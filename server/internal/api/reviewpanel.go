package api

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The Review panel on a merge request's page (P1.19): whether the caller
// may ask, on which bots and at what rough cost, and asking.

// panelMergeRequest is the merge request an item is or comments on: the
// thread's own merge request event when there is one.
func (s *Server) panelMergeRequest(ctx context.Context, it store.WorkItem) (store.WorkItem, bool) {
	if it.Source != "gitlab" || !strings.HasPrefix(it.ThreadKey, "gitlab:mr:") || it.ReplyTo["mergeRequest"] == "" {
		return it, false
	}
	if it.Kind == "merge_request" {
		return it, true
	}
	if mr, err := s.Store.LatestThreadItem(ctx, it.ThreadKey, "merge_request"); err == nil {
		return mr, true
	}
	return it, true
}

func (s *Server) GetReviewPanel(ctx context.Context, req *wb.GetReviewPanelRequest) (*wb.GetReviewPanelResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	it, err := s.visibleWorkItem(ctx, c, req.GetWorkItemId())
	if err != nil {
		return nil, err
	}
	mr, ok := s.panelMergeRequest(ctx, it)
	out := &wb.GetReviewPanelResponse{Offer: &wb.ReviewPanelOffer{Applies: ok}}
	if !ok {
		out.Offer.Unavailable = "the Review panel reviews merge requests"
		return out, nil
	}
	offer, err := s.panelOffer(ctx, c, mr)
	if err != nil {
		return nil, err
	}
	out.Offer = offer
	runs, err := s.Store.ReviewPanels(ctx, mr.ThreadKey, 10)
	if err != nil {
		return nil, toStatus(err)
	}
	ids := []string{}
	for _, r := range runs {
		ids = append(ids, r.RequestedBy)
	}
	names := s.people(ctx, ids...)
	for _, r := range runs {
		out.Runs = append(out.Runs, panelRun(r, names))
	}
	return out, nil
}

func (s *Server) panelOffer(ctx context.Context, c identity.Caller, mr store.WorkItem) (*wb.ReviewPanelOffer, error) {
	o := &wb.ReviewPanelOffer{Applies: true}
	if s.Work == nil {
		o.Unavailable = "the work ledger is not running on this server"
		return o, nil
	}
	offer, err := s.Work.ReviewPanelOffer(ctx, mr.CrewID)
	if err != nil {
		return nil, toStatus(err)
	}
	for _, seat := range offer.Seats {
		o.Seats = append(o.Seats, &wb.ReviewPanelSeat{Bot: seat.Bot, DisplayName: seat.DisplayName, Model: seat.Model, Checker: seat.Checker})
	}
	o.EstimateMicros = offer.EstimateMicros
	switch {
	case offer.Unavailable != "":
		o.Unavailable = offer.Unavailable
	case !s.crewMember(ctx, c, mr.CrewID):
		o.Unavailable = "only members of the merge request's crew can ask the Review panel"
	case ingest.ClosedMergeRequest(mr) != "":
		o.Unavailable = "the merge request is " + ingest.ClosedMergeRequest(mr)
	default:
		o.CanAsk = true
	}
	return o, nil
}

func (s *Server) AskReviewPanel(ctx context.Context, req *wb.AskReviewPanelRequest) (*wb.AskReviewPanelResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	w, err := s.work()
	if err != nil {
		return nil, err
	}
	it, err := s.visibleWorkItem(ctx, c, req.GetWorkItemId())
	if err != nil {
		return nil, err
	}
	mr, ok := s.panelMergeRequest(ctx, it)
	if !ok {
		return nil, status.Error(codes.InvalidArgument, "the Review panel reviews merge requests, and this item is not one")
	}
	offer, err := s.panelOffer(ctx, c, mr)
	if err != nil {
		return nil, err
	}
	if !offer.GetCanAsk() {
		code := codes.FailedPrecondition
		if !s.crewMember(ctx, c, mr.CrewID) {
			code = codes.PermissionDenied
		}
		return nil, status.Error(code, offer.GetUnavailable())
	}
	p, err := w.RequestReviewPanel(ctx, s.workActor(c), ledger.PanelRequest{CrewID: mr.CrewID, RequesterID: c.ID, Item: mr, Via: store.PanelViaWorkbench})
	if errors.Is(err, ledger.ErrPanelRunning) {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	if err != nil {
		return nil, workStatus(err)
	}
	return &wb.AskReviewPanelResponse{Run: panelRun(p, s.people(ctx, p.RequestedBy))}, nil
}

func panelRun(r store.ReviewPanel, names people) *wb.ReviewPanelRun {
	out := &wb.ReviewPanelRun{Id: r.ID, GoalId: r.GoalID, Status: r.Status, Via: r.Via, RequestedBy: r.RequestedBy,
		CreatedAt: timestamppb.New(r.CreatedAt), FinishedAt: tsPtr(r.FinishedAt), Detail: r.Detail, Comment: r.Comment,
		EstimateMicros: r.EstimateMicros, Reviewers: r.Reviewers, Checker: r.Checker}
	if p := names.person(r.RequestedBy); p != nil {
		out.RequestedByName = p.GetDisplayName()
		if out.RequestedByName == "" {
			out.RequestedByName = p.GetEmail()
		}
	}
	return out
}
