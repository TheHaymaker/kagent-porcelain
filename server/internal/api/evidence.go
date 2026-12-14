package api

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/evidence"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// GetEvidence implements EvidenceService (P2.9): a screenshot one of the
// goal's checks cites, for the people who may see the goal. A goal the
// caller may not see, or a ref none of its checks cites, is NotFound, so
// the answer says nothing about other goals' evidence.
func (s *Server) GetEvidence(ctx context.Context, req *wb.GetEvidenceRequest) (*wb.GetEvidenceResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	ref := req.GetRef()
	if !evidence.ValidRef(ref) {
		return nil, status.Error(codes.InvalidArgument, "ref must be sha256: and 64 lowercase hex digits")
	}
	if s.Evidence == nil {
		return nil, status.Error(codes.Unavailable, "evidence storage is not configured (work.evidenceBucket)")
	}
	g, err := s.visibleGoal(ctx, c, req.GetGoalId())
	if err != nil {
		return nil, err
	}
	tasks, err := s.Store.ListTasks(ctx, g.ID)
	if err != nil {
		return nil, workStatus(err)
	}
	if !citedBy(tasks, ref) {
		return nil, status.Error(codes.NotFound, "not found")
	}
	data, contentType, err := s.Evidence.Get(ctx, ref)
	if errors.Is(err, evidence.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "the screenshot was cited but is not stored")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &wb.GetEvidenceResponse{Ref: ref, ContentType: contentType, Data: data}, nil
}

// citedBy reports whether a check or a report on one of the tasks cites ref.
func citedBy(tasks []store.WorkTask, ref string) bool {
	for _, t := range tasks {
		if evidence.Cites(t.Report, ref) {
			return true
		}
		for _, ch := range t.Verification.Checks {
			if evidence.Cites(ch.Evidence, ref) {
				return true
			}
		}
	}
	return false
}
