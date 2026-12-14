package ledger

import (
	"context"
	"errors"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A goal only uses its own crew's bots and agents (H14, M31). A personal
// goal hands no task to a bot, and an agent in a crew's namespace works
// only for that crew's goals; agents outside crew namespaces stay open.
func TestGoalsAssignOnlyTheirCrewsBotsAndAgents(t *testing.T) {
	c, f, _ := newConductor(t)
	ctx := context.Background()
	c.Bots = storeBots{c.Store}
	for _, cr := range []store.Crew{{ID: "crew_pay", Slug: "pay", Name: "Payments", Namespace: "crew-pay", CreatedBy: "pat"},
		{ID: "crew_ops", Slug: "ops", Name: "Ops", Namespace: "crew-ops", CreatedBy: "pat"}} {
		if _, err := c.Store.CreateCrew(ctx, cr, nil); err != nil {
			t.Fatal(err)
		}
	}
	alice := Actor{ID: "alice"}
	refused := []struct {
		name string
		spec GoalSpec
	}{
		{"a personal goal with a bot", GoalSpec{Title: "Mine", RequesterID: "alice",
			Tasks: []TaskSpec{{Title: "Watch CI", AssigneeKind: store.AssigneeBot, Assignee: "ci-watcher"}}}},
		{"a personal goal with a crew's agent", GoalSpec{Title: "Mine", RequesterID: "alice",
			Tasks: []TaskSpec{{Title: "Deploy", Assignee: "crew-pay/deployer"}}}},
		{"another crew's agent", GoalSpec{Title: "Ops", CrewID: "crew_ops", RequesterID: "alice",
			Tasks: []TaskSpec{{Title: "Deploy", Assignee: "crew-pay/deployer"}}}},
		{"a crew namespace no crew owns", GoalSpec{Title: "Ops", CrewID: "crew_ops", RequesterID: "alice",
			Tasks: []TaskSpec{{Title: "Deploy", Assignee: "crew-ghost/deployer"}}}},
	}
	for _, r := range refused {
		if _, _, err := c.CreateGoal(ctx, alice, r.spec); !errors.Is(err, ErrPermission) {
			t.Errorf("%s: %v, want permission denied", r.name, err)
		}
	}
	if goals, _ := c.Store.ListGoals(ctx, store.GoalFilter{}, store.Page{}); len(goals) != 0 {
		t.Fatalf("a refused goal was recorded: %d goals", len(goals))
	}
	// Its own crew's agent, and a platform agent, are fine.
	if _, _, err := c.CreateGoal(ctx, alice, GoalSpec{Title: "Pay", CrewID: "crew_pay", RequesterID: "alice",
		Tasks: []TaskSpec{{Key: "a", Title: "Deploy", Assignee: "crew-pay/deployer"}, {Key: "b", Title: "Write up", Assignee: "workbench/analyst"}}}); err != nil {
		t.Fatalf("own crew's agent: %v", err)
	}
	g, _, err := c.CreateGoal(ctx, alice, GoalSpec{Title: "Mine", RequesterID: "alice",
		Tasks: []TaskSpec{{Key: "a", Title: "Draft", Assignee: "workbench/analyst"}}})
	if err != nil {
		t.Fatalf("a personal goal with a platform agent: %v", err)
	}
	// Planning more tasks is held to the same rule.
	if _, err := c.Plan(ctx, alice, g.ID, []TaskSpec{{Title: "Watch CI", AssigneeKind: store.AssigneeBot, Assignee: "ci-watcher"}}); !errors.Is(err, ErrPermission) {
		t.Fatalf("planning a bot into a personal goal: %v", err)
	}
	if _, err := c.Plan(ctx, alice, g.ID, []TaskSpec{{Title: "Deploy", Assignee: "crew-ops/deployer"}}); !errors.Is(err, ErrPermission) {
		t.Fatalf("planning a crew's agent into a personal goal: %v", err)
	}
	if len(f.started) != 0 {
		t.Fatalf("%d sessions started", len(f.started))
	}
}

// A task recorded before the rule, assigning a personal goal's task to a
// bot or another crew's agent, does not start either.
func TestOldCrossCrewTasksDoNotStart(t *testing.T) {
	c, f, _ := newConductor(t)
	ctx := context.Background()
	c.Bots = storeBots{c.Store}
	if _, err := c.Store.CreateCrew(ctx, store.Crew{ID: "crew_pay", Slug: "pay", Name: "Payments", Namespace: "crew-pay", CreatedBy: "pat"}, nil); err != nil {
		t.Fatal(err)
	}
	g, err := c.Store.CreateGoal(ctx, store.WorkGoal{Title: "Old", RequesterID: "alice", CreatedBy: "alice"}, []store.WorkTask{
		{ID: store.NewID("task"), Title: "Watch CI", AssigneeKind: store.AssigneeBot, Assignee: "bot_pay", VerificationKind: store.VerifyNone, MaxAttempts: 1},
		{ID: store.NewID("task"), Title: "Deploy", AssigneeKind: store.AssigneeAgent, Assignee: "crew-pay/deployer", VerificationKind: store.VerifyNone, MaxAttempts: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.advance(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	tasks, err := c.Store.ListTasks(ctx, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		mustStatus(t, task, store.TaskReady)
		if _, err := c.StartTask(ctx, Actor{ID: "alice"}, task.ID); !errors.Is(err, ErrPermission) {
			t.Errorf("start %q: %v, want permission denied", task.Title, err)
		}
	}
	if len(f.started) != 0 {
		t.Fatalf("%d sessions started", len(f.started))
	}
}
