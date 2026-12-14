package api

import (
	"context"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/structpb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/workflow"
)

func TestWorkflowMethodPolicies(t *testing.T) {
	p := MethodPolicies()
	for m, want := range map[string]auth.AccessMode{
		"ListWorkflows": auth.AccessRead, "GetWorkflow": auth.AccessRead, "GetWorkflowRun": auth.AccessRead, "SaveWorkflow": auth.AccessUpdate,
		"PublishWorkflow": auth.AccessUpdate, "UnpublishWorkflow": auth.AccessUpdate, "RunWorkflow": auth.AccessUpdate,
		"SignOffWorkflowStep": auth.AccessUpdate, "DeleteWorkflow": auth.AccessDelete,
		"StopWorkflowStep": auth.AccessUpdate, "RetryWorkflowStep": auth.AccessUpdate,
	} {
		if got, ok := p["/workbench.v1.WorkflowService/"+m]; !ok || got != want {
			t.Errorf("%s: %v %v", m, got, ok)
		}
	}
}

// A maker saves a draft, asks to publish it, a maintainer approves, and a
// run's nodes come back with their tasks.
func TestWorkflowOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	if _, err := srv.ListWorkflows(ctx, &wb.ListWorkflowsRequest{CrewId: "payments"}); code(err) != codes.Unauthenticated {
		t.Fatalf("signed out: %v", err)
	}
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := srv.ListWorkflows(ctx, &wb.ListWorkflowsRequest{CrewId: "payments"}); code(err) != codes.Unimplemented {
		t.Fatalf("not configured: %v", err)
	}
	if _, err := s.CreateCrew(ctx, store.Crew{ID: "payments", Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "bob"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint, AddedBy: "bob"},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember, AddedBy: "bob"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateBot(ctx, store.Bot{Name: "triage", CrewID: "payments", DisplayName: "Triage", Status: store.BotActive, OwnerID: "bob",
		AgentRef: "crew-payments/triage", Goal: "Sort bugs", MemoryScope: "bot"}); err != nil {
		t.Fatal(err)
	}
	lib := &library.Service{Store: s, Audit: srv.Audit, Crews: library.StaticCrews{}, IsPlatform: func(g []string) bool { return srv.Authz.Has(g, "platform") }}
	bots := &bot.Service{Store: s, Audit: srv.Audit}
	conductor := &ledger.Conductor{Store: s, Sessions: &workSessions{}, Bots: bots, Audit: srv.Audit}
	srv.Workflows = &workflow.Service{Store: s, Checker: lib, Approvals: srv.Approvals, Bots: bots, Goals: conductor, Audit: srv.Audit,
		Role: func(ctx context.Context, person string, groups []string, crewID string) (string, error) {
			rows, err := s.MembershipsFor(ctx, person, groups)
			for _, m := range rows {
				if m.CrewID == crewID {
					return m.Role, err
				}
			}
			return "", err
		}}
	srv.Approvals.Appliers = map[policy.Kind]approval.Applier{policy.WorkflowPublish: srv.Workflows}

	manifest, err := structpb.NewStruct(map[string]any{"description": "Sort new bugs", "nodes": []any{
		map[string]any{"id": "start", "kind": "source", "label": "By hand", "trigger": map[string]any{"source": "manual"}},
		map[string]any{"id": "sort", "kind": "bot", "label": "Sort", "bot": "triage", "position": map[string]any{"x": 240, "y": 80}},
		map[string]any{"id": "ok", "kind": "person_approval", "label": "Maintainer agrees"},
	}, "edges": []any{map[string]any{"from": "start", "to": "sort"}, map[string]any{"from": "sort", "to": "ok"}}})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := srv.SaveWorkflow(ctx, &wb.SaveWorkflowRequest{CrewId: "payments", Name: "sort-bugs", Manifest: manifest})
	if err != nil {
		t.Fatal(err)
	}
	w := saved.Workflow
	if w.Status != wb.WorkflowStatus_WORKFLOW_STATUS_DRAFT || w.Description != "Sort new bugs" || w.CreatedBy.GetId() != "alice" ||
		len(w.Manifest.AsMap()["nodes"].([]any)) != 3 {
		t.Fatalf("saved: %v", w)
	}
	if _, err := srv.SaveWorkflow(ctx, &wb.SaveWorkflowRequest{CrewId: "payments", Name: "Sort Bugs", Manifest: manifest}); code(err) != codes.InvalidArgument {
		t.Fatalf("bad name: %v", err)
	}
	if _, err := srv.RunWorkflow(ctx, &wb.RunWorkflowRequest{Id: w.Id}); code(err) != codes.Aborted && code(err) != codes.FailedPrecondition && code(err) != codes.AlreadyExists {
		t.Fatalf("running a draft: %v", err)
	}
	pub, err := srv.PublishWorkflow(ctx, &wb.PublishWorkflowRequest{Id: w.Id})
	if err != nil || pub.Workflow.Status != wb.WorkflowStatus_WORKFLOW_STATUS_IN_REVIEW || pub.Workflow.ApprovalId == "" {
		t.Fatalf("publish: %v %v", pub, err)
	}
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters", "approvers"}}
	if _, err := srv.Approvals.Decide(ctx, *as, approval.Decision{ApprovalID: pub.Workflow.ApprovalId, Approved: true}); err != nil {
		t.Fatal(err)
	}
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	got, err := srv.GetWorkflow(ctx, &wb.GetWorkflowRequest{Id: w.Id})
	if err != nil || got.Workflow.Status != wb.WorkflowStatus_WORKFLOW_STATUS_PUBLISHED || got.Workflow.PublishedAt == nil || got.Workflow.Route != nil {
		t.Fatalf("published: %v %v", got, err)
	}
	list, err := srv.ListWorkflows(ctx, &wb.ListWorkflowsRequest{CrewId: "payments"})
	if err != nil || len(list.Workflows) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	// The run says which task each node is.
	run, err := srv.RunWorkflow(ctx, &wb.RunWorkflowRequest{Id: w.Id, Note: "Cart bug"})
	if err != nil {
		t.Fatal(err)
	}
	r := run.Run
	if r.Trigger != "manual" || len(r.Tasks) != 1 || len(r.Nodes) != 3 || r.Goal.GetRequester().GetId() != "alice" {
		t.Fatalf("run: %v", r)
	}
	byNode := map[string]*wb.WorkflowRunNode{}
	for _, n := range r.Nodes {
		byNode[n.NodeId] = n
	}
	if byNode["sort"].TaskId != r.Tasks[0].Id || byNode["ok"].TaskId != r.Tasks[0].Id || byNode["ok"].Approver != "maintainers" ||
		byNode["ok"].CarrierNodeId != "sort" || byNode["start"].TaskId != "" {
		t.Fatalf("nodes: %v", r.Nodes)
	}
	one, err := srv.GetWorkflowRun(ctx, &wb.GetWorkflowRunRequest{GoalId: r.GoalId})
	if err != nil || one.Workflow.Id != w.Id || one.Run.GoalId != r.GoalId {
		t.Fatalf("get run: %v %v", one, err)
	}
	runs, err := srv.ListWorkflowRuns(ctx, &wb.ListWorkflowRunsRequest{Id: w.Id})
	if err != nil || len(runs.Runs) != 1 {
		t.Fatalf("runs: %v %v", runs, err)
	}
	// The person the run is for may stop its running step, then retry it;
	// the step shows what it has spent.
	if n := byNode["sort"]; !n.CanStop || n.CanRetry || byNode["ok"].CanStop || byNode["start"].CanStop {
		t.Fatalf("actions on a running step: %v", r.Nodes)
	}
	if sid := r.Tasks[0].SessionId; sid != "" {
		if err := srv.Store.RecordUsage(ctx, store.UsageRecord{PersonID: "alice", SessionID: sid, Model: "m", CostMicros: 2500, RequestID: "p64-" + sid}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := srv.RetryWorkflowStep(ctx, &wb.RetryWorkflowStepRequest{GoalId: r.GoalId, NodeId: "sort"}); code(err) != codes.InvalidArgument {
		t.Fatalf("retrying a running step: %v", err)
	}
	stopped, err := srv.StopWorkflowStep(ctx, &wb.StopWorkflowStepRequest{GoalId: r.GoalId, NodeId: "sort", Reason: "Not this one"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range stopped.Run.Nodes {
		if n.NodeId == "sort" && (n.CanStop || !n.CanRetry || (r.Tasks[0].SessionId != "" && (n.SpendMicros != 2500 || stopped.Run.SpendMicros != 2500))) {
			t.Fatalf("a stopped step: %v", n)
		}
	}
	if stopped.Run.Tasks[0].Status != wb.TaskStatus_TASK_STATUS_CANCELLED {
		t.Fatalf("stopped: %v", stopped.Run.Tasks[0])
	}
	retried, err := srv.RetryWorkflowStep(ctx, &wb.RetryWorkflowStepRequest{GoalId: r.GoalId, NodeId: "sort"})
	if err != nil || retried.Run.Tasks[0].Status == wb.TaskStatus_TASK_STATUS_CANCELLED {
		t.Fatalf("retried: %v %v", retried, err)
	}
	// A member is not the approver of the step.
	if _, err := srv.SignOffWorkflowStep(ctx, &wb.SignOffWorkflowStepRequest{GoalId: r.GoalId, NodeId: "ok", Approve: true}); code(err) != codes.PermissionDenied {
		t.Fatalf("a member signing off: %v", err)
	}
	// An outsider sees none of it.
	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	if _, err := srv.GetWorkflow(ctx, &wb.GetWorkflowRequest{Id: w.Id}); code(err) != codes.NotFound {
		t.Fatalf("outsider: %v", err)
	}
	if _, err := srv.GetWorkflowRun(ctx, &wb.GetWorkflowRunRequest{GoalId: r.GoalId}); code(err) != codes.NotFound {
		t.Fatalf("outsider run: %v", err)
	}
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	down, err := srv.UnpublishWorkflow(ctx, &wb.UnpublishWorkflowRequest{Id: w.Id})
	if err != nil || down.Workflow.Status != wb.WorkflowStatus_WORKFLOW_STATUS_DRAFT {
		t.Fatalf("unpublish: %v %v", down, err)
	}
	if _, err := srv.DeleteWorkflow(ctx, &wb.DeleteWorkflowRequest{Id: w.Id}); err != nil {
		t.Fatal(err)
	}
}
