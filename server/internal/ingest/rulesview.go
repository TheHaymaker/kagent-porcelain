package ingest

import (
	"context"
	"errors"
	"fmt"
	"path"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// CentralRulesFile is where the routing rules live in Git, for people to
// find and change by merge request. Until each repo has its own
// .workbench/routing.yaml (P5.16) every item is routed by it.
const CentralRulesFile = "deploy/routing/rules.yaml"

// BuiltInRule is a rule Workbench applies itself, outside the rules file.
// The list below describes route; it decides nothing.
type BuiltInRule struct {
	// Name is the rule its routing decisions record, or their prefix.
	Name    string
	Summary string
	// BeforeFile: applied before the file's rules decide; otherwise after
	// none matched.
	BeforeFile bool
}

// BuiltInRules are the rules route applies around the file's, in its order
// (P5.5 shows them read-only). Keep them in step with route.
var BuiltInRules = []BuiltInRule{
	{Name: "integration:", BeforeFile: true,
		Summary: "An integration's label filter comes first: an issue without one of its labels stays in the Inbox and goes to no bot."},
	{Name: "comment:", BeforeFile: true,
		Summary: fmt.Sprintf("Comments on merge requests: one Workbench or a bot posted wakes no one; a person's comment on a bot's own branch "+
			"(bot/<bot>/<issue>-…) goes to that bot in the crew holding the issue, at most %d review/fix rounds per merge request, then a person "+
			"takes over; other comments go to no bot.", MaxReviewRounds)},
	{Name: RulePanel, BeforeFile: true,
		Summary: "A /review-panel comment from a member of the merge request's crew starts the Review panel (two reviews on different model families, " +
			"one comment); anyone else's is ignored with the reason. Nothing else starts it."},
	{Name: RuleClosedMergeRequest, BeforeFile: true,
		Summary: "Events for a closed or merged merge request wake no bot."},
	{Name: RuleBadBotBranch, BeforeFile: true,
		Summary: "Merge requests and pipelines on a branch under bot/ that is not named bot/<bot>/<issue>-… are ignored, for a person to look at."},
	{Name: RuleThread, BeforeFile: true,
		Summary: "Later events in a thread a bot was handed go to the bot holding it, unless a file rule ignores them."},
	{Name: RuleBotBranch, BeforeFile: true,
		Summary: "A merge request or pipeline on a bot's own branch stays with the crew holding its issue; the file's rule still chooses the bot."},
	{Name: RuleNoNewCommits, BeforeFile: true,
		Summary: "A merge request update whose head commit the bot already reviewed starts nothing; opening and reopening are always reviewed."},
	{Name: "integration:", BeforeFile: false,
		Summary: "Work no file rule routes goes to its integration's default bot, if the integration has a crew and the bot is active there."},
}

// MayApplyTo reports whether a rule can match work from an integration of
// kind source (gitlab, jira) on project (a GitLab project path; ignored
// when empty). Fields the integration does not decide (kind, state, label)
// never rule it out.
func (m Match) MayApplyTo(source, project string) bool {
	one := func(vals Values, s string) bool {
		if len(vals) == 0 || s == "" {
			return true
		}
		for _, v := range vals {
			if ok, _ := path.Match(v, s); ok {
				return true
			}
		}
		return false
	}
	return one(m.Source, source) && (source != SourceGitLab || one(m.Project, project))
}

// ReplayLimit is how many of an integration's items one replay covers by
// default, and MaxReplay at most.
const (
	ReplayLimit = 20
	MaxReplay   = 50
)

// ReplayIntegration routes an integration's newest items that no bot has
// again under the current rules, as Replay does for one: unrouted, failed,
// routed and never started, or ignored by a rule rather than by a person.
// Routed items wait for a start slot (MaxSessions at a time per
// integration). The count is shown first, as for DirectMany. Platform
// engineers only; the API checks.
func (c *Consumer) ReplayIntegration(ctx context.Context, by identity.Caller, integrationID string, limit, confirm int) (BulkResult, error) {
	if integrationID == "" {
		return BulkResult{}, invalidf("integration_id is required")
	}
	switch {
	case limit <= 0:
		limit = ReplayLimit
	case limit > MaxReplay:
		return BulkResult{}, invalidf("replay at most %d items at once", MaxReplay)
	}
	ig, err := c.Store.GetIntegration(ctx, integrationID)
	if err != nil {
		return BulkResult{}, err
	}
	items, err := c.Store.ReplayableWorkItems(ctx, ig.ID, limit)
	if err != nil {
		return BulkResult{}, err
	}
	r := BulkResult{Count: len(items), Problems: map[string]string{}}
	if confirm == 0 {
		return r, nil
	}
	if confirm != r.Count {
		return r, fmt.Errorf("%w: you confirmed %d items, and the replay now covers %d: look again", ErrCountChanged, confirm, r.Count)
	}
	r.Applied = true
	for _, rec := range items {
		c.record(ctx, store.AuditEvent{Type: ItemReplayed, ActorID: by.ID, Surface: rec.Source, SessionID: rec.SessionID,
			Summary: fmt.Sprintf("Work item %s replayed with integration %s: %s", rec.ID, ig.Name, rec.Title), Detail: c.detail(rec, nil)})
		got, err := c.process(ctx, rec, true, true)
		switch {
		case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
			return r, err
		case err != nil:
			r.Problems[rec.ID] = err.Error()
		case got.StartQueuedAt != nil:
			r.Queued++
		default:
			r.Done++
		}
	}
	c.record(ctx, store.AuditEvent{Type: ItemBulk, ActorID: by.ID, Surface: "web",
		Summary: fmt.Sprintf("Replayed %d items from integration %s (%d waiting to start, %d could not)", r.Count, ig.Name, r.Queued, len(r.Problems)),
		Detail:  map[string]any{"action": "replay", "integrationId": ig.ID, "count": r.Count, "queued": r.Queued, "done": r.Done, "problems": len(r.Problems)}})
	return r, nil
}
