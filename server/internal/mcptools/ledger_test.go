package mcptools

import (
	"context"
	"strings"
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

// A goal from chat names an app or a crew the way a person would, and is
// held to the same checks as the CreateGoal API (ADR 0020 sections 6, 9).
func TestWorkToolsByNameAndCrew(t *testing.T) {
	tools, s, _ := setup(t)
	ctx := context.Background()
	tools.Work = &ledger.Conductor{Store: s, Sessions: workSessions{}, Audit: &audit.Memory{},
		Phases: ledger.PhaseAgents{Builder: "workbench/builder"}}
	_ = s.UpsertPerson(ctx, store.Person{ID: "alice", Groups: []string{"qa"}})
	mine, _ := s.CreateApp(ctx, store.App{Name: "expense-tracker", Description: "Track expenses", OwnerID: "alice"})
	gone, _ := s.CreateApp(ctx, store.App{Name: "old-app", OwnerID: "alice", Status: store.AppArchived})
	theirs, _ := s.CreateApp(ctx, store.App{Name: "carols-app", OwnerID: "carol"})
	e2e, err := s.CreateCrew(ctx, store.Crew{Slug: "e2e", Name: "E2E crew", Namespace: "crew-e2e", CreatedBy: "pat"},
		[]store.CrewMember{{Kind: "person", Subject: "alice", Role: "member"}})
	if err != nil {
		t.Fatal(err)
	}
	// alice is in this one through a directory group.
	byGroup, _ := s.CreateCrew(ctx, store.Crew{Slug: "qa", Name: "QA", Namespace: "crew-qa", CreatedBy: "pat"},
		[]store.CrewMember{{Kind: "group", Subject: "qa", Role: "member"}})
	payments, _ := s.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "pat"},
		[]store.CrewMember{{Kind: "person", Subject: "carol", Role: "maintainer"}})
	archived, _ := s.CreateCrew(ctx, store.Crew{Slug: "old", Name: "Old", Namespace: "crew-old", CreatedBy: "pat"},
		[]store.CrewMember{{Kind: "person", Subject: "alice", Role: "member"}})
	if _, err := s.ArchiveCrew(ctx, archived.ID); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, tools, runtime)

	// workbench_list_apps: the requester's own, without archived ones.
	out, isErr := call(t, cs, ToolListApps, map[string]any{})
	apps, _ := out["apps"].([]any)
	if isErr || len(apps) != 1 {
		t.Fatalf("list apps: %v", out)
	}
	if a := apps[0].(map[string]any); a["appId"] != mine.ID || a["name"] != "expense-tracker" || a["status"] != store.AppBuilding {
		t.Fatalf("list apps: %v", a)
	}
	// Bob has none, and is told so rather than shown alice's.
	bob := connect(t, tools, identity.Caller{ID: "runtime:b", RuntimeSessionID: "bobs", CreatorID: "bob"})
	if out, isErr := call(t, bob, ToolListApps, map[string]any{}); isErr || len(out["apps"].([]any)) != 0 {
		t.Fatalf("bob's apps: %v", out)
	}
	cs = connect(t, tools, runtime)

	// work_plan by app name (any case) and by ID.
	for _, ref := range []string{"Expense-Tracker", mine.ID} {
		out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"title": "Add export", "appId": ref})
		if isErr {
			t.Fatalf("plan for %q: %v", ref, out)
		}
		if g, _ := s.GetGoal(ctx, out["goalId"].(string)); g.AppID != mine.ID || g.CrewID != "" || g.RequesterID != "alice" {
			t.Fatalf("plan for %q: %+v", ref, g)
		}
	}
	// A name never reaches someone else's app, by name or by ID, and the
	// error lists what the requester does have.
	for _, ref := range []string{"carols-app", theirs.ID, "no-such-app"} {
		out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"title": "Sneaky", "appId": ref})
		if !isErr {
			t.Fatalf("planned a goal on %q: %v", ref, out)
		}
		if msg, _ := out["error"].(string); ref != theirs.ID && !strings.Contains(msg, "expense-tracker ("+mine.ID+")") {
			t.Fatalf("the error must list the requester's apps: %q", msg)
		} else if strings.Contains(msg, theirs.ID) && ref != theirs.ID {
			t.Fatalf("the error leaks another person's app: %q", msg)
		}
	}
	// An archived app is still the requester's by ID, as before.
	if out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"title": "Revive", "appId": gone.ID}); isErr {
		t.Fatalf("plan on own archived app by ID: %v", out)
	}

	// work_plan for a crew: by slug, name or ID, for members only.
	for _, ref := range []string{"e2e", "e2e CREW", e2e.ID, "qa"} {
		out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"title": "Fix flaky tests", "crewId": ref,
			"tasks": []any{map[string]any{"key": "fix", "title": "Fix", "assigneeKind": "bot", "assignee": "fix-bot", "verification": "none"}}})
		if isErr {
			t.Fatalf("crew goal for %q: %v", ref, out)
		}
		want := e2e.ID
		if ref == "qa" {
			want = byGroup.ID
		}
		if g, _ := s.GetGoal(ctx, out["goalId"].(string)); g.CrewID != want || g.AppID != "" || g.RequesterID != "alice" {
			t.Fatalf("crew goal for %q: %+v", ref, g)
		}
	}
	for _, ref := range []string{"payments", payments.ID, "Payments", "old", archived.ID, "nope"} {
		out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"title": "Not mine", "crewId": ref})
		if !isErr {
			t.Fatalf("planned a goal for crew %q: %v", ref, out)
		}
		msg, _ := out["error"].(string)
		if !strings.Contains(msg, "E2E crew (e2e)") || strings.Contains(msg, "crew-payments") || strings.Contains(msg, payments.ID+" ") {
			t.Fatalf("the error must list only the requester's crews: %q", msg)
		}
	}
	// Someone in no crew is told that.
	bob = connect(t, tools, identity.Caller{ID: "runtime:b", RuntimeSessionID: "bobs", CreatorID: "bob"})
	if out, isErr := call(t, bob, ToolWorkPlan, map[string]any{"title": "x", "crewId": "e2e"}); !isErr || !strings.Contains(out["error"].(string), "not a member of any crew") {
		t.Fatalf("bob planned for a crew he is not in: %v", out)
	}
	// An app and a crew together must both pass.
	cs = connect(t, tools, runtime)
	if out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"title": "Both", "appId": "expense-tracker", "crewId": "payments"}); !isErr {
		t.Fatalf("app passed but crew must not: %v", out)
	}
	out, isErr = call(t, cs, ToolWorkPlan, map[string]any{"title": "Both", "appId": "expense-tracker", "crewId": "e2e"})
	if isErr {
		t.Fatal(out)
	}
	if g, _ := s.GetGoal(ctx, out["goalId"].(string)); g.CrewID != e2e.ID || g.AppID != mine.ID {
		t.Fatalf("%+v", g)
	}

	// work_board by app name; with nothing to go on, the error lists the apps.
	board, isErr := call(t, cs, ToolWorkBoard, map[string]any{"appId": "expense-tracker"})
	if isErr || len(board["goals"].([]any)) != 3 {
		t.Fatalf("board by name: %v", board)
	}
	if out, isErr := call(t, cs, ToolWorkBoard, map[string]any{"appId": "carols-app"}); !isErr {
		t.Fatalf("read another person's board by name: %v", out)
	}
	out, isErr = call(t, cs, ToolWorkBoard, map[string]any{})
	if msg, _ := out["error"].(string); !isErr || !strings.Contains(msg, "expense-tracker ("+mine.ID+")") || strings.Contains(msg, "carols-app") {
		t.Fatalf("the error must list the requester's apps: %v", out)
	}
	// connect points the tools at one caller at a time.
	bob = connect(t, tools, identity.Caller{ID: "runtime:b", RuntimeSessionID: "bobs", CreatorID: "bob"})
	out, isErr = call(t, bob, ToolWorkBoard, map[string]any{})
	if msg, _ := out["error"].(string); !isErr || !strings.Contains(msg, "no apps yet") {
		t.Fatalf("bob has no apps: %v", out)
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

// The requester's own chat plans an open goal that waits for Start, as the
// board's "Plan it in chat" asks it to; nobody else's chat can, and an
// auto-start or finished goal is not extended from chat.
func TestWorkPlanExtendsTheRequestersGoal(t *testing.T) {
	tools, s, _ := setup(t)
	ctx := context.Background()
	w := &ledger.Conductor{Store: s, Sessions: workSessions{}, Audit: &audit.Memory{}}
	tools.Work = w
	empty, _, err := w.CreateGoal(ctx, ledger.Actor{ID: "alice"}, ledger.GoalSpec{Title: "Census connector", RequesterID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	task := map[string]any{"key": "c", "title": "Build the connector", "assignee": "workbench/workbench-connector-builder", "verification": "none", "deliverable": "connector"}

	other := connect(t, tools, identity.Caller{ID: "runtime:x", RuntimeSessionID: "x", CreatorID: "bob"})
	if out, isErr := call(t, other, ToolWorkPlan, map[string]any{"goalId": empty.ID, "tasks": []any{task}}); !isErr {
		t.Fatalf("bob's chat planned alice's goal: %v", out)
	}

	cs := connect(t, tools, runtime)
	out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"goalId": empty.ID, "tasks": []any{task}})
	if isErr {
		t.Fatal(out)
	}
	added := out["tasks"].([]any)
	if len(added) != 1 || added[0].(map[string]any)["status"] != store.TaskReady {
		t.Fatalf("the task is added and waits for Start: %v", added)
	}
	if tasks, _ := s.ListTasks(ctx, empty.ID); len(tasks) != 1 || tasks[0].SessionID != "" {
		t.Fatalf("nothing starts from chat: %+v", tasks)
	}

	auto, _, err := w.CreateGoal(ctx, ledger.Actor{ID: "alice"}, ledger.GoalSpec{Title: "Runs itself", RequesterID: "alice", AutoStart: true})
	if err != nil {
		t.Fatal(err)
	}
	if out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"goalId": auto.ID, "tasks": []any{task}}); !isErr {
		t.Fatalf("chat added tasks to an auto-start goal: %v", out)
	}
}
