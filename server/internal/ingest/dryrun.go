package ingest

import (
	"context"
	"fmt"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The dry run (P5.5): where one work item would go under the rules in
// force now, decided exactly as routing decides it, with nothing routed,
// started or recorded.

// RuleCheck is one rule of the rules file, as it meets an item.
type RuleCheck struct {
	Name    string
	Matches bool
	// Chosen is the first rule that matches: the one the file picks.
	Chosen bool
}

// DryRun is a dry run's answer.
type DryRun struct {
	// Decision is what routing would decide; nothing records it.
	Decision Decision
	// Rules are the rules that would route it: its repository's own
	// (Origin set) or the central file.
	Rules *Rules
	// Checks are the file's rules in order, each matched against the item.
	Checks []RuleCheck
	// FileDecision is what the file alone would decide. Decision differs
	// when a built-in rule (a label filter, a thread's holder, a bot's
	// branch, the integration's default bot) decided instead.
	FileDecision Decision
}

// DryRun routes rec as routing would, and records nothing. It reads what
// routing reads (the integration, the thread, the crew's bots); a
// review/fix round is not counted, so a dry run never uses one up.
func (c *Consumer) DryRun(ctx context.Context, rec store.WorkItem) (DryRun, error) {
	rules, err := c.rulesFor(ctx, rec)
	if err != nil {
		return DryRun{}, err
	}
	d, err := c.wouldDecide(ctx, rec)
	if err != nil {
		return DryRun{}, err
	}
	out := DryRun{Decision: d, Rules: rules}
	w := FromRecord(rec)
	out.FileDecision = rules.Route(w)
	chosen := false
	if rules != nil {
		for _, r := range rules.Rules {
			m := r.Match.matches(w)
			out.Checks = append(out.Checks, RuleCheck{Name: r.Name, Matches: m, Chosen: m && !chosen})
			chosen = chosen || m
		}
	}
	if d.Round != "" {
		out.Decision.Reason += fmt.Sprintf(" (a review/fix round: at most %d per merge request, then a person takes over)", MaxReviewRounds)
	}
	return out, nil
}
