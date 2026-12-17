package approval

import (
	"context"
	"fmt"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// LibraryPublishRequest asks to publish one Library version (ADR 0012).
type LibraryPublishRequest struct {
	VersionID string
	EntryID   string
	Kind      string
	Name      string
	Scope     string
	ScopeID   string
	Semver    string
	// OCIRef is the digest-pinned artifact the reviewer is asked to allow.
	OCIRef string
	// ApproverGroups review it; the Library chooses them by scope.
	ApproverGroups []string
	Note           string
}

// RequestLibraryPublish opens a library_publish approval. Like a promotion
// requested from the catalogue, it wraps no kagent pause: it is routed,
// shown and decided like every other approval, and the Library publishes the
// version once it is approved. The submitter can never decide it.
func (s *Service) RequestLibraryPublish(ctx context.Context, c identity.Caller, r LibraryPublishRequest) (store.Approval, error) {
	if r.VersionID == "" || r.OCIRef == "" {
		return store.Approval{}, fmt.Errorf("%w: a publish request needs a version and its artifact", ErrInvalid)
	}
	if len(r.ApproverGroups) == 0 {
		return store.Approval{}, fmt.Errorf("%w: nobody is configured to review Library publishes", ErrInvalid)
	}
	call := store.Call{Tool: hitl.Tool{ID: "publish", Name: string(policy.LibraryPublish), Args: map[string]any{
		"versionId": r.VersionID, "entryId": r.EntryID, "kind": r.Kind, "name": r.Name, "scope": r.Scope, "scopeId": r.ScopeID,
		"semver": r.Semver, "ociRef": r.OCIRef, "note": r.Note,
	}}, Kind: policy.LibraryPublish}
	hint := fmt.Sprintf("Publish %s %s %s to %s scope", r.Kind, r.Name, r.Semver, r.Scope)
	a, created, err := s.Store.CreateApproval(ctx, store.Approval{
		// One approval per submission: a version sent back to draft and
		// submitted again gets a fresh review.
		Fingerprint: "library:" + r.VersionID + ":" + store.NewID("p"), Agent: "library", RequesterID: c.ID,
		Kind: policy.LibraryPublish, Hint: firstNonEmpty(r.Note, hint), Calls: []store.Call{call},
		ApproverGroups: r.ApproverGroups, RequesterMayDecide: false,
	})
	if err != nil || !created {
		return a, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.ApprovalRequested, ActorID: c.ID, ApprovalID: a.ID, Surface: c.Surface,
		Summary: "Asked to " + lowerFirst(hint), Detail: map[string]any{"calls": a.Calls, "kind": a.Kind}})
	s.announce(ctx, a)
	return a, nil
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return string(s[0]|0x20) + s[1:]
}
