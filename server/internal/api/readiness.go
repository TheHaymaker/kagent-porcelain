package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate"
	"github.com/thehaymaker/kagent-porcelain/server/internal/readiness"
)

var readinessStatusToProto = map[readiness.Status]wb.ReadinessStatus{readiness.Ready: wb.ReadinessStatus_READINESS_STATUS_READY,
	readiness.NeedsYou: wb.ReadinessStatus_READINESS_STATUS_NEEDS_YOU, readiness.Optional: wb.ReadinessStatus_READINESS_STATUS_OPTIONAL}

var readinessKindToProto = map[string]wb.ReadinessKind{readiness.KindIntegration: wb.ReadinessKind_READINESS_KIND_INTEGRATION,
	readiness.KindCrew: wb.ReadinessKind_READINESS_KIND_CREW, readiness.KindBot: wb.ReadinessKind_READINESS_KIND_BOT,
	readiness.KindRules: wb.ReadinessKind_READINESS_KIND_ROUTING_RULES}

// checkOffer is a check's Create offer for the caller, nil when it has none.
func (s *Server) checkOffer(ctx context.Context, c readiness.Check) *wb.CreateOffer {
	if c.Create == nil {
		return nil
	}
	return s.offer(ctx, autocreate.Target{Crew: c.Create.Crew, Bot: c.Create.Bot, Rule: c.Create.Rule})
}

// GetReadiness implements ReadinessService. The caller must be able to see
// the subject, exactly as through its own service: an integration or a
// crew is its crew's and platform engineers'; a bot is everyone's, but its
// crew's checks are shown only to those who may see the crew.
func (s *Server) GetReadiness(ctx context.Context, req *wb.GetReadinessRequest) (*wb.GetReadinessResponse, error) {
	if _, err := s.caller(ctx); err != nil {
		return nil, err
	}
	if s.Readiness == nil {
		return nil, status.Error(codes.Unimplemented, "readiness checks are not set up on this deployment")
	}
	var (
		checks []readiness.Check
		err    error
	)
	switch req.GetKind() {
	case wb.ReadinessKind_READINESS_KIND_INTEGRATION:
		a, aerr := s.integrationActor(ctx)
		if aerr != nil {
			return nil, aerr
		}
		if _, err := s.Integrations.Get(ctx, a, req.GetId()); err != nil {
			return nil, integrationStatus(err)
		}
		checks, err = s.Readiness.Integration(ctx, req.GetId())
	case wb.ReadinessKind_READINESS_KIND_CREW:
		a, aerr := s.crewActor(ctx)
		if aerr != nil {
			return nil, aerr
		}
		if _, err := s.Crews.Get(ctx, a, req.GetId()); err != nil {
			return nil, crewStatus(err)
		}
		checks, err = s.Readiness.Crew(ctx, req.GetId())
	case wb.ReadinessKind_READINESS_KIND_BOT:
		if _, _, perr := s.botPerson(ctx); perr != nil {
			return nil, perr
		}
		b, berr := s.Bots.Get(ctx, req.GetId())
		if berr != nil {
			return nil, botErr(berr)
		}
		checks, err = s.Readiness.Bot(ctx, b.ID, s.seesCrew(ctx, b.CrewID))
	case wb.ReadinessKind_READINESS_KIND_ROUTING_RULES:
		// The rules live in Git and are everyone's to read; Create is
		// still offered only to those who may press it.
		checks, err = s.Readiness.RoutingRules(ctx)
	default:
		return nil, status.Error(codes.InvalidArgument, "kind must be integration, crew, bot or routing rules")
	}
	if err != nil {
		return nil, toStatus(err)
	}
	out := &wb.GetReadinessResponse{Ready: readiness.AllReady(checks)}
	for _, c := range checks {
		out.Checks = append(out.Checks, &wb.ReadinessCheck{Code: c.Code, Status: readinessStatusToProto[c.Status], Message: c.Message,
			Fix: &wb.ReadinessFix{Label: c.Fix.Label, Link: c.Fix.Link}, SubjectKind: readinessKindToProto[c.SubjectKind],
			SubjectId: c.SubjectID, SubjectName: c.SubjectName, Create: s.checkOffer(ctx, c)})
	}
	return out, nil
}

// seesCrew reports whether the caller may see a crew.
func (s *Server) seesCrew(ctx context.Context, crewID string) bool {
	if crewID == "" || s.Crews == nil {
		return false
	}
	a, err := s.crewActor(ctx)
	if err != nil {
		return false
	}
	_, err = s.Crews.Get(ctx, a, crewID)
	return err == nil
}
