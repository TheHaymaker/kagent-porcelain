package messaging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/components"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Audit event types the driver records. Kept here rather than in package
// audit so the messaging layer owns its vocabulary; the dotted shape matches.
const (
	AuditTurn            = "messaging.turn"
	AuditDenied          = "messaging.denied"
	AuditDecisionRefused = "messaging.decision_refused"
)

// ErrNotLinked means the sender's channel identity reaches no Workbench person.
var ErrNotLinked = errors.New("channel identity is not linked to a Workbench account")

// Agent is the part of kagent the driver needs. kagent.Loopback implements
// it; every call is made as the person, so kagent's own ownership and
// authorization checks apply exactly as they do to the web app.
type Agent interface {
	CreateSession(ctx context.Context, as, agent, name string) (string, error)
	Stream(ctx context.Context, as, agent string, msg hitl.Message, yield func(kagent.Event) error) error
	Follow(ctx context.Context, as, agent, taskID string, yield func(kagent.Event) error) error
}

// Approvals is the part of the approval service the driver needs. Decisions
// go through it, never around it, so separation of duties holds in chat as
// it does on the web: a requester still cannot approve their own production
// deploy.
type Approvals interface {
	SyncSession(ctx context.Context, c identity.Caller, sessionID string) error
	Decide(ctx context.Context, c identity.Caller, d approval.Decision) (store.Approval, error)
	Viewable(c identity.Caller, a store.Approval, auditor bool) bool
}

// Driver runs chat turns for every channel.
type Driver struct {
	Store     *store.Store
	Agent     Agent
	Approvals Approvals
	Audit     audit.Recorder
	// Components validates surfaces before they are drawn. Optional.
	Components *components.Validator
	// Work receives messages that mention someone other than the bot.
	Work WorkSink
	// DefaultAgent (namespace/name) answers new conversations.
	DefaultAgent string
	// PublicURL is the web app's address, for links.
	PublicURL string
	// StreamInterval is how often a growing reply is redrawn in place. Zero
	// posts each reply once, when the agent stops or shows a card.
	StreamInterval time.Duration
	// TurnTimeout bounds one turn. Zero means 30 minutes.
	TurnTimeout time.Duration
	Log         *slog.Logger

	mu       sync.Mutex
	channels map[string]Channel
	locks    map[string]*sync.Mutex
	wg       sync.WaitGroup
	now      func() time.Time
}

// maxLegs bounds how many times one turn follows a task that resumed by
// itself (a remembered answer decided its approval).
const maxLegs = 5

// AddChannel registers a channel's transport and renderer.
func (d *Driver) AddChannel(c Channel) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.channels == nil {
		d.channels = map[string]Channel{}
	}
	d.channels[c.Transport.Channel()] = c
}

func (d *Driver) channel(name string) (Channel, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.channels[name]
	return c, ok
}

func (d *Driver) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.Default()
}

func (d *Driver) clock() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

// lock serialises turns in one conversation: a second message waits for the
// first reply rather than racing it into the same session.
func (d *Driver) lock(key string) func() {
	d.mu.Lock()
	if d.locks == nil {
		d.locks = map[string]*sync.Mutex{}
	}
	m, ok := d.locks[key]
	if !ok {
		m = &sync.Mutex{}
		d.locks[key] = m
	}
	d.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// Dispatch handles a message in the background. Channels such as Teams
// expect their webhook to answer within seconds, while a turn can stream
// for minutes; replies go out through the transport.
func (d *Driver) Dispatch(m InboundMessage) {
	d.background(func(ctx context.Context) {
		if err := d.Handle(ctx, m); err != nil {
			d.log().ErrorContext(ctx, "messaging turn failed", "channel", m.Conversation.Channel, "error", err)
		}
	})
}

func (d *Driver) background(fn func(ctx context.Context)) {
	timeout := d.TurnTimeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		fn(ctx)
	}()
}

// Wait blocks until background work has finished, for tests and shutdown.
func (d *Driver) Wait() { d.wg.Wait() }

// Handle processes one inbound message to the end.
func (d *Driver) Handle(ctx context.Context, m InboundMessage) error {
	ch, ok := d.channel(m.Conversation.Channel)
	if !ok {
		return fmt.Errorf("no channel %q", m.Conversation.Channel)
	}
	caller, err := d.resolve(ctx, m.Conversation.Channel, m.From)
	if err != nil {
		if !errors.Is(err, ErrNotLinked) {
			return err
		}
		return d.denied(ctx, ch, m)
	}
	if m.Conversation.Personal {
		if err := d.Store.SetMessagingContact(ctx, m.Conversation.Channel, caller.ID, m.Conversation.ReplyRef); err != nil {
			d.log().WarnContext(ctx, "record messaging contact", "error", err)
		}
	}
	if m.Action != nil {
		switch m.Action.Kind {
		case ActionDecide:
			return d.decide(ctx, ch, caller, m)
		case ActionComponent:
			return d.press(ctx, ch, caller, m)
		}
		return nil
	}
	d.offerWork(ctx, caller, m)
	text := strings.TrimSpace(m.Text)
	if !m.AddressedToBot || text == "" {
		return nil
	}
	if strings.EqualFold(text, "help") {
		_, err := d.post(ctx, ch, m.Conversation.ReplyRef, OutboundUpdate{Kind: UpdateNotice, Title: "Workbench in Teams",
			Text: "Tell me what you need in plain words and an agent will work on it here, as in the web app. " +
				"When it asks for approval you'll get a card; approvals that need someone else go to them. " +
				"In a channel, mention me to start; each thread is its own conversation.",
			Link: d.link("/")})
		return err
	}
	unlock := d.lock(lockKey(m.Conversation.Channel, m.Conversation.Key, caller.ID))
	defer unlock()
	conv, err := d.conversation(ctx, ch, caller, m.Conversation, text)
	if err != nil {
		d.postText(ctx, ch, m.Conversation.ReplyRef, "I couldn't start a conversation with the agent. Try again in a moment.")
		return err
	}
	conv.ReplyRef = m.Conversation.ReplyRef
	msg := hitl.Message{MessageID: uuid.NewString(), ContextID: conv.SessionID, Role: "ROLE_USER", Parts: []hitl.Part{{Text: text}}}
	if conv.PendingAskID != "" && conv.PendingTaskID != "" {
		msg = askUserAnswer(conv, msg, text)
	}
	t := d.newTurn(ch, caller, conv, "message", text)
	return d.run(ctx, t, func(ctx context.Context, yield func(kagent.Event) error) error {
		return d.Agent.Stream(ctx, caller.ID, conv.Agent, msg, yield)
	})
}

func lockKey(channel, key, person string) string { return channel + "\x00" + key + "\x00" + person }

// resolve turns a channel identity into a Workbench caller through an
// identity link. There is no other way in: deny by default.
func (d *Driver) resolve(ctx context.Context, channel string, id Identity) (identity.Caller, error) {
	if id.Issuer == "" || id.Subject == "" {
		return identity.Caller{}, ErrNotLinked
	}
	personID, err := d.Store.ResolveLink(ctx, id.Issuer, id.Subject)
	if errors.Is(err, store.ErrNotFound) {
		return identity.Caller{}, ErrNotLinked
	}
	if err != nil {
		return identity.Caller{}, err
	}
	return d.callerFor(ctx, channel, personID)
}

func (d *Driver) callerFor(ctx context.Context, channel, personID string) (identity.Caller, error) {
	p, err := d.Store.GetPerson(ctx, personID)
	if err != nil {
		return identity.Caller{}, err
	}
	// Groups are those of the person's last company sign-in, as for any
	// linked identity (ADR 0004).
	return identity.Caller{ID: p.ID, Email: p.Email, Name: p.DisplayName, Groups: p.Groups, Surface: channel}, nil
}

func (d *Driver) denied(ctx context.Context, ch Channel, m InboundMessage) error {
	if !m.AddressedToBot && m.Action == nil {
		// Channel chatter that was not for the bot asks for nothing.
		return nil
	}
	d.Audit.Record(ctx, store.AuditEvent{Type: AuditDenied, Surface: m.Conversation.Channel,
		Summary: "Message from an unlinked " + m.Conversation.Channel + " account was not sent to an agent",
		Detail:  map[string]any{"issuer": m.From.Issuer, "subject": m.From.Subject, "action": m.Action != nil}})
	_, err := d.post(ctx, ch, m.Conversation.ReplyRef, OutboundUpdate{Kind: UpdateSignIn,
		Title: "Link your account to use Workbench here",
		Text: "I don't know who you are in Workbench yet. Sign in to Workbench, open Settings and link this " +
			"Microsoft account; then message me again.",
		Link: d.link("/settings")})
	return err
}

func (d *Driver) offerWork(ctx context.Context, caller identity.Caller, m InboundMessage) {
	if d.Work == nil {
		return
	}
	others := 0
	for _, mn := range m.Mentions {
		if !mn.Bot {
			others++
		}
	}
	if others == 0 {
		return
	}
	if err := d.Work.Offer(ctx, WorkItem{Channel: m.Conversation.Channel, ConversationKey: m.Conversation.Key, MessageID: m.ID,
		PersonID: caller.ID, Text: m.Text, Mentions: m.Mentions, ReplyRef: m.Conversation.ReplyRef}); err != nil {
		d.log().WarnContext(ctx, "offer message to ingestion", "error", err)
	}
}

// conversation returns the session this channel conversation drives,
// starting one the first time.
func (d *Driver) conversation(ctx context.Context, ch Channel, caller identity.Caller, ref ConversationRef, firstText string) (store.MessagingConversation, error) {
	conv, err := d.Store.GetMessagingConversation(ctx, ref.Channel, ref.Key, caller.ID)
	if err == nil {
		return conv, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return conv, err
	}
	if d.DefaultAgent == "" {
		return conv, errors.New("messaging: no default agent configured")
	}
	name, _ := Redact(firstText)
	if utf8.RuneCountInString(name) > 60 {
		name = string([]rune(name)[:57]) + "…"
	}
	sessionID, err := d.Agent.CreateSession(ctx, caller.ID, d.DefaultAgent, name)
	if err != nil {
		return conv, fmt.Errorf("create session: %w", err)
	}
	conv, _, err = d.Store.CreateMessagingConversation(ctx, store.MessagingConversation{Channel: ref.Channel, ConversationKey: ref.Key,
		PersonID: caller.ID, SessionID: sessionID, Agent: d.DefaultAgent, ReplyRef: ref.ReplyRef})
	return conv, err
}

// askUserAnswer turns the person's reply into the answer to the agent's
// pending question: one line per question when it asked several.
func askUserAnswer(conv store.MessagingConversation, msg hitl.Message, text string) hitl.Message {
	n := max(conv.PendingQuestions, 1)
	lines := []string{text}
	if n > 1 {
		lines = strings.SplitN(text, "\n", n)
		for len(lines) < n {
			lines = append(lines, "")
		}
	}
	answers := make([]any, n)
	for i := range n {
		answers[i] = map[string]any{"answer": []any{strings.TrimSpace(lines[i])}}
	}
	msg.TaskID = conv.PendingTaskID
	msg.Extensions = []string{hitl.ExtensionURI}
	msg.Metadata = map[string]any{hitl.ExtensionURI: map[string]any{"type": "ask_user_response", "id": conv.PendingAskID, "answers": answers}}
	return msg
}

func (d *Driver) link(path string) string {
	if d.PublicURL == "" {
		return ""
	}
	return strings.TrimRight(d.PublicURL, "/") + path
}

// post renders and posts one update.
func (d *Driver) post(ctx context.Context, ch Channel, ref json.RawMessage, u OutboundUpdate) (string, error) {
	payload, err := ch.Renderer.Render(u)
	if err != nil {
		return "", err
	}
	return ch.Transport.Post(ctx, ref, payload)
}

func (d *Driver) replace(ctx context.Context, ch Channel, ref json.RawMessage, id string, u OutboundUpdate) error {
	payload, err := ch.Renderer.Render(u)
	if err != nil {
		return err
	}
	return ch.Transport.Replace(ctx, ref, id, payload)
}

func (d *Driver) postText(ctx context.Context, ch Channel, ref json.RawMessage, text string) {
	text, _ = Redact(text)
	if _, err := d.post(ctx, ch, ref, OutboundUpdate{Kind: UpdateText, Text: text}); err != nil {
		d.log().WarnContext(ctx, "post to channel", "error", err)
	}
}
