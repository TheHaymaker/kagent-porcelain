package api

import (
	"context"
	"encoding/json"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/workflow"
)

var workflowStatuses = map[string]wb.WorkflowStatus{
	store.WorkflowDraft:     wb.WorkflowStatus_WORKFLOW_STATUS_DRAFT,
	store.WorkflowInReview:  wb.WorkflowStatus_WORKFLOW_STATUS_IN_REVIEW,
	store.WorkflowPublished: wb.WorkflowStatus_WORKFLOW_STATUS_PUBLISHED,
}

func (s *Server) workflows() (*workflow.Service, error) {
	if s.Workflows == nil {
		return nil, status.Error(codes.Unimplemented, "workflows are not configured on this server")
	}
	return s.Workflows, nil
}

// workflowStatus maps the workflow component's errors, and the ledger's
// for a run, to gRPC statuses.
func workflowStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ledger.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, ledger.ErrPermission):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return libStatus(err)
}

func rawStruct(raw []byte) *structpb.Struct {
	var m map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return toStruct(m)
}

func (p people) workflow(w workflow.Workflow) *wb.Workflow {
	out := &wb.Workflow{Id: w.ID, CrewId: w.CrewID, Name: w.Name, Description: w.Description, Status: workflowStatuses[w.Status],
		Manifest: rawStruct(w.Manifest), Published: rawStruct(w.Published), Changed: w.Changed, Version: int32(w.Version), ApprovalId: w.ApprovalID,
		ReviewNote: w.ReviewNote, CreatedBy: p.person(w.CreatedBy), UpdatedBy: p.person(w.UpdatedBy), SubmittedBy: p.person(w.SubmittedBy),
		CreatedAt: tsp(w.CreatedAt), UpdatedAt: tsp(w.UpdatedAt)}
	if w.PublishedAt != nil {
		out.PublishedAt = tsp(*w.PublishedAt)
	}
	for _, g := range w.Applied.Grants {
		out.Grants = append(out.Grants, &wb.WorkflowGrant{BotId: g.BotID, Bot: g.Bot, Server: g.Server, Tools: g.Tools})
	}
	if r := w.Applied.Route; r != nil {
		out.Route = &wb.WorkflowRoute{RuleName: r.Rule.Name, Target: r.Target, Yaml: r.YAML, Project: r.Project, MergeRequestUrl: r.URL,
			RemovalUrl: r.RemovalURL, Problem: r.Problem}
	}
	return out
}

func (s *Server) workflowOut(ctx context.Context, w workflow.Workflow) *wb.Workflow {
	return s.people(ctx, w.CreatedBy, w.UpdatedBy, w.SubmittedBy).workflow(w)
}

func (s *Server) workflowRun(ctx context.Context, r workflow.Run) *wb.WorkflowRun {
	out := &wb.WorkflowRun{GoalId: r.GoalID, WorkflowId: r.WorkflowID, Trigger: r.Trigger, TriggerRef: r.TriggerRef,
		Goal: s.people(ctx, r.Goal.RequesterID).goal(r.Goal), Tasks: tasksOut(r.Tasks), Manifest: rawStruct(r.Manifest), CreatedAt: tsp(r.CreatedAt)}
	status := map[string]string{}
	for _, t := range r.Tasks {
		status[t.ID] = t.Status
	}
	var m struct {
		Nodes []struct {
			ID string `json:"id"`
		} `json:"nodes"`
	}
	_ = json.Unmarshal(r.Manifest, &m)
	approvalOf := map[string]string{}
	for botNode, node := range r.Nodes.Approvals {
		approvalOf[node] = botNode
	}
	for _, n := range m.Nodes {
		node := &wb.WorkflowRunNode{NodeId: n.ID}
		step := n.ID
		if c := r.Nodes.Carrier[n.ID]; c != "" {
			step, node.CarrierNodeId = c, c
		}
		node.TaskId = r.Nodes.Tasks[step]
		for _, id := range r.Nodes.OnRequest {
			if id == n.ID {
				node.OnRequest, node.TaskId, node.CarrierNodeId = true, "", ""
			}
		}
		// The person approval node shows who answers and whether it waits.
		if botNode := approvalOf[n.ID]; botNode != "" {
			node.Approver = r.Nodes.Approvers[botNode]
			node.TaskId, node.CarrierNodeId = r.Nodes.Tasks[botNode], botNode
			node.AwaitingPerson = status[node.TaskId] == store.TaskAwaitingVerification
		}
		// Spend and the actions belong to the bot node whose task it is.
		if node.TaskId != "" && node.CarrierNodeId == "" {
			node.SpendMicros = r.Spend[node.TaskId]
			switch status[node.TaskId] {
			case store.TaskPending, store.TaskReady, store.TaskRunning, store.TaskAwaitingVerification:
				node.CanStop = r.MayControl
			case store.TaskFailed, store.TaskCancelled:
				node.CanRetry = r.MayControl
			}
		}
		out.Nodes = append(out.Nodes, node)
	}
	for _, micros := range r.Spend {
		out.SpendMicros += micros
	}
	if r.Item != nil {
		out.Item = &wb.WorkflowRunItem{Id: r.Item.ID, Source: r.Item.Source, Title: r.Item.Title}
		if len(r.Item.Links) > 0 {
			out.Item.Url = r.Item.Links[0]
		}
	}
	return out
}

// ListWorkflows implements WorkflowService.
func (s *Server) ListWorkflows(ctx context.Context, req *wb.ListWorkflowsRequest) (*wb.ListWorkflowsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := s.workflows()
	if err != nil {
		return nil, err
	}
	list, err := svc.List(ctx, c, req.GetCrewId())
	if err != nil {
		return nil, workflowStatus(err)
	}
	out := &wb.ListWorkflowsResponse{}
	for _, w := range list {
		out.Workflows = append(out.Workflows, s.workflowOut(ctx, w))
	}
	return out, nil
}

// GetWorkflow implements WorkflowService.
func (s *Server) GetWorkflow(ctx context.Context, req *wb.GetWorkflowRequest) (*wb.GetWorkflowResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := s.workflows()
	if err != nil {
		return nil, err
	}
	w, err := svc.Get(ctx, c, req.GetId())
	if err != nil {
		return nil, workflowStatus(err)
	}
	return &wb.GetWorkflowResponse{Workflow: s.workflowOut(ctx, w)}, nil
}

// SaveWorkflow implements WorkflowService.
func (s *Server) SaveWorkflow(ctx context.Context, req *wb.SaveWorkflowRequest) (*wb.SaveWorkflowResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := s.workflows()
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(req.GetManifest().AsMap())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "manifest: "+err.Error())
	}
	w, err := svc.SaveDraft(ctx, c, workflow.Save{ID: req.GetId(), CrewID: req.GetCrewId(), Name: req.GetName(), Version: int(req.GetVersion()), Manifest: raw})
	if err != nil {
		return nil, workflowStatus(err)
	}
	return &wb.SaveWorkflowResponse{Workflow: s.workflowOut(ctx, w)}, nil
}

// DeleteWorkflow implements WorkflowService.
func (s *Server) DeleteWorkflow(ctx context.Context, req *wb.DeleteWorkflowRequest) (*wb.DeleteWorkflowResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := s.workflows()
	if err != nil {
		return nil, err
	}
	if err := svc.Delete(ctx, c, req.GetId()); err != nil {
		return nil, workflowStatus(err)
	}
	return &wb.DeleteWorkflowResponse{}, nil
}

// PublishWorkflow implements WorkflowService.
func (s *Server) PublishWorkflow(ctx context.Context, req *wb.PublishWorkflowRequest) (*wb.PublishWorkflowResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := s.workflows()
	if err != nil {
		return nil, err
	}
	w, err := svc.Publish(ctx, c, req.GetId())
	if err != nil {
		return nil, workflowStatus(err)
	}
	return &wb.PublishWorkflowResponse{Workflow: s.workflowOut(ctx, w)}, nil
}

// UnpublishWorkflow implements WorkflowService.
func (s *Server) UnpublishWorkflow(ctx context.Context, req *wb.UnpublishWorkflowRequest) (*wb.UnpublishWorkflowResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := s.workflows()
	if err != nil {
		return nil, err
	}
	w, err := svc.Unpublish(ctx, c, req.GetId())
	if err != nil {
		return nil, workflowStatus(err)
	}
	return &wb.UnpublishWorkflowResponse{Workflow: s.workflowOut(ctx, w)}, nil
}

// RunWorkflow implements WorkflowService.
func (s *Server) RunWorkflow(ctx context.Context, req *wb.RunWorkflowRequest) (*wb.RunWorkflowResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := s.workflows()
	if err != nil {
		return nil, err
	}
	r, err := svc.Run(ctx, c, req.GetId(), req.GetNote())
	if err != nil {
		return nil, workflowStatus(err)
	}
	return &wb.RunWorkflowResponse{Run: s.workflowRun(ctx, r)}, nil
}

// ListWorkflowRuns implements WorkflowService.
func (s *Server) ListWorkflowRuns(ctx context.Context, req *wb.ListWorkflowRunsRequest) (*wb.ListWorkflowRunsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := s.workflows()
	if err != nil {
		return nil, err
	}
	runs, err := svc.Runs(ctx, c, req.GetId(), int(req.GetLimit()))
	if err != nil {
		return nil, workflowStatus(err)
	}
	out := &wb.ListWorkflowRunsResponse{}
	for _, r := range runs {
		out.Runs = append(out.Runs, s.workflowRun(ctx, r))
	}
	return out, nil
}

// GetWorkflowRun implements WorkflowService.
func (s *Server) GetWorkflowRun(ctx context.Context, req *wb.GetWorkflowRunRequest) (*wb.GetWorkflowRunResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := s.workflows()
	if err != nil {
		return nil, err
	}
	r, w, err := svc.RunOf(ctx, c, req.GetGoalId())
	if err != nil {
		return nil, workflowStatus(err)
	}
	return &wb.GetWorkflowRunResponse{Run: s.workflowRun(ctx, r), Workflow: s.workflowOut(ctx, w)}, nil
}

// SignOffWorkflowStep implements WorkflowService.
func (s *Server) SignOffWorkflowStep(ctx context.Context, req *wb.SignOffWorkflowStepRequest) (*wb.SignOffWorkflowStepResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := s.workflows()
	if err != nil {
		return nil, err
	}
	r, err := svc.SignOff(ctx, c, req.GetGoalId(), req.GetNodeId(), req.GetApprove(), req.GetNote())
	if err != nil {
		return nil, workflowStatus(err)
	}
	return &wb.SignOffWorkflowStepResponse{Run: s.workflowRun(ctx, r)}, nil
}

// StopWorkflowStep implements WorkflowService.
func (s *Server) StopWorkflowStep(ctx context.Context, req *wb.StopWorkflowStepRequest) (*wb.StopWorkflowStepResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := s.workflows()
	if err != nil {
		return nil, err
	}
	r, err := svc.Stop(ctx, c, req.GetGoalId(), req.GetNodeId(), req.GetReason())
	if err != nil {
		return nil, workflowStatus(err)
	}
	return &wb.StopWorkflowStepResponse{Run: s.workflowRun(ctx, r)}, nil
}

// RetryWorkflowStep implements WorkflowService.
func (s *Server) RetryWorkflowStep(ctx context.Context, req *wb.RetryWorkflowStepRequest) (*wb.RetryWorkflowStepResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := s.workflows()
	if err != nil {
		return nil, err
	}
	r, err := svc.Retry(ctx, c, req.GetGoalId(), req.GetNodeId())
	if err != nil {
		return nil, workflowStatus(err)
	}
	return &wb.RetryWorkflowStepResponse{Run: s.workflowRun(ctx, r)}, nil
}
