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

// A bot at its own monthly cap starts nothing more, with the reason "bot cap
// reached" (P0.13), while other bots in its crew still start.
func TestBotAtItsCapIsRefusedOthersStillRun(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.svc.Budget = &usage.Meter{Store: e.store}
	capped := activate(t, e, create(t, e))
	other, err := e.svc.Create(ctx, alice, "crew_pilot", implementer(store.AutonomyDraft, "gitlab_get_issue"))
	if err != nil {
		t.Fatal(err)
	}
	activate(t, e, other)
	_ = e.store.SetLimit(ctx, store.Limit{Subject: "bot", SubjectID: capped.ID, MonthlyCents: 50})
	_ = e.store.RecordUsage(ctx, store.UsageRecord{CrewID: "crew_pilot", BotID: capped.ID, Model: "m", CostMicros: 500_000})
	item := WorkItemRef{ID: "wi_1", Source: "gitlab", ExternalID: "1", Title: "Pipeline 1 failed", DedupeKey: "gitlab:apps/cat:main"}
	_, err = e.svc.StartOrResume(ctx, "ci-watcher", "crew_pilot", item)
	if !errors.Is(err, usage.ErrBotCap) || !errors.Is(err, usage.ErrBudgetSpent) || !strings.Contains(err.Error(), "bot cap reached") {
		t.Fatalf("a bot at its cap: %v", err)
	}
	if len(e.sessions.starts) != 0 {
		t.Fatal("a capped bot reached kagent")
	}
	if _, err := e.svc.StartOrResume(ctx, "implementer", "crew_pilot", item); err != nil {
		t.Fatalf("another bot in the crew: %v", err)
	}
	// Tasks: a capped bot takes none.
	if _, err := e.svc.Agent(ctx, "crew_pilot", "ci-watcher"); !errors.Is(err, usage.ErrBotCap) {
		t.Fatalf("a capped bot's agent for a task: %v", err)
	}
	if _, err := e.svc.Agent(ctx, "crew_pilot", "implementer"); err != nil {
		t.Fatal(err)
	}
}

// A task's bot comes only from the goal's own crew (H14, M31): a personal
// goal gets none, even by the bot's ID, and nor does another crew. The bot's
// crew pays for its run, so a spent crew budget refuses it too.
func TestTaskBotsStayInTheGoalsCrew(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.svc.Budget = &usage.Meter{Store: e.store}
	b := activate(t, e, create(t, e))
	for _, ref := range []string{"ci-watcher", b.ID} {
		if _, err := e.svc.Agent(ctx, "", ref); !errors.Is(err, ErrPermission) {
			t.Errorf("a personal goal's bot %s: %v", ref, err)
		}
	}
	if _, err := e.svc.Agent(ctx, "crew_other", b.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("another crew's goal naming the bot by ID: %v", err)
	}
	if got, err := e.svc.Agent(ctx, "crew_pilot", b.ID); err != nil || got != "crew-pilot/ci-watcher" {
		t.Fatalf("its own crew by ID: %q, %v", got, err)
	}
	_ = e.store.SetLimit(ctx, store.Limit{Subject: "crew", SubjectID: "crew_pilot", MonthlyCents: 100})
	_ = e.store.RecordUsage(ctx, store.UsageRecord{CrewID: "crew_pilot", BotID: b.ID, Model: "m", CostMicros: 2_000_000})
	_, err := e.svc.Agent(ctx, "crew_pilot", "ci-watcher")
	if !errors.Is(err, usage.ErrBudgetSpent) || errors.Is(err, usage.ErrBotCap) || !strings.Contains(err.Error(), "crew budget spent") {
		t.Fatalf("a bot whose crew spent its budget: %v", err)
	}
}
