package policy

import (
	"fmt"
	"slices"
	"strings"
)

// The approval reviewer (P3.10) approves routine requests and sends risky
// ones to a crew maintainer. Whether a request is risky is decided here,
// by fixed rules, not by the bot: the bot may escalate anything, but it can
// approve only what these rules call routine.

// Review rule names, recorded on every decision so a reader can see which
// rule made a request routine or risky.
const (
	// RuleRoutine: every fact is known, and none is risky.
	RuleRoutine = "routine"
	// RuleNewDataSource: the request reads a data source the crew has not
	// had approved before.
	RuleNewDataSource = "new_data_source"
	// RuleCostsMoney: the request costs money.
	RuleCostsMoney = "costs_money"
	// RuleOutsideCrew: the request reaches people outside the crew.
	RuleOutsideCrew = "outside_crew"
	// RuleFactsMissing: the request did not say what it reads, costs or
	// reaches, so it cannot be called routine.
	RuleFactsMissing = "facts_missing"
	// RuleBotEscalated: the rules found nothing, but the bot sent it to a
	// person anyway.
	RuleBotEscalated = "bot_escalated"
	// RuleNoReviewer: the crew has no reviewer bot that could start.
	RuleNoReviewer = "no_reviewer"
)

// ReviewFacts are what a reviewable request says about itself. The code
// that opens the request fills them in from what it is about to do; they
// are never taken from a model's words.
type ReviewFacts struct {
	// Declared must be true: a request that has not filled in its facts is
	// risky, not routine. It is what separates "no data sources" from "did
	// not say".
	Declared bool `json:"declared"`
	// DataSources the request reads (BigQuery tables or datasets, APIs).
	DataSources []string `json:"dataSources,omitempty"`
	// MonthlyCostCents is what it is expected to cost each month.
	MonthlyCostCents int64 `json:"monthlyCostCents,omitempty"`
	// CostsMoney is set when it costs money that is not a monthly figure
	// (a one-off charge, billing per call).
	CostsMoney bool `json:"costsMoney,omitempty"`
	// Audience is who it reaches: person IDs.
	Audience []string `json:"audience,omitempty"`
	// AudienceExternal is set when it reaches anyone Workbench cannot name:
	// a channel, a mailing list, the public.
	AudienceExternal bool `json:"audienceExternal,omitempty"`
}

// ReviewContext is what Workbench knows about the crew, read when the
// request is assessed.
type ReviewContext struct {
	// KnownDataSources are the sources of the crew's earlier approved
	// requests that were not reversed.
	KnownDataSources []string
	// CrewMember says whether a person is in the crew.
	CrewMember func(personID string) bool
}

// Risk is one rule that makes a request risky.
type Risk struct {
	Rule   string `json:"rule"`
	Reason string `json:"reason"`
}

// Assessment is the rules' verdict on one request.
type Assessment struct {
	// Rule is RuleRoutine, or the first risk's rule.
	Rule  string `json:"rule"`
	Risks []Risk `json:"risks,omitempty"`
}

// Routine reports whether no rule found a risk.
func (a Assessment) Routine() bool { return len(a.Risks) == 0 }

// Assess applies the review rules. Every risk is listed, not only the first.
func Assess(f ReviewFacts, c ReviewContext) Assessment {
	var risks []Risk
	if !f.Declared {
		risks = append(risks, Risk{Rule: RuleFactsMissing,
			Reason: "The request did not say which data it reads, what it costs or who it reaches."})
	}
	var fresh []string
	for _, s := range f.DataSources {
		s = strings.TrimSpace(s)
		if s != "" && !slices.ContainsFunc(c.KnownDataSources, func(k string) bool { return strings.EqualFold(k, s) }) && !slices.Contains(fresh, s) {
			fresh = append(fresh, s)
		}
	}
	if len(fresh) > 0 {
		risks = append(risks, Risk{Rule: RuleNewDataSource,
			Reason: "It reads data the crew has not had approved before: " + strings.Join(fresh, ", ") + "."})
	}
	switch {
	case f.MonthlyCostCents > 0:
		risks = append(risks, Risk{Rule: RuleCostsMoney,
			Reason: fmt.Sprintf("It costs about $%d.%02d a month.", f.MonthlyCostCents/100, f.MonthlyCostCents%100)})
	case f.CostsMoney || f.MonthlyCostCents < 0:
		risks = append(risks, Risk{Rule: RuleCostsMoney, Reason: "It costs money."})
	}
	var outside []string
	for _, p := range f.Audience {
		if p = strings.TrimSpace(p); p != "" && (c.CrewMember == nil || !c.CrewMember(p)) && !slices.Contains(outside, p) {
			outside = append(outside, p)
		}
	}
	switch {
	case f.AudienceExternal:
		risks = append(risks, Risk{Rule: RuleOutsideCrew, Reason: "It reaches people outside Workbench."})
	case len(outside) > 0:
		risks = append(risks, Risk{Rule: RuleOutsideCrew,
			Reason: fmt.Sprintf("It reaches %d %s outside the crew.", len(outside), plural(len(outside), "person", "people"))})
	}
	a := Assessment{Rule: RuleRoutine, Risks: risks}
	if len(risks) > 0 {
		a.Rule = risks[0].Rule
	}
	return a
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
