package api

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// offer is what Create would make for a target, and whether the caller may
// press it; nil when Create is off or there is nothing a template makes.
func (s *Server) offer(ctx context.Context, t autocreate.Target) *wb.CreateOffer {
	if s.Missing == nil || s.Crews == nil {
		return nil
	}
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil
	}
	p, err := s.Missing.Plan(ctx, a, t)
	if err != nil {
		return nil
	}
	if !p.Allowed && len(p.Bots) == 0 {
		// Nothing to make (it exists, or no template makes it).
		return nil
	}
	return &wb.CreateOffer{Crew: t.Crew, Bot: t.Bot, Rule: t.Rule, NewCrew: p.NewCrew, Bots: p.Bots, CanCreate: p.Allowed, WhyNot: p.Why}
}

// decisionTarget is what a routing decision found missing, if Create can
// make it.
func decisionTarget(d store.RoutingDecision) (autocreate.Target, bool) {
	if d.Code != ingest.CodeCrewMissing && d.Code != ingest.CodeBotMissing {
		return autocreate.Target{}, false
	}
	c := d.MissingCrew
	if c == "" {
		c = d.CrewID
	}
	rule := d.Rule
	switch {
	case strings.HasPrefix(rule, "integration:"):
		rule = "the integration's default bot"
	case strings.HasPrefix(rule, ingest.RuleHandoff):
		rule = "a handoff by " + strings.TrimPrefix(rule, ingest.RuleHandoff)
	case rule == "default":
		rule = "the routing rules' default"
	case rule != "":
		rule = "rule " + rule
	}
	return autocreate.Target{Crew: c, Bot: d.MissingBot, Rule: rule}, c != "" && d.MissingBot != ""
}

func (s *Server) decisionOffer(ctx context.Context, d store.RoutingDecision) *wb.CreateOffer {
	t, ok := decisionTarget(d)
	if !ok {
		return nil
	}
	return s.offer(ctx, t)
}

func missingStatus(err error) error {
	switch {
	case errors.Is(err, autocreate.ErrNoTemplate):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, autocreate.ErrNothing):
		return status.Error(codes.AlreadyExists, err.Error())
	}
	return crewStatus(err)
}

// CreateMissing implements CrewService (P1.24). Who may press Create is the
// autocreate service's to decide, and it decides again here: a new crew is
// for those who may create crews (platform engineers), a missing bot for
// the crew's maintainers and platform engineers.
func (s *Server) CreateMissing(ctx context.Context, req *wb.CreateMissingRequest) (*wb.CreateMissingResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	if s.Missing == nil {
		return nil, status.Error(codes.Unimplemented, "creating missing crews and bots is not set up on this deployment")
	}
	t := autocreate.Target{Crew: strings.TrimSpace(req.GetCrew()), Bot: strings.TrimSpace(req.GetBot()), Rule: strings.TrimSpace(req.GetRule())}
	itemID := req.GetWorkItemId()
	if itemID != "" {
		it, err := s.visibleWorkItem(ctx, c, itemID)
		if err != nil {
			return nil, err
		}
		if it.Status != store.WorkUnrouted {
			return nil, status.Errorf(codes.FailedPrecondition, "work item %s is %s, not waiting for a crew or bot", it.ID, it.Status)
		}
		decisions, err := s.Store.ListRoutingDecisions(ctx, store.RoutingFilter{WorkItemID: it.ID}, store.Page{Size: 1})
		if err != nil {
			return nil, toStatus(err)
		}
		var ok bool
		if len(decisions) > 0 {
			t, ok = decisionTarget(decisions[0])
		}
		if !ok {
			return nil, status.Errorf(codes.FailedPrecondition, "work item %s is not waiting for a crew or bot Create can make", it.ID)
		}
	}
	if t.Crew == "" || t.Bot == "" {
		return nil, status.Error(codes.InvalidArgument, "name the crew and the bot, or the work item")
	}
	res, err := s.Missing.Create(ctx, a, c, t, itemID)
	if err != nil {
		return nil, missingStatus(err)
	}
	role := crew.Maintainer
	if r, err := s.Crews.RoleOf(ctx, a.ID, a.Groups, res.Crew.ID); err == nil {
		role = r
	}
	out := &wb.CreateMissingResponse{Crew: s.crewOut(ctx, res.Crew, role), NewCrew: res.NewCrew, Skipped: res.Skipped, Steps: res.Steps}
	for _, b := range res.Bots {
		out.Bots = append(out.Bots, b.Name)
	}
	if res.Item != nil {
		out.Item = s.people(ctx, res.Item.DirectedBy).workItem(*res.Item)
	}
	return out, nil
}
