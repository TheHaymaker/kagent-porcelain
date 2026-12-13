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
		ct.DefaultBot = t.DefaultBot
		for _, b := range t.Bots {
			if b.IfAlertSource {
				ct.IfAlertSource = append(ct.IfAlertSource, b.Name)
				continue
			}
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

// ApplyCrewTemplate implements CrewService (P5.6).
func (s *Server) ApplyCrewTemplate(ctx context.Context, req *wb.ApplyCrewTemplateRequest) (*wb.ApplyCrewTemplateResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	if s.Missing == nil {
		return nil, status.Error(codes.Unimplemented, "crew templates are not set up on this deployment")
	}
	res, err := s.Missing.ApplyTemplate(ctx, a, req.GetCrewId(), req.GetTemplate())
	if err != nil {
		return nil, crewStatus(err)
	}
	role := crew.Maintainer
	if r, err := s.Crews.RoleOf(ctx, a.ID, a.Groups, res.Crew.ID); err == nil {
		role = r
	}
	out := &wb.ApplyCrewTemplateResponse{Crew: s.crewOut(ctx, res.Crew, role), Integrations: res.Integrations, Skipped: res.Skipped}
	for _, b := range res.Bots {
		out.Bots = append(out.Bots, b.Name)
	}
	return out, nil
}
