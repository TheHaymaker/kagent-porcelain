package mcptools

import (
	"context"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type workSessions struct{}

func (workSessions) Start(_ context.Context, _, _, _ string, msg hitl.Message) (kagent.Task, error) {
	return kagent.Task{ID: "a2a-" + msg.MessageID, ContextID: "sess-" + msg.MessageID, State: hitl.StateWorking}, nil
}
func (workSessions) Task(_ context.Context, _, _, id string) (kagent.Task, error) {
	return kagent.Task{ID: id, State: hitl.StateWorking}, nil
}
func (workSessions) Cancel(context.Context, string, string, string, string) error { return nil }
func (workSessions) Watch(context.Context, string, string, string, string) error  { return nil }

func TestWorkTools(t *testing.T) {
	tools, s, _ := setup(t)
	ctx := context.Background()
	tools.Work = &ledger.Conductor{Store: s, Sessions: workSessions{}, Audit: &audit.Memory{},
		Phases: ledger.PhaseAgents{Planner: "workbench/planner", Builder: "workbench/builder", Reviewer: "workbench/reviewer"}}

	// A builder conversation (not a task) creates a goal for its requester.
	cs := connect(t, tools, runtime)
	out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"title": "Cat todo app", "autoStart": true,
		"phases": []any{map[string]any{"title": "Lists", "instructions": "Make lists"}}})
	if isErr {
		t.Fatal(out)
	}
	goalID := out["goalId"].(string)
	g, _ := s.GetGoal(ctx, goalID)
	if g.RequesterID != "alice" || g.CreatedBy != "agent:workbench/builder" {
		t.Fatalf("goal must be for the requester and attributed to the agent: %+v", g)
	}
	if tasks := out["tasks"].([]any); len(tasks) != 2 {
		t.Fatalf("one phase with a reviewer is a build and a review: %v", tasks)
	}
	// It is not a task session, so it cannot extend the goal or report.
	if out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"goalId": goalID, "phases": []any{map[string]any{"title": "More"}}}); !isErr {
		t.Fatalf("non-task session extended a goal: %v", out)
	}
	tasks, _ := s.ListTasks(ctx, goalID)
	build := tasks[0]
	if build.Status != store.TaskRunning {
		t.Fatalf("auto-start: %+v", build)
	}
	if out, isErr := call(t, cs, ToolWorkReport, map[string]any{"taskId": build.ID, "outcome": "done", "summary": "built"}); !isErr {
		t.Fatalf("another session reported the build: %v", out)
	}

	// The build's own session reports, reads the board, and plans the next phase.
	_ = s.WatchSession(ctx, store.WatchedSession{SessionID: build.SessionID, Agent: "workbench/builder", RequesterID: "alice"})
	bs := connect(t, tools, identity.Caller{ID: "runtime:b", RuntimeSessionID: build.SessionID, CreatorID: "alice"})
	board, isErr := call(t, bs, ToolWorkBoard, map[string]any{})
	if isErr || len(board["tasks"].([]any)) != 2 {
		t.Fatalf("board: %v", board)
	}
	out, isErr = call(t, bs, ToolWorkPlan, map[string]any{"goalId": goalID, "phases": []any{map[string]any{"title": "Sharing"}}})
	if isErr {
		t.Fatal(out)
	}
	added := out["tasks"].([]any)
	next := added[0].(map[string]any)
	if len(added) != 2 || next["dependsOn"].([]any)[0] != build.ID || next["status"] != store.TaskPending {
		t.Fatalf("the next phase follows this build: %v", added)
	}
	rep, isErr := call(t, bs, ToolWorkReport, map[string]any{"taskId": build.ID, "outcome": "done", "summary": "built", "details": map[string]any{"url": "https://p"}})
	if isErr || rep["status"] != store.TaskAwaitingVerification {
		t.Fatalf("a report alone never finishes a task: %v", rep)
	}

	// Someone else's goal is not readable.
	other := connect(t, tools, identity.Caller{ID: "runtime:x", RuntimeSessionID: "x", CreatorID: "bob"})
	if out, isErr := call(t, other, ToolWorkBoard, map[string]any{"goalId": goalID}); !isErr {
		t.Fatalf("bob's agent read alice's board: %v", out)
	}
}

// work_plan marks a task as one of the goal's deliverables, and the board
// tool reads it back (P2.3).
func TestWorkPlanDeliverables(t *testing.T) {
	tools, s, _ := setup(t)
	ctx := context.Background()
	tools.Work = &ledger.Conductor{Store: s, Sessions: workSessions{}, Audit: &audit.Memory{}}
	cs := connect(t, tools, runtime)
	out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"title": "No-shows", "tasks": []any{
		map[string]any{"key": "report", "title": "No-shows per office", "assignee": "workbench/analyst", "deliverable": "report"},
		map[string]any{"key": "notes", "title": "Write it up", "assignee": "workbench/builder"}}})
	if isErr {
		t.Fatal(out)
	}
	tasks := out["tasks"].([]any)
	if first := tasks[0].(map[string]any); first["deliverable"] != store.DeliverableReport {
		t.Fatalf("deliverable: %v", first)
	}
	if _, has := tasks[1].(map[string]any)["deliverable"]; has {
		t.Fatalf("a plain task has no deliverable: %v", tasks[1])
	}
	stored, _ := s.ListTasks(ctx, out["goalId"].(string))
	if stored[0].Deliverable != store.DeliverableReport {
		t.Fatalf("stored: %+v", stored[0])
	}
	board, isErr := call(t, cs, ToolWorkBoard, map[string]any{"goalId": out["goalId"]})
	if isErr || board["tasks"].([]any)[0].(map[string]any)["deliverable"] != store.DeliverableReport {
		t.Fatalf("board: %v", board)
	}
	if out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"title": "x", "tasks": []any{
		map[string]any{"key": "a", "title": "A", "assignee": "workbench/builder", "deliverable": "spreadsheet"}}}); !isErr {
		t.Fatalf("an unknown deliverable was accepted: %v", out)
	}
}
