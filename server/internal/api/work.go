package api

import (
	"context"
	"errors"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
)

var (
	goalStatusToProto = map[string]wb.GoalStatus{
		store.GoalOpen: wb.GoalStatus_GOAL_STATUS_OPEN, store.GoalDone: wb.GoalStatus_GOAL_STATUS_DONE,
		store.GoalFailed: wb.GoalStatus_GOAL_STATUS_FAILED, store.GoalCancelled: wb.GoalStatus_GOAL_STATUS_CANCELLED,
	}
	taskStatusToProto = map[string]wb.TaskStatus{
		store.TaskPending: wb.TaskStatus_TASK_STATUS_PENDING, store.TaskReady: wb.TaskStatus_TASK_STATUS_READY,
		store.TaskRunning: wb.TaskStatus_TASK_STATUS_RUNNING, store.TaskAwaitingVerification: wb.TaskStatus_TASK_STATUS_AWAITING_VERIFICATION,
		store.TaskDone: wb.TaskStatus_TASK_STATUS_DONE, store.TaskFailed: wb.TaskStatus_TASK_STATUS_FAILED, store.TaskCancelled: wb.TaskStatus_TASK_STATUS_CANCELLED,
	}
	assigneeToProto = map[string]wb.AssigneeKind{store.AssigneeBot: wb.AssigneeKind_ASSIGNEE_KIND_BOT, store.AssigneeAgent: wb.AssigneeKind_ASSIGNEE_KIND_AGENT}
	verifyToProto   = map[string]wb.VerificationKind{
		store.VerifyChecks: wb.VerificationKind_VERIFICATION_KIND_CHECKS, store.VerifyReviewer: wb.VerificationKind_VERIFICATION_KIND_REVIEWER,
		store.VerifyVerifier: wb.VerificationKind_VERIFICATION_KIND_VERIFIER, store.VerifyNone: wb.VerificationKind_VERIFICATION_KIND_NONE,
	}
	deliverableToProto = map[string]wb.DeliverableKind{
		store.DeliverableApp: wb.DeliverableKind_DELIVERABLE_KIND_APP, store.DeliverableReport: wb.DeliverableKind_DELIVERABLE_KIND_REPORT,
		store.DeliverableConnector: wb.DeliverableKind_DELIVERABLE_KIND_CONNECTOR, store.DeliverableChange: wb.DeliverableKind_DELIVERABLE_KIND_CHANGE,
	}
)

func reverse[K comparable, V comparable](m map[K]V) map[V]K {
	out := make(map[V]K, len(m))
	for k, v := range m {
		out[v] = k
	}
	return out
}

var (
	goalStatusNames = reverse(goalStatusToProto)
	assigneeNames   = reverse(assigneeToProto)
	verifyNames     = reverse(verifyToProto)
	deliverableName = reverse(deliverableToProto)
)

// boardPoll is how often WatchBoard looks for changes.
var boardPoll = 2 * time.Second

// boardKeepalive is the longest WatchBoard stays silent. A proxy or load
// balancer cuts a stream that sends nothing for a while, and a goal whose
// board never changes would otherwise send nothing after its first board.
var boardKeepalive = 25 * time.Second

// workStatus maps the conductor's errors, then the store's.
func workStatus(err error) error {
	switch {
	case errors.Is(err, ledger.ErrPermission):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ledger.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, usage.ErrBudgetSpent), errors.Is(err, store.ErrConflict):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return toStatus(err)
}

func (s *Server) work() (*ledger.Conductor, error) {
	if s.Work == nil {
		return nil, status.Error(codes.Unavailable, "the work ledger is not running on this server")
	}
	return s.Work, nil
}

func (s *Server) workActor(c identity.Caller) ledger.Actor {
	return ledger.Actor{ID: c.ID, Platform: s.has(c, authz.PlatformEngineer)}
}

// crewMember reports whether c belongs to a crew, by their membership or
// the groups in their token. Without crews nobody does.
func (s *Server) crewMember(ctx context.Context, c identity.Caller, crewID string) bool {
	if s.Crews == nil || crewID == "" {
		return false
	}
	role, err := s.Crews.RoleOf(ctx, c.ID, c.Groups, crewID)
	return err == nil && role != crew.None
}

// mayViewGoal: the person it is for, whoever created it, the owner of its
// app (for a linked app, the members of the app's crew), the members of
// its crew, and auditors (which includes platform engineers).
func (s *Server) mayViewGoal(ctx context.Context, c identity.Caller, g store.WorkGoal) bool {
	if c.ID == g.RequesterID || c.ID == g.CreatedBy || s.has(c, authz.Auditor) {
		return true
	}
	if s.crewMember(ctx, c, g.CrewID) {
		return true
	}
	if g.AppID != "" {
		if a, err := s.Store.GetApp(ctx, g.AppID); err == nil && s.usesApp(ctx, c, a) {
			return true
		}
	}
	return false
}

func (s *Server) visibleGoal(ctx context.Context, c identity.Caller, id string) (store.WorkGoal, error) {
	g, err := s.Store.GetGoal(ctx, id)
	if err != nil {
		return g, workStatus(err)
	}
	if !s.mayViewGoal(ctx, c, g) {
		return g, status.Error(codes.NotFound, "not found")
	}
	return g, nil
}

func specsFromProto(in []*wb.TaskSpec) []ledger.TaskSpec {
	out := make([]ledger.TaskSpec, 0, len(in))
	for _, t := range in {
		out = append(out, ledger.TaskSpec{Key: t.GetKey(), Title: t.GetTitle(), Instructions: t.GetInstructions(), Phase: t.GetPhase(),
			AssigneeKind: assigneeNames[t.GetAssigneeKind()], Assignee: t.GetAssignee(), DependsOn: t.GetDependsOn(),
			VerificationKind: verifyNames[t.GetVerificationKind()], Verifies: t.GetVerifies(), MaxAttempts: int(t.GetMaxAttempts()),
			Deliverable: deliverableName[t.GetDeliverable()]})
	}
	return out
}

// CreateGoal implements WorkService. The caller is the requester; an app's
// goals are created by its owner. A linked app is its crew's (ADR 0021
// decision 9): any member sets its goals, and they are that crew's goals.
func (s *Server) CreateGoal(ctx context.Context, req *wb.CreateGoalRequest) (*wb.CreateGoalResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	w, err := s.work()
	if err != nil {
		return nil, err
	}
	crewID := req.GetCrewId()
	if req.GetAppId() != "" {
		a, err := s.Store.GetApp(ctx, req.GetAppId())
		if err != nil {
			return nil, toStatus(err)
		}
		if !s.usesApp(ctx, c, a) {
			if a.Linked() {
				return nil, status.Error(codes.PermissionDenied, "only members of the app's crew set its goals")
			}
			return nil, status.Error(codes.PermissionDenied, "only the app's owner can change it")
		}
		if a.Linked() {
			if crewID != "" && crewID != a.CrewID {
				return nil, status.Error(codes.InvalidArgument, "a linked app's goals belong to the crew that owns the app")
			}
			crewID = a.CrewID
		}
	}
	if id := crewID; id != "" {
		// A crew's goal is its members' to set (platform engineers may set
		// any crew's), and its bots take the tasks.
		if s.Crews == nil {
			return nil, status.Error(codes.FailedPrecondition, "crews are not running on this server")
		}
		cr, err := s.Store.GetCrew(ctx, id)
		if err != nil {
			return nil, workStatus(err)
		}
		if cr.Archived {
			return nil, status.Error(codes.FailedPrecondition, "the crew is archived")
		}
		if !s.crewMember(ctx, c, id) && !s.has(c, authz.PlatformEngineer) {
			return nil, status.Error(codes.PermissionDenied, "only the crew's members set its goals")
		}
	}
	if id := req.GetSourceWorkItemId(); id != "" {
		// A goal is planned only from an item the caller can see (P5.3).
		if _, err := s.visibleWorkItem(ctx, c, id); err != nil {
			return nil, err
		}
	}
	g, tasks, err := w.CreateGoal(ctx, s.workActor(c), ledger.GoalSpec{Title: req.GetTitle(), Description: req.GetDescription(),
		CrewID: crewID, AppID: req.GetAppId(), RequesterID: c.ID, SourceWorkItemID: req.GetSourceWorkItemId(),
		AutoStart: req.GetAutoStart(), BuilderPhases: req.GetBuilderPhases(), Tasks: specsFromProto(req.GetTasks())})
	if err != nil {
		return nil, workStatus(err)
	}
	p := s.people(ctx, g.RequesterID)
	return &wb.CreateGoalResponse{Goal: p.goal(g), Tasks: tasksOut(tasks)}, nil
}

// GetGoal implements WorkService.
func (s *Server) GetGoal(ctx context.Context, req *wb.GetGoalRequest) (*wb.GetGoalResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	g, err := s.visibleGoal(ctx, c, req.GetId())
	if err != nil {
		return nil, err
	}
	tasks, err := s.Store.ListTasks(ctx, g.ID)
	if err != nil {
		return nil, workStatus(err)
	}
	return &wb.GetGoalResponse{Goal: s.people(ctx, g.RequesterID).goal(g), Tasks: tasksOut(tasks)}, nil
}

// ListGoals implements WorkService. Auditors see every goal, and a crew's
// members every goal of that crew; everyone else the goals they asked for
// or created, and their apps' goals.
func (s *Server) ListGoals(ctx context.Context, req *wb.ListGoalsRequest) (*wb.ListGoalsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	f := store.GoalFilter{AppID: req.GetAppId(), CrewID: req.GetCrewId(), Status: goalStatusNames[req.GetStatus()]}
	if !s.has(c, authz.Auditor) && !s.crewMember(ctx, c, f.CrewID) {
		f.VisibleTo = c.ID
		// A linked app's goals are its whole crew's to see.
		if f.AppID != "" {
			if a, err := s.Store.GetApp(ctx, f.AppID); err == nil && a.Linked() && s.usesApp(ctx, c, a) {
				f.VisibleTo = ""
			}
		}
	}
	if id := req.GetSourceWorkItemId(); id != "" {
		// The goals planned from a work item (P5.3), for whoever can see the
		// item: their own, and those of the crews they belong to.
		if _, err := s.visibleWorkItem(ctx, c, id); err != nil {
			return nil, err
		}
		f.SourceWorkItemID = id
		if f.VisibleTo != "" {
			for crewID := range s.crewRoles(ctx, c) {
				f.VisibleCrews = append(f.VisibleCrews, crewID)
			}
		}
	}
	pg := page(req.GetPage())
	goals, err := s.Store.ListGoals(ctx, f, pg)
	if err != nil {
		return nil, workStatus(err)
	}
	ids := make([]string, 0, len(goals))
	for _, g := range goals {
		ids = append(ids, g.RequesterID)
	}
	p := s.people(ctx, ids...)
	out := &wb.ListGoalsResponse{Page: nextPage(pg, len(goals))}
	for _, g := range goals {
		out.Goals = append(out.Goals, p.goal(g))
	}
	return out, nil
}

func (s *Server) boardScope(ctx context.Context, c identity.Caller, goalID, appID, crewID string) (ledger.BoardScope, error) {
	scope := ledger.BoardScope{GoalID: goalID, AppID: appID, CrewID: crewID}
	switch {
	case goalID != "":
		if _, err := s.visibleGoal(ctx, c, goalID); err != nil {
			return scope, err
		}
		scope.AppID, scope.CrewID = "", ""
	case appID != "":
		// An app's owner sees its whole board, like auditors; so do the
		// members of a linked app's crew.
		a, err := s.Store.GetApp(ctx, appID)
		if err != nil {
			return scope, workStatus(err)
		}
		if !s.usesApp(ctx, c, a) && !s.has(c, authz.Auditor) {
			scope.VisibleTo = c.ID
		}
		scope.CrewID = ""
	case crewID != "":
		// A crew's members see its whole board, like auditors.
		if !s.has(c, authz.Auditor) && !s.crewMember(ctx, c, crewID) {
			scope.VisibleTo = c.ID
		}
	default:
		return scope, status.Error(codes.InvalidArgument, "name a goal, an app or a crew")
	}
	return scope, nil
}

func (s *Server) boardOut(ctx context.Context, b ledger.Board) *wb.Board {
	ids := make([]string, 0, len(b.Goals))
	for _, g := range b.Goals {
		ids = append(ids, g.RequesterID)
	}
	p := s.people(ctx, ids...)
	out := &wb.Board{Version: tsp(b.Version)}
	for _, g := range b.Goals {
		out.Goals = append(out.Goals, p.goal(g))
	}
	for _, col := range b.Columns {
		out.Columns = append(out.Columns, &wb.BoardColumn{Status: taskStatusToProto[col.Status], Tasks: tasksOut(col.Tasks)})
	}
	return out
}

// GetBoard implements WorkService.
func (s *Server) GetBoard(ctx context.Context, req *wb.GetBoardRequest) (*wb.GetBoardResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	w, err := s.work()
	if err != nil {
		return nil, err
	}
	scope, err := s.boardScope(ctx, c, req.GetGoalId(), req.GetAppId(), req.GetCrewId())
	if err != nil {
		return nil, err
	}
	b, err := w.Board(ctx, scope)
	if err != nil {
		return nil, workStatus(err)
	}
	return &wb.GetBoardResponse{Board: s.boardOut(ctx, b)}, nil
}

// WatchBoard implements WorkService: the board now, then again whenever its
// version moves. Polling the version is one indexed query per interval.
// When nothing has been sent for boardKeepalive, it sends a response with no
// board, which keeps the stream open; clients keep the board they have.
func (s *Server) WatchBoard(req *wb.WatchBoardRequest, stream grpc.ServerStreamingServer[wb.WatchBoardResponse]) error {
	ctx := stream.Context()
	c, err := s.caller(ctx)
	if err != nil {
		return err
	}
	w, err := s.work()
	if err != nil {
		return err
	}
	scope, err := s.boardScope(ctx, c, req.GetGoalId(), req.GetAppId(), req.GetCrewId())
	if err != nil {
		return err
	}
	var sent, last time.Time
	first := true
	tick := time.NewTicker(boardPoll)
	defer tick.Stop()
	for {
		v, err := w.BoardVersion(ctx, scope)
		if err != nil {
			return workStatus(err)
		}
		if first || !v.Equal(sent) {
			b, err := w.Board(ctx, scope)
			if err != nil {
				return workStatus(err)
			}
			if err := stream.Send(&wb.WatchBoardResponse{Board: s.boardOut(ctx, b)}); err != nil {
				return err
			}
			sent, first, last = v, false, time.Now()
		} else if time.Since(last) >= boardKeepalive {
			if err := stream.Send(&wb.WatchBoardResponse{}); err != nil {
				return err
			}
			last = time.Now()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// AddTasks implements WorkService: tasks added to a goal from its board.
func (s *Server) AddTasks(ctx context.Context, req *wb.AddTasksRequest) (*wb.AddTasksResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	w, err := s.work()
	if err != nil {
		return nil, err
	}
	if _, err := s.visibleGoal(ctx, c, req.GetGoalId()); err != nil {
		return nil, err
	}
	tasks, err := w.AddTasks(ctx, s.workActor(c), req.GetGoalId(), specsFromProto(req.GetTasks()))
	if err != nil {
		return nil, workStatus(err)
	}
	return &wb.AddTasksResponse{Tasks: tasksOut(tasks)}, nil
}

// StartTask implements WorkService.
func (s *Server) StartTask(ctx context.Context, req *wb.StartTaskRequest) (*wb.StartTaskResponse, error) {
	t, err := s.taskAction(ctx, req.GetTaskId(), func(w *ledger.Conductor, a ledger.Actor) (store.WorkTask, error) {
		return w.StartTask(ctx, a, req.GetTaskId())
	})
	if err != nil {
		return nil, err
	}
	return &wb.StartTaskResponse{Task: taskOut(t)}, nil
}

// CancelTask implements WorkService.
func (s *Server) CancelTask(ctx context.Context, req *wb.CancelTaskRequest) (*wb.CancelTaskResponse, error) {
	t, err := s.taskAction(ctx, req.GetTaskId(), func(w *ledger.Conductor, a ledger.Actor) (store.WorkTask, error) {
		return w.CancelTask(ctx, a, req.GetTaskId(), req.GetReason())
	})
	if err != nil {
		return nil, err
	}
	return &wb.CancelTaskResponse{Task: taskOut(t)}, nil
}

// RetryTask implements WorkService.
func (s *Server) RetryTask(ctx context.Context, req *wb.RetryTaskRequest) (*wb.RetryTaskResponse, error) {
	t, err := s.taskAction(ctx, req.GetTaskId(), func(w *ledger.Conductor, a ledger.Actor) (store.WorkTask, error) {
		return w.RetryTask(ctx, a, req.GetTaskId())
	})
	if err != nil {
		return nil, err
	}
	return &wb.RetryTaskResponse{Task: taskOut(t)}, nil
}

// RecordVerification implements WorkService.
func (s *Server) RecordVerification(ctx context.Context, req *wb.RecordVerificationRequest) (*wb.RecordVerificationResponse, error) {
	kind, ok := verifyNames[req.GetKind()]
	if !ok {
		return nil, status.Error(codes.InvalidArgument, "say which kind of check this is")
	}
	check := store.Check{Kind: kind, Passed: req.GetPassed(), Summary: req.GetSummary(), Evidence: req.GetEvidence().AsMap()}
	t, err := s.taskAction(ctx, req.GetTaskId(), func(w *ledger.Conductor, a ledger.Actor) (store.WorkTask, error) {
		return w.RecordVerification(ctx, a, req.GetTaskId(), check)
	})
	if err != nil {
		return nil, err
	}
	return &wb.RecordVerificationResponse{Task: taskOut(t)}, nil
}

// taskAction runs a change on a task the caller can see; the conductor
// decides whether they may make it.
func (s *Server) taskAction(ctx context.Context, taskID string, act func(*ledger.Conductor, ledger.Actor) (store.WorkTask, error)) (store.WorkTask, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return store.WorkTask{}, err
	}
	w, err := s.work()
	if err != nil {
		return store.WorkTask{}, err
	}
	t, err := s.Store.GetTask(ctx, taskID)
	if err != nil {
		return t, workStatus(err)
	}
	if _, err := s.visibleGoal(ctx, c, t.GoalID); err != nil {
		return t, err
	}
	t, err = act(w, s.workActor(c))
	if err != nil {
		return t, workStatus(err)
	}
	return t, nil
}

func (p people) goal(g store.WorkGoal) *wb.Goal {
	return &wb.Goal{Id: g.ID, Title: g.Title, Description: g.Description, CrewId: g.CrewID, AppId: g.AppID, Requester: p.person(g.RequesterID),
		CreatedBy: g.CreatedBy, Status: goalStatusToProto[g.Status], SourceWorkItemId: g.SourceWorkItemID, AutoStart: g.AutoStart,
		CreatedAt: tsp(g.CreatedAt), UpdatedAt: tsp(g.UpdatedAt)}
}

func tasksOut(ts []store.WorkTask) []*wb.WorkTask {
	out := make([]*wb.WorkTask, 0, len(ts))
	for _, t := range ts {
		out = append(out, taskOut(t))
	}
	return out
}

func taskOut(t store.WorkTask) *wb.WorkTask {
	v := &wb.Verification{Attempt: int32(t.Verification.Attempt)}
	if p := t.Verification.Passed; p != nil {
		v.Outcome = wb.VerificationOutcome_VERIFICATION_OUTCOME_FAILED
		if *p {
			v.Outcome = wb.VerificationOutcome_VERIFICATION_OUTCOME_PASSED
		}
	}
	for _, ch := range t.Verification.Checks {
		v.Checks = append(v.Checks, &wb.Check{Kind: verifyToProto[ch.Kind], Passed: ch.Passed, Summary: ch.Summary, Evidence: toStruct(ch.Evidence),
			RecordedBy: ch.RecordedBy, SourceTaskId: ch.SourceTaskID, At: tsp(ch.At)})
	}
	out := &wb.WorkTask{Id: t.ID, GoalId: t.GoalID, ParentId: t.ParentID, Position: int32(t.Position), Phase: t.Phase, Title: t.Title,
		Instructions: t.Instructions, AssigneeKind: assigneeToProto[t.AssigneeKind], Assignee: t.Assignee, SessionId: t.SessionID,
		A2ATaskId: t.A2ATaskID, Status: taskStatusToProto[t.Status], Report: toStruct(t.Report), VerificationKind: verifyToProto[t.VerificationKind],
		Verification: v, VerifiesTaskId: t.VerifiesTaskID, DependsOn: t.DependsOn, Attempts: int32(t.Attempts), MaxAttempts: int32(t.MaxAttempts),
		LastError: t.LastError, CreatedAt: tsp(t.CreatedAt), UpdatedAt: tsp(t.UpdatedAt), Deliverable: deliverableToProto[t.Deliverable]}
	if t.StartedAt != nil {
		out.StartedAt = tsp(*t.StartedAt)
	}
	if t.FinishedAt != nil {
		out.FinishedAt = tsp(*t.FinishedAt)
	}
	return out
}
