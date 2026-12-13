package api

import (
	"context"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
)

// DuplicateCrew implements CrewService (P1.27): a new crew with the
// source's bots and settings, and none of its secrets or history. Only
// platform engineers duplicate crews; the autocreate service decides.
func (s *Server) DuplicateCrew(ctx context.Context, req *wb.DuplicateCrewRequest) (*wb.DuplicateCrewResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	if s.Missing == nil {
		return nil, status.Error(codes.Unimplemented, "duplicating crews is not set up on this deployment")
	}
	if strings.TrimSpace(req.GetId()) == "" {
		return nil, status.Error(codes.InvalidArgument, "say which crew to duplicate")
	}
	res, err := s.Missing.Duplicate(ctx, a, req.GetId(), autocreate.Copy{Slug: req.GetSlug(), Name: req.GetName(),
		IncludeMembers: req.GetIncludeMembers()})
	if err != nil {
		return nil, crewStatus(err)
	}
	out := &wb.DuplicateCrewResponse{Crew: s.crewOut(ctx, res.Crew, crew.Maintainer), NotCopied: res.NotCopied, Steps: res.Steps}
	for _, b := range res.Bots {
		out.Bots = append(out.Bots, b.Name)
	}
	for _, ig := range res.Integrations {
		out.Integrations = append(out.Integrations, ig.Name)
	}
	return out, nil
}
