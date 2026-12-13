package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
)

// ListCrewTemplates implements CrewService (P1.25): the crew templates in
// agents/crews/defaults.yaml.
func (s *Server) ListCrewTemplates(ctx context.Context, _ *wb.ListCrewTemplatesRequest) (*wb.ListCrewTemplatesResponse, error) {
	if _, err := s.crewActor(ctx); err != nil {
		return nil, err
	}
	d, err := autocreate.LoadDefaults()
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	out := &wb.ListCrewTemplatesResponse{}
	for _, t := range d.Templates {
		ct := &wb.CrewTemplate{Name: t.Name, Title: t.Title, Description: t.Description}
		for _, b := range t.Bots {
			ct.Bots = append(ct.Bots, b.Name)
		}
		out.Templates = append(out.Templates, ct)
	}
	return out, nil
}

// createFromTemplate is CreateCrew with a crew template: the crew, then
// the template's bots.
func (s *Server) createFromTemplate(ctx context.Context, a crew.Actor, n crew.NewCrew, template string) (*wb.CreateCrewResponse, error) {
	if s.Missing == nil {
		return nil, status.Error(codes.Unimplemented, "crew templates are not set up on this deployment")
	}
	res, err := s.Missing.CreateFromTemplate(ctx, a, n, template)
	if err != nil && res.Crew.ID == "" {
		return nil, crewStatus(err)
	}
	out := &wb.CreateCrewResponse{Crew: s.crewOut(ctx, res.Crew, crew.Maintainer), Skipped: res.Skipped}
	for _, b := range res.Bots {
		out.Bots = append(out.Bots, b.Name)
	}
	if err != nil {
		out.Skipped = append(out.Skipped, err.Error())
	}
	return out, nil
}
