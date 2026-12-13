package api

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
)

// crewActor is the caller as the crew domain sees them.
func (s *Server) crewActor(ctx context.Context) (crew.Actor, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return crew.Actor{}, err
	}
	if s.Crews == nil {
		return crew.Actor{}, status.Error(codes.Unimplemented, "crews are not enabled")
	}
	return actorOf(c, s.has(c, authz.PlatformEngineer), s.has(c, authz.Auditor)), nil
}

func actorOf(c identity.Caller, platform, auditor bool) crew.Actor {
	return crew.Actor{ID: c.ID, Groups: c.Groups, Surface: c.Surface, Platform: platform, Auditor: auditor}
}

func crewStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, crew.ErrPermission):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, crew.ErrInvalid), errors.Is(err, crew.ErrWidens):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, crew.ErrArchived):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, store.ErrConflict):
		return status.Error(codes.AlreadyExists, "a crew with that slug already exists")
	}
	return toStatus(err)
}

var crewRoleToProto = map[crew.Role]wb.CrewRole{crew.Member: wb.CrewRole_CREW_ROLE_MEMBER, crew.Maintainer: wb.CrewRole_CREW_ROLE_MAINTAINER}

var crewRoleFromProto = map[wb.CrewRole]string{wb.CrewRole_CREW_ROLE_MEMBER: store.CrewRoleMember, wb.CrewRole_CREW_ROLE_MAINTAINER: store.CrewRoleMaint}

var memberKindToProto = map[string]wb.CrewMemberKind{store.CrewMemberGroup: wb.CrewMemberKind_CREW_MEMBER_KIND_GROUP,
	store.CrewMemberPerson: wb.CrewMemberKind_CREW_MEMBER_KIND_PERSON}

var memberKindFromProto = map[wb.CrewMemberKind]string{wb.CrewMemberKind_CREW_MEMBER_KIND_GROUP: store.CrewMemberGroup,
	wb.CrewMemberKind_CREW_MEMBER_KIND_PERSON: store.CrewMemberPerson}

var provisionToProto = map[string]wb.CrewProvisionState{store.CrewPending: wb.CrewProvisionState_CREW_PROVISION_STATE_PENDING,
	store.CrewReady: wb.CrewProvisionState_CREW_PROVISION_STATE_READY, store.CrewFailed: wb.CrewProvisionState_CREW_PROVISION_STATE_FAILED}

func kindFromProto(k wb.ActionKind) policy.Kind {
	for pk, wk := range kindToProto {
		if wk == k {
			return pk
		}
	}
	return policy.Kind(enumSuffix(k.String(), "ACTION_KIND_"))
}

func (s *Server) crewOut(ctx context.Context, c store.Crew, role crew.Role) *wb.Crew {
	p := s.people(ctx, c.CreatedBy)
	budget, _ := s.Crews.Budget(ctx, c.ID)
	spent, _ := s.Store.CrewSpentMicros(ctx, c.ID, usage.MonthStart(timeNow()))
	return &wb.Crew{Id: c.ID, Slug: c.Slug, Name: c.Name, Description: c.Description, Namespace: c.Namespace,
		GcpServiceAccount: c.GCPServiceAccount, LitellmKeyRef: c.LiteLLMKeyRef, CreatedBy: p.person(c.CreatedBy),
		CreatedAt: tsp(c.CreatedAt), UpdatedAt: tsp(c.UpdatedAt), Archived: c.Archived, ProvisionState: provisionToProto[c.ProvisionState],
		ProvisionError: c.ProvisionError, CallerRole: crewRoleToProto[role], MonthlyBudgetCents: budget, SpentCentsMtd: spent / 10_000}
}

func (s *Server) membersOut(ctx context.Context, members []store.CrewMember) []*wb.CrewMember {
	var ids []string
	for _, m := range members {
		ids = append(ids, m.Subject, m.AddedBy)
	}
	p := s.people(ctx, ids...)
	out := make([]*wb.CrewMember, 0, len(members))
	for _, m := range members {
		o := &wb.CrewMember{Kind: memberKindToProto[m.Kind], Subject: m.Subject, Role: crewRoleToProto[crew.Role(m.Role)],
			AddedBy: p.person(m.AddedBy), AddedAt: tsp(m.AddedAt)}
		if m.Kind == store.CrewMemberPerson {
			o.Person = p.person(m.Subject)
		}
		out = append(out, o)
	}
	return out
}

func memberIn(m *wb.CrewMember) store.CrewMember {
	return store.CrewMember{Kind: memberKindFromProto[m.GetKind()], Subject: m.GetSubject(), Role: crewRoleFromProto[m.GetRole()]}
}

func grantsOut(grants []store.CrewToolGrant) []*wb.CrewToolGrant {
	out := make([]*wb.CrewToolGrant, 0, len(grants))
	for _, g := range grants {
		out = append(out, &wb.CrewToolGrant{Server: g.Server, Tool: g.Tool})
	}
	return out
}

// CreateCrew implements CrewService.
func (s *Server) CreateCrew(ctx context.Context, req *wb.CreateCrewRequest) (*wb.CreateCrewResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	n := crew.NewCrew{Slug: req.GetSlug(), Name: req.GetName(), Description: req.GetDescription()}
	for _, m := range req.GetMembers() {
		n.Members = append(n.Members, memberIn(m))
	}
	if req.GetTemplate() != "" {
		return s.createFromTemplate(ctx, a, n, req.GetTemplate())
	}
	c, _, err := s.Crews.Create(ctx, a, n)
	if err != nil {
		return nil, crewStatus(err)
	}
	return &wb.CreateCrewResponse{Crew: s.crewOut(ctx, c, crew.Maintainer)}, nil
}

// GetCrew implements CrewService.
func (s *Server) GetCrew(ctx context.Context, req *wb.GetCrewRequest) (*wb.GetCrewResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.Crews.Get(ctx, a, req.GetId())
	if err != nil {
		return nil, crewStatus(err)
	}
	return &wb.GetCrewResponse{Crew: s.crewOut(ctx, v.Crew, v.Role), Members: s.membersOut(ctx, v.Members), Grants: grantsOut(v.Grants)}, nil
}

// ListCrews implements CrewService.
func (s *Server) ListCrews(ctx context.Context, req *wb.ListCrewsRequest) (*wb.ListCrewsResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	pg := page(req.GetPage())
	crews, roles, err := s.Crews.List(ctx, a, req.GetMine(), req.GetIncludeArchived(), pg)
	if err != nil {
		return nil, crewStatus(err)
	}
	out := &wb.ListCrewsResponse{Page: nextPage(pg, len(crews))}
	for _, c := range crews {
		out.Crews = append(out.Crews, s.crewOut(ctx, c, roles[c.ID]))
	}
	return out, nil
}

// UpdateCrew implements CrewService.
func (s *Server) UpdateCrew(ctx context.Context, req *wb.UpdateCrewRequest) (*wb.UpdateCrewResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s.Crews.Update(ctx, a, req.GetId(), req.GetName(), req.GetDescription())
	if err != nil {
		return nil, crewStatus(err)
	}
	role, _ := s.Crews.RoleOf(ctx, a.ID, a.Groups, c.ID)
	return &wb.UpdateCrewResponse{Crew: s.crewOut(ctx, c, role)}, nil
}

// ArchiveCrew implements CrewService.
func (s *Server) ArchiveCrew(ctx context.Context, req *wb.ArchiveCrewRequest) (*wb.ArchiveCrewResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s.Crews.Archive(ctx, a, req.GetId())
	if err != nil {
		return nil, crewStatus(err)
	}
	role, _ := s.Crews.RoleOf(ctx, a.ID, a.Groups, c.ID)
	return &wb.ArchiveCrewResponse{Crew: s.crewOut(ctx, c, role)}, nil
}

// ProvisionCrew implements CrewService.
func (s *Server) ProvisionCrew(ctx context.Context, req *wb.ProvisionCrewRequest) (*wb.ProvisionCrewResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	c, steps, err := s.Crews.Provision(ctx, a, req.GetId())
	if err != nil {
		return nil, crewStatus(err)
	}
	role, _ := s.Crews.RoleOf(ctx, a.ID, a.Groups, c.ID)
	return &wb.ProvisionCrewResponse{Crew: s.crewOut(ctx, c, role), Steps: steps}, nil
}

// AddCrewMember implements CrewService.
func (s *Server) AddCrewMember(ctx context.Context, req *wb.AddCrewMemberRequest) (*wb.AddCrewMemberResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	members, err := s.Crews.AddMember(ctx, a, req.GetCrewId(), memberIn(req.GetMember()))
	if err != nil {
		return nil, crewStatus(err)
	}
	return &wb.AddCrewMemberResponse{Members: s.membersOut(ctx, members)}, nil
}

// RemoveCrewMember implements CrewService.
func (s *Server) RemoveCrewMember(ctx context.Context, req *wb.RemoveCrewMemberRequest) (*wb.RemoveCrewMemberResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	members, err := s.Crews.RemoveMember(ctx, a, req.GetCrewId(), memberKindFromProto[req.GetKind()], req.GetSubject())
	if err != nil {
		return nil, crewStatus(err)
	}
	return &wb.RemoveCrewMemberResponse{Members: s.membersOut(ctx, members)}, nil
}

// SetCrewToolGrants implements CrewService.
func (s *Server) SetCrewToolGrants(ctx context.Context, req *wb.SetCrewToolGrantsRequest) (*wb.SetCrewToolGrantsResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	grants := make([]store.CrewToolGrant, 0, len(req.GetGrants()))
	for _, g := range req.GetGrants() {
		grants = append(grants, store.CrewToolGrant{Server: g.GetServer(), Tool: g.GetTool()})
	}
	got, err := s.Crews.SetGrants(ctx, a, req.GetCrewId(), grants)
	if err != nil {
		return nil, crewStatus(err)
	}
	return &wb.SetCrewToolGrantsResponse{Grants: grantsOut(got)}, nil
}

// SetCrewBudget implements CrewService.
func (s *Server) SetCrewBudget(ctx context.Context, req *wb.SetCrewBudgetRequest) (*wb.SetCrewBudgetResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s.Crews.SetBudget(ctx, a, req.GetCrewId(), req.GetMonthlyCents())
	if err != nil {
		return nil, crewStatus(err)
	}
	role, _ := s.Crews.RoleOf(ctx, a.ID, a.Groups, c.ID)
	return &wb.SetCrewBudgetResponse{Crew: s.crewOut(ctx, c, role)}, nil
}

func (s *Server) ceilingOut(ctx context.Context, c crew.StoredCeiling) *wb.PolicyCeiling {
	out := &wb.PolicyCeiling{DeniedTools: c.Ceiling.DeniedTools, AskEveryCall: c.Ceiling.AskEveryCall, UpdatedAt: tsp(c.UpdatedAt),
		MaxAutonomy: c.Ceiling.Autonomy()}
	if c.UpdatedBy != "" {
		out.UpdatedBy = s.people(ctx, c.UpdatedBy).person(c.UpdatedBy)
	}
	for _, r := range c.Ceiling.ExtraRules {
		out.ExtraRules = append(out.ExtraRules, &wb.CeilingRule{Kind: kindToProto[r.Kind], Tools: r.Tools})
	}
	for _, o := range c.Ceiling.Overrides {
		out.Overrides = append(out.Overrides, &wb.KindOverride{Kind: kindToProto[o.Kind], RequesterMayDecide: o.RequesterMayDecide, ApproverGroups: o.ApproverGroups})
	}
	return out
}

func ceilingIn(p *wb.PolicyCeiling) crew.Ceiling {
	c := crew.Ceiling{DeniedTools: p.GetDeniedTools(), AskEveryCall: p.GetAskEveryCall(), MaxAutonomy: p.GetMaxAutonomy()}
	for _, r := range p.GetExtraRules() {
		c.ExtraRules = append(c.ExtraRules, crew.CeilingRule{Kind: kindFromProto(r.GetKind()), Tools: r.GetTools()})
	}
	for _, o := range p.GetOverrides() {
		c.Overrides = append(c.Overrides, crew.KindOverride{Kind: kindFromProto(o.GetKind()), RequesterMayDecide: o.RequesterMayDecide,
			ApproverGroups: o.GetApproverGroups()})
	}
	return c
}

// GetCrewPolicyCeiling implements CrewService.
func (s *Server) GetCrewPolicyCeiling(ctx context.Context, req *wb.GetCrewPolicyCeilingRequest) (*wb.GetCrewPolicyCeilingResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s.Crews.GetCeiling(ctx, a, req.GetCrewId())
	if err != nil {
		return nil, crewStatus(err)
	}
	return &wb.GetCrewPolicyCeilingResponse{Ceiling: s.ceilingOut(ctx, c)}, nil
}

// SetCrewPolicyCeiling implements CrewService.
func (s *Server) SetCrewPolicyCeiling(ctx context.Context, req *wb.SetCrewPolicyCeilingRequest) (*wb.SetCrewPolicyCeilingResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s.Crews.SetCeiling(ctx, a, req.GetCrewId(), ceilingIn(req.GetCeiling()))
	if err != nil {
		return nil, crewStatus(err)
	}
	return &wb.SetCrewPolicyCeilingResponse{Ceiling: s.ceilingOut(ctx, c)}, nil
}

func (s *Server) crewSessionOut(p people, cs store.CrewSession) *wb.CrewSession {
	return &wb.CrewSession{SessionId: cs.SessionID, CrewId: cs.CrewID, Agent: cs.Agent, Creator: p.person(cs.CreatorID),
		AddedBy: p.person(cs.AddedBy), AddedAt: tsp(cs.AddedAt), ShareToken: cs.ShareToken}
}

// ShareSessionToCrew implements CrewService.
func (s *Server) ShareSessionToCrew(ctx context.Context, req *wb.ShareSessionToCrewRequest) (*wb.ShareSessionToCrewResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	cs, err := s.Crews.ShareSession(ctx, a, req.GetCrewId(), req.GetSessionId(), req.GetShareToken())
	if err != nil {
		return nil, crewStatus(err)
	}
	return &wb.ShareSessionToCrewResponse{Session: s.crewSessionOut(s.people(ctx, cs.CreatorID), cs)}, nil
}

// UnshareSessionFromCrew implements CrewService.
func (s *Server) UnshareSessionFromCrew(ctx context.Context, req *wb.UnshareSessionFromCrewRequest) (*wb.UnshareSessionFromCrewResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.Crews.UnshareSession(ctx, a, req.GetCrewId(), req.GetSessionId()); err != nil {
		return nil, crewStatus(err)
	}
	return &wb.UnshareSessionFromCrewResponse{}, nil
}

// ListCrewSessions implements CrewService.
func (s *Server) ListCrewSessions(ctx context.Context, req *wb.ListCrewSessionsRequest) (*wb.ListCrewSessionsResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	pg := page(req.GetPage())
	list, err := s.Crews.ListSessions(ctx, a, req.GetCrewId(), pg)
	if err != nil {
		return nil, crewStatus(err)
	}
	var ids []string
	for _, cs := range list {
		ids = append(ids, cs.CreatorID, cs.AddedBy)
	}
	p := s.people(ctx, ids...)
	out := &wb.ListCrewSessionsResponse{Page: nextPage(pg, len(list))}
	for _, cs := range list {
		out.Sessions = append(out.Sessions, s.crewSessionOut(p, cs))
	}
	return out, nil
}

// SteerCrewSession implements CrewService.
func (s *Server) SteerCrewSession(ctx context.Context, req *wb.SteerCrewSessionRequest) (*wb.SteerCrewSessionResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.Crews.Steer(ctx, a, req.GetCrewId(), req.GetSessionId(), req.GetTaskId(), req.GetText()); err != nil {
		return nil, crewStatus(err)
	}
	return &wb.SteerCrewSessionResponse{}, nil
}
