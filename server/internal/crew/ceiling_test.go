package crew

import (
	"errors"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
)

func org() policy.Policy {
	p := policy.Default("approvers")
	// A second approver group for production, so narrowing to a subset is possible.
	p.Kinds[0].ApproverGroups = append(p.Kinds[0].ApproverGroups, "release-managers")
	return p
}

func ptr(b bool) *bool { return &b }

func TestCeilingRefusesWidening(t *testing.T) {
	for name, c := range map[string]Ceiling{
		"requester decides production": {Overrides: []KindOverride{{Kind: policy.ProductionDeploy, RequesterMayDecide: ptr(true)}}},
		"requester decides IAM":        {Overrides: []KindOverride{{Kind: policy.IAMChange, RequesterMayDecide: ptr(true)}}},
		"adds an approver group":       {Overrides: []KindOverride{{Kind: policy.ProductionDeploy, ApproverGroups: []string{"crew-payments"}}}},
		"adds a group beside org's":    {Overrides: []KindOverride{{Kind: policy.DataDeletion, ApproverGroups: []string{"approvers", "crew-payments"}}}},
	} {
		if err := c.Validate(org()); !errors.Is(err, ErrWidens) {
			t.Errorf("%s: want ErrWidens, got %v", name, err)
		}
	}
}

func TestCeilingRefusesMalformed(t *testing.T) {
	for name, c := range map[string]Ceiling{
		"ordinary rule":     {ExtraRules: []CeilingRule{{Kind: policy.Ordinary, Tools: []string{"*"}}}},
		"unknown kind":      {ExtraRules: []CeilingRule{{Kind: "launch_missiles", Tools: []string{"*"}}}},
		"rule with no tool": {ExtraRules: []CeilingRule{{Kind: policy.NewSpend}}},
		"bad pattern":       {DeniedTools: []string{"[oops"}},
		"empty pattern":     {DeniedTools: []string{" "}},
		"twice":             {Overrides: []KindOverride{{Kind: policy.NewSpend}, {Kind: policy.NewSpend}}},
	} {
		if err := c.Validate(org()); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
	// A kind the organisation does not define cannot be added either.
	narrow := policy.Policy{Kinds: org().Kinds[:1]}
	if err := (Ceiling{ExtraRules: []CeilingRule{{Kind: policy.IAMChange, Tools: []string{"x"}}}}).Validate(narrow); !errors.Is(err, ErrInvalid) {
		t.Errorf("kind missing from org: %v", err)
	}
}

func TestCeilingNarrows(t *testing.T) {
	c := Ceiling{
		DeniedTools:  []string{"gitlab_merge_*", "*_drop_*"},
		ExtraRules:   []CeilingRule{{Kind: policy.DataDeletion, Tools: []string{"gitlab_close_issue"}}},
		Overrides:    []KindOverride{{Kind: policy.DataDeletion, RequesterMayDecide: ptr(false)}, {Kind: policy.ProductionDeploy, ApproverGroups: []string{"release-managers"}}},
		AskEveryCall: true,
	}
	o := org()
	if err := c.Validate(o); err != nil {
		t.Fatal(err)
	}
	eff := c.Effective(o)
	if err := Narrows(o, eff.Policy); err != nil {
		t.Fatal(err)
	}
	if o.Classify("gitlab_close_issue", nil) != policy.Ordinary || eff.Classify("gitlab_close_issue", nil) != policy.DataDeletion {
		t.Fatal("extra rule must make the call ask")
	}
	if eff.Classify("cloudrun_set_iam_invoker", nil) != policy.IAMChange {
		t.Fatal("organisation rules still apply")
	}
	if !eff.Denied("gitlab_merge_request") || !eff.Denied("bigquery__x_drop_table") || eff.Denied("gitlab_get_file") {
		t.Fatal("denied tools")
	}
	if !eff.AlwaysAsk(policy.Ordinary) {
		t.Fatal("ask every call")
	}
	r := eff.Route(policy.DataDeletion, "alice")
	if r.MayDecide(policy.Decider{ID: "alice"}) {
		t.Fatal("the crew barred the requester from deciding deletions")
	}
	r = eff.Route(policy.ProductionDeploy, "alice")
	if r.MayDecide(policy.Decider{ID: "bob", Groups: []string{"approvers"}}) || !r.MayDecide(policy.Decider{ID: "carol", Groups: []string{"release-managers"}}) {
		t.Fatal("production routed to the narrower group only")
	}
	// The organisation's policy object is untouched.
	if !o.For(policy.DataDeletion).RequesterMayDecide || len(o.For(policy.ProductionDeploy).ApproverGroups) != 2 {
		t.Fatal("Effective must not modify the organisation's policy")
	}
}

func TestEmptyCeilingIsOrgPolicy(t *testing.T) {
	o := org()
	eff := Ceiling{}.Effective(o)
	if err := Narrows(o, eff.Policy); err != nil || len(eff.Policy.Kinds) != len(o.Kinds) || eff.AlwaysAsk(policy.Ordinary) {
		t.Fatalf("%v %+v", err, eff)
	}
}

func TestNarrowsCatchesWidening(t *testing.T) {
	o := org()
	wide := Ceiling{}.Effective(o).Policy
	wide.Kinds[0].RequesterMayDecide = true
	if !errors.Is(Narrows(o, wide), ErrWidens) {
		t.Fatal("requester may decide")
	}
	wide = Ceiling{}.Effective(o).Policy
	wide.Kinds = wide.Kinds[1:]
	if !errors.Is(Narrows(o, wide), ErrWidens) {
		t.Fatal("removed kind")
	}
	wide = Ceiling{}.Effective(o).Policy
	wide.Kinds[1].Rules = wide.Kinds[1].Rules[:0]
	if !errors.Is(Narrows(o, wide), ErrWidens) {
		t.Fatal("removed rule")
	}
}

func TestServiceAccountID(t *testing.T) {
	if got := ServiceAccountID("payments"); got != "crew-payments" {
		t.Fatal(got)
	}
	long := ServiceAccountID("platform-reliability-engineering-x")
	if len(long) > 30 || long == ServiceAccountID("platform-reliability-engineering-y") {
		t.Fatalf("long slugs: %q", long)
	}
}

// The autonomy ceiling is suggest, draft or ready; unset, it is draft, so
// Ready stays off until a crew turns it on.
func TestCeilingAutonomy(t *testing.T) {
	if got := (Ceiling{}).Autonomy(); got != "draft" {
		t.Fatalf("default %q", got)
	}
	for _, level := range []string{"", "suggest", "draft", "ready"} {
		if err := (Ceiling{MaxAutonomy: level}).Validate(org()); err != nil {
			t.Errorf("%q: %v", level, err)
		}
	}
	if err := (Ceiling{MaxAutonomy: "merge"}).Validate(org()); !errors.Is(err, ErrInvalid) {
		t.Errorf("an unknown level: %v", err)
	}
}
