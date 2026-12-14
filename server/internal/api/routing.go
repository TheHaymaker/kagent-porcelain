package api

import (
	"cmp"
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// GetRoutingRules implements WorkItemService: the routing rules, read-only
// (P5.5). They change by merge request in Git; this only shows them, with
// what each rule's bot may do. With an integration, the caller must be
// able to see it, and each rule says whether it can match its work.
func (s *Server) GetRoutingRules(ctx context.Context, req *wb.GetRoutingRulesRequest) (*wb.GetRoutingRulesResponse, error) {
	if _, err := s.caller(ctx); err != nil {
		return nil, err
	}
	source, project := "", ""
	if id := req.GetIntegrationId(); id != "" {
		a, err := s.integrationActor(ctx)
		if err != nil {
			return nil, err
		}
		if s.Integrations == nil {
			return nil, status.Error(codes.FailedPrecondition, "integrations are not configured")
		}
		v, err := s.Integrations.Get(ctx, a, id)
		if err != nil {
			return nil, integrationStatus(err)
		}
		source = v.Kind
		if v.Kind == store.IntegrationGitLab {
			project = v.Target
		}
	}
	out := &wb.GetRoutingRulesResponse{File: ingest.CentralRulesFile}
	for _, b := range ingest.BuiltInRules {
		out.BuiltIn = append(out.BuiltIn, &wb.BuiltInRoutingRule{Name: b.Name, Summary: b.Summary, BeforeFile: b.BeforeFile})
	}
	var rules *ingest.Rules
	if s.Ingest != nil {
		rules = s.Ingest.Rules()
	}
	if rules == nil {
		return out, nil
	}
	out.Configured, out.Version = true, rules.Version
	targets := map[[2]string]*wb.RoutingTarget{}
	target := func(crew, bot string) (*wb.RoutingTarget, error) {
		k := [2]string{crew, bot}
		if t, ok := targets[k]; ok {
			return t, nil
		}
		t, err := s.routingTarget(ctx, crew, bot)
		targets[k] = t
		return t, err
	}
	for _, r := range rules.Rules {
		rr := &wb.RoutingRule{Name: r.Name, Match: routingMatch(r.Match), Action: cmp.Or(r.Action, ingest.ActionRoute), Bot: r.Bot, Crew: r.Crew,
			MayApply: source != "" && r.Match.MayApplyTo(source, project)}
		if rr.Action == ingest.ActionRoute {
			t, err := target(r.Crew, r.Bot)
			if err != nil {
				return nil, toStatus(err)
			}
			rr.Target = t
		}
		out.Rules = append(out.Rules, rr)
	}
	def := &wb.RoutingRule{Name: "default", Action: ingest.ActionUnrouted, MayApply: source != ""}
	if d := rules.Default; d != nil {
		def.Action, def.Bot, def.Crew = cmp.Or(d.Action, ingest.ActionUnrouted), d.Bot, d.Crew
		if def.Action == ingest.ActionRoute {
			t, err := target(d.Crew, d.Bot)
			if err != nil {
				return nil, toStatus(err)
			}
			def.Target = t
		}
	}
	out.Default = def
	return out, nil
}

// routingTarget is what a rule's bot may do in the crew the rule names (by
// slug or ID). A crew or bot that does not exist is not found, which is
// not an error: routing offers Create for it.
func (s *Server) routingTarget(ctx context.Context, crewRef, bot string) (*wb.RoutingTarget, error) {
	t := &wb.RoutingTarget{}
	crew, err := s.Store.GetCrew(ctx, crewRef)
	if errors.Is(err, store.ErrNotFound) {
		crew, err = s.Store.GetCrewBySlug(ctx, crewRef)
	}
	if errors.Is(err, store.ErrNotFound) {
		return t, nil
	}
	if err != nil {
		return nil, err
	}
	t.CrewId = crew.ID
	b, err := s.Store.FindBot(ctx, crew.ID, bot)
	if errors.Is(err, store.ErrNotFound) {
		return t, nil
	}
	if err != nil {
		return nil, err
	}
	t.Found, t.BotId, t.BotDisplayName, t.Status = true, b.ID, b.DisplayName, b.Status
	t.Autonomy, t.Handoff, t.MaxRunsPerMergeRequest = b.Autonomy, b.Handoff, int32(b.MaxRunsPerMergeRequest)
	return t, nil
}

func routingMatch(m ingest.Match) []*wb.RoutingMatch {
	var out []*wb.RoutingMatch
	for _, f := range []struct {
		name string
		v    ingest.Values
	}{{"source", m.Source}, {"kind", m.Kind}, {"state", m.State}, {"label", m.Label}, {"component", m.Component},
		{"pipeline", m.Pipeline}, {"alertName", m.AlertName}, {"project", m.Project}} {
		if len(f.v) > 0 {
			out = append(out, &wb.RoutingMatch{Field: f.name, Values: f.v})
		}
	}
	return out
}

// ReplayIntegrationItems implements WorkItemService. Platform engineers
// only, as for ReplayWorkItem.
func (s *Server) ReplayIntegrationItems(ctx context.Context, req *wb.ReplayIntegrationItemsRequest) (*wb.ReplayIntegrationItemsResponse, error) {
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
	r, err := s.Ingest.ReplayIntegration(ctx, c, req.GetIntegrationId(), int(req.GetLimit()), int(req.GetConfirmCount()))
	if err != nil {
		return nil, workItemStatus(err)
	}
	return &wb.ReplayIntegrationItemsResponse{Count: int32(r.Count), Applied: r.Applied, Queued: int32(r.Queued), Done: int32(r.Done),
		Problems: problems(r.Problems)}, nil
}

// DryRunRouting implements WorkItemService: where one item would go under
// the rules in force now (P5.5). It decides as routing does and records
// nothing. Whoever can see the item may run it.
func (s *Server) DryRunRouting(ctx context.Context, req *wb.DryRunRoutingRequest) (*wb.DryRunRoutingResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	it, err := s.visibleWorkItem(ctx, c, req.GetWorkItemId())
	if err != nil {
		return nil, err
	}
	if s.Ingest == nil {
		return nil, status.Error(codes.FailedPrecondition, "work intake is not running on this server")
	}
	run, err := s.Ingest.DryRun(ctx, it)
	if err != nil {
		return nil, toStatus(err)
	}
	d := run.Decision
	rd := routingDecision(store.RoutingDecision{WorkItemID: it.ID, RulesVersion: d.Version, Rule: d.Rule, Outcome: d.Outcome, Bot: d.Bot,
		CrewID: d.Crew, Reason: d.Reason, Code: d.Code, MissingCrew: d.MissingCrew, MissingBot: d.MissingBot})
	rd.DecidedAt = nil
	out := &wb.DryRunRoutingResponse{Decision: rd, RulesFile: ingest.CentralRulesFile, FileRule: run.FileDecision.Rule}
	if run.Rules != nil {
		out.RulesVersion = run.Rules.Version
		if run.Rules.Origin != "" {
			out.RulesFile = run.Rules.Origin
		}
	}
	if d.Rule != run.FileDecision.Rule {
		out.BuiltIn = d.Rule
	}
	for _, ch := range run.Checks {
		out.RuleChecks = append(out.RuleChecks, &wb.DryRunRuleCheck{Name: ch.Name, Matches: ch.Matches, Chosen: ch.Chosen})
	}
	if d.Outcome == store.RouteRouted && d.Bot != "" {
		if out.Target, err = s.routingTarget(ctx, d.Crew, d.Bot); err != nil {
			return nil, toStatus(err)
		}
	}
	last, err := s.Store.ListRoutingDecisions(ctx, store.RoutingFilter{WorkItemID: it.ID}, store.Page{Size: 1})
	if err != nil {
		return nil, toStatus(err)
	}
	if len(last) > 0 {
		l := last[0]
		out.Last = routingDecision(l)
		out.SameAsLast = l.Outcome == d.Outcome && l.Bot == d.Bot && l.CrewID == d.Crew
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
