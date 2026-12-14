package messaging

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/components"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func policyDecider(c identity.Caller) policy.Decider {
	return policy.Decider{ID: c.ID, Groups: c.Groups}
}

// decide takes an Approve or Refuse pressed on a card. The card carries only
// the approval's id and the verdict; the approval itself, and whether this
// person may decide it, come from the approval service (ADR 0003).
func (d *Driver) decide(ctx context.Context, ch Channel, caller identity.Caller, m InboundMessage) error {
	act := m.Action
	a, err := d.Store.GetApproval(ctx, act.ApprovalID)
	if err != nil || !d.Approvals.Viewable(caller, a, false) {
		d.refused(ctx, caller, act, "not found or not visible")
		d.postText(ctx, ch, m.Conversation.ReplyRef, "That approval doesn't exist or isn't one you can see.")
		return nil
	}
	decided, err := d.Approvals.Decide(ctx, caller, approval.Decision{ApprovalID: a.ID, Approved: act.Approve, Reason: act.Reason})
	if err != nil {
		d.refused(ctx, caller, act, err.Error())
		msg := "That decision wasn't recorded."
		switch {
		case errors.Is(err, approval.ErrPermission), errors.Is(err, approval.ErrInvalid), errors.Is(err, approval.ErrConflict):
			// These messages are written for the person who will read them.
			msg += " " + upperFirst(trimSentinel(err.Error())) + "."
		}
		d.postText(ctx, ch, m.Conversation.ReplyRef, msg)
		return nil
	}
	if d.redrawCards(ctx, decided) == 0 {
		d.postText(ctx, ch, m.Conversation.ReplyRef, verdict(decided.State == store.ApprovalApproved)+": "+describe(decided)+".")
	}
	d.resume(decided)
	return nil
}

func (d *Driver) refused(ctx context.Context, caller identity.Caller, act *Action, why string) {
	d.Audit.Record(ctx, store.AuditEvent{Type: AuditDecisionRefused, ActorID: caller.ID, ApprovalID: act.ApprovalID, Surface: caller.Surface,
		Summary: "A decision pressed in " + caller.Surface + " was not recorded", Detail: map[string]any{"approve": act.Approve, "error": why}})
}

// trimSentinel drops the "permission denied: " style prefix the approval
// errors wrap their message in.
func trimSentinel(s string) string {
	for _, e := range []error{approval.ErrPermission, approval.ErrInvalid, approval.ErrConflict} {
		s = strings.TrimPrefix(s, e.Error()+": ")
	}
	return s
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func verdict(approved bool) string {
	if approved {
		return "Allowed"
	}
	return "Refused"
}

// redrawCards redraws every card posted for an approval, each for its own
// viewer, and returns how many it redrew.
func (d *Driver) redrawCards(ctx context.Context, a store.Approval) int {
	cards, err := d.Store.MessagingCards(ctx, a.ID)
	if err != nil {
		d.log().WarnContext(ctx, "list approval cards", "error", err)
		return 0
	}
	n := 0
	for _, c := range cards {
		ch, ok := d.channel(c.Channel)
		if !ok {
			continue
		}
		viewer, err := d.callerFor(ctx, c.Channel, c.ViewerID)
		if err != nil {
			continue
		}
		view := d.approvalView(ctx, viewer, a)
		if err := d.replace(ctx, ch, c.ReplyRef, c.ActivityID, OutboundUpdate{Kind: UpdateApproval, Approval: &view}); err != nil {
			d.log().WarnContext(ctx, "redraw approval card", "approval", a.ID, "error", err)
			continue
		}
		n++
	}
	return n
}

// resume follows a decided approval's task, in the background, into the
// requester's channel conversation, so whoever asked sees the agent carry on
// wherever the decision was taken.
func (d *Driver) resume(a store.Approval) {
	if a.TaskID == "" || a.SessionID == "" {
		return
	}
	d.background(func(ctx context.Context) {
		convs, err := d.Store.MessagingConversationsForSession(ctx, a.SessionID)
		if err != nil {
			d.log().WarnContext(ctx, "find conversation to resume", "error", err)
			return
		}
		for _, conv := range convs {
			if conv.PersonID != a.RequesterID {
				continue
			}
			ch, ok := d.channel(conv.Channel)
			if !ok {
				continue
			}
			caller, err := d.callerFor(ctx, conv.Channel, conv.PersonID)
			if err != nil {
				return
			}
			unlock := d.lock(lockKey(conv.Channel, conv.ConversationKey, conv.PersonID))
			defer unlock()
			t := d.newTurn(ch, caller, conv, "follow", "resumed after "+describe(a))
			_ = d.run(ctx, t, func(ctx context.Context, yield func(kagent.Event) error) error {
				return d.Agent.Follow(ctx, conv.PersonID, conv.Agent, a.TaskID, yield)
			})
			return
		}
	})
}

// press sends an A2UI Button's action back to the agent, as the web app's
// ComponentService.SendAction does. The surface must belong to this
// conversation's session: a card cannot steer someone else's agent.
func (d *Driver) press(ctx context.Context, ch Channel, caller identity.Caller, m InboundMessage) error {
	act := m.Action
	if act.Event == "" || len(act.Event) > 128 {
		return nil
	}
	unlock := d.lock(lockKey(m.Conversation.Channel, m.Conversation.Key, caller.ID))
	defer unlock()
	conv, err := d.Store.GetMessagingConversation(ctx, m.Conversation.Channel, m.Conversation.Key, caller.ID)
	if err != nil {
		d.postText(ctx, ch, m.Conversation.ReplyRef, "That button belongs to a conversation you don't have here.")
		return nil
	}
	candidates, err := d.Store.FindSurface(ctx, act.SurfaceID)
	if err != nil {
		return err
	}
	found := false
	for _, sf := range candidates {
		if sf.SessionID == conv.SessionID {
			found = true
			break
		}
	}
	if !found {
		d.postText(ctx, ch, m.Conversation.ReplyRef, "That button has expired.")
		return nil
	}
	conv.ReplyRef = m.Conversation.ReplyRef
	action := map[string]any{"version": components.Version, "action": map[string]any{
		"name": act.Event, "surfaceId": act.SurfaceID, "sourceComponentId": act.ComponentID, "context": act.Context,
	}}
	msg := hitl.Message{MessageID: uuid.NewString(), ContextID: conv.SessionID, Role: "ROLE_USER", Parts: []hitl.Part{
		{Text: fmt.Sprintf("(pressed %q)", act.Event)},
		{Data: []any{action}, Metadata: map[string]any{"mimeType": components.MimeType}},
	}}
	d.Audit.Record(ctx, store.AuditEvent{Type: audit.ComponentAction, ActorID: caller.ID, SessionID: conv.SessionID, Surface: caller.Surface,
		Summary: fmt.Sprintf("Pressed %q", act.Event)})
	t := d.newTurn(ch, caller, conv, "action", act.Event)
	return d.run(ctx, t, func(ctx context.Context, yield func(kagent.Event) error) error {
		return d.Agent.Stream(ctx, caller.ID, conv.Agent, msg, yield)
	})
}
