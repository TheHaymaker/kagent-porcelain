package api

import (
	"context"
	"slices"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The crew part of the Settings screen (P5.13).

var startRoleToProto = map[string]wb.StartRole{
	crew.StartMembers: wb.StartRole_START_ROLE_MEMBERS, crew.StartMaintainers: wb.StartRole_START_ROLE_MAINTAINERS,
	crew.StartPlatform: wb.StartRole_START_ROLE_PLATFORM,
}

func startRoleFromProto(r wb.StartRole) string {
	for k, v := range startRoleToProto {
		if v == r {
			return k
		}
	}
	return ""
}

// autonomyLevels are the tiles, loosest last.
var autonomyLevels = []struct{ level, title, description string }{
	{store.AutonomySuggest, "Suggest", "Bots comment with what to change; they never touch code."},
	{store.AutonomyDraft, "Draft", "Bots work on their own branch and open draft merge requests for a person to review."},
	{store.AutonomyReady, "Ready", "Bots may also mark their own merge request ready for review. A person still merges."},
}

func (s *Server) crewSettings(ctx context.Context, a crew.Actor, crewID string) (*wb.CrewSettings, error) {
	c, err := s.Crews.GetCeiling(ctx, a, crewID)
	if err != nil {
		return nil, crewStatus(err)
	}
	cr, err := s.Store.GetCrew(ctx, crewID)
	if err != nil {
		return nil, toStatus(err)
	}
	bots, err := s.Store.ListBots(ctx, store.BotFilter{CrewID: crewID}, store.Page{Size: 500})
	if err != nil {
		return nil, toStatus(err)
	}
	limits, err := s.Store.Limits(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	ceiling := c.Ceiling.Autonomy()
	out := &wb.CrewSettings{CrewId: crewID, MaxAutonomy: ceiling, CallerMayEdit: s.Crews.MayManage(ctx, a, crewID), UpdatedAt: tsp(c.UpdatedAt)}
	if c.UpdatedBy != "" {
		out.UpdatedBy = s.people(ctx, c.UpdatedBy).person(c.UpdatedBy)
	}
	for _, l := range autonomyLevels {
		t := &wb.AutonomyTile{Level: l.level, Title: l.title, Description: l.description,
			Allowed: store.AutonomyRank(l.level) <= store.AutonomyRank(ceiling)}
		for _, b := range bots {
			if b.Status != store.BotRetired && b.Autonomy == l.level {
				t.Bots++
			}
		}
		out.Autonomy = append(out.Autonomy, t)
	}
	sp := c.Ceiling.Starts()
	out.StartPolicy = &wb.StartPolicy{SingleItem: startRoleToProto[sp.Single], Bulk: startRoleToProto[sp.Bulk]}
	for _, r := range crew.LockedRules {
		out.LockedRules = append(out.LockedRules, &wb.LockedRule{Id: r.ID, Title: r.Title, Description: r.Description})
	}
	g := &wb.GatewayStatus{Enforced: cr.LiteLLMKeyRef != ""}
	for _, l := range limits {
		if l.Subject == "crew" && l.SubjectID == crewID {
			g.MonthlyBudgetCents = l.MonthlyCents
		}
	}
	switch {
	case !g.Enforced:
		g.Summary = "No model gateway key: the crew's bots' model calls are not metered or capped by its budget."
	case g.MonthlyBudgetCents == 0:
		g.Summary = "The crew's bots call models through the gateway with the crew's key, so every call is metered. No budget is set."
	default:
		g.Summary = "The crew's bots call models through the gateway with the crew's key: every call is metered and stops at the crew's budget."
	}
	out.Gateway = g
	// The organisation's model list with what this crew allows (P0.11).
	allowed := s.Crews.ModelsFor(c.Ceiling)
	for _, name := range s.Crews.OrgModels() {
		m := &wb.ModelChoice{Name: name, Family: crew.ModelFamily(name), Allowed: slices.Contains(allowed, name),
			IsDefault: name == s.Crews.DefaultModel}
		for _, b := range bots {
			if b.Status != store.BotRetired && (b.Model == name || (b.Model == "" && m.IsDefault)) {
				m.Bots++
			}
		}
		out.Models = append(out.Models, m)
	}
	return out, nil
}

// GetCrewSettings implements SettingsService.
func (s *Server) GetCrewSettings(ctx context.Context, req *wb.GetCrewSettingsRequest) (*wb.GetCrewSettingsResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.crewSettings(ctx, a, req.GetCrewId())
	if err != nil {
		return nil, err
	}
	return &wb.GetCrewSettingsResponse{Settings: out}, nil
}

// SetCrewStartPolicy implements SettingsService.
func (s *Server) SetCrewStartPolicy(ctx context.Context, req *wb.SetCrewStartPolicyRequest) (*wb.SetCrewStartPolicyResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	p := req.GetStartPolicy()
	if _, err := s.Crews.SetStartPolicy(ctx, a, req.GetCrewId(), crew.StartPolicy{Single: startRoleFromProto(p.GetSingleItem()),
		Bulk: startRoleFromProto(p.GetBulk())}); err != nil {
		return nil, crewStatus(err)
	}
	out, err := s.crewSettings(ctx, a, req.GetCrewId())
	if err != nil {
		return nil, err
	}
	return &wb.SetCrewStartPolicyResponse{Settings: out}, nil
}

// SetCrewAutonomyCeiling implements SettingsService.
func (s *Server) SetCrewAutonomyCeiling(ctx context.Context, req *wb.SetCrewAutonomyCeilingRequest) (*wb.SetCrewAutonomyCeilingResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.Crews.SetMaxAutonomy(ctx, a, req.GetCrewId(), req.GetMaxAutonomy()); err != nil {
		return nil, crewStatus(err)
	}
	out, err := s.crewSettings(ctx, a, req.GetCrewId())
	if err != nil {
		return nil, err
	}
	return &wb.SetCrewAutonomyCeilingResponse{Settings: out}, nil
}

// SetCrewAllowedModels implements SettingsService.
func (s *Server) SetCrewAllowedModels(ctx context.Context, req *wb.SetCrewAllowedModelsRequest) (*wb.SetCrewAllowedModelsResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.Crews.SetAllowedModels(ctx, a, req.GetCrewId(), req.GetModels()); err != nil {
		return nil, crewStatus(err)
	}
	out, err := s.crewSettings(ctx, a, req.GetCrewId())
	if err != nil {
		return nil, err
	}
	return &wb.SetCrewAllowedModelsResponse{Settings: out}, nil
}
