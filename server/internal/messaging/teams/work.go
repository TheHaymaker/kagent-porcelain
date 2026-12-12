package teams

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/messaging"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// This file joins Teams to work ingestion (ADR 0009): a channel message that
// mentions a crew becomes a work item, and a bot's reply to that item is
// posted back into the message's thread.

// Ingest is ingestion's Teams receiver. ingest.Receivers implements it.
type Ingest interface {
	Teams(ctx context.Context, m ingest.TeamsMessage) error
}

// Crews finds a crew by slug. crew.Service implements it.
type Crews interface {
	Lookup(ctx context.Context, ref string) (store.Crew, error)
}

// WorkSink implements messaging.WorkSink: of a message's mentions, the
// first that names a live crew (by its slug, as a Teams tag such as
// @payments, or "payments crew") makes the message that crew's work.
// Mentions of people are not work.
type WorkSink struct {
	Ingest Ingest
	Crews  Crews
	Now    func() time.Time
}

var _ messaging.WorkSink = WorkSink{}

// Offer implements messaging.WorkSink.
func (w WorkSink) Offer(ctx context.Context, item messaging.WorkItem) error {
	if item.Channel != ChannelName {
		return nil
	}
	slug, err := w.crew(ctx, item.Mentions)
	if err != nil || slug == "" {
		return err
	}
	ref, err := readRef(item.ReplyRef)
	if err != nil {
		return err
	}
	conv, thread := splitThread(ref.ConversationID)
	at := time.Now()
	if w.Now != nil {
		at = w.Now()
	}
	return w.Ingest.Teams(ctx, ingest.TeamsMessage{ConversationID: conv, MessageID: item.MessageID, ThreadID: thread,
		ServiceURL: ref.ServiceURL, Crew: slug, Text: item.Text, Sender: item.PersonID, PersonID: item.PersonID, Time: at})
}

func (w WorkSink) crew(ctx context.Context, mentions []messaging.Mention) (string, error) {
	for _, m := range mentions {
		if m.Bot {
			continue
		}
		for _, slug := range crewSlugs(m.Name) {
			c, err := w.Crews.Lookup(ctx, slug)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return "", err
			}
			if !c.Archived {
				return c.Slug, nil
			}
		}
	}
	return "", nil
}

// crewSlugs are the slugs a mention's name could mean: "Payments Crew" may
// be crew payments-crew or crew payments.
func crewSlugs(name string) []string {
	s := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "@")))
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '_' }), "-")
	if s == "" {
		return nil
	}
	out := []string{s}
	if base, ok := strings.CutSuffix(s, "-crew"); ok && base != "" {
		out = append(out, base)
	}
	return out
}

// splitThread separates a channel thread's root message from its
// conversation ID ("19:…@thread.tacv2;messageid=123").
func splitThread(id string) (conversation, root string) {
	conversation, root, _ = strings.Cut(id, ";messageid=")
	return conversation, root
}

// isChannel reports whether a conversation is a Teams channel, the only
// kind whose messages have reply threads. Chats are not threaded.
func isChannel(conversation string) bool {
	return strings.Contains(conversation, "@thread.tacv2") || strings.Contains(conversation, "@thread.skype")
}

// Reply implements writeback.TeamsReplier: a bot's reply to a work item,
// in the thread of the message that raised it (or the chat it came from).
// The text is redacted like everything else the bot posts to Teams.
func (t *Transport) Reply(ctx context.Context, ref map[string]string, text string) (string, error) {
	conv, root := splitThread(ref["conversation"])
	if root == "" {
		root = ref["replyTo"]
	}
	if conv == "" || ref["serviceUrl"] == "" {
		return "", fmt.Errorf("teams: a reply needs a conversation and a service URL")
	}
	if root != "" && isChannel(conv) {
		conv += ";messageid=" + root
	}
	redacted, _ := messaging.Redact(text)
	payload, err := Renderer{}.Render(messaging.OutboundUpdate{Kind: messaging.UpdateText, Text: redacted})
	if err != nil {
		return "", err
	}
	return t.Connector.Send(ctx, ref["serviceUrl"], conv, payload)
}
