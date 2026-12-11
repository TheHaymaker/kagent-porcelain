package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// CrewMemberships lists the crews a person belongs to, so members see their
// crews' work. The crews component implements it; without it only platform
// engineers and auditors see work items.
type CrewMemberships interface {
	CrewsOf(ctx context.Context, personID string) ([]string, error)
}

// workScope returns nil when c sees every crew's work, or the crews c may see.
func (s *Server) workScope(ctx context.Context, c identity.Caller) ([]string, error) {
	if s.has(c, authz.PlatformEngineer) || s.has(c, authz.Auditor) {
		return nil, nil
	}
	crews := []string{}
	if s.WorkCrews != nil {
		got, err := s.WorkCrews.CrewsOf(ctx, c.ID)
		if err != nil {
			return nil, toStatus(err)
		}
		crews = append(crews, got...)
	}
	return crews, nil
}

// ListWorkItems implements WorkItemService.
func (s *Server) ListWorkItems(ctx context.Context, req *wb.ListWorkItemsRequest) (*wb.ListWorkItemsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	scope, err := s.workScope(ctx, c)
	if err != nil {
		return nil, err
	}
	pg := page(req.GetPage())
	items, err := s.Store.ListWorkItems(ctx, store.WorkItemFilter{Source: req.GetSource(), Status: req.GetStatus(), CrewID: req.GetCrewId(),
		Bot: req.GetBot(), CrewIDs: scope}, pg)
	if err != nil {
		return nil, toStatus(err)
	}
	var ids []string
	for _, it := range items {
		ids = append(ids, it.DirectedBy)
	}
	p := s.people(ctx, ids...)
	out := &wb.ListWorkItemsResponse{Page: nextPage(pg, len(items))}
	for _, it := range items {
		out.Items = append(out.Items, p.workItem(it))
	}
	return out, nil
}

// GetWorkItem implements WorkItemService. The raw payload is for platform
// engineers only: it may carry more than the normalised item shows.
func (s *Server) GetWorkItem(ctx context.Context, req *wb.GetWorkItemRequest) (*wb.GetWorkItemResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	it, err := s.visibleWorkItem(ctx, c, req.GetId())
	if err != nil {
		return nil, err
	}
	decisions, err := s.Store.ListRoutingDecisions(ctx, store.RoutingFilter{WorkItemID: it.ID}, store.Page{Size: 200})
	if err != nil {
		return nil, toStatus(err)
	}
	out := &wb.GetWorkItemResponse{Item: s.people(ctx, it.DirectedBy).workItem(it)}
	for _, d := range decisions {
		out.Decisions = append(out.Decisions, routingDecision(d))
	}
	if s.has(c, authz.PlatformEngineer) && it.RawPayloadRef != "" {
		if raw, err := s.Store.WorkItemPayload(ctx, it.RawPayloadRef); err == nil {
			out.RawPayload = string(raw)
		}
	}
	return out, nil
}

func (s *Server) visibleWorkItem(ctx context.Context, c identity.Caller, id string) (store.WorkItem, error) {
	if id == "" {
		return store.WorkItem{}, status.Error(codes.InvalidArgument, "id is required")
	}
	scope, err := s.workScope(ctx, c)
	if err != nil {
		return store.WorkItem{}, err
	}
	it, err := s.Store.GetWorkItem(ctx, id)
	if err != nil {
		return it, toStatus(err)
	}
	if scope != nil && (it.CrewID == "" || !contains(scope, it.CrewID)) {
		// Not found rather than denied: whether the item exists is not theirs to know.
		return it, status.Error(codes.NotFound, "not found")
	}
	return it, nil
}

// ListRoutingDecisions implements WorkItemService.
func (s *Server) ListRoutingDecisions(ctx context.Context, req *wb.ListRoutingDecisionsRequest) (*wb.ListRoutingDecisionsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	scope, err := s.workScope(ctx, c)
	if err != nil {
		return nil, err
	}
	pg := page(req.GetPage())
	list, err := s.Store.ListRoutingDecisions(ctx, store.RoutingFilter{WorkItemID: req.GetWorkItemId(), CrewID: req.GetCrewId(),
		Outcome: req.GetOutcome(), CrewIDs: scope}, pg)
	if err != nil {
		return nil, toStatus(err)
	}
	out := &wb.ListRoutingDecisionsResponse{Page: nextPage(pg, len(list))}
	for _, d := range list {
		out.Decisions = append(out.Decisions, routingDecision(d))
	}
	return out, nil
}

// ReplayWorkItem implements WorkItemService.
func (s *Server) ReplayWorkItem(ctx context.Context, req *wb.ReplayWorkItemRequest) (*wb.ReplayWorkItemResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	if !s.has(c, authz.PlatformEngineer) {
		return nil, status.Error(codes.PermissionDenied, "only platform engineers replay work items")
	}
	if s.Ingest == nil {
		return nil, status.Error(codes.FailedPrecondition, "ingestion is not configured")
	}
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	it, err := s.Ingest.Replay(ctx, c, req.GetId())
	if err != nil && it.ID == "" {
		return nil, toStatus(err)
	}
	// Otherwise a failure to start the bot is on the item (status failed,
	// last_error), which is what the caller needs to see.
	return &wb.ReplayWorkItemResponse{Item: s.people(ctx, it.DirectedBy).workItem(it)}, nil
}

func (p people) workItem(w store.WorkItem) *wb.WorkItem {
	return &wb.WorkItem{Id: w.ID, Source: w.Source, Kind: w.Kind, State: w.State, ExternalId: w.ExternalID, Title: w.Title, Body: w.Body,
		Links: w.Links, Reporter: w.Reporter, DirectedBy: p.person(w.DirectedBy), Labels: w.Labels, Component: w.Component,
		Project: w.Project, Pipeline: w.Pipeline, AlertName: w.AlertName, CrewId: w.CrewID, Bot: w.Bot, SessionId: w.SessionID,
		Status: w.Status, Attempts: int32(w.Attempts), LastError: w.LastError, ReceivedAt: tsp(w.ReceivedAt), UpdatedAt: tsp(w.UpdatedAt),
		DedupeKey: w.DedupeKey}
}

func routingDecision(d store.RoutingDecision) *wb.RoutingDecision {
	return &wb.RoutingDecision{Id: d.ID, WorkItemId: d.WorkItemID, DecidedAt: tsp(d.DecidedAt), RulesVersion: d.RulesVersion, Rule: d.Rule,
		Outcome: d.Outcome, Bot: d.Bot, CrewId: d.CrewID, Reason: d.Reason, Replay: d.Replay}
}

var _ wb.WorkItemServiceServer = (*Server)(nil)
