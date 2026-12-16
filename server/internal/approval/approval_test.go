package approval

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

type sent struct {
	as, actor, agent string
	msg              hitl.Message
}

// fakeKagent holds the paused task state and records what was sent.
type fakeKagent struct {
	tasks map[string]kagent.Task
	gone  map[string]bool
	sent  []sent
	fail  error
	// failTasks fails sends into these tasks only.
	failTasks map[string]bool
	// hang makes sends into these tasks wait until the attempt runs out
	// of time.
	hang map[string]bool
	// slow makes sends into these tasks take this long first.
	slow map[string]time.Duration

	sessionReads []string
}

func (f *fakeKagent) Session(_ context.Context, as, id string) (kagent.SessionInfo, error) {
	// kagent lets a creator read their own session and the system principal
	// list every creator's; anyone else sees nothing.
	f.sessionReads = append(f.sessionReads, as)
	if as != "alice" && as != identity.SystemPrincipal {
		return kagent.SessionInfo{}, errors.New("not found")
	}
	return kagent.SessionInfo{ID: id, Agent: "workbench/builder", Creator: "alice"}, nil
}
func (f *fakeKagent) Task(_ context.Context, as, agent, id string) (kagent.Task, error) {
	if as != "alice" {
		return kagent.Task{}, errors.New("tasks must be read as their owner")
	}
	if f.gone[id] {
		return kagent.Task{}, fmt.Errorf("%w: %s", kagent.ErrTaskNotFound, id)
	}
	return f.tasks[id], nil
}
func (f *fakeKagent) Send(ctx context.Context, as, actor, agent string, msg hitl.Message) error {
	if f.hang[msg.TaskID] {
		<-ctx.Done()
		return ctx.Err()
	}
	if d := f.slow[msg.TaskID]; d > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
		}
	}
	if f.fail != nil {
		return f.fail
	}
	if f.failTasks[msg.TaskID] {
		return errors.New("agent runtime unavailable")
	}
	f.sent = append(f.sent, sent{as, actor, agent, msg})
	return nil
}
func (f *fakeKagent) PausedTasks(_ context.Context, as, agent, session string) ([]kagent.Task, error) {
	var out []kagent.Task
	for _, t := range f.tasks {
		if t.State == hitl.StateInputRequired {
			out = append(out, t)
		}
	}
	return out, nil
}
func (f *fakeKagent) Watch(context.Context, string, string, string, string) error { return nil }

type fakeNotify struct{ notices map[string][]notify.Notice }

func (f *fakeNotify) Notify(_ context.Context, ids []string, n notify.Notice) {
	for _, id := range ids {
		f.notices[id] = append(f.notices[id], n)
	}
}

type fakePromoter struct{ promoted []string }

func (f *fakePromoter) Promote(_ context.Context, a store.Approval) (store.Deployment, error) {
	f.promoted = append(f.promoted, a.ID)
	return store.Deployment{}, nil
}

func pause(taskID string, tools ...hitl.Tool) *hitl.Message {
	raw := make([]any, len(tools))
	for i, t := range tools {
		raw[i] = map[string]any{"id": t.ID, "name": t.Name, "args": t.Args}
	}
	return &hitl.Message{Extensions: []string{hitl.ExtensionURI}, Metadata: map[string]any{hitl.ExtensionURI: map[string]any{
		"type": "tool_approval_request", "hint": "Approval is required", "tools": raw}}}
}

type env struct {
	svc   *Service
	k     *fakeKagent
	n     *fakeNotify
	p     *fakePromoter
	audit *audit.Memory
	s     *store.Store
}

func setup(t *testing.T) env {
	s := testdb.New(t)
	ctx := context.Background()
	for _, p := range []store.Person{{ID: "alice", Groups: []string{"requesters", "approvers"}}, {ID: "bob", Groups: []string{"approvers"}}, {ID: "carol", Groups: []string{"requesters"}}} {
		if err := s.UpsertPerson(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	// app_1 is alice's: the app the promotion pauses in these tests name.
	if _, err := s.CreateApp(ctx, store.App{ID: "app_1", Name: "cats", OwnerID: "alice", Status: store.AppPreview}); err != nil {
		t.Fatal(err)
	}
	e := env{k: &fakeKagent{tasks: map[string]kagent.Task{}}, n: &fakeNotify{notices: map[string][]notify.Notice{}}, p: &fakePromoter{}, audit: &audit.Memory{}, s: s}
	e.svc = &Service{Store: s, Policy: policy.Default("approvers"), Kagent: e.k, Audit: e.audit, Notify: e.n, Promoter: e.p}
	return e
}

func (e env) observe(t *testing.T, taskID string, msg *hitl.Message) store.Approval {
	t.Helper()
	e.k.tasks[taskID] = kagent.Task{ID: taskID, ContextID: "ctx", State: hitl.StateInputRequired, Message: msg}
	if err := e.svc.Observe(context.Background(), Observation{SessionID: "ctx", TaskID: taskID, State: hitl.StateInputRequired, Message: msg}); err != nil {
		t.Fatal(err)
	}
	list, _ := e.s.ListSessionApprovals(context.Background(), "ctx")
	return list[len(list)-1]
}

var (
	alice = identity.Caller{ID: "alice", Groups: []string{"requesters", "approvers"}}
	bob   = identity.Caller{ID: "bob", Groups: []string{"approvers"}, Surface: "teams"}
	carol = identity.Caller{ID: "carol", Groups: []string{"requesters"}}
)

func TestProductionDeployNeedsSomeoneElse(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	msg := pause("t1", hitl.Tool{ID: "c1", Name: "workbench_request_promotion", Args: map[string]any{"appId": "app_1", "revision": "r7"}})
	a := e.observe(t, "t1", msg)
	again := e.observe(t, "t1", msg)
	if again.ID != a.ID {
		t.Fatal("the same pause must yield one approval")
	}
	if a.Kind != policy.ProductionDeploy || a.RequesterMayDecide || a.AppID != "app_1" {
		t.Fatalf("approval %+v", a)
	}
	if len(e.n.notices["bob"]) != 1 || len(e.n.notices["alice"]) != 1 || e.n.notices["alice"][0].Title[:7] != "Waiting" {
		t.Fatalf("approver must be asked and requester told it is waiting: %+v", e.n.notices)
	}
	if ViewFor(alice, a).CallerMayDecide || !ViewFor(bob, a).CallerMayDecide || ViewFor(carol, a).CallerMayDecide {
		t.Fatal("view permissions")
	}

	if _, err := e.svc.Decide(ctx, alice, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrPermission) {
		t.Fatalf("requester must not approve their own production deploy, even as an approver: %v", err)
	}
	if _, err := e.svc.Decide(ctx, carol, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrPermission) {
		t.Fatal("non-approver must not decide")
	}
	if _, err := e.svc.Decide(ctx, bob, Decision{ApprovalID: a.ID, Approved: true, Remember: "always"}); !errors.Is(err, ErrInvalid) {
		t.Fatal("always-ask answers must not be rememberable")
	}
	if _, err := e.svc.Decide(ctx, bob, Decision{ApprovalID: a.ID, Approved: false}); !errors.Is(err, ErrInvalid) {
		t.Fatal("refusing an always-ask action needs a reason")
	}
	got, err := e.svc.Decide(ctx, bob, Decision{ApprovalID: a.ID, Approved: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != store.ApprovalApproved || !got.Delivered || got.DecidedByID != "bob" {
		t.Fatalf("decided %+v", got)
	}
	if len(e.p.promoted) != 1 {
		t.Fatal("approved production deploy must promote")
	}
	if len(e.k.sent) != 1 {
		t.Fatal("decision must be sent into the task")
	}
	s := e.k.sent[0]
	if s.as != "alice" || s.actor != "bob" || s.msg.TaskID != "t1" || s.msg.ContextID != "ctx" {
		t.Fatalf("decision must continue alice's task, recorded as bob's: %+v", s)
	}
	payload := s.msg.Metadata[hitl.ExtensionURI].(map[string]any)
	if payload["type"] != "tool_approval_response" {
		t.Fatal("wrong payload")
	}
	if _, err := e.svc.Decide(ctx, bob, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrConflict) {
		t.Fatal("deciding twice must conflict")
	}
	last := e.audit.Events[len(e.audit.Events)-1]
	if last.Type != audit.ApprovalDelivered {
		t.Fatalf("audit %v", e.audit.Types())
	}
	for _, ev := range e.audit.Events {
		if ev.Type == audit.ApprovalDecided && (ev.ActorID != "bob" || ev.OnBehalfOfID != "alice" || ev.Surface != "teams") {
			t.Fatalf("decision audit must name the decider and the requester: %+v", ev)
		}
	}
}

func TestRememberedAnswers(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "c1", Name: "gitlab_commit_files"}))
	if a.Kind != policy.Ordinary || !a.RequesterMayDecide {
		t.Fatalf("%+v", a)
	}
	if len(e.n.notices["bob"]) != 0 {
		t.Fatal("ordinary approvals are not sent to approvers")
	}
	if _, err := e.svc.Decide(ctx, bob, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrPermission) {
		t.Fatal("ordinary approvals are the requester's")
	}
	if _, err := e.svc.Decide(ctx, alice, Decision{ApprovalID: a.ID, Approved: true, Remember: "conversation"}); err != nil {
		t.Fatal(err)
	}
	next := e.observe(t, "t2", pause("t2", hitl.Tool{ID: "c9", Name: "gitlab_commit_files"}))
	if next.State != store.ApprovalApproved || next.Reason != "remembered answer" || !next.Delivered {
		t.Fatalf("remembered answer must apply: %+v", next)
	}
	if len(e.k.sent) != 2 || e.k.sent[1].msg.TaskID != "t2" {
		t.Fatal("remembered decision must be sent")
	}
	mixed := e.observe(t, "t3", pause("t3", hitl.Tool{ID: "a", Name: "gitlab_commit_files"}, hitl.Tool{ID: "b", Name: "gitlab_create_merge_request"}))
	if mixed.State != store.ApprovalPending {
		t.Fatal("a remembered answer applies only when every call has one")
	}
}

func TestPerCallDecisions(t *testing.T) {
	e := setup(t)
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "a", Name: "read_x"}, hitl.Tool{ID: "b", Name: "write_y"}))
	got, err := e.svc.Decide(context.Background(), alice, Decision{ApprovalID: a.ID, Approved: true, Reason: "not y",
		Calls: []hitl.Decision{{ID: "b", Approved: false}}})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != store.ApprovalRejected || got.Decisions[0].Approved != true || got.Decisions[1].Reason != "not y" {
		t.Fatalf("%+v", got.Decisions)
	}
	if _, err := e.svc.Decide(context.Background(), alice, Decision{ApprovalID: a.ID, Calls: []hitl.Decision{{ID: "zzz"}}}); err == nil {
		t.Fatal("decided approval")
	}
}

func TestStaleDeliveryAndRetry(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "a", Name: "x"}))
	e.k.fail = errors.New("kagent down")
	got, err := e.svc.Decide(ctx, alice, Decision{ApprovalID: a.ID, Approved: true})
	if err != nil || got.Delivered {
		t.Fatalf("decision stands even when delivery fails: %v %+v", err, got)
	}
	e.k.fail = nil
	und, _ := e.s.ListUndelivered(ctx, 10)
	for _, u := range und {
		e.svc.deliver(ctx, u)
	}
	got, _ = e.s.GetApproval(ctx, a.ID)
	if !got.Delivered || len(e.k.sent) != 1 {
		t.Fatal("retry must deliver")
	}

	b := e.observe(t, "t2", pause("t2", hitl.Tool{ID: "a", Name: "x"}))
	e.k.tasks["t2"] = kagent.Task{ID: "t2", State: hitl.StateCanceled}
	got, _ = e.svc.Decide(ctx, alice, Decision{ApprovalID: b.ID, Approved: true})
	if !got.Delivered || len(e.k.sent) != 1 {
		t.Fatal("a decision for a task that moved on must not be sent")
	}
	if e.audit.Types()[len(e.audit.Events)-1] != audit.ApprovalDeliveryStale {
		t.Fatal("stale delivery must be recorded")
	}
}

// A decision that cannot reach its task yet says so in Activity, once per
// reason, and is retried less often while it keeps failing (walkthrough:
// an approved deploy never reached the builder and nothing showed why).
func TestFailedDeliveryShowsInActivityOnce(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 20, 15, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return now }
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "a", Name: "deploy_preview"}))
	e.k.fail = errors.New("agent runtime unavailable")
	if _, err := e.svc.Decide(ctx, alice, Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	failed := func() int {
		n := 0
		for _, ev := range e.audit.Events {
			if ev.Type == audit.ApprovalDeliveryFailed && ev.ApprovalID == a.ID {
				n++
			}
		}
		return n
	}
	if failed() != 1 {
		t.Fatalf("a failed delivery must be recorded once, got %d: %v", failed(), e.audit.Types())
	}
	// Not due yet: the next round skips it.
	e.svc.redeliver(ctx)
	if failed() != 1 {
		t.Fatal("a decision must wait before its next attempt")
	}
	now = now.Add(time.Minute)
	e.svc.redeliver(ctx)
	if failed() != 1 {
		t.Fatal("the same reason must not be recorded again")
	}
	e.k.fail = errors.New("connection refused")
	now = now.Add(time.Hour)
	e.svc.redeliver(ctx)
	if failed() != 2 {
		t.Fatal("a new reason must be recorded")
	}
	e.k.fail = nil
	now = now.Add(time.Hour)
	e.svc.redeliver(ctx)
	got, _ := e.s.GetApproval(ctx, a.ID)
	if !got.Delivered || len(e.k.sent) != 1 || e.audit.Types()[len(e.audit.Events)-1] != audit.ApprovalDelivered {
		t.Fatalf("a retry must deliver once the task answers: %+v %v", got, e.audit.Types())
	}
}

// A decision for a task that stays missing is set aside, not retried for
// ever, but one not-found answer is not enough.
func TestDecisionForMissingTaskIsSetAsideAfterGrace(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 20, 15, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return now }
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "a", Name: "x"}))
	e.k.gone = map[string]bool{"t1": true}
	got, err := e.svc.Decide(ctx, alice, Decision{ApprovalID: a.ID, Approved: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Delivered || e.audit.Types()[len(e.audit.Events)-1] != audit.ApprovalDeliveryFailed {
		t.Fatalf("one not-found answer must not set a decision aside: %+v %v", got, e.audit.Types())
	}
	now = now.Add(missingTaskGrace / 2)
	e.svc.redeliver(ctx)
	if got, _ = e.s.GetApproval(ctx, a.ID); got.Delivered {
		t.Fatal("a decision must keep trying through the grace period")
	}
	now = now.Add(missingTaskGrace)
	e.svc.redeliver(ctx)
	got, _ = e.s.GetApproval(ctx, a.ID)
	if !got.Delivered || len(e.k.sent) != 0 || e.audit.Types()[len(e.audit.Events)-1] != audit.ApprovalDeliveryStale {
		t.Fatalf("a task still missing after the grace period must be set aside as stale: %+v %v", got, e.audit.Types())
	}
}

// kagent says "not found" when the caller may not see a task: once that
// clears, the decision must still arrive.
func TestDecisionArrivesWhenTaskComesBack(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 20, 15, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return now }
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "a", Name: "x"}))
	e.k.gone = map[string]bool{"t1": true}
	if _, err := e.svc.Decide(ctx, alice, Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	delete(e.k.gone, "t1")
	now = now.Add(time.Minute)
	e.svc.redeliver(ctx)
	got, _ := e.s.GetApproval(ctx, a.ID)
	if !got.Delivered || len(e.k.sent) != 1 || e.audit.Types()[len(e.audit.Events)-1] != audit.ApprovalDelivered {
		t.Fatalf("a decision must arrive once its task can be seen again: %+v %v", got, e.audit.Types())
	}
}

// ctxAudit drops events whose context is done, as the audit table's writer
// does.
type ctxAudit struct{ *audit.Memory }

func (c ctxAudit) Record(ctx context.Context, ev store.AuditEvent) {
	if ctx.Err() == nil {
		c.Memory.Record(ctx, ev)
	}
}

func TestTimedOutAttemptIsStillRecorded(t *testing.T) {
	e := setup(t)
	e.svc.Audit = ctxAudit{e.audit}
	// The attempt outlasts a record's own deadline, as in production (30s
	// against 10s): the record's clock must start once the attempt ends.
	e.svc.timeout = 60 * time.Millisecond
	e.svc.recordWithin = 20 * time.Millisecond
	ctx := context.Background()
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "a", Name: "deploy_preview"}))
	e.k.hang = map[string]bool{"t1": true}
	if _, err := e.svc.Decide(ctx, alice, Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	last := e.audit.Events[len(e.audit.Events)-1]
	if last.Type != audit.ApprovalDeliveryFailed || !strings.Contains(last.Detail["error"].(string), "waking it from a pause") {
		t.Fatalf("an attempt that ran out of time must show in Activity: %v %+v", e.audit.Types(), last.Detail)
	}
}

// Redeliver waits longer than the attempt made as the decision was taken:
// kagent may have to wake the session's runtime first.
func TestRedeliverWaitsLongerForASlowSession(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return now }
	e.svc.timeout = 20 * time.Millisecond
	e.svc.retryTimeout = 2 * time.Second
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "a", Name: "deploy_preview"}))
	slow := 200 * time.Millisecond
	e.k.slow = map[string]time.Duration{"t1": slow}
	if _, err := e.svc.Decide(ctx, alice, Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.s.GetApproval(ctx, a.ID); got.Delivered {
		t.Fatal("delivered within the short attempt")
	}
	now = now.Add(time.Hour)
	e.svc.redeliver(ctx)
	got, _ := e.s.GetApproval(ctx, a.ID)
	if !got.Delivered || len(e.k.sent) != 1 {
		t.Fatalf("a session that answers within the retry's time must get the decision: %+v %d", got, len(e.k.sent))
	}
}

// Old decisions that keep failing must not keep a new one waiting.
func TestNewDecisionIsNotStarvedByOldFailures(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return now }
	e.k.failTasks = map[string]bool{"new": true}
	for i := range maxRetriesPerRound + 5 {
		id := fmt.Sprintf("old%d", i)
		e.k.failTasks[id] = true
		a := e.observe(t, id, pause(id, hitl.Tool{ID: "a", Name: "x"}))
		if _, err := e.svc.Decide(ctx, alice, Decision{ApprovalID: a.ID, Approved: true}); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
	}
	fresh := e.observe(t, "new", pause("new", hitl.Tool{ID: "a", Name: "x"}))
	if _, err := e.svc.Decide(ctx, alice, Decision{ApprovalID: fresh.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	// Only the new decision's task answers now.
	delete(e.k.failTasks, "new")
	now = now.Add(time.Minute)
	e.svc.redeliver(ctx)
	got, _ := e.s.GetApproval(ctx, fresh.ID)
	if !got.Delivered {
		t.Fatal("the newest decision must be tried in the first round")
	}
}

func TestRetryWaitGrowsToACap(t *testing.T) {
	if retryWait(1) != firstRetryWait || retryWait(2) != 2*firstRetryWait || retryWait(50) != maxRetryWait {
		t.Fatal(retryWait(1), retryWait(2), retryWait(50))
	}
}

func TestTerminalSupersedesAndNotifies(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "a", Name: "x"}))
	if err := e.svc.Observe(ctx, Observation{SessionID: "ctx", TaskID: "t1", State: hitl.StateCompleted}); err != nil {
		t.Fatal(err)
	}
	got, _ := e.s.GetApproval(ctx, a.ID)
	if got.State != store.ApprovalSuperseded {
		t.Fatal("pending approval on a finished task must be superseded")
	}
	ns := e.n.notices["alice"]
	if ns[len(ns)-1].Kind != notify.TaskFinished {
		t.Fatal("requester must hear the task finished")
	}
}

func TestAskUserNotifiesOnly(t *testing.T) {
	e := setup(t)
	msg := &hitl.Message{Extensions: []string{hitl.ExtensionURI}, Metadata: map[string]any{hitl.ExtensionURI: map[string]any{"type": "ask_user_request", "id": "q1"}}}
	if err := e.svc.Observe(context.Background(), Observation{SessionID: "ctx", TaskID: "t", State: hitl.StateInputRequired, Message: msg}); err != nil {
		t.Fatal(err)
	}
	list, _ := e.s.ListSessionApprovals(context.Background(), "ctx")
	if len(list) != 0 || e.n.notices["alice"][0].Kind != notify.InputNeeded {
		t.Fatal("questions are answered in chat, not as approvals")
	}
}

func TestReassign(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "a", Name: "bigquery_delete_table"}))
	if _, err := e.svc.Reassign(ctx, carol, a.ID, "bob", ""); !errors.Is(err, ErrPermission) {
		t.Fatal("a bystander must not reassign")
	}
	if _, err := e.svc.Reassign(ctx, alice, a.ID, "alice", ""); !errors.Is(err, ErrInvalid) {
		t.Fatal("cannot assign to the requester")
	}
	// A data deletion always asks: reassigning it can point to someone who
	// may already decide, never make a new decider (review C1).
	if _, err := e.svc.Reassign(ctx, alice, a.ID, "carol", "you own that dataset"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("carol is no approver, so she must not be named on a data deletion: %v", err)
	}
	got, err := e.svc.Reassign(ctx, alice, a.ID, "bob", "you own that dataset")
	if err != nil || got.ApproverIDs[0] != "bob" {
		t.Fatal(err)
	}
	if !ViewFor(bob, got).CallerMayDecide || ViewFor(carol, got).CallerMayDecide {
		t.Fatal("bob may decide; carol still may not")
	}

	// An ordinary call is the requester's own: they may hand it to anyone.
	o := e.observe(t, "t2", pause("t2", hitl.Tool{ID: "o", Name: "gitlab_commit_files"}))
	got, err = e.svc.Reassign(ctx, alice, o.ID, "carol", "")
	if err != nil || !ViewFor(carol, got).CallerMayDecide {
		t.Fatalf("an ordinary call can be handed to a colleague: %v", err)
	}
}

// Review C1: the requester names a colleague with no approver role on their
// own production deploy, and the colleague approves it. Neither step may
// work, whatever approver_ids holds.
func TestReassignCannotBypassApprovers(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "c1", Name: "workbench_request_promotion", Args: map[string]any{"appId": "app_1"}}))
	if _, err := e.svc.Reassign(ctx, alice, a.ID, "carol", "please"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the requester must not name a non-approver on a production deploy: %v", err)
	}
	// Even if a name got onto the approval some other way (a row from
	// before the fix), it does not count for an always-ask kind.
	forced, err := e.s.Reassign(ctx, a.ID, "carol")
	if err != nil {
		t.Fatal(err)
	}
	if ViewFor(carol, forced).CallerMayDecide {
		t.Fatal("a name on an always-ask approval must not make a decider")
	}
	if _, err := e.svc.Decide(ctx, carol, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrPermission) {
		t.Fatalf("carol must not approve: %v", err)
	}
	if len(e.p.promoted) != 0 {
		t.Fatal("nothing may be promoted")
	}
	// Pointing the request at an approver still works, and they decide.
	if _, err := e.svc.Reassign(ctx, alice, a.ID, "bob", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Decide(ctx, bob, Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
}

// Review M4: a production deploy pause in carol's session names alice's
// app. alice is an approver, so without the check she would be the only
// person to decide her own app's promotion.
func TestPromotionOfSomeoneElsesAppIsRefused(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if _, err := e.s.CreateApp(ctx, store.App{ID: "app_2", Name: "dogs", OwnerID: "bob", Status: store.AppPreview}); err != nil {
		t.Fatal(err)
	}
	// The session is alice's (fakeKagent); the app is bob's, and bob is an approver.
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "c1", Name: "workbench_request_promotion", Args: map[string]any{"appId": "app_2"}}))
	if a.State != store.ApprovalRejected || a.DecidedByID != identity.SystemPrincipal || !strings.Contains(a.Reason, "belongs to someone else") {
		t.Fatalf("a promotion of someone else's app must be refused at once: %+v", a)
	}
	if len(e.n.notices["bob"]) != 0 {
		t.Fatal("nobody may be asked to allow it")
	}
	if _, err := e.svc.Decide(ctx, bob, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrConflict) {
		t.Fatalf("bob must not approve his own app's promotion from alice's session: %v", err)
	}
	if len(e.k.sent) != 1 || len(e.p.promoted) != 0 {
		t.Fatalf("the refusal is delivered and nothing is promoted: %+v %v", e.k.sent, e.p.promoted)
	}
	// An app Workbench doesn't know is refused too.
	b := e.observe(t, "t2", pause("t2", hitl.Tool{ID: "c1", Name: "workbench_request_promotion", Args: map[string]any{"appId": "app_none"}}))
	if b.State != store.ApprovalRejected {
		t.Fatalf("%+v", b)
	}
}

// Review M5: a platform engineer who is also an approver asks to promote
// someone else's app, then approves it.
func TestWhoAskedForAPromotionCannotDecideIt(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	app, _ := e.s.CreateApp(ctx, store.App{Name: "tracker", OwnerID: "carol"})
	_, _ = e.s.RecordDeployment(ctx, store.Deployment{AppID: app.ID, Environment: store.EnvPreview, Revision: "r1", DeployedBy: "x"})
	app, _ = e.s.GetApp(ctx, app.ID)
	a, err := e.svc.RequestPromotion(ctx, bob, app, "", "ship it", "")
	if err != nil {
		t.Fatal(err)
	}
	if a.RequesterID != "carol" || a.RequestedBy != "bob" {
		t.Fatalf("the owner is the requester and bob who asked is recorded: %+v", a)
	}
	if ViewFor(bob, a).CallerMayDecide {
		t.Fatal("bob asked, so he must not decide")
	}
	if _, err := e.svc.Decide(ctx, bob, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrPermission) {
		t.Fatalf("bob must not approve what he asked for: %v", err)
	}
	if _, err := e.svc.Reassign(ctx, carol, a.ID, "bob", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nobody may hand it to bob either: %v", err)
	}
	// The database holds the rule too.
	if _, err := e.s.Decide(ctx, a.ID, "bob", true, []hitl.Decision{}, ""); err == nil || !strings.Contains(err.Error(), "approval_asker_does_not_decide") {
		t.Fatalf("the database must refuse bob's decision: %v", err)
	}
	list, _ := e.s.ListPendingForDecider(ctx, "bob", []string{"approvers"}, store.Page{})
	if len(list) != 0 {
		t.Fatal("it is not bob's to decide, so it is not on his list")
	}
	got, err := e.svc.Decide(ctx, alice, Decision{ApprovalID: a.ID, Approved: true})
	if err != nil || got.DecidedByID != "alice" || len(e.p.promoted) != 1 {
		t.Fatalf("another approver decides: %v %+v", err, got)
	}
	// The owner asking leaves no separate asker.
	app2, _ := e.s.CreateApp(ctx, store.App{Name: "cats2", OwnerID: "alice"})
	_, _ = e.s.RecordDeployment(ctx, store.Deployment{AppID: app2.ID, Environment: store.EnvPreview, Revision: "r1", DeployedBy: "x"})
	app2, _ = e.s.GetApp(ctx, app2.ID)
	own, err := e.svc.RequestPromotion(ctx, alice, app2, "", "", "")
	if err != nil || own.RequestedBy != "" {
		t.Fatalf("%v %+v", err, own)
	}
}

// Review M18: bob steers alice's crew session into asking for a deploy, and
// may not approve what he steered, whether he steered before the pause or
// while it waited.
func TestSteererCannotDecide(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if err := e.s.RecordSteer(ctx, "ctx", "bob"); err != nil {
		t.Fatal(err)
	}
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "c1", Name: "workbench_request_promotion", Args: map[string]any{"appId": "app_1"}}))
	if !slices.Equal(a.SteererIDs, []string{"bob"}) {
		t.Fatalf("the approval must name its session's steerers: %+v", a.SteererIDs)
	}
	if ViewFor(bob, a).CallerMayDecide {
		t.Fatal("a steerer must not decide")
	}
	if _, err := e.svc.Decide(ctx, bob, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrPermission) {
		t.Fatalf("bob steered, so he must not approve: %v", err)
	}
	if _, err := e.s.Decide(ctx, a.ID, "bob", true, []hitl.Decision{}, ""); err == nil || !strings.Contains(err.Error(), "approval_steerer_does_not_decide") {
		t.Fatalf("the database must refuse a steerer's decision: %v", err)
	}

	// A steer while an approval waits names the steerer on it too. The
	// requester steering their own session is not a steerer.
	_ = e.s.UpsertPerson(ctx, store.Person{ID: "dave", Groups: []string{"approvers"}})
	d := e.observe(t, "t2", pause("t2", hitl.Tool{ID: "c2", Name: "iam_set_policy"}))
	if slices.Contains(d.SteererIDs, "dave") {
		t.Fatal("dave has not steered yet")
	}
	if err := e.s.RecordSteer(ctx, "ctx", "dave"); err != nil {
		t.Fatal(err)
	}
	if err := e.s.RecordSteer(ctx, "ctx", "alice"); err != nil {
		t.Fatal(err)
	}
	d, _ = e.s.GetApproval(ctx, d.ID)
	if !slices.Contains(d.SteererIDs, "dave") || slices.Contains(d.SteererIDs, "alice") {
		t.Fatalf("pending approvals name later steerers, never the requester: %v", d.SteererIDs)
	}
	if _, err := e.svc.Decide(ctx, identity.Caller{ID: "dave", Groups: []string{"approvers"}}, Decision{ApprovalID: d.ID, Approved: true}); !errors.Is(err, ErrPermission) {
		t.Fatalf("dave steered while it waited: %v", err)
	}
}

func TestRequestPromotionFromCatalogue(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	app, _ := e.s.CreateApp(ctx, store.App{Name: "tracker", OwnerID: "alice"})
	if _, err := e.svc.RequestPromotion(ctx, alice, app, "", "", ""); !errors.Is(err, ErrInvalid) {
		t.Fatal("nothing to promote yet")
	}
	_, _ = e.s.RecordDeployment(ctx, store.Deployment{AppID: app.ID, Environment: store.EnvPreview, Revision: "r1", DeployedBy: "x"})
	app, _ = e.s.GetApp(ctx, app.ID)
	a, err := e.svc.RequestPromotion(ctx, alice, app, "", "please", "")
	if err != nil || a.Kind != policy.ProductionDeploy || a.TaskID != "" {
		t.Fatalf("%v %+v", err, a)
	}
	again, _ := e.svc.RequestPromotion(ctx, alice, app, "r1", "", "")
	if again.ID != a.ID {
		t.Fatal("one open request per revision")
	}
	got, err := e.svc.Decide(ctx, bob, Decision{ApprovalID: a.ID, Approved: true})
	if err != nil || !got.Delivered || len(e.p.promoted) != 1 || len(e.k.sent) != 0 {
		t.Fatalf("catalogue promotion: %v %+v", err, got)
	}
}

func TestSyncSessionFindsPausesWithoutPush(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.k.tasks["t9"] = kagent.Task{ID: "t9", ContextID: "ctx", State: hitl.StateInputRequired, Message: pause("t9", hitl.Tool{ID: "a", Name: "bigquery_delete_table"})}
	if err := e.svc.SyncSession(ctx, carol, "ctx"); !errors.Is(err, ErrPermission) {
		t.Fatal("only the requester may sync their session")
	}
	if err := e.svc.SyncSession(ctx, alice, "ctx"); err != nil {
		t.Fatal(err)
	}
	list, _ := e.s.ListSessionApprovals(ctx, "ctx")
	if len(list) != 1 || list[0].Kind != policy.DataDeletion {
		t.Fatalf("%+v", list)
	}
}

// kagent scopes session reads to their creator, so a requester's first sync
// must read the session as the requester, not as the system principal.
func TestSyncSessionReadsAsCreator(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.k.tasks["t10"] = kagent.Task{ID: "t10", ContextID: "fresh", State: hitl.StateInputRequired, Message: pause("t10", hitl.Tool{ID: "a", Name: "bigquery_delete_table"})}
	if err := e.svc.SyncSession(ctx, alice, "fresh"); err != nil {
		t.Fatal(err)
	}
	if len(e.k.sessionReads) != 1 || e.k.sessionReads[0] != "alice" {
		t.Fatalf("session reads: %v", e.k.sessionReads)
	}
}
