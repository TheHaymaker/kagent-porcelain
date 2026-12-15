package api

import (
	"context"
	"testing"
	"time"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type workSessions struct{ cancelled []string }

func (workSessions) Start(_ context.Context, _, _, _ string, msg hitl.Message) (kagent.Task, error) {
	return kagent.Task{ID: "a2a-" + msg.MessageID, ContextID: "sess-" + msg.MessageID, State: hitl.StateWorking}, nil
}
func (workSessions) Task(_ context.Context, _, _, id string) (kagent.Task, error) {
	return kagent.Task{ID: id, State: hitl.StateWorking}, nil
}
func (w *workSessions) Cancel(_ context.Context, _, _, _, id string) error {
	w.cancelled = append(w.cancelled, id)
	return nil
}
func (workSessions) Watch(context.Context, string, string, string, string) error { return nil }

// boardStream is a WatchBoard stream that stops after `want` responses (the
// first board when want is 0).
type boardStream struct {
	grpc.ServerStream
	ctx    context.Context
	cancel context.CancelFunc
	got    []*wb.WatchBoardResponse
	want   int
}

func (b *boardStream) Context() context.Context { return b.ctx }
func (b *boardStream) Send(r *wb.WatchBoardResponse) error {
	b.got = append(b.got, r)
	if len(b.got) >= max(b.want, 1) {
		b.cancel()
	}
	return nil
}

func TestWorkOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	sessions := &workSessions{}
	srv.Work = &ledger.Conductor{Store: s, Sessions: sessions, Audit: &audit.Memory{}}
	app, _ := s.CreateApp(ctx, store.App{Name: "tracker", OwnerID: "alice"})

	if p := MethodPolicies(); p["/workbench.v1.WorkService/WatchBoard"] != auth.AccessRead || p["/workbench.v1.WorkService/StartTask"] != auth.AccessUpdate ||
		p["/workbench.v1.WorkService/CreateGoal"] != auth.AccessCreate {
		t.Fatal("work access modes")
	}

	*as = identity.Caller{ID: "bob"}
	if _, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "x", AppId: app.ID}); code(err) != codes.PermissionDenied {
		t.Fatalf("only the app's owner plans its work: %v", err)
	}
	*as = identity.Caller{ID: "alice"}
	if _, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "x", BuilderPhases: true}); code(err) != codes.InvalidArgument {
		t.Fatalf("template without configured agents: %v", err)
	}
	created, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "Add login", AppId: app.ID, Tasks: []*wb.TaskSpec{
		{Key: "build", Title: "Build it", Assignee: "workbench/builder", VerificationKind: wb.VerificationKind_VERIFICATION_KIND_REVIEWER},
		{Key: "review", Title: "Review it", Assignee: "workbench/reviewer", VerificationKind: wb.VerificationKind_VERIFICATION_KIND_REVIEWER, Verifies: "build"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	build, review := created.Tasks[0], created.Tasks[1]
	if build.Status != wb.TaskStatus_TASK_STATUS_READY || review.VerifiesTaskId != build.Id || created.Goal.Requester.GetId() != "alice" {
		t.Fatalf("%+v", created)
	}

	*as = identity.Caller{ID: "mallory"}
	if _, err := srv.GetGoal(ctx, &wb.GetGoalRequest{Id: created.Goal.Id}); code(err) != codes.NotFound {
		t.Fatalf("a stranger must not see the goal: %v", err)
	}
	if _, err := srv.StartTask(ctx, &wb.StartTaskRequest{TaskId: build.Id}); code(err) != codes.NotFound {
		t.Fatalf("a stranger must not start the task: %v", err)
	}
	if b, err := srv.GetBoard(ctx, &wb.GetBoardRequest{AppId: app.ID}); err != nil || len(b.Board.Goals) != 0 {
		t.Fatalf("a stranger's app board is empty: %v %v", err, b)
	}

	*as = identity.Caller{ID: "alice"}
	started, err := srv.StartTask(ctx, &wb.StartTaskRequest{TaskId: build.Id})
	if err != nil || started.Task.Status != wb.TaskStatus_TASK_STATUS_RUNNING || started.Task.SessionId == "" {
		t.Fatalf("%v %+v", err, started)
	}
	// The requester cannot pass a reviewer check by hand.
	if _, err := srv.RecordVerification(ctx, &wb.RecordVerificationRequest{TaskId: build.Id, Kind: wb.VerificationKind_VERIFICATION_KIND_REVIEWER, Passed: true}); code(err) != codes.PermissionDenied {
		t.Fatalf("requester recording a review: %v", err)
	}
	board, err := srv.GetBoard(ctx, &wb.GetBoardRequest{AppId: app.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(board.Board.Columns) != 7 || board.Board.Columns[2].Status != wb.TaskStatus_TASK_STATUS_RUNNING || len(board.Board.Columns[2].Tasks) != 1 {
		t.Fatalf("board %+v", board.Board.Columns)
	}
	cancelled, err := srv.CancelTask(ctx, &wb.CancelTaskRequest{TaskId: build.Id, Reason: "wrong approach"})
	if err != nil || cancelled.Task.Status != wb.TaskStatus_TASK_STATUS_CANCELLED || len(sessions.cancelled) != 1 {
		t.Fatalf("%v %+v %v", err, cancelled, sessions.cancelled)
	}
	retried, err := srv.RetryTask(ctx, &wb.RetryTaskRequest{TaskId: build.Id})
	if err != nil || retried.Task.Status != wb.TaskStatus_TASK_STATUS_READY {
		t.Fatalf("%v %+v", err, retried)
	}
	list, err := srv.ListGoals(ctx, &wb.ListGoalsRequest{AppId: app.ID})
	if err != nil || len(list.Goals) != 1 || list.Goals[0].Status != wb.GoalStatus_GOAL_STATUS_OPEN {
		t.Fatalf("%v %+v", err, list)
	}

	boardPoll = 10 * time.Millisecond
	sctx, cancel := context.WithCancel(ctx)
	stream := &boardStream{ctx: sctx, cancel: cancel}
	if err := srv.WatchBoard(&wb.WatchBoardRequest{GoalId: created.Goal.Id}, stream); err != nil {
		t.Fatal(err)
	}
	if len(stream.got) != 1 || len(stream.got[0].Board.Goals) != 1 {
		t.Fatalf("watch %+v", stream.got)
	}

	// A board that doesn't change still hears from the server, with no board,
	// so proxies don't cut the stream for being silent.
	defer func(k time.Duration) { boardKeepalive = k }(boardKeepalive)
	boardKeepalive = 30 * time.Millisecond
	kctx, kcancel := context.WithCancel(ctx)
	quiet := &boardStream{ctx: kctx, cancel: kcancel, want: 2}
	if err := srv.WatchBoard(&wb.WatchBoardRequest{GoalId: created.Goal.Id}, quiet); err != nil {
		t.Fatal(err)
	}
	if len(quiet.got) != 2 || quiet.got[0].Board == nil || quiet.got[1].Board != nil {
		t.Fatalf("keepalive %+v", quiet.got)
	}
}
