package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// ListAuditEvents implements AuditService. Auditors and platform engineers
// see everything; everyone else sees events on their own conversations,
// apps and approvals, and what they did themselves.
func (s *Server) ListAuditEvents(ctx context.Context, req *wb.ListAuditEventsRequest) (*wb.ListAuditEventsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	f := store.AuditFilter{SessionID: req.GetSessionId(), AppID: req.GetAppId(), ActorID: req.GetActorId(), TypePrefix: req.GetTypePrefix()}
	for _, sf := range req.GetSurfaces() {
		f.Surfaces = append(f.Surfaces, strings.ToLower(strings.TrimPrefix(strings.TrimSpace(sf), "/")))
	}
	if bad := store.UnknownSurface(f.Surfaces); bad != "" {
		return nil, status.Errorf(codes.InvalidArgument, "no surface %q: use %s", bad, strings.Join(store.Surfaces, ", "))
	}
	if req.GetSince() != nil {
		f.Since = req.GetSince().AsTime()
	}
	if req.GetUntil() != nil {
		f.Until = req.GetUntil().AsTime()
	}
	if !s.has(c, authz.Auditor) {
		f.VisibleTo = c.ID
	}
	pg := page(req.GetPage())
	events, err := s.Store.ListAudit(ctx, f, pg)
	if err != nil {
		return nil, toStatus(err)
	}
	var ids []string
	for _, e := range events {
		ids = append(ids, e.ActorID, e.OnBehalfOfID)
	}
	p := s.people(ctx, ids...)
	out := &wb.ListAuditEventsResponse{Page: nextPage(pg, len(events))}
	for _, e := range events {
		ev := p.auditEvent(e)
		ev.PrevHash, ev.Hash = hex.EncodeToString(e.PrevHash), hex.EncodeToString(e.Hash)
		out.Events = append(out.Events, ev)
	}
	return out, nil
}

// VerifyChain implements AuditService. Only auditors and platform engineers
// may run it: it reads every event, and its answer is about the whole trail.
// A break is itself recorded, so the finding outlives the request.
func (s *Server) VerifyChain(ctx context.Context, req *wb.VerifyChainRequest) (*wb.VerifyChainResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	if !s.has(c, authz.Auditor) {
		return nil, status.Error(codes.PermissionDenied, "only auditors and platform engineers verify the audit trail")
	}
	var anchors []audit.Anchor
	for _, a := range req.GetAnchors() {
		h, err := hex.DecodeString(a.GetHash())
		if err != nil || len(h) != sha256.Size {
			return nil, status.Errorf(codes.InvalidArgument, "anchor %d: hash must be 64 hex characters", a.GetSeq())
		}
		anchors = append(anchors, audit.Anchor{Seq: a.GetSeq(), Hash: h})
	}
	r, err := audit.VerifyChain(ctx, s.Store, anchors...)
	if err != nil {
		return nil, toStatus(err)
	}
	if !r.OK {
		s.Audit.Record(ctx, store.AuditEvent{Type: audit.ChainBroken, ActorID: c.ID, Surface: c.Surface,
			Summary: "Found a break in the audit trail: " + r.Reason,
			Detail:  map[string]any{"brokenAtSeq": r.BrokenAtSeq, "brokenEventId": r.BrokenEventID, "checked": r.Checked}})
	}
	return &wb.VerifyChainResponse{Ok: r.OK, Checked: r.Checked, HeadSeq: r.HeadSeq, HeadHash: hex.EncodeToString(r.HeadHash),
		BrokenAtSeq: r.BrokenAtSeq, BrokenEventId: r.BrokenEventID, Reason: r.Reason}, nil
}
