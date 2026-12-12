package approval

import (
	"context"
	"fmt"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Applier carries out an approved action that no kagent pause wraps. It is
// called once, when an eligible person allows the approval.
type Applier interface {
	ApplyApproved(ctx context.Context, a store.Approval) error
}

// ActionRequest asks for an approval of something Workbench itself will do
// once it is allowed, rather than a paused tool call resuming. The policy
// routes it like any other approval of its kind, so separation of duties and
// the audit trail are the same.
type ActionRequest struct {
	Kind policy.Kind
	// RequesterID is the person the action is for; the policy decides
	// whether they may decide it themselves.
	RequesterID string
	// ActorID is who asked (a bot, "bot:<id>"), for the audit trail.
	ActorID   string
	Agent     string
	SessionID string
	Hint      string
	Call      hitl.Tool
	Surface   string
}

// RequestAction opens an approval for an action. Its Applier runs when it
// is allowed; a refusal changes nothing.
func (s *Service) RequestAction(ctx context.Context, r ActionRequest) (store.Approval, error) {
	if !r.Kind.Valid() || r.Kind == policy.Ordinary {
		return store.Approval{}, fmt.Errorf("%w: %q is not an action kind", ErrInvalid, r.Kind)
	}
	if r.RequesterID == "" || r.Agent == "" {
		return store.Approval{}, fmt.Errorf("%w: an action needs a requester and an agent", ErrInvalid)
	}
	if s.Appliers[r.Kind] == nil {
		return store.Approval{}, fmt.Errorf("%w: nothing can carry out a %s", ErrInvalid, r.Kind)
	}
	// A configured policy that does not mention the kind would route it as
	// ordinary, for the requester alone. Refuse instead: closed, not open.
	if s.Policy.For(r.Kind).Kind != r.Kind {
		return store.Approval{}, fmt.Errorf("%w: the approval policy does not say who decides a %s; add it to the policy", ErrInvalid, r.Kind)
	}
	// A crew's ceiling narrows who decides its bots' requests too.
	var ceilings []sessionCeiling
	if r.SessionID != "" {
		var err error
		if ceilings, err = s.ceilings(ctx, r.SessionID); err != nil {
			return store.Approval{}, err
		}
	}
	route := s.route(r.Kind, r.RequesterID, ceilings)
	if r.Call.ID == "" {
		r.Call.ID = string(r.Kind)
	}
	a, _, err := s.Store.CreateApproval(ctx, store.Approval{
		Fingerprint: "action:" + store.NewID("f"), SessionID: r.SessionID, Agent: r.Agent, RequesterID: r.RequesterID,
		Kind: r.Kind, Hint: r.Hint, Calls: []store.Call{{Tool: r.Call, Kind: r.Kind}},
		ApproverGroups: route.ApproverGroups, RequesterMayDecide: route.RequesterMayDecide,
	})
	if err != nil {
		return a, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.ApprovalRequested, ActorID: r.ActorID, OnBehalfOfID: r.RequesterID,
		SessionID: r.SessionID, ApprovalID: a.ID, Surface: r.Surface,
		Summary: fmt.Sprintf("Asked for a %s: %s", r.Kind, r.Hint), Detail: map[string]any{"calls": a.Calls, "kind": r.Kind}})
	s.announce(ctx, a)
	return a, nil
}

// apply runs the applier for an approved action, if its kind has one.
// Failures are logged and audited; the decision stands.
func (s *Service) apply(ctx context.Context, a store.Approval) {
	ap := s.Appliers[a.Kind]
	if ap == nil {
		return
	}
	if err := ap.ApplyApproved(ctx, a); err != nil {
		s.log().ErrorContext(ctx, "approved action failed", "approval", a.ID, "kind", a.Kind, "error", err)
	}
}
