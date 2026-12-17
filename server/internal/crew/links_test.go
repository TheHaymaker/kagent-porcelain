package crew

import (
	"context"
	"slices"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// TestWhatOthersAskOfCrews covers the crew answers other components are
// wired to: lookup by slug, membership from a person's recorded groups, and
// the ceilings of the crews that own a session.
func TestWhatOthersAskOfCrews(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	c := r.create(t)
	_ = r.db.UpsertPerson(ctx, store.Person{ID: "alice", Groups: alice.Groups})
	_ = r.db.UpsertPerson(ctx, store.Person{ID: "mallory", Groups: mallory.Groups})

	if got, err := r.svc.Lookup(ctx, "payments"); err != nil || got.ID != c.ID {
		t.Fatalf("by slug: %v %+v", err, got)
	}
	if id, err := r.svc.CrewID(ctx, c.ID); err != nil || id != c.ID {
		t.Fatalf("by ID: %v %s", err, id)
	}
	if _, err := r.svc.Lookup(ctx, "nope"); err == nil {
		t.Fatal("unknown crew")
	}
	if got, _ := r.svc.CrewsOf(ctx, "alice"); !slices.Equal(got, []string{c.ID}) {
		t.Fatalf("alice is in payments through her group: %v", got)
	}
	if got, _ := r.svc.CrewsOf(ctx, "mallory"); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	if !r.svc.IsMember(ctx, "payments", "alice") || !r.svc.IsMember(ctx, c.ID, "alice") || r.svc.IsMember(ctx, c.ID, "mallory") ||
		r.svc.IsMember(ctx, c.ID, "nobody") {
		t.Fatal("membership")
	}

	if _, err := r.svc.SetCeiling(ctx, bob, c.ID, Ceiling{DeniedTools: []string{"gitlab_merge_*"}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.svc.SessionCeilings(ctx, "s-alice"); len(got) != 0 {
		t.Fatalf("a personal session runs under the organisation's policy: %v", got)
	}
	r.svc.BotCrew = func(_ context.Context, id string) (string, error) {
		if id == "s-bot" {
			return c.ID, nil
		}
		return "", nil
	}
	got, err := r.svc.SessionCeilings(ctx, "s-bot")
	if err != nil || len(got) != 1 || !got[c.ID].Denied("gitlab_merge_merge_request") {
		t.Fatalf("a bot's session runs under its crew's ceiling: %v %+v", err, got)
	}
	if _, err := r.svc.ShareSession(ctx, alice, c.ID, "s-alice", ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.svc.SessionCeilings(ctx, "s-alice"); len(got) != 1 {
		t.Fatalf("a session shared with the crew runs under its ceiling: %v", got)
	}
}
