package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// turn is one exchange: the stream of a reply, drawn into a channel as it
// arrives.
type turn struct {
	d      *Driver
	ch     Channel
	caller identity.Caller
	conv   store.MessagingConversation
	kind   string // message, action, follow
	said   string

	// The reply text being written, and the message it is drawn in.
	buf    strings.Builder
	msgID  string
	shown  string
	lastAt time.Time

	surfaces  map[string]*Surface
	surfaceAt map[string]string

	state      string
	taskID     string
	pause      *hitl.Message
	redactions int
	cards      int
	failure    string
}

func (d *Driver) newTurn(ch Channel, caller identity.Caller, conv store.MessagingConversation, kind, said string) *turn {
	return &turn{d: d, ch: ch, caller: caller, conv: conv, kind: kind, said: said,
		surfaces: map[string]*Surface{}, surfaceAt: map[string]string{}}
}

type streamFunc func(ctx context.Context, yield func(kagent.Event) error) error

// run streams the turn, then deals with how it stopped: a pause becomes
// approval cards or a question; a task that resumed on its own (a
// remembered answer) is followed to its next stop.
func (d *Driver) run(ctx context.Context, t *turn, stream streamFunc) error {
	if _, err := d.post(ctx, t.ch, t.conv.ReplyRef, OutboundUpdate{Kind: UpdateTyping}); err != nil {
		d.log().DebugContext(ctx, "typing indicator", "error", err)
	}
	t.conv.PendingTaskID, t.conv.PendingAskID, t.conv.PendingQuestions = "", "", 0
	var streamErr error
	for leg := 0; leg < maxLegs; leg++ {
		r := newReader()
		t.state, t.pause = "", nil
		streamErr = stream(ctx, func(ev kagent.Event) error {
			for _, p := range r.read(ev) {
				t.apply(ctx, p)
			}
			return nil
		})
		t.pushText(ctx, true)
		if streamErr != nil || t.state != hitl.StateInputRequired {
			break
		}
		if !t.paused(ctx) {
			break
		}
		taskID := t.taskID
		stream = func(ctx context.Context, yield func(kagent.Event) error) error {
			return d.Agent.Follow(ctx, t.conv.PersonID, t.conv.Agent, taskID, yield)
		}
	}
	if streamErr != nil {
		t.failure = streamErr.Error()
		msg, _ := Redact(streamErr.Error())
		_, _ = d.post(ctx, t.ch, t.conv.ReplyRef, OutboundUpdate{Kind: UpdateNotice, Title: "The agent could not be reached",
			Text: msg, Link: d.link("/c/" + t.conv.SessionID)})
	} else if t.state == hitl.StateFailed || t.state == hitl.StateRejected || t.state == hitl.StateCanceled {
		_, _ = d.post(ctx, t.ch, t.conv.ReplyRef, OutboundUpdate{Kind: UpdateNotice, Title: "The agent stopped",
			Text: "The task ended as " + strings.ToLower(strings.TrimPrefix(t.state, "TASK_STATE_")) + ".", Link: d.link("/c/" + t.conv.SessionID)})
	}
	if t.conv.ID != "" {
		if err := d.Store.TouchMessagingConversation(ctx, t.conv); err != nil {
			d.log().WarnContext(ctx, "record messaging turn", "error", err)
		}
	}
	t.record(ctx)
	return nil
}

func (t *turn) apply(ctx context.Context, p piece) {
	switch p.kind {
	case pieceText:
		if p.newBlock && t.buf.Len() > 0 {
			t.buf.WriteString("\n\n")
		}
		t.buf.WriteString(p.text)
		if t.d.StreamInterval > 0 && t.d.clock().Sub(t.lastAt) >= t.d.StreamInterval {
			t.pushText(ctx, false)
		}
	case pieceSurface:
		t.pushText(ctx, true)
		t.surface(ctx, p.a2ui)
	case pieceStatus:
		if p.state != "" {
			t.state = p.state
		}
		if p.taskID != "" {
			t.taskID = p.taskID
		}
		if p.state == hitl.StateInputRequired {
			t.pause = p.message
		}
	}
}

// pushText draws the reply so far. Mid-stream it shows text only up to the
// last whitespace, so a credential still arriving token by token is never
// shown half-written (and so unrecognisable to the redactor). final ends the
// message: later text starts a new one.
func (t *turn) pushText(ctx context.Context, final bool) {
	text := t.buf.String()
	if !final {
		cut := strings.LastIndexFunc(text, unicode.IsSpace)
		if cut < 0 {
			return
		}
		text = text[:cut]
	}
	red, n := Redact(text)
	red = strings.TrimSpace(red)
	if red != "" && red != t.shown {
		u := OutboundUpdate{Kind: UpdateText, Text: red}
		if t.msgID == "" {
			id, err := t.d.post(ctx, t.ch, t.conv.ReplyRef, u)
			if err != nil {
				t.d.log().WarnContext(ctx, "post reply", "error", err)
			}
			t.msgID = id
		} else if err := t.d.replace(ctx, t.ch, t.conv.ReplyRef, t.msgID, u); err != nil {
			t.d.log().WarnContext(ctx, "update reply", "error", err)
		}
		t.shown = red
		t.lastAt = t.d.clock()
	}
	if final {
		t.redactions += n
		t.buf.Reset()
		t.msgID, t.shown = "", ""
	}
}

// surface folds A2UI messages into their surfaces and draws each one,
// replacing the card drawn for it earlier in the turn.
func (t *turn) surface(ctx context.Context, msgs []map[string]any) {
	bySurface := map[string][]map[string]any{}
	var order []string
	for _, m := range msgs {
		id := SurfaceIDOf(m)
		if id == "" {
			continue
		}
		if _, ok := bySurface[id]; !ok {
			order = append(order, id)
		}
		bySurface[id] = append(bySurface[id], m)
	}
	for _, id := range order {
		batch := bySurface[id]
		if v := t.d.Components; v != nil {
			if _, err := v.Validate(batch); err != nil {
				t.d.log().WarnContext(ctx, "surface refused", "surface", id, "error", err)
				continue
			}
		}
		s, ok := t.surfaces[id]
		if !ok {
			s = NewSurface(id)
			t.surfaces[id] = s
		}
		for _, m := range batch {
			s.Apply(m)
		}
		if s.Deleted {
			continue
		}
		red, n := s.Redacted()
		t.redactions += n
		u := OutboundUpdate{Kind: UpdateSurface, Surface: red, Approvals: t.d.approvalViews(ctx, t.caller, red.ApprovalIDs())}
		if at, ok := t.surfaceAt[id]; ok && at != "" {
			if err := t.d.replace(ctx, t.ch, t.conv.ReplyRef, at, u); err != nil {
				t.d.log().WarnContext(ctx, "update surface", "error", err)
			}
			continue
		}
		at, err := t.d.post(ctx, t.ch, t.conv.ReplyRef, u)
		if err != nil {
			t.d.log().WarnContext(ctx, "post surface", "error", err)
		}
		t.surfaceAt[id] = at
	}
}

// paused deals with a stop for input. It reports true when the task has
// already resumed (every call was decided by a remembered answer) and
// should be followed.
func (t *turn) paused(ctx context.Context) bool {
	req, ok := hitl.ReadRequest(t.taskID, t.conv.SessionID, t.pause)
	if !ok {
		_, _ = t.d.post(ctx, t.ch, t.conv.ReplyRef, OutboundUpdate{Kind: UpdateNotice, Title: "The agent is waiting for you",
			Text: "It needs input this chat can't show. Open the conversation in Workbench to answer.", Link: t.d.link("/c/" + t.conv.SessionID)})
		return false
	}
	if req.Kind == hitl.KindAskUser {
		questions := askUserQuestions(t.pause)
		t.conv.PendingTaskID, t.conv.PendingAskID, t.conv.PendingQuestions = req.TaskID, req.AskUserID, max(len(questions), 1)
		text := hintOr(req.Hint, "The agent has a question.")
		if len(questions) > 0 {
			text = strings.Join(questions, "\n\n")
		}
		if len(questions) > 1 {
			text += "\n\nReply with one line per question."
		} else {
			text += "\n\nReply here to answer."
		}
		text, _ = Redact(text)
		_, _ = t.d.post(ctx, t.ch, t.conv.ReplyRef, OutboundUpdate{Kind: UpdateText, Text: text})
		return false
	}
	// A tool approval: the approval service turns the pause into approvals
	// (routing, separation of duties, remembered answers) exactly as it does
	// for the web app.
	if err := t.d.Approvals.SyncSession(ctx, t.caller, t.conv.SessionID); err != nil {
		t.d.log().WarnContext(ctx, "sync approvals", "session", t.conv.SessionID, "error", err)
	}
	list, err := t.d.Store.ListSessionApprovals(ctx, t.conv.SessionID)
	if err != nil {
		t.d.log().WarnContext(ctx, "list approvals", "error", err)
		return false
	}
	pending, decided := 0, 0
	for _, a := range list {
		if a.TaskID != req.TaskID {
			continue
		}
		switch {
		case a.State == store.ApprovalPending && a.Fingerprint == req.Fingerprint():
			pending++
			t.d.postApproval(ctx, t.ch, t.conv.ReplyRef, t.caller, a)
			t.cards++
		case a.State != store.ApprovalPending && a.Fingerprint == req.Fingerprint():
			decided++
		}
	}
	return pending == 0 && decided > 0
}

func askUserQuestions(m *hitl.Message) []string {
	if m == nil {
		return nil
	}
	payload, _ := m.Metadata[hitl.ExtensionURI].(map[string]any)
	list, _ := payload["questions"].([]any)
	var out []string
	for _, q := range list {
		entry, ok := q.(map[string]any)
		if !ok {
			continue
		}
		text, _ := entry["question"].(string)
		if text == "" {
			continue
		}
		if choices, ok := entry["choices"].([]any); ok && len(choices) > 0 {
			var cs []string
			for _, c := range choices {
				if s, ok := c.(string); ok {
					cs = append(cs, s)
				}
			}
			text += " (" + strings.Join(cs, " / ") + ")"
		}
		out = append(out, text)
	}
	return out
}

// postApproval draws an approval as viewer sees it and remembers the card,
// so a decision can redraw it.
func (d *Driver) postApproval(ctx context.Context, ch Channel, ref json.RawMessage, viewer identity.Caller, a store.Approval) {
	view := d.approvalView(ctx, viewer, a)
	id, err := d.post(ctx, ch, ref, OutboundUpdate{Kind: UpdateApproval, Approval: &view})
	if err != nil {
		d.log().WarnContext(ctx, "post approval card", "approval", a.ID, "error", err)
		return
	}
	if id == "" {
		return
	}
	if err := d.Store.AddMessagingCard(ctx, store.MessagingCard{ApprovalID: a.ID, Channel: ch.Transport.Channel(), ActivityID: id,
		ViewerID: viewer.ID, ReplyRef: ref}); err != nil {
		d.log().WarnContext(ctx, "record approval card", "error", err)
	}
}

// approvalViews fetches the approvals a surface's ApprovalCards point at,
// as the viewer may see them. A card for an approval the viewer may not see
// gets no view and so no buttons.
func (d *Driver) approvalViews(ctx context.Context, viewer identity.Caller, ids []string) map[string]ApprovalView {
	if len(ids) == 0 {
		return nil
	}
	out := map[string]ApprovalView{}
	for _, id := range ids {
		a, err := d.Store.GetApproval(ctx, id)
		if err != nil || !d.Approvals.Viewable(viewer, a, false) {
			continue
		}
		out[id] = d.approvalView(ctx, viewer, a)
	}
	return out
}

func (d *Driver) approvalView(ctx context.Context, viewer identity.Caller, a store.Approval) ApprovalView {
	v := ApprovalView{ID: a.ID, Kind: string(a.Kind), State: a.State, Reason: a.Reason, Link: d.link("/approvals/" + a.ID)}
	for _, c := range a.Calls {
		v.Calls = append(v.Calls, c.Name)
	}
	v.Title = "Approval needed: " + describe(a)
	if a.State != store.ApprovalPending {
		v.Title = strings.ToUpper(a.State[:1]) + a.State[1:] + ": " + describe(a)
	}
	v.Summary, _ = Redact(a.Hint)
	v.Requester = d.personName(ctx, a.RequesterID)
	if a.DecidedByID != "" {
		v.DecidedBy = d.personName(ctx, a.DecidedByID)
	}
	v.MayDecide = a.State == store.ApprovalPending && a.Routing().MayDecide(policyDecider(viewer))
	v.ReasonRequired = a.Kind.AlwaysAsk()
	if a.State == store.ApprovalPending && !v.MayDecide {
		v.WaitingOn = slices.Clone(a.ApproverGroups)
	}
	return v
}

func (d *Driver) personName(ctx context.Context, id string) string {
	p, err := d.Store.GetPerson(ctx, id)
	if err != nil {
		return id
	}
	return firstNonEmpty(p.DisplayName, p.Email, p.ID)
}

func describe(a store.Approval) string {
	names := make([]string, len(a.Calls))
	for i, c := range a.Calls {
		names[i] = c.Name
	}
	tools := strings.Join(names, ", ")
	switch a.Kind {
	case "production_deploy":
		return "production deploy"
	case "ordinary", "":
		return tools
	}
	return strings.ReplaceAll(string(a.Kind), "_", " ") + " (" + tools + ")"
}

// record audits the turn: who directed it, through which channel, and how
// it ended. The person's words are kept short and redacted.
func (t *turn) record(ctx context.Context) {
	said, _ := Redact(t.said)
	if utf8.RuneCountInString(said) > 120 {
		said = string([]rune(said)[:117]) + "…"
	}
	detail := map[string]any{"channel": t.ch.Transport.Channel(), "conversation": t.conv.ID, "kind": t.kind,
		"state": t.state, "redactions": t.redactions, "approvalCards": t.cards, "bot": t.ch.Transport.Channel() + "-bot"}
	if t.failure != "" {
		detail["error"], _ = Redact(t.failure)
	}
	t.d.Audit.Record(ctx, store.AuditEvent{Type: AuditTurn, ActorID: t.caller.ID, SessionID: t.conv.SessionID, TaskID: t.taskID,
		Surface: t.ch.Transport.Channel(), Summary: fmt.Sprintf("%s %s: %s", t.ch.Transport.Channel(), t.kind, said), Detail: detail})
}

func hintOr(h, fallback string) string { return firstNonEmpty(h, fallback) }

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
