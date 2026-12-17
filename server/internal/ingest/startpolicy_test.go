package ingest

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fixedStarts struct{ single, bulk string }

func (f fixedStarts) StartRoles(context.Context, string) (string, string, error) {
	return f.single, f.bulk, nil
}

// A crew's start policy decides who may start or assign its bots; ignoring
// is not a start, and platform engineers may always act.
func TestCrewStartPolicyIsEnforced(t *testing.T) {
	f := newDirectFixture(t, "")
	ctx := context.Background()
	items := f.issues(t, 4, false)
	f.c.Starts = fixedStarts{single: "maintainers", bulk: "platform"}

	_, err := f.c.Direct(ctx, f.member, items[0].ID, Action{Kind: DirectStart, Bot: "triage"})
	if !errors.Is(err, ErrPermission) || !strings.Contains(err.Error(), "only its maintainers") {
		t.Fatalf("member start: %v", err)
	}
	if _, err := f.c.Direct(ctx, f.member, items[0].ID, Action{Kind: DirectAssign, Bot: "triage"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("member assign: %v", err)
	}
	if _, err := f.c.Direct(ctx, f.member, items[0].ID, Action{Kind: DirectIgnore, Reason: "noise"}); err != nil {
		t.Fatalf("member ignore: %v", err)
	}
	if _, err := f.c.Direct(ctx, f.maint, items[1].ID, Action{Kind: DirectStart, Bot: "triage"}); err != nil {
		t.Fatalf("maintainer start: %v", err)
	}

	ids := []string{items[2].ID, items[3].ID}
	start := Action{Kind: DirectStart, Bot: "triage"}
	if _, err := f.c.DirectMany(ctx, f.maint, ids, start, 2); !errors.Is(err, ErrPermission) ||
		!strings.Contains(err.Error(), "only platform engineers") {
		t.Fatalf("maintainer bulk start: %v", err)
	}
	if _, err := f.c.StartWaiting(ctx, f.maint, f.ig.ID, "triage", 0); !errors.Is(err, ErrPermission) {
		t.Fatalf("maintainer start waiting: %v", err)
	}
	if r, err := f.c.DirectMany(ctx, f.plat, ids, start, 2); err != nil || !r.Applied || r.Done+r.Queued != 2 {
		t.Fatalf("platform bulk start %+v %v", r, err)
	}

	// Without a policy the defaults hold: members start one item.
	f.c.Starts = nil
	more := f.issues(t, 1, false)
	if _, err := f.c.Direct(ctx, f.member, more[0].ID, Action{Kind: DirectStart, Bot: "triage"}); err != nil {
		t.Fatalf("default member start: %v", err)
	}
}
