package api

import (
	"context"
	"errors"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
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
		Bot: req.GetBot(), IntegrationID: req.GetIntegrationId(), CrewIDs: scope}, pg)
	if err != nil {
		return nil, toStatus(err)
	}
	var ids []string
	for _, it := range items {
		ids = append(ids, it.DirectedBy)
	}
	p := s.people(ctx, ids...)
	mrs, err := s.Store.MergeRequestsFor(ctx, items, scope)
	if err != nil {
		return nil, toStatus(err)
	}
	out := &wb.ListWorkItemsResponse{Page: nextPage(pg, len(items))}
	for _, it := range items {
		w := p.workItem(it)
		w.MergeRequest = mergeRequest(mrs, it.ID)
		out.Items = append(out.Items, w)
	}
	return out, nil
}

// mergeRequest is the merge request a work item is about, or the one a bot
// opened for it (P1.21); nil when there is none.
func mergeRequest(mrs map[string]store.MergeRequestFacts, id string) *wb.WorkItemMergeRequest {
	f, ok := mrs[id]
	if !ok {
		return nil
	}
	out := &wb.WorkItemMergeRequest{Url: f.URL, Reference: f.Reference, Iid: f.IID, Title: f.Title, Draft: f.Draft, State: f.State,
		BranchBot: f.BranchBot}
	for _, r := range f.Runs {
		out.Runs = append(out.Runs, &wb.MergeRequestRuns{Bot: r.Bot, BotDisplayName: r.BotDisplayName, Used: int32(r.Used),
			Limit: int32(r.Limit), Running: r.Running})
	}
	return out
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
	scope, err := s.workScope(ctx, c)
	if err != nil {
		return nil, err
	}
	mrs, err := s.Store.MergeRequestsFor(ctx, []store.WorkItem{it}, scope)
	if err != nil {
		return nil, toStatus(err)
	}
	out := &wb.GetWorkItemResponse{Item: s.people(ctx, it.DirectedBy).workItem(it)}
	out.Item.MergeRequest = mergeRequest(mrs, it.ID)
	for i, d := range decisions {
		rd := routingDecision(d)
		if i == 0 && it.Status == store.WorkUnrouted {
			// The item waits for what its latest decision found missing:
			// offer Create, if a template makes it (P1.24).
			rd.Create = s.decisionOffer(ctx, d)
		}
		out.Decisions = append(out.Decisions, rd)
	}
	if s.has(c, authz.PlatformEngineer) && it.RawPayloadRef != "" {
		if raw, err := s.Store.WorkItemPayload(ctx, it.RawPayloadRef); err == nil {
			out.RawPayload = string(raw)
		}
	}
	chain, err := s.Store.WorkItemChain(ctx, it)
	if err != nil {
		return nil, toStatus(err)
	}
	for _, cs := range chain.Sessions {
		out.Sessions = append(out.Sessions, chainSession(cs))
	}
	return out, nil
}

// GetSessionHandoffs implements WorkItemService: the handoff card in a bot's
// session. The links are the work item's, so whoever may read the item
// may read them; an item the caller may not see is not found.
func (s *Server) GetSessionHandoffs(ctx context.Context, req *wb.GetSessionHandoffsRequest) (*wb.GetSessionHandoffsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetSessionId() == "" {
		return nil, status.Error(codes.InvalidArgument, "session_id is required")
	}
	it, chain, err := s.Store.SessionWorkItem(ctx, req.GetSessionId())
	if errors.Is(err, store.ErrNotFound) {
		// Not a bot's session on a work item: no handoffs to show.
		return &wb.GetSessionHandoffsResponse{}, nil
	}
	if err != nil {
		return nil, toStatus(err)
	}
	if _, err := s.visibleWorkItem(ctx, c, it.ID); err != nil {
		return nil, err
	}
	out := &wb.GetSessionHandoffsResponse{WorkItemId: it.ID}
	if cs := chain.Find(req.GetSessionId()); cs != nil {
		out.Session = chainSession(*cs)
		out.Previous = sessionHandoff(cs.HandedOver)
		out.Next = sessionHandoff(cs.Next)
	}
	return out, nil
}

func chainSession(cs store.ChainSession) *wb.WorkItemSession {
	out := &wb.WorkItemSession{Bot: cs.Bot, BotDisplayName: cs.BotDisplayName, BotId: cs.BotID, SessionId: cs.SessionID, State: cs.State,
		StartedAt: tsp(cs.StartedAt), Error: cs.Error, HandedOver: sessionHandoff(cs.HandedOver), Next: sessionHandoff(cs.Next)}
	if cs.FinishedAt != nil {
		out.FinishedAt = tsp(*cs.FinishedAt)
	}
	return out
}

func sessionHandoff(h *store.Handoff) *wb.SessionHandoff {
	if h == nil {
		return nil
	}
	return &wb.SessionHandoff{FromBot: h.FromBot, FromBotDisplayName: h.FromBotDisplayName, FromSessionId: h.FromSessionID, ToBot: h.ToBot,
		ToBotDisplayName: h.ToBotDisplayName, ToSessionId: h.ToSessionID, ToState: h.ToState, ToError: h.ToError, LeftForPerson: h.LeftForPerson,
		Note: h.Note, At: tsp(h.At), WorkItemId: h.WorkItemID}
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
		DedupeKey: w.DedupeKey, IntegrationId: w.IntegrationID, StartQueued: w.StartQueuedAt != nil}
}

func routingDecision(d store.RoutingDecision) *wb.RoutingDecision {
	return &wb.RoutingDecision{Id: d.ID, WorkItemId: d.WorkItemID, DecidedAt: tsp(d.DecidedAt), RulesVersion: d.RulesVersion, Rule: d.Rule,
		Outcome: d.Outcome, Bot: d.Bot, CrewId: d.CrewID, Reason: d.Reason, Replay: d.Replay, Code: d.Code,
		MissingCrew: d.MissingCrew, MissingBot: d.MissingBot}
}

// itemActor is the signed-in person acting on work items. It fails when
// ingestion, which carries the actions out, is off.
func (s *Server) itemActor(ctx context.Context) (ingest.Actor, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return ingest.Actor{}, err
	}
	if s.Ingest == nil {
		return ingest.Actor{}, status.Error(codes.FailedPrecondition, "ingestion is not configured")
	}
	name := c.Name
	if name == "" {
		name = c.Email
	}
	if name == "" {
		name = personName(s.people(ctx, c.ID).person(c.ID))
	}
	surface := c.Surface
	if surface == "" {
		surface = "web"
	}
	return ingest.Actor{ID: c.ID, Name: name, Groups: c.Groups, Surface: surface, Platform: s.has(c, authz.PlatformEngineer)}, nil
}

func personName(p *wb.Person) string {
	if p.GetDisplayName() != "" {
		return p.GetDisplayName()
	}
	return p.GetEmail()
}

// workItemStatus maps the work item actions' errors to status codes, keeping
// their messages, which are written for the person who will read them.
func workItemStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNotFound):
		return status.Error(codes.NotFound, "not found")
	case errors.Is(err, ingest.ErrPermission):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ingest.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, ingest.ErrConflict), errors.Is(err, ingest.ErrCountChanged), errors.Is(err, ingest.ErrStartFailed):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return toStatus(err)
}

func (s *Server) directOne(ctx context.Context, id string, act ingest.Action) (*wb.WorkItem, error) {
	a, err := s.itemActor(ctx)
	if err != nil {
		return nil, err
	}
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	it, err := s.Ingest.Direct(ctx, a, id, act)
	if err != nil {
		return nil, workItemStatus(err)
	}
	return s.people(ctx, it.DirectedBy).workItem(it), nil
}

// StartWorkItem implements WorkItemService.
func (s *Server) StartWorkItem(ctx context.Context, req *wb.StartWorkItemRequest) (*wb.StartWorkItemResponse, error) {
	it, err := s.directOne(ctx, req.GetId(), ingest.Action{Kind: ingest.DirectStart, Bot: req.GetBot()})
	if err != nil {
		return nil, err
	}
	return &wb.StartWorkItemResponse{Item: it}, nil
}

// AssignWorkItem implements WorkItemService.
func (s *Server) AssignWorkItem(ctx context.Context, req *wb.AssignWorkItemRequest) (*wb.AssignWorkItemResponse, error) {
	it, err := s.directOne(ctx, req.GetId(), ingest.Action{Kind: ingest.DirectAssign, Bot: req.GetBot()})
	if err != nil {
		return nil, err
	}
	return &wb.AssignWorkItemResponse{Item: it}, nil
}

// IgnoreWorkItem implements WorkItemService.
func (s *Server) IgnoreWorkItem(ctx context.Context, req *wb.IgnoreWorkItemRequest) (*wb.IgnoreWorkItemResponse, error) {
	it, err := s.directOne(ctx, req.GetId(), ingest.Action{Kind: ingest.DirectIgnore, Reason: req.GetReason()})
	if err != nil {
		return nil, err
	}
	return &wb.IgnoreWorkItemResponse{Item: it}, nil
}

// UndoIgnoreWorkItem implements WorkItemService.
func (s *Server) UndoIgnoreWorkItem(ctx context.Context, req *wb.UndoIgnoreWorkItemRequest) (*wb.UndoIgnoreWorkItemResponse, error) {
	it, err := s.directOne(ctx, req.GetId(), ingest.Action{Kind: ingest.DirectUnignore})
	if err != nil {
		return nil, err
	}
	return &wb.UndoIgnoreWorkItemResponse{Item: it}, nil
}

var bulkActions = map[wb.WorkItemAction]string{wb.WorkItemAction_WORK_ITEM_ACTION_START: ingest.DirectStart,
	wb.WorkItemAction_WORK_ITEM_ACTION_ASSIGN: ingest.DirectAssign, wb.WorkItemAction_WORK_ITEM_ACTION_IGNORE: ingest.DirectIgnore}

func problems(m map[string]string) []*wb.WorkItemProblem {
	out := make([]*wb.WorkItemProblem, 0, len(m))
	for id, msg := range m {
		out = append(out, &wb.WorkItemProblem{Id: id, Message: msg})
	}
	slices.SortFunc(out, func(a, b *wb.WorkItemProblem) int { return strings.Compare(a.Id, b.Id) })
	return out
}

// BulkWorkItems implements WorkItemService.
func (s *Server) BulkWorkItems(ctx context.Context, req *wb.BulkWorkItemsRequest) (*wb.BulkWorkItemsResponse, error) {
	a, err := s.itemActor(ctx)
	if err != nil {
		return nil, err
	}
	kind, ok := bulkActions[req.GetAction()]
	if !ok {
		return nil, status.Error(codes.InvalidArgument, "choose start, assign or ignore")
	}
	r, err := s.Ingest.DirectMany(ctx, a, req.GetIds(), ingest.Action{Kind: kind, Bot: req.GetBot(), Reason: req.GetReason()},
		int(req.GetConfirmCount()))
	if err != nil {
		return nil, workItemStatus(err)
	}
	return &wb.BulkWorkItemsResponse{Count: int32(r.Count), Applied: r.Applied, Queued: int32(r.Queued), Done: int32(r.Done),
		Problems: problems(r.Problems)}, nil
}

// StartWaitingWorkItems implements WorkItemService.
func (s *Server) StartWaitingWorkItems(ctx context.Context, req *wb.StartWaitingWorkItemsRequest) (*wb.StartWaitingWorkItemsResponse, error) {
	a, err := s.itemActor(ctx)
	if err != nil {
		return nil, err
	}
	r, err := s.Ingest.StartWaiting(ctx, a, req.GetIntegrationId(), req.GetBot(), int(req.GetConfirmCount()))
	if err != nil {
		return nil, workItemStatus(err)
	}
	return &wb.StartWaitingWorkItemsResponse{Count: int32(r.Count), Applied: r.Applied, Queued: int32(r.Queued),
		Problems: problems(r.Problems)}, nil
}

var _ wb.WorkItemServiceServer = (*Server)(nil)
