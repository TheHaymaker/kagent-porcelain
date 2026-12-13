package ledger

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
)

// A task whose crew has spent its budget does not start (P0.6): it stays
// ready with the reason "crew budget spent", no session is opened, and the
// refusal is audited once. Once the budget is raised, it starts.
func TestCrewOverBudgetLeavesTaskReady(t *testing.T) {
	c, f, rec := newConductor(t)
	ctx := context.Background()
	c.Budget = &usage.Meter{Store: c.Store}
	alice := Actor{ID: "alice"}
	_ = c.Store.SetLimit(ctx, store.Limit{Subject: "crew", SubjectID: "crew_pilot", MonthlyCents: 100})
	_ = c.Store.RecordUsage(ctx, store.UsageRecord{CrewID: "crew_pilot", Model: "m", CostMicros: 1_000_000})
	_, tasks, err := c.CreateGoal(ctx, alice, GoalSpec{Title: "Fix it", CrewID: "crew_pilot", RequesterID: "alice", AutoStart: true,
		Tasks: []TaskSpec{{Key: "a", Title: "First", Assignee: "crew/a"}}})
	if err != nil {
		t.Fatal(err)
	}
	mustStatus(t, tasks[0], store.TaskReady)
	if !strings.Contains(tasks[0].LastError, "crew budget spent") || len(f.started) != 0 {
		t.Fatalf("refused start: %q, %d sessions", tasks[0].LastError, len(f.started))
	}
	_, err = c.StartTask(ctx, alice, tasks[0].ID)
	if !errors.Is(err, usage.ErrBudgetSpent) || !strings.Contains(err.Error(), "crew budget spent") {
		t.Fatalf("a start by hand over budget: %v", err)
	}
	refusals := 0
	for _, typ := range rec.Types() {
		if typ == audit.WorkTaskRefused {
			refusals++
		}
	}
	if refusals != 1 {
		t.Fatalf("the refusal is audited once, got %d", refusals)
	}
	_ = c.Store.SetLimit(ctx, store.Limit{Subject: "crew", SubjectID: "crew_pilot", MonthlyCents: 500})
	started, err := c.StartTask(ctx, alice, tasks[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	mustStatus(t, started, store.TaskRunning)
	if started.LastError != "" {
		t.Fatalf("the refusal reason is cleared once it starts: %q", started.LastError)
	}
}

// A personal goal (no crew) is paid for by its requester: their own or
// their team's limit refuses it.
func TestPersonalGoalOverLimitLeavesTaskReady(t *testing.T) {
	c, f, rec := newConductor(t)
	ctx := context.Background()
	c.Budget = &usage.Meter{Store: c.Store}
	_ = c.Store.UpsertPerson(ctx, store.Person{ID: "alice", Groups: []string{"finance"}})
	_ = c.Store.SetLimit(ctx, store.Limit{Subject: "team", SubjectID: "finance", MonthlyCents: 100})
	_ = c.Store.RecordUsage(ctx, store.UsageRecord{PersonID: "alice", Model: "m", CostMicros: 2_000_000})
	_, tasks, err := c.CreateGoal(ctx, Actor{ID: "alice"}, GoalSpec{Title: "My report", RequesterID: "alice", AutoStart: true,
		Tasks: []TaskSpec{{Key: "a", Title: "Draft", Assignee: "workbench/analyst"}}})
	if err != nil {
		t.Fatal(err)
	}
	mustStatus(t, tasks[0], store.TaskReady)
	if !strings.Contains(tasks[0].LastError, "personal budget spent") || !strings.Contains(tasks[0].LastError, "team finance") || len(f.started) != 0 {
		t.Fatalf("refused start: %q, %d sessions", tasks[0].LastError, len(f.started))
	}
	if !slices.Contains(rec.Types(), audit.WorkTaskRefused) {
		t.Fatal("the refusal is audited")
	}
	// Another person's goal is not affected.
	_, tasks, err = c.CreateGoal(ctx, Actor{ID: "bob"}, GoalSpec{Title: "Bob's", RequesterID: "bob", AutoStart: true,
		Tasks: []TaskSpec{{Key: "a", Title: "Draft", Assignee: "workbench/analyst"}}})
	if err != nil {
		t.Fatal(err)
	}
	mustStatus(t, tasks[0], store.TaskRunning)
}
