package mcptools

import (
	"context"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const noShowsQuery = "SELECT office, COUNT(*) AS noshows FROM `bookings.visits` WHERE status = 'no_show' GROUP BY office ORDER BY noshows DESC"

func dashboardArgs(title string) map[string]any {
	return map[string]any{"title": title, "question": "How many no-shows per office last week?", "query": noShowsQuery,
		"source": "bookings.visits", "chart": map[string]any{"kind": "bar", "labels": "office", "series": []any{"noshows"}}}
}

// "Make it a dashboard" from a goal's report task adds an app lane to the
// same goal (P3.5): a builder task and the Verifier's check on it.
func TestDashboardJoinsTheGoal(t *testing.T) {
	tools, s, _ := setup(t)
	ctx := context.Background()
	tools.Work = &ledger.Conductor{Store: s, Sessions: workSessions{}, Audit: &audit.Memory{},
		Phases: ledger.PhaseAgents{Builder: "workbench/builder", Verifier: "workbench/verifier"}}
	g, tasks, err := tools.Work.CreateGoal(ctx, ledger.Actor{ID: "alice"}, ledger.GoalSpec{Title: "Fill tomorrow's gaps", RequesterID: "alice", AutoStart: true,
		Tasks: []ledger.TaskSpec{{Key: "report", Title: "No-shows by office", Assignee: "workbench/analyst", Deliverable: store.DeliverableReport}}})
	if err != nil {
		t.Fatal(err)
	}
	report, _ := s.GetTask(ctx, tasks[0].ID)
	if report.SessionID == "" {
		t.Fatalf("the report task should be running: %+v", report)
	}
	_ = s.WatchSession(ctx, store.WatchedSession{SessionID: report.SessionID, Agent: "workbench/analyst", RequesterID: "alice"})
	as := connect(t, tools, identity.Caller{ID: "runtime:a", RuntimeSessionID: report.SessionID, CreatorID: "alice"})

	out, isErr := call(t, as, ToolReportMakeDashboard, dashboardArgs("No-shows by office"))
	if isErr {
		t.Fatal(out)
	}
	if out["goalId"] != g.ID || out["newGoal"] != false {
		t.Fatalf("the dashboard joins the goal the Analyst is working on: %v", out)
	}
	all, _ := s.ListTasks(ctx, g.ID)
	if len(all) != 3 {
		t.Fatalf("want the report, the dashboard and its check, got %d tasks", len(all))
	}
	var build, check store.WorkTask
	for _, task := range all {
		switch {
		case task.Deliverable == store.DeliverableApp:
			build = task
		case task.VerifiesTaskID != "":
			check = task
		}
	}
	if build.ID == "" || build.Assignee != "workbench/builder" || build.VerificationKind != store.VerifyVerifier || build.Title != "Dashboard: No-shows by office" {
		t.Fatalf("the app lane is the builder's, checked by the Verifier: %+v", build)
	}
	for _, want := range []string{DashboardScaffold, noShowsQuery, "read-only", "bar chart", "labels from office", "bookings.visits"} {
		if !strings.Contains(build.Instructions, want) {
			t.Errorf("builder instructions lack %q:\n%s", want, build.Instructions)
		}
	}
	if check.VerifiesTaskID != build.ID || check.Assignee != "workbench/verifier" || check.Deliverable != "" {
		t.Fatalf("the Verifier checks the dashboard: %+v", check)
	}

	// Asking again adds nothing.
	again, isErr := call(t, as, ToolReportMakeDashboard, dashboardArgs("no-shows by office"))
	if isErr || again["alreadyPlanned"] != true || again["goalId"] != g.ID {
		t.Fatalf("a second call: %v", again)
	}
	if all, _ := s.ListTasks(ctx, g.ID); len(all) != 3 {
		t.Fatalf("a second call added a lane: %d tasks", len(all))
	}
	// Another report on the same goal is another lane.
	if out, isErr := call(t, as, ToolReportMakeDashboard, dashboardArgs("Cancellations by week")); isErr {
		t.Fatal(out)
	}
	if all, _ := s.ListTasks(ctx, g.ID); len(all) != 5 {
		t.Fatalf("a different report is its own lane: %d tasks", len(all))
	}
}

// From a chat with no goal, the dashboard is a new goal for the requester,
// which waits for their Start.
func TestDashboardFromChatMakesAGoal(t *testing.T) {
	tools, s, _ := setup(t)
	ctx := context.Background()
	// No phase agents configured: the platform's builder and Verifier in
	// the calling agent's namespace take the tasks.
	tools.Work = &ledger.Conductor{Store: s, Sessions: workSessions{}, Audit: &audit.Memory{}}
	cs := connect(t, tools, runtime)
	out, isErr := call(t, cs, ToolReportMakeDashboard, dashboardArgs("No-shows by office"))
	if isErr {
		t.Fatal(out)
	}
	if out["newGoal"] != true {
		t.Fatalf("want a new goal: %v", out)
	}
	g, err := s.GetGoal(ctx, out["goalId"].(string))
	if err != nil || g.RequesterID != "alice" || g.AutoStart || g.Title != "Dashboard: No-shows by office" {
		t.Fatalf("the goal is the requester's and not auto-started: %+v %v", g, err)
	}
	tasks, _ := s.ListTasks(ctx, g.ID)
	if len(tasks) != 2 {
		t.Fatalf("want a build and its check, got %d", len(tasks))
	}
	for _, task := range tasks {
		if task.SessionID != "" || task.Status == store.TaskRunning {
			t.Fatalf("nothing starts before the requester presses Start: %+v", task)
		}
		want := "workbench/workbench-builder"
		if task.VerifiesTaskID != "" {
			want = "workbench/workbench-verifier"
		}
		if task.Assignee != want {
			t.Fatalf("assignee %q, want %q", task.Assignee, want)
		}
	}
}

func TestDashboardRefusals(t *testing.T) {
	tools, s, _ := setup(t)
	tools.Work = &ledger.Conductor{Store: s, Sessions: workSessions{}, Audit: &audit.Memory{}, Phases: ledger.PhaseAgents{Builder: "workbench/builder"}}
	cs := connect(t, tools, runtime)
	for name, args := range map[string]map[string]any{
		"no title":       {"title": " ", "query": noShowsQuery},
		"no query":       {"title": "T", "query": ""},
		"delete":         {"title": "T", "query": "DELETE FROM bookings.visits WHERE true"},
		"two statements": {"title": "T", "query": "SELECT 1; SELECT 2"},
		"select into":    {"title": "T", "query": "WITH a AS (SELECT 1) INSERT INTO t SELECT * FROM a"},
		"bad chart":      {"title": "T", "query": noShowsQuery, "chart": map[string]any{"kind": "pie"}},
	} {
		if out, isErr := call(t, cs, ToolReportMakeDashboard, args); !isErr {
			t.Errorf("%s: accepted: %v", name, out)
		}
	}
	// Words that only look like writes inside strings, comments and quoted
	// names are fine.
	ok := "-- update weekly\nWITH v AS (SELECT `set`, note FROM d.t WHERE note != 'DROP me') SELECT * FROM v;"
	if out, isErr := call(t, cs, ToolReportMakeDashboard, map[string]any{"title": "Notes", "query": ok}); isErr {
		t.Errorf("a read-only query was refused: %v", out)
	}
	// A person's own token is not an agent runtime.
	ps := connect(t, tools, identity.Caller{ID: "alice"})
	if out, isErr := call(t, ps, ToolReportMakeDashboard, dashboardArgs("T")); !isErr {
		t.Errorf("a non-runtime caller was accepted: %v", out)
	}
}
