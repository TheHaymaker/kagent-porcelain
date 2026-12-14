package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// TestCrewGoalsAndWork wires the ledger, bots and crews as the server does:
// a crew's members set its goals and see its board and work items, a task
// assigned to the crew's bot starts with the bot's agent, and outsiders
// see nothing.
func TestCrewGoalsAndWork(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	_ = s.UpsertPerson(ctx, store.Person{ID: "dave", Groups: []string{"payments-team"}})
	crews := &crew.Service{Store: s, Audit: srv.Audit, Org: srv.Policy}
	srv.Crews, srv.WorkCrews = crews, crews
	cr, err := s.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: crew.Namespace("payments"), CreatedBy: "pat"},
		[]store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMaint},
			{Kind: store.CrewMemberGroup, Subject: "payments-team", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	bots := &bot.Service{Store: s, Audit: &audit.Memory{}}
	owner := bot.Person{ID: "alice"}
	b, err := bots.Create(ctx, owner, cr.ID, bot.Definition{APIVersion: bot.APIVersion, Kind: bot.KindBot,
		Metadata: bot.Metadata{Name: "fixer"}, Spec: bot.Spec{Goal: "Fix failing pipelines", Agent: "crew-payments/fixer"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bots.SetStatus(ctx, owner, b.ID, store.BotActive, ""); err != nil {
		t.Fatal(err)
	}
	srv.Bots = bots
	srv.Work = &ledger.Conductor{Store: s, Sessions: &workSessions{}, Bots: bots, Audit: &audit.Memory{}}

	goal := &wb.CreateGoalRequest{Title: "Green main", CrewId: cr.ID, AutoStart: true, Tasks: []*wb.TaskSpec{
		{Key: "fix", Title: "Fix the pipeline", AssigneeKind: wb.AssigneeKind_ASSIGNEE_KIND_BOT, Assignee: "fixer",
			VerificationKind: wb.VerificationKind_VERIFICATION_KIND_NONE}}}
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	if _, err := srv.CreateGoal(ctx, goal); code(err) != codes.PermissionDenied {
		t.Fatalf("an outsider cannot set a crew's goal: %v", err)
	}
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	created, err := srv.CreateGoal(ctx, goal)
	if err != nil {
		t.Fatal(err)
	}
	if task := created.Tasks[0]; task.Status != wb.TaskStatus_TASK_STATUS_RUNNING || task.SessionId == "" {
		t.Fatalf("the crew's bot takes its task: %+v", task)
	}
	// A personal goal cannot use the crew's bot or its agent (H14, M31).
	for _, task := range []*wb.TaskSpec{{Title: "Fix", AssigneeKind: wb.AssigneeKind_ASSIGNEE_KIND_BOT, Assignee: b.ID},
		{Title: "Fix", Assignee: "crew-payments/fixer"}} {
		if _, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "Mine", Tasks: []*wb.TaskSpec{task}}); code(err) != codes.PermissionDenied {
			t.Fatalf("a personal goal assigning %s: %v", task.GetAssignee(), err)
		}
	}
	// A task can be one of the goal's deliverables (P2.3); the API carries it both ways.
	withChange, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "Add a field", Tasks: []*wb.TaskSpec{
		{Key: "mr", Title: "Open the merge request", Assignee: "workbench/builder", Deliverable: wb.DeliverableKind_DELIVERABLE_KIND_CHANGE},
		{Key: "notes", Title: "Write it up", Assignee: "workbench/builder"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := withChange.Tasks; got[0].Deliverable != wb.DeliverableKind_DELIVERABLE_KIND_CHANGE || got[1].Deliverable != wb.DeliverableKind_DELIVERABLE_KIND_UNSPECIFIED {
		t.Fatalf("deliverables: %v %v", got[0].Deliverable, got[1].Deliverable)
	}
	if read, err := srv.GetGoal(ctx, &wb.GetGoalRequest{Id: withChange.Goal.Id}); err != nil || read.Tasks[0].Deliverable != wb.DeliverableKind_DELIVERABLE_KIND_CHANGE {
		t.Fatalf("read back: %v %v", read, err)
	}
	if _, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "x", CrewId: cr.ID, AutoStart: true, Tasks: []*wb.TaskSpec{
		{Key: "a", Title: "a", AssigneeKind: wb.AssigneeKind_ASSIGNEE_KIND_BOT, Assignee: "nobody"}}}); err != nil {
		t.Fatal(err)
	}

	// dave is in the crew through a group: he sees the goal and the board.
	*as = identity.Caller{ID: "dave", Groups: []string{"payments-team"}}
	if _, err := srv.GetGoal(ctx, &wb.GetGoalRequest{Id: created.Goal.Id}); err != nil {
		t.Fatalf("a crew member sees the crew's goal: %v", err)
	}
	board, err := srv.GetBoard(ctx, &wb.GetBoardRequest{CrewId: cr.ID})
	if err != nil || len(board.Board.Goals) != 2 {
		t.Fatalf("a crew member sees the crew's whole board: %v %+v", err, board)
	}
	list, err := srv.ListGoals(ctx, &wb.ListGoalsRequest{CrewId: cr.ID})
	if err != nil || len(list.Goals) != 2 {
		t.Fatalf("%v %+v", err, list)
	}

	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	if _, err := srv.GetGoal(ctx, &wb.GetGoalRequest{Id: created.Goal.Id}); code(err) != codes.NotFound {
		t.Fatalf("outsiders do not see a crew's goal: %v", err)
	}
	if board, _ := srv.GetBoard(ctx, &wb.GetBoardRequest{CrewId: cr.ID}); len(board.GetBoard().GetGoals()) != 0 {
		t.Fatal("outsiders see none of a crew's board")
	}

	// Work items routed to the crew are its members' to see.
	item, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "pipeline", ExternalID: "p1", DedupeKey: "gitlab:p1",
		Title: "main failed"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateWorkItem(ctx, item.ID, store.WorkItemUpdate{Status: store.WorkRouted, CrewID: cr.ID, Bot: "fixer"}); err != nil {
		t.Fatal(err)
	}
	if got, err := srv.ListWorkItems(ctx, &wb.ListWorkItemsRequest{}); err != nil || len(got.Items) != 0 {
		t.Fatalf("outsiders see no crew work: %v %+v", err, got)
	}
	*as = identity.Caller{ID: "dave", Groups: []string{"payments-team"}}
	if got, err := srv.ListWorkItems(ctx, &wb.ListWorkItemsRequest{}); err != nil || len(got.Items) != 1 {
		t.Fatalf("members see their crew's work: %v %+v", err, got)
	}

	// Plan as a goal (P5.3): a goal planned from an item names it, and the
	// item's goals are listed for whoever can see the item.
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	if _, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "Sneaky", SourceWorkItemId: item.ID}); code(err) != codes.NotFound {
		t.Fatalf("an outsider planned a goal from an item they cannot see: %v", err)
	}
	if _, err := srv.ListGoals(ctx, &wb.ListGoalsRequest{SourceWorkItemId: item.ID}); code(err) != codes.NotFound {
		t.Fatalf("an outsider listed an item's goals: %v", err)
	}
	*as = identity.Caller{ID: "dave", Groups: []string{"payments-team"}}
	if _, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "x", SourceWorkItemId: "wi_missing"}); code(err) != codes.NotFound {
		t.Fatalf("a goal from an item that does not exist: %v", err)
	}
	planned, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "Fix main for good", CrewId: cr.ID, SourceWorkItemId: item.ID})
	if err != nil || planned.Goal.SourceWorkItemId != item.ID {
		t.Fatalf("plan as a goal: %v %+v", err, planned)
	}
	// alice did not plan it, but it is her crew's and she can see the item.
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	mine, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "My own follow-up", SourceWorkItemId: item.ID})
	if err != nil {
		t.Fatal(err)
	}
	from, err := srv.ListGoals(ctx, &wb.ListGoalsRequest{SourceWorkItemId: item.ID})
	if err != nil || len(from.Goals) != 2 {
		t.Fatalf("the item's goals: %v %+v", err, from)
	}
	// dave sees the crew's goal, but not alice's personal one.
	*as = identity.Caller{ID: "dave", Groups: []string{"payments-team"}}
	from, err = srv.ListGoals(ctx, &wb.ListGoalsRequest{SourceWorkItemId: item.ID})
	if err != nil || len(from.Goals) != 1 || from.Goals[0].Id != planned.Goal.Id {
		t.Fatalf("a member sees the crew's goals from the item, not a colleague's own (%s): %v %+v", mine.Goal.Id, err, from)
	}
	// Without the filter, listing is as it was: only his own.
	all, err := srv.ListGoals(ctx, &wb.ListGoalsRequest{})
	if err != nil || len(all.Goals) != 1 {
		t.Fatalf("unfiltered listing changed: %v %+v", err, all)
	}
}
