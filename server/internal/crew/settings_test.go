package crew

import (
	"context"
	"errors"
	"testing"
)

func TestStartPolicyOnlyTightens(t *testing.T) {
	for _, tc := range []struct {
		p    StartPolicy
		want error
	}{
		{StartPolicy{}, nil},
		{StartPolicy{Single: StartMaintainers, Bulk: StartPlatform}, nil},
		{StartPolicy{Bulk: StartMembers}, ErrWidens},
		{StartPolicy{Single: "everyone"}, ErrInvalid},
	} {
		if err := tc.p.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%+v: %v, want %v", tc.p, err, tc.want)
		}
	}
	p := StartPolicy{Single: StartMaintainers}
	if p.Allows(Member, false, false) || !p.Allows(Maintainer, false, false) || !p.Allows(Member, true, true) {
		t.Fatal("single start policy")
	}
	if (StartPolicy{}).Allows(Member, false, true) || !(StartPolicy{}).Allows(Member, false, false) {
		t.Fatal("defaults: members start one item, maintainers many")
	}
	if (StartPolicy{Bulk: StartPlatform}).Allows(Maintainer, false, true) {
		t.Fatal("platform-only bulk")
	}
}

// Changing one part of the settings keeps the others, and a whole-ceiling
// write without a start policy keeps the stored one.
func TestSettingsChangeOnlyTheirPart(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	c := r.create(t)
	if _, err := r.svc.SetStartPolicy(ctx, alice, c.ID, StartPolicy{Single: StartMaintainers}); !errors.Is(err, ErrPermission) {
		t.Fatalf("members do not set the start policy: %v", err)
	}
	if _, err := r.svc.SetCeiling(ctx, bob, c.ID, Ceiling{DeniedTools: []string{"gitlab_merge_*"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.SetStartPolicy(ctx, bob, c.ID, StartPolicy{Single: StartMaintainers}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.SetMaxAutonomy(ctx, bob, c.ID, "suggest"); err != nil {
		t.Fatal(err)
	}
	got, err := r.svc.GetCeiling(ctx, alice, c.ID)
	if err != nil || len(got.Ceiling.DeniedTools) != 1 || got.Ceiling.Autonomy() != "suggest" ||
		got.Ceiling.Starts() != (StartPolicy{Single: StartMaintainers, Bulk: StartMaintainers}) {
		t.Fatalf("%v %+v", err, got.Ceiling)
	}
	if _, err := r.svc.SetCeiling(ctx, bob, c.ID, Ceiling{AskEveryCall: true}); err != nil {
		t.Fatal(err)
	}
	single, bulk, err := r.svc.StartRoles(ctx, c.ID)
	if err != nil || single != StartMaintainers || bulk != StartMaintainers {
		t.Fatalf("start policy lost: %q %q %v", single, bulk, err)
	}
	if !r.svc.MayManage(ctx, bob, c.ID) || r.svc.MayManage(ctx, alice, c.ID) {
		t.Fatal("MayManage")
	}
}
