package bot

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
)

// A crew that has spent its monthly budget starts nothing more (P0.6): the
// start is refused with the reason "crew budget spent", never reaches
// kagent, records no run, and is audited. Another crew is not affected.
func TestCrewOverBudgetStartsNoRun(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.svc.Budget = &usage.Meter{Store: e.store}
	b := activate(t, e, create(t, e))
	item := WorkItemRef{ID: "wi_1", Source: "gitlab", ExternalID: "1", Title: "Pipeline 1 failed", DedupeKey: "gitlab:apps/cat:main"}
	if err := e.store.SetLimit(ctx, store.Limit{Subject: "crew", SubjectID: "crew_pilot", MonthlyCents: 500}); err != nil {
		t.Fatal(err)
	}
	// Under budget it runs.
	if _, err := e.svc.StartOrResume(ctx, "ci-watcher", "crew_pilot", item); err != nil {
		t.Fatalf("under budget: %v", err)
	}
	if err := e.store.RecordUsage(ctx, store.UsageRecord{CrewID: "crew_pilot", BotID: b.ID, Model: "m", CostMicros: 5_000_000}); err != nil {
		t.Fatal(err)
	}
	starts := len(e.sessions.starts)
	item.DedupeKey = "gitlab:apps/cat:other"
	_, err := e.svc.StartOrResume(ctx, "ci-watcher", "crew_pilot", item)
	if !errors.Is(err, usage.ErrBudgetSpent) || !strings.Contains(err.Error(), "crew budget spent") || !strings.Contains(err.Error(), "$5.00") {
		t.Fatalf("over budget: %v", err)
	}
	if len(e.sessions.starts) != starts {
		t.Fatal("a refused start reached kagent")
	}
	runs, _ := e.svc.ListRuns(ctx, b.ID, store.Page{})
	if len(runs) != 1 {
		t.Fatalf("a refused start recorded a run: %d runs", len(runs))
	}
	if !slices.Contains(e.audit.Types(), AuditRunRefused) {
		t.Fatal("the refusal is audited")
	}
	// Resuming the same conversation spends too, so it is refused as well.
	item.DedupeKey = "gitlab:apps/cat:main"
	if _, err := e.svc.StartOrResume(ctx, "ci-watcher", "crew_pilot", item); !errors.Is(err, usage.ErrBudgetSpent) {
		t.Fatalf("a resume over budget: %v", err)
	}
	// A crew without a budget, or another crew's spend, does not stop it.
	other, err := e.svc.Create(ctx, alice, "crew_other", ciWatcher())
	if err != nil {
		t.Fatal(err)
	}
	activate(t, e, other)
	if _, err := e.svc.StartOrResume(ctx, "ci-watcher", "crew_other", item); err != nil {
		t.Fatalf("another crew: %v", err)
	}
	// Raising the budget lets the crew's bots start again.
	if err := e.store.SetLimit(ctx, store.Limit{Subject: "crew", SubjectID: "crew_pilot", MonthlyCents: 1000}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.StartOrResume(ctx, "ci-watcher", "crew_pilot", item); err != nil {
		t.Fatalf("after the budget was raised: %v", err)
	}
}
