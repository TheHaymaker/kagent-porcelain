package policy

import (
	"slices"
	"testing"
)

func TestOnlyThreeKindsAreReviewable(t *testing.T) {
	for _, k := range []Kind{ProductionDeploy, IAMChange, DataDeletion, BotChange, NewSpend, WorkflowChange, LibraryPublish, Ordinary} {
		if k.Reviewable() {
			t.Errorf("%s must stay with people", k)
		}
	}
	for _, k := range []Kind{DataSharing, ConnectorDeploy, WorkflowPublish} {
		if !k.Reviewable() || !k.Direct() || !k.AlwaysAsk() {
			t.Errorf("%s: reviewable %v, direct %v", k, k.Reviewable(), k.Direct())
		}
		kp := Default("approvers").For(k)
		if kp.Kind != k || kp.RequesterMayDecide || len(kp.ApproverGroups) == 0 {
			t.Errorf("%s: default policy %+v", k, kp)
		}
	}
	if err := Default("approvers").Validate(); err != nil {
		t.Fatal(err)
	}
	// A policy may not let a requester decide their own reviewed request,
	// nor leave a crew with no fallback approver.
	for _, kp := range []KindPolicy{{Kind: DataSharing, ApproverGroups: []string{"a"}, RequesterMayDecide: true}, {Kind: WorkflowPublish}} {
		if err := (Policy{Kinds: []KindPolicy{kp}}).Validate(); err == nil {
			t.Errorf("%+v: want an error", kp)
		}
	}
}

func TestAssess(t *testing.T) {
	crew := ReviewContext{KnownDataSources: []string{"sales.orders"}, CrewMember: func(id string) bool { return id == "alice" || id == "bob" }}
	cases := []struct {
		name  string
		facts ReviewFacts
		rules []string
	}{
		{"routine", ReviewFacts{Declared: true, DataSources: []string{"Sales.Orders"}, Audience: []string{"bob"}}, nil},
		{"nothing at all", ReviewFacts{Declared: true}, nil},
		{"undeclared", ReviewFacts{}, []string{RuleFactsMissing}},
		{"new source", ReviewFacts{Declared: true, DataSources: []string{"sales.orders", "hr.salaries"}}, []string{RuleNewDataSource}},
		{"monthly cost", ReviewFacts{Declared: true, MonthlyCostCents: 1250}, []string{RuleCostsMoney}},
		{"one-off cost", ReviewFacts{Declared: true, CostsMoney: true}, []string{RuleCostsMoney}},
		{"outside crew", ReviewFacts{Declared: true, Audience: []string{"bob", "mallory"}}, []string{RuleOutsideCrew}},
		{"external", ReviewFacts{Declared: true, AudienceExternal: true}, []string{RuleOutsideCrew}},
		{"all three", ReviewFacts{Declared: true, DataSources: []string{"x"}, MonthlyCostCents: 1, Audience: []string{"eve"}},
			[]string{RuleNewDataSource, RuleCostsMoney, RuleOutsideCrew}},
	}
	for _, c := range cases {
		a := Assess(c.facts, crew)
		var got []string
		for _, r := range a.Risks {
			got = append(got, r.Rule)
			if r.Reason == "" {
				t.Errorf("%s: %s has no reason", c.name, r.Rule)
			}
		}
		if !slices.Equal(got, c.rules) {
			t.Errorf("%s: rules %v, want %v", c.name, got, c.rules)
		}
		if want := len(c.rules) == 0; a.Routine() != want || (want && a.Rule != RuleRoutine) || (!want && a.Rule != c.rules[0]) {
			t.Errorf("%s: routine %v rule %s", c.name, a.Routine(), a.Rule)
		}
	}
	// Nobody can be shown to be in the crew without a membership check.
	if a := Assess(ReviewFacts{Declared: true, Audience: []string{"bob"}}, ReviewContext{}); a.Routine() {
		t.Error("an audience with no membership check must be risky")
	}
}
