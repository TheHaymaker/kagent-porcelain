package api

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestCostRange(t *testing.T) {
	for _, c := range []struct {
		micros    []int64
		low, high int64
	}{
		{nil, 0, 0},
		{[]int64{1}, 1, 1},             // anything spent is at least a cent
		{[]int64{1_200_000}, 120, 120}, // one run: no range to speak of
		{[]int64{900_000, 400_000}, 40, 90},
		{[]int64{10_000, 20_000, 30_000, 40_000, 50_000, 60_000, 70_000, 9_000_000}, 2, 7}, // an outlier does not set the range
	} {
		if low, high := costRange(c.micros); low != c.low || high != c.high {
			t.Errorf("costRange(%v) = %d–%d, want %d–%d", c.micros, low, high, c.low, c.high)
		}
	}
}

// A goal's estimate comes from what finished deliverables of the same kind
// cost, preferring the same assignee's, and says so when it has none.
func TestGoalEstimate(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	srv.Work = &ledger.Conductor{Store: s, Sessions: &workSessions{}, Audit: &audit.Memory{}}
	if MethodPolicies()["/workbench.v1.EstimateService/GetGoalEstimate"] != auth.AccessRead {
		t.Fatal("an estimate is a read")
	}

	// finished records a goal whose deliverable finished and what its
	// sessions cost: the builder's own and its check's.
	n := 0
	finished := func(kind, assignee string, buildMicros, checkMicros int64) {
		t.Helper()
		n++
		g, err := s.CreateGoal(ctx, store.WorkGoal{Title: fmt.Sprintf("past %d", n), RequesterID: "bob", CreatedBy: "bob", Status: store.GoalOpen}, []store.WorkTask{
			{ID: fmt.Sprintf("wt_b%d", n), Title: "Build", AssigneeKind: "agent", Assignee: assignee, Status: store.TaskReady, VerificationKind: "none", Deliverable: kind, MaxAttempts: 3},
			{ID: fmt.Sprintf("wt_c%d", n), Title: "Check", AssigneeKind: "agent", Assignee: "workbench/verifier", Status: store.TaskPending, VerificationKind: "none", VerifiesTaskID: fmt.Sprintf("wt_b%d", n), MaxAttempts: 3, Position: 1},
		})
		if err != nil {
			t.Fatal(err)
		}
		tasks, _ := s.ListTasks(ctx, g.ID)
		now := time.Now()
		for i, task := range tasks {
			session := fmt.Sprintf("sess-%d-%d", n, i)
			micros := []int64{buildMicros, checkMicros}[i]
			if _, err := s.UpdateTask(ctx, task.ID, nil, func(w *store.WorkTask) error {
				w.Status, w.SessionID, w.FinishedAt = store.TaskDone, session, &now
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if micros > 0 {
				if err := s.RecordUsage(ctx, store.UsageRecord{PersonID: "bob", SessionID: session, Model: []string{"gemini-builder", "gemini-checker"}[i], CostMicros: micros}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	finished("app", "workbench/builder", 600_000, 200_000)   // $0.80
	finished("app", "workbench/builder", 1_000_000, 200_000) // $1.20
	finished("app", "workbench/other", 5_000_000, 0)         // another agent's: not the builder's range
	finished("app", "workbench/builder", 0, 0)               // unmetered: not counted as free
	finished("report", "workbench/analyst", 300_000, 0)      // $0.30

	*as = identity.Caller{ID: "alice"}
	created, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "Fill tomorrow's gaps", Tasks: []*wb.TaskSpec{
		{Key: "connector", Title: "Booking system", Assignee: "workbench/connector-builder", Deliverable: wb.DeliverableKind_DELIVERABLE_KIND_CONNECTOR},
		{Key: "app", Title: "Tomorrow's gaps", Assignee: "workbench/builder", Deliverable: wb.DeliverableKind_DELIVERABLE_KIND_APP},
		{Key: "try", Title: "Try it", Assignee: "workbench/verifier", Verifies: "app", VerificationKind: wb.VerificationKind_VERIFICATION_KIND_VERIFIER},
		{Key: "report", Title: "No-shows by office", Assignee: "workbench/someone-new", Deliverable: wb.DeliverableKind_DELIVERABLE_KIND_REPORT},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := srv.GetGoalEstimate(ctx, &wb.GetGoalEstimateRequest{GoalId: created.Goal.Id})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Deliverables) != 3 {
		t.Fatalf("one estimate per deliverable, checks left out: %+v", got.Deliverables)
	}
	connector, app, report := got.Deliverables[0], got.Deliverables[1], got.Deliverables[2]
	if connector.PastRuns != 0 || connector.LowCents != 0 || connector.HighCents != 0 || connector.SameAssignee {
		t.Errorf("no connector has finished, so no estimate: %+v", connector)
	}
	if app.PastRuns != 2 || app.LowCents != 80 || app.HighCents != 120 || !app.SameAssignee || !slices.Equal(app.Models, []string{"gemini-builder", "gemini-checker"}) {
		t.Errorf("app, from the builder's two metered runs and their checks: %+v", app)
	}
	if report.PastRuns != 1 || report.LowCents != 30 || report.HighCents != 30 || report.SameAssignee {
		t.Errorf("report, from another agent's run when its own has none: %+v", report)
	}
	if got.LowCents != 110 || got.HighCents != 150 || got.Complete {
		t.Errorf("total of what has an estimate, marked incomplete: %+v", got)
	}

	// A goal with no deliverable has nothing to estimate.
	plain, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "Tidy up", Tasks: []*wb.TaskSpec{{Key: "a", Title: "A", Assignee: "workbench/builder"}}})
	if err != nil {
		t.Fatal(err)
	}
	if e, err := srv.GetGoalEstimate(ctx, &wb.GetGoalEstimateRequest{GoalId: plain.Goal.Id}); err != nil || len(e.Deliverables) != 0 || e.Complete {
		t.Errorf("no deliverables: %+v %v", e, err)
	}

	// Someone who cannot see the goal cannot see its estimate.
	*as = identity.Caller{ID: "bob"}
	if _, err := srv.GetGoalEstimate(ctx, &wb.GetGoalEstimateRequest{GoalId: created.Goal.Id}); code(err) != codes.NotFound {
		t.Errorf("another person's goal: %v", err)
	}
}
