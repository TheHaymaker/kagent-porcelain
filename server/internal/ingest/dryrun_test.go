package ingest

import (
	"context"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A dry run decides as routing does (the file's rule, then the built-in
// rules: a bot's branch, a thread's holder), and changes nothing: no
// routing decision, no start, no status change, no review round used.
func TestDryRunDecidesAsRoutingAndRecordsNothing(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	decisions := func(id string) int {
		ds, err := f.s.ListRoutingDecisions(ctx, store.RoutingFilter{WorkItemID: id}, store.Page{Size: 100})
		if err != nil {
			t.Fatal(err)
		}
		return len(ds)
	}
	starts := func() int {
		f.st.mu.Lock()
		defer f.st.mu.Unlock()
		return len(f.st.calls)
	}
	before, startsBefore, mrBefore := decisions(f.mr.ID), starts(), f.mr

	// The merge request on the Implementer's branch: the file picks the MR
	// reviewer, and the bot-branch rule keeps it with the issue's crew.
	run, err := f.c.DryRun(ctx, f.mr)
	if err != nil {
		t.Fatal(err)
	}
	if run.Decision.Outcome != store.RouteRouted || run.Decision.Bot != "mr-reviewer" || run.Decision.Crew != f.crew ||
		run.FileDecision.Rule != "merge-request-review" || run.Decision.Rule == run.FileDecision.Rule {
		t.Fatalf("merge request: %+v (file %+v)", run.Decision, run.FileDecision)
	}
	if len(run.Checks) != 1 || !run.Checks[0].Matches || !run.Checks[0].Chosen || run.Rules == nil || run.Rules.Version == "" {
		t.Fatalf("checks %+v", run.Checks)
	}

	// A person's comment on the bot's branch would be a review/fix round;
	// the dry run says so and uses none up.
	comment := f.comment("dana", botBranchName, "Please handle the year boundary.")
	commentDecisions, startsNow := decisions(comment.ID), starts()
	run, err = f.c.DryRun(ctx, comment)
	if err != nil {
		t.Fatal(err)
	}
	if run.Decision.Bot != "implementer" || run.Decision.Round == "" {
		t.Fatalf("comment: %+v", run.Decision)
	}
	// The issue the Implementer was handed stays with it.
	run, err = f.c.DryRun(ctx, f.issueItem)
	if err != nil {
		t.Fatal(err)
	}
	if run.Decision.Outcome != store.RouteRouted || run.Decision.Bot == "" {
		t.Fatalf("issue: %+v", run.Decision)
	}

	if decisions(f.mr.ID) != before || decisions(comment.ID) != commentDecisions || starts() != startsNow || startsNow < startsBefore {
		t.Fatal("a dry run recorded a decision or started a bot")
	}
	got, err := f.s.GetWorkItem(ctx, f.mr.ID)
	if err != nil || got.Status != mrBefore.Status || got.Bot != mrBefore.Bot || got.SessionID != mrBefore.SessionID {
		t.Fatalf("a dry run changed the item: %+v", got)
	}
	// The next real comment still gets the round the dry run did not use.
	again := f.comment("dana", botBranchName, "And the leap year.")
	if again.Bot != "implementer" || again.Status != store.WorkStarted {
		t.Fatalf("after dry runs: %+v", again)
	}
}
