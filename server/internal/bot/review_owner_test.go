package bot

import (
	"context"
	"errors"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Review A9a: a crew's approval reviewer runs as its owner, so it starts on
// a request only when its owner maintains the crew and isn't the requester.
func TestReviewerStartsOnlyForAMaintainerOwnerWhoIsNotTheRequester(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c, err := e.store.CreateCrew(ctx, store.Crew{Slug: "makers", Name: "Makers", Namespace: "crew-makers", CreatedBy: "bob"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint, AddedBy: "bob"},
		{Kind: store.CrewMemberGroup, Subject: "makers-maintainers", Role: store.CrewRoleMaint, AddedBy: "bob"},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember, AddedBy: "bob"},
	})
	if err != nil {
		t.Fatal(err)
	}
	def := Definition{APIVersion: APIVersion, Kind: KindBot, Metadata: Metadata{Name: approval.ReviewerBotName, DisplayName: "Approval reviewer"},
		Spec: Spec{Goal: "Review requests", Agent: "crew-pilot/approval-reviewer"}}
	b, err := e.svc.Create(ctx, alice, c.ID, def)
	if err != nil {
		t.Fatal(err)
	}
	activate(t, e, b)

	// alice owns the reviewer but only is a member: it must not start.
	if _, err := e.svc.StartReview(ctx, c.ID, "apr_1", "carol", "Publish", "review it"); !errors.Is(err, ErrNotActive) {
		t.Fatalf("a reviewer whose owner doesn't maintain the crew must not start: %v", err)
	}
	if len(e.sessions.starts) != 0 {
		t.Fatal("no run may start")
	}
	// Through a maintainers' group alice maintains it.
	if err := e.store.UpsertPerson(ctx, store.Person{ID: "alice", Groups: []string{"requesters", "makers-maintainers"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.StartReview(ctx, c.ID, "apr_2", "alice", "Publish", "review it"); !errors.Is(err, ErrNotActive) {
		t.Fatalf("a reviewer must not review its own owner's request: %v", err)
	}
	if len(e.sessions.starts) != 0 {
		t.Fatal("no run may start")
	}
	got, err := e.svc.StartReview(ctx, c.ID, "apr_3", "carol", "Publish", "review it")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != b.ID || got.OwnerID != "alice" || len(e.sessions.starts) != 1 || e.sessions.starts[0].Principal != "alice" {
		t.Fatalf("the reviewer starts as its owner: %+v %+v", got, e.sessions.starts)
	}
}
