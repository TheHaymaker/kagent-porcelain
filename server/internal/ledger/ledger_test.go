package ledger

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

// fakeSessions starts sessions in memory and records what it was asked.
type fakeSessions struct {
	mu        sync.Mutex
	started   []hitl.Message
	agents    []string
	as        []string
	cancelled []string
	states    map[string]string // a2a task ID → state
	failStart bool
}

func (f *fakeSessions) Start(_ context.Context, as, _, agent string, msg hitl.Message) (kagent.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failStart {
		return kagent.Task{}, errors.New("kagent is down")
	}
	f.started = append(f.started, msg)
	f.agents = append(f.agents, agent)
	f.as = append(f.as, as)
	return kagent.Task{ID: "a2a-" + msg.MessageID, ContextID: "sess-" + msg.MessageID, State: hitl.StateWorking}, nil
}

func (f *fakeSessions) Task(_ context.Context, _, _, id string) (kagent.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.states[id]
	if st == "" {
		st = hitl.StateWorking
	}
	return kagent.Task{ID: id, State: st}, nil
}

func (f *fakeSessions) Cancel(_ context.Context, _, _, _, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, id)
	return nil
}

func (f *fakeSessions) Watch(context.Context, string, string, string, string) error { return nil }

var agents = PhaseAgents{Planner: "workbench/planner", Builder: "workbench/builder", Tester: "workbench/tester",
	Reviewer: "workbench/reviewer", Verifier: "workbench/verifier"}

func newConductor(t *testing.T) (*Conductor, *fakeSessions, *audit.Memory) {
	s := testdb.New(t)
	f := &fakeSessions{states: map[string]string{}}
	rec := &audit.Memory{}
	return &Conductor{Store: s, Sessions: f, Audit: rec, Phases: agents, CallbackURL: "http://hooks/hooks/a2a"}, f, rec
}

// byPhase returns the goal's tasks keyed by phase (first of each).
func byPhase(t *testing.T, c *Conductor, goalID string) map[string]store.WorkTask {
	t.Helper()
	tasks, err := c.Store.ListTasks(context.Background(), goalID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.WorkTask{}
	for _, task := range tasks {
		if _, ok := out[task.Phase]; !ok {
			out[task.Phase] = task
		}
	}
	return out
}

func session(task store.WorkTask) Actor {
	return Actor{ID: actorFor(task), SessionID: task.SessionID}
}

func mustStatus(t *testing.T, task store.WorkTask, want string) {
	t.Helper()
	if task.Status != want {
		t.Fatalf("%s (%s) is %s, want %s (last error %q)", task.Title, task.Phase, task.Status, want, task.LastError)
	}
}

func TestBuilderPhasesRunToDoneOnlyThroughIndependentChecks(t *testing.T) {
	c, f, rec := newConductor(t)
	ctx := context.Background()
	alice := Actor{ID: "alice"}
	g, tasks, err := c.CreateGoal(ctx, alice, GoalSpec{Title: "Cat todo app", RequesterID: "alice", AppID: "app_1", AutoStart: true, BuilderPhases: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 5 {
		t.Fatalf("want planner + build, test, review, verify; got %d tasks", len(tasks))
	}
	p := byPhase(t, c, g.ID)
	mustStatus(t, p["planner"], store.TaskRunning)
	mustStatus(t, p["builder"], store.TaskPending)
	if f.agents[0] != "workbench/planner" || f.as[0] != "alice" {
		t.Fatalf("planner session started as %v with %v", f.as, f.agents)
	}

	// Only the task's own session may report it.
	if _, err := c.Report(ctx, Actor{ID: "agent:x", SessionID: "other"}, Report{TaskID: p["planner"].ID, Outcome: "done"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("report from another session: %v", err)
	}
	planner, err := c.Report(ctx, session(p["planner"]), Report{TaskID: p["planner"].ID, Outcome: "done", Summary: "Plan agreed"})
	if err != nil {
		t.Fatal(err)
	}
	// The planner's claim does not finish it.
	mustStatus(t, planner, store.TaskAwaitingVerification)

	// Someone else cannot sign it off; the requester can.
	if _, err := c.RecordVerification(ctx, Actor{ID: "mallory"}, planner.ID, store.Check{Kind: store.VerifyNone, Passed: true}); !errors.Is(err, ErrPermission) {
		t.Fatalf("stranger sign-off: %v", err)
	}
	if _, err := c.RecordVerification(ctx, alice, planner.ID, store.Check{Kind: store.VerifyNone, Passed: true, Summary: "Looks right"}); err != nil {
		t.Fatal(err)
	}
	p = byPhase(t, c, g.ID)
	mustStatus(t, p["planner"], store.TaskDone)
	mustStatus(t, p["builder"], store.TaskRunning)

	// The builder reports; it waits for its checks, and the tester starts.
	build, err := c.Report(ctx, session(p["builder"]), Report{TaskID: p["builder"].ID, Outcome: "done", Summary: "Deployed", Details: map[string]any{"url": "https://x"}})
	if err != nil {
		t.Fatal(err)
	}
	mustStatus(t, build, store.TaskAwaitingVerification)
	p = byPhase(t, c, g.ID)
	mustStatus(t, p["tester"], store.TaskRunning)
	mustStatus(t, p["reviewer"], store.TaskPending)

	// A tester must name its build_run_checks run.
	if _, err := c.Report(ctx, session(p["tester"]), Report{TaskID: p["tester"].ID, Outcome: "done"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("tester without checks: %v", err)
	}
	if _, err := c.Report(ctx, session(p["tester"]), Report{TaskID: p["tester"].ID, Outcome: "done", Checks: &ChecksResult{BuildID: "b1", Passed: true, Summary: "12 passed"}}); err != nil {
		t.Fatal(err)
	}
	p = byPhase(t, c, g.ID)
	mustStatus(t, p["tester"], store.TaskDone)
	mustStatus(t, p["builder"], store.TaskAwaitingVerification) // the Verifier is its finishing check
	mustStatus(t, p["reviewer"], store.TaskRunning)

	// The reviewer finds a must-fix problem: the build goes round again and
	// its checks are reset for the new attempt.
	if _, err := c.Report(ctx, session(p["reviewer"]), Report{TaskID: p["reviewer"].ID, Outcome: "done",
		Verdict: &Verdict{Passed: false, Summary: "Secrets in the repo", MustFix: []string{"remove .env"}}}); err != nil {
		t.Fatal(err)
	}
	p = byPhase(t, c, g.ID)
	mustStatus(t, p["builder"], store.TaskRunning)
	if p["builder"].Attempts != 2 || p["builder"].LastError == "" {
		t.Fatalf("build attempt %d, last error %q", p["builder"].Attempts, p["builder"].LastError)
	}
	mustStatus(t, p["tester"], store.TaskPending)
	mustStatus(t, p["reviewer"], store.TaskPending)
	last := f.started[len(f.started)-1]
	if last.MessageID != p["builder"].ID+"-2" {
		t.Fatalf("second attempt message %q", last.MessageID)
	}

	// Second attempt passes every check.
	if _, err := c.Report(ctx, session(p["builder"]), Report{TaskID: p["builder"].ID, Outcome: "done", Summary: "Fixed"}); err != nil {
		t.Fatal(err)
	}
	p = byPhase(t, c, g.ID)
	if _, err := c.Report(ctx, session(p["tester"]), Report{TaskID: p["tester"].ID, Outcome: "done", Checks: &ChecksResult{BuildID: "b2", Passed: true}}); err != nil {
		t.Fatal(err)
	}
	p = byPhase(t, c, g.ID)
	if _, err := c.Report(ctx, session(p["reviewer"]), Report{TaskID: p["reviewer"].ID, Outcome: "done", Verdict: &Verdict{Passed: true, Summary: "Fine"}}); err != nil {
		t.Fatal(err)
	}
	p = byPhase(t, c, g.ID)
	mustStatus(t, p["builder"], store.TaskAwaitingVerification)
	if _, err := c.Report(ctx, session(p["verifier"]), Report{TaskID: p["verifier"].ID, Outcome: "done",
		Verdict: &Verdict{Passed: true, Summary: "All steps work", Evidence: map[string]any{"screenshots": []any{"s1.png"}}}}); err != nil {
		t.Fatal(err)
	}
	p = byPhase(t, c, g.ID)
	for _, ph := range []string{"planner", "builder", "tester", "reviewer", "verifier"} {
		mustStatus(t, p[ph], store.TaskDone)
	}
	b := p["builder"]
	if b.Verification.Passed == nil || !*b.Verification.Passed || len(b.Verification.Checks) != 3 || b.Verification.Attempt != 2 {
		t.Fatalf("build verification %+v", b.Verification)
	}
	g, _ = c.Store.GetGoal(ctx, g.ID)
	if g.Status != store.GoalDone {
		t.Fatalf("goal is %s", g.Status)
	}
	types := rec.Types()
	for _, want := range []string{audit.WorkGoalCreated, audit.WorkTaskStarted, audit.WorkTaskReported, audit.WorkTaskVerification,
		audit.WorkTaskFailed, audit.WorkTaskRetried, audit.WorkTaskReset, audit.WorkTaskDone, audit.WorkGoalFinished} {
		if !slices.Contains(types, want) {
			t.Errorf("no %s in audit: %v", want, types)
		}
	}
	for _, e := range rec.Events {
		if e.OnBehalfOfID != "alice" {
			t.Errorf("%s lacks attribution to alice: %+v", e.Type, e)
		}
	}

	// The board shows it, per app.
	board, err := c.Board(ctx, BoardScope{AppID: "app_1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(board.Goals) != 1 || len(board.Columns) != len(store.TaskStatuses) || len(board.Columns[4].Tasks) != 5 {
		t.Fatalf("board %+v", board)
	}
}

func TestSessionEndsAndRetries(t *testing.T) {
	c, f, _ := newConductor(t)
	ctx := context.Background()
	alice := Actor{ID: "alice"}
	g, tasks, err := c.CreateGoal(ctx, alice, GoalSpec{Title: "Fix flaky test", RequesterID: "alice", Tasks: []TaskSpec{
		{Key: "fix", Title: "Fix it", Assignee: "crew/fixer", VerificationKind: store.VerifyReviewer, MaxAttempts: 1},
		{Key: "review", Title: "Review the fix", Assignee: "crew/reviewer", VerificationKind: store.VerifyReviewer, Verifies: "fix"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	fix := tasks[0]
	mustStatus(t, fix, store.TaskReady) // not auto-start: a person starts it
	if _, err := c.StartTask(ctx, Actor{ID: "bob"}, fix.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("bob started alice's task: %v", err)
	}
	fix, err = c.StartTask(ctx, alice, fix.ID)
	if err != nil {
		t.Fatal(err)
	}
	mustStatus(t, fix, store.TaskRunning)

	// A push for another A2A task in the session is ignored; the task's own
	// failure, read back from kagent, fails it with no retries left.
	f.states[fix.A2ATaskID] = hitl.StateFailed
	if err := c.ObserveSession(ctx, fix.SessionID, "something-else"); err != nil {
		t.Fatal(err)
	}
	fix, _ = c.Store.GetTask(ctx, fix.ID)
	mustStatus(t, fix, store.TaskRunning)
	Sweeper{Conductor: c}.Sweep(ctx)
	fix, _ = c.Store.GetTask(ctx, fix.ID)
	mustStatus(t, fix, store.TaskFailed)
	g, _ = c.Store.GetGoal(ctx, g.ID)
	if g.Status != store.GoalFailed {
		t.Fatalf("goal is %s", g.Status)
	}

	// A person retries past the limit; a completed session without a report
	// still only awaits verification.
	fix, err = c.RetryTask(ctx, alice, fix.ID)
	if err != nil {
		t.Fatal(err)
	}
	mustStatus(t, fix, store.TaskReady)
	fix, _ = c.StartTask(ctx, alice, fix.ID)
	f.states[fix.A2ATaskID] = hitl.StateCompleted
	if err := c.ObserveSession(ctx, fix.SessionID, fix.A2ATaskID); err != nil {
		t.Fatal(err)
	}
	fix, _ = c.Store.GetTask(ctx, fix.ID)
	mustStatus(t, fix, store.TaskAwaitingVerification)
	review, _ := c.Store.GetTask(ctx, tasks[1].ID)
	mustStatus(t, review, store.TaskReady)

	// Cancelling the review leaves the fix unverifiable but not cancelled;
	// cancelling the fix's dependents cascades.
	review, err = c.StartTask(ctx, alice, review.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CancelTask(ctx, alice, review.ID, "not needed"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.cancelled, review.A2ATaskID) {
		t.Fatalf("review session not cancelled: %v", f.cancelled)
	}
	// The assignee cannot sign off its own work, even after its check is gone.
	if _, err := c.RecordVerification(ctx, Actor{ID: "agent:crew/fixer", SessionID: fix.SessionID}, fix.ID, store.Check{Kind: store.VerifyReviewer, Passed: true}); !errors.Is(err, ErrPermission) {
		t.Fatalf("self verification: %v", err)
	}
	// A platform engineer can record the review instead.
	fix, err = c.RecordVerification(ctx, Actor{ID: "pat", Platform: true}, fix.ID, store.Check{Kind: store.VerifyReviewer, Passed: true, Summary: "Reviewed by hand"})
	if err != nil {
		t.Fatal(err)
	}
	mustStatus(t, fix, store.TaskDone)
	g, _ = c.Store.GetGoal(ctx, g.ID)
	if g.Status != store.GoalDone {
		t.Fatalf("goal is %s", g.Status)
	}
}

func TestStartFailureAndCascade(t *testing.T) {
	c, f, _ := newConductor(t)
	ctx := context.Background()
	alice := Actor{ID: "alice"}
	f.failStart = true
	g, tasks, err := c.CreateGoal(ctx, alice, GoalSpec{Title: "Two steps", CrewID: "crew_pilot", RequesterID: "alice", AutoStart: true, Tasks: []TaskSpec{
		{Key: "a", Title: "First", Assignee: "crew/a"},
		{Key: "b", Title: "Second", Assignee: "crew/b", DependsOn: []string{"a"}},
		{Key: "bot", Title: "By a bot", AssigneeKind: store.AssigneeBot, Assignee: "triage"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	mustStatus(t, tasks[0], store.TaskFailed) // could not start; no automatic retry
	mustStatus(t, tasks[2], store.TaskReady)  // no bot directory on this server: left ready
	if _, err := c.CancelTask(ctx, alice, tasks[0].ID, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("cancel a failed task: %v", err)
	}
	f.failStart = false
	if _, err := c.RetryTask(ctx, alice, tasks[0].ID); err != nil {
		t.Fatal(err)
	}
	first, _ := c.Store.GetTask(ctx, tasks[0].ID)
	mustStatus(t, first, store.TaskRunning)
	if _, err := c.CancelTask(ctx, alice, first.ID, "changed my mind"); err != nil {
		t.Fatal(err)
	}
	second, _ := c.Store.GetTask(ctx, tasks[1].ID)
	mustStatus(t, second, store.TaskCancelled)
	if _, err := c.CancelTask(ctx, alice, tasks[2].ID, ""); err != nil {
		t.Fatal(err)
	}
	g, _ = c.Store.GetGoal(ctx, g.ID)
	if g.Status != store.GoalCancelled {
		t.Fatalf("goal is %s", g.Status)
	}
}

func TestPlanValidation(t *testing.T) {
	c := &Conductor{}
	cases := map[string][]TaskSpec{
		"cycle":        {{Key: "a", Title: "A", Assignee: "n/a", DependsOn: []string{"b"}}, {Key: "b", Title: "B", Assignee: "n/b", DependsOn: []string{"a"}}},
		"unknown dep":  {{Key: "a", Title: "A", Assignee: "n/a", DependsOn: []string{"zzz"}}},
		"bad agent":    {{Key: "a", Title: "A", Assignee: "builder"}},
		"self check":   {{Key: "a", Title: "A", Assignee: "n/a", VerificationKind: store.VerifyReviewer, Verifies: "a"}},
		"kindless chk": {{Key: "a", Title: "A", Assignee: "n/a"}, {Key: "b", Title: "B", Assignee: "n/b", Verifies: "a"}},
		"bad kind":     {{Key: "a", Title: "A", Assignee: "n/a", VerificationKind: "vibes"}},
		"dup key":      {{Key: "a", Title: "A", Assignee: "n/a"}, {Key: "a", Title: "B", Assignee: "n/b"}},
		"no title":     {{Key: "a", Assignee: "n/a"}},
	}
	for name, specs := range cases {
		if _, err := c.resolve(nil, specs); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	got, err := c.resolve(nil, []TaskSpec{{Key: "a", Title: "A", Assignee: "n/a"}, {Key: "b", Title: "B", Assignee: "n/b", VerificationKind: store.VerifyChecks, Verifies: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if got[1].VerifiesTaskID != got[0].ID || !slices.Contains(got[1].DependsOn, got[0].ID) {
		t.Fatalf("check task should depend on what it checks: %+v", got[1])
	}
}

func TestPhaseTemplate(t *testing.T) {
	if _, err := BuilderPlan(PhaseAgents{}, "x"); !errors.Is(err, ErrInvalid) {
		t.Fatal("template without agents should be refused")
	}
	specs, err := BuilderPlan(PhaseAgents{Planner: "w/p", Builder: "w/b", Reviewer: "w/r"}, "x")
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 3 || specs[1].VerificationKind != store.VerifyReviewer || specs[2].Verifies != specs[1].Key {
		t.Fatalf("without tester and Verifier, the reviewer finishes the build: %+v", specs)
	}
	full, _ := BuilderPlan(agents, "x")
	if len(full) != 5 || full[1].VerificationKind != store.VerifyVerifier || full[4].DependsOn[0] != full[3].Key {
		t.Fatalf("full template %+v", full)
	}
}

// A goal's deliverables are tasks that say what the requester gets (P2.3).
func TestDeliverables(t *testing.T) {
	c, _, _ := newConductor(t)
	ctx := context.Background()
	alice := Actor{ID: "alice"}
	g, tasks, err := c.CreateGoal(ctx, alice, GoalSpec{Title: "No-shows", RequesterID: "alice", Tasks: []TaskSpec{
		{Key: "report", Title: "No-shows per office", Assignee: "workbench/analyst", Deliverable: store.DeliverableReport},
		{Key: "app", Title: "A page to open", Assignee: "workbench/builder", DependsOn: []string{"report"}, Deliverable: store.DeliverableApp, VerificationKind: store.VerifyVerifier},
		{Key: "try", Title: "Try the page", Assignee: "workbench/verifier", Verifies: "app", VerificationKind: store.VerifyVerifier},
		{Key: "notes", Title: "Write it up", Assignee: "workbench/builder"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{store.DeliverableReport, store.DeliverableApp, "", ""}
	for i, task := range tasks {
		if task.Deliverable != want[i] {
			t.Fatalf("task %q: deliverable %q, want %q", task.Title, task.Deliverable, want[i])
		}
	}
	// It survives a status change, and tasks planned later can carry one.
	started, err := c.StartTask(ctx, alice, tasks[0].ID)
	if err != nil || started.Deliverable != store.DeliverableReport {
		t.Fatalf("after start: %+v %v", started, err)
	}
	added, err := c.Plan(ctx, alice, g.ID, []TaskSpec{{Key: "mr", Title: "Add the field", Assignee: "workbench/builder", Deliverable: store.DeliverableChange}})
	if err != nil || added[0].Deliverable != store.DeliverableChange {
		t.Fatalf("planned later: %+v %v", added, err)
	}
	b, err := c.Board(ctx, BoardScope{GoalID: g.ID})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, col := range b.Columns {
		for _, task := range col.Tasks {
			if task.Deliverable != "" {
				n++
			}
		}
	}
	if n != 3 {
		t.Fatalf("the board carries %d deliverables, want 3", n)
	}

	// Only the four kinds, and never a check task.
	if _, _, err := c.CreateGoal(ctx, alice, GoalSpec{Title: "x", RequesterID: "alice", Tasks: []TaskSpec{
		{Key: "a", Title: "A", Assignee: "crew/a", Deliverable: "spreadsheet"}}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown deliverable: %v", err)
	}
	if _, _, err := c.CreateGoal(ctx, alice, GoalSpec{Title: "x", RequesterID: "alice", Tasks: []TaskSpec{
		{Key: "a", Title: "A", Assignee: "crew/a", Deliverable: store.DeliverableApp},
		{Key: "b", Title: "Check A", Assignee: "crew/b", Verifies: "a", VerificationKind: store.VerifyReviewer, Deliverable: store.DeliverableApp}}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a check task as a deliverable: %v", err)
	}
}
