package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
)

// The Usage screen's crew budget (P0.12): a used-up crew lists its paused
// bots and the work it holds; a maintainer raises it with a reason, which
// starts the held goal again, or lowers it, which pauses the crew, and can
// undo either; a member only sees it.
func TestCrewBudgetRaiseAndUndo(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	srv.Crews = &crew.Service{Store: s, Audit: srv.Audit, Org: srv.Policy, Kagent: srv.Kagent}
	meter := &usage.Meter{Store: s}
	srv.Work = &ledger.Conductor{Store: s, Sessions: &workSessions{}, Budget: meter, Audit: &audit.Memory{}}
	c, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateBot(ctx, store.Bot{Name: "implementer", CrewID: c.ID, Goal: "fix", AgentRef: "crew-apps/implementer", Status: store.BotActive, OwnerID: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.SetLimit(ctx, store.Limit{Subject: "crew", SubjectID: c.ID, MonthlyCents: 500})
	_ = s.SetLimit(ctx, store.Limit{Subject: "maker", SubjectID: c.ID, MonthlyCents: 2500})
	_ = s.RecordUsage(ctx, store.UsageRecord{CrewID: c.ID, BotID: b.ID, SessionID: "sess-bot", Surface: "bot", Model: "m", CostMicros: 5_000_000})
	_ = s.RecordUsage(ctx, store.UsageRecord{PersonID: "alice", SessionID: "sess-mine", Surface: "web", Model: "m", CostMicros: 660_000})
	// A goal whose task the spent budget holds, and a refused work item.
	_, tasks, err := srv.Work.CreateGoal(ctx, ledger.Actor{ID: "alice"}, ledger.GoalSpec{Title: "Due dates", CrewID: c.ID, RequesterID: "alice", AutoStart: true,
		Tasks: []ledger.TaskSpec{{Key: "a", Title: "Build it", Assignee: "crew-apps/builder"}}})
	if err != nil || tasks[0].Status != store.TaskReady {
		t.Fatalf("%v %+v", err, tasks)
	}
	w, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "issue", ExternalID: "14", DedupeKey: "gitlab:14", Title: "Add due dates",
		Status: store.WorkReceived, CrewID: c.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateWorkItem(ctx, w.ID, store.WorkItemUpdate{Status: store.WorkFailed, CrewID: c.ID, Bot: "implementer",
		LastError: "implementer cannot start: crew budget spent: the crew has spent $5.00 of its $5.00 budget this month"}); err != nil {
		t.Fatal(err)
	}

	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	got, err := srv.GetCrewBudget(ctx, &wb.GetCrewBudgetRequest{CrewId: c.ID})
	if err != nil {
		t.Fatal(err)
	}
	bg := got.Budget
	if !bg.UsedUp || bg.CanChange || bg.SpentCentsMtd != 500 || len(bg.Bots) != 1 || !bg.Bots[0].Paused || len(bg.Maintainers) != 1 || bg.Maintainers[0] != "bob" ||
		bg.MakerBudgetCents != 2500 || bg.MySpentCentsMtd != 66 || bg.ResetsAt.AsTime().Day() != 1 {
		t.Fatalf("%+v", bg)
	}
	if len(bg.Waiting) != 2 {
		t.Fatalf("waiting: %+v", bg.Waiting)
	}
	if _, err := srv.ChangeCrewBudget(ctx, &wb.ChangeCrewBudgetRequest{CrewId: c.ID, MonthlyCents: 1000, Reason: "more"}); code(err) != codes.PermissionDenied {
		t.Fatalf("a member raises: %v", err)
	}
	sessions, err := srv.ListUsageSessions(ctx, &wb.ListUsageSessionsRequest{CrewId: c.ID})
	if err != nil || len(sessions.Sessions) != 1 || sessions.Sessions[0].ActorName != "implementer" || sessions.Sessions[0].Surface != "bot" || sessions.Sessions[0].CostCents != 500 {
		t.Fatalf("crew sessions: %v %+v", err, sessions.GetSessions())
	}
	mine, err := srv.ListUsageSessions(ctx, &wb.ListUsageSessionsRequest{})
	if err != nil || len(mine.Sessions) != 1 || mine.Sessions[0].SessionId != "sess-mine" || mine.Sessions[0].Surface != "web" {
		t.Fatalf("own sessions: %v %+v", err, mine.GetSessions())
	}

	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	if _, err := srv.GetCrewBudget(ctx, &wb.GetCrewBudgetRequest{CrewId: c.ID}); code(err) != codes.NotFound {
		t.Fatalf("an outsider: %v", err)
	}
	if _, err := srv.ListUsageSessions(ctx, &wb.ListUsageSessionsRequest{CrewId: c.ID}); code(err) != codes.NotFound {
		t.Fatalf("an outsider's sessions: %v", err)
	}

	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	if _, err := srv.ChangeCrewBudget(ctx, &wb.ChangeCrewBudgetRequest{CrewId: c.ID, MonthlyCents: 1000}); code(err) != codes.InvalidArgument {
		t.Fatalf("no reason: %v", err)
	}
	if _, err := srv.ChangeCrewBudget(ctx, &wb.ChangeCrewBudgetRequest{CrewId: c.ID, MonthlyCents: 500, Reason: "same"}); code(err) != codes.InvalidArgument {
		t.Fatalf("unchanged: %v", err)
	}
	raised, err := srv.ChangeCrewBudget(ctx, &wb.ChangeCrewBudgetRequest{CrewId: c.ID, MonthlyCents: 1000, Reason: "Demo on Friday"})
	if err != nil {
		t.Fatal(err)
	}
	if raised.Resumed != 1 || raised.Budget.UsedUp || raised.Budget.MonthlyCents != 1000 || raised.Budget.Bots[0].Paused {
		t.Fatalf("the raise resumes the held goal: %+v", raised)
	}
	task, _ := s.GetTask(ctx, tasks[0].ID)
	if task.Status != store.TaskRunning || task.LastError != "" {
		t.Fatalf("the held task started: %+v", task)
	}
	// Someone else cannot undo it; the raiser can, once.
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	if _, err := srv.UndoCrewBudgetChange(ctx, &wb.UndoCrewBudgetChangeRequest{CrewId: c.ID, ChangeId: raised.ChangeId}); code(err) != codes.PermissionDenied {
		t.Fatalf("another person undoes: %v", err)
	}
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	undone, err := srv.UndoCrewBudgetChange(ctx, &wb.UndoCrewBudgetChangeRequest{CrewId: c.ID, ChangeId: raised.ChangeId})
	if err != nil || undone.Budget.MonthlyCents != 500 || !undone.Budget.UsedUp {
		t.Fatalf("undo: %v %+v", err, undone.GetBudget())
	}
	if _, err := srv.UndoCrewBudgetChange(ctx, &wb.UndoCrewBudgetChangeRequest{CrewId: c.ID, ChangeId: raised.ChangeId}); code(err) != codes.FailedPrecondition {
		t.Fatalf("undo twice: %v", err)
	}
	// Too late to undo a later raise.
	again, err := srv.ChangeCrewBudget(ctx, &wb.ChangeCrewBudgetRequest{CrewId: c.ID, MonthlyCents: 800, Reason: "a bit more"})
	if err != nil {
		t.Fatal(err)
	}
	was := timeNow
	timeNow = func() time.Time { return was().Add(10 * time.Minute) }
	defer func() { timeNow = was }()
	if _, err := srv.UndoCrewBudgetChange(ctx, &wb.UndoCrewBudgetChangeRequest{CrewId: c.ID, ChangeId: again.ChangeId}); code(err) != codes.FailedPrecondition {
		t.Fatalf("a late undo: %v", err)
	}
	timeNow = was

	// A maintainer lowers it: not to $0, and below this month's spend it
	// pauses the crew's bots; undoing the cut lifts that.
	if _, err := srv.ChangeCrewBudget(ctx, &wb.ChangeCrewBudgetRequest{CrewId: c.ID, MonthlyCents: 0, Reason: "stop"}); code(err) != codes.InvalidArgument {
		t.Fatalf("lowered to nothing: %v", err)
	}
	cut, err := srv.ChangeCrewBudget(ctx, &wb.ChangeCrewBudgetRequest{CrewId: c.ID, MonthlyCents: 300, Reason: "Quarter-end savings"})
	if err != nil {
		t.Fatal(err)
	}
	if cut.Resumed != 0 || !cut.Budget.UsedUp || cut.Budget.MonthlyCents != 300 || !cut.Budget.Bots[0].Paused {
		t.Fatalf("the cut pauses the crew: %+v", cut)
	}
	if err := meter.AllowCrew(ctx, c.ID); !errors.Is(err, usage.ErrBudgetSpent) {
		t.Fatalf("a start after the cut: %v", err)
	}
	back, err := srv.UndoCrewBudgetChange(ctx, &wb.UndoCrewBudgetChangeRequest{CrewId: c.ID, ChangeId: cut.ChangeId})
	if err != nil || back.Budget.MonthlyCents != 800 || back.Budget.UsedUp {
		t.Fatalf("undo the cut: %v %+v", err, back.GetBudget())
	}
}
