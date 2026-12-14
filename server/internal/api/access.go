package api

import (
	"context"
	"errors"
	"sort"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/accesstoken"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/mcptools"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// accessActor is the signed-in caller managing tokens. s.caller refuses a
// caller that itself holds a token, so a token can never make another.
func (s *Server) accessActor(ctx context.Context) (accesstoken.Actor, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return accesstoken.Actor{}, err
	}
	if s.Tokens == nil {
		return accesstoken.Actor{}, status.Error(codes.Unimplemented, "personal tokens are not enabled")
	}
	name := c.Name
	if name == "" {
		name = c.Email
	}
	surface := c.Surface
	if surface == "" {
		surface = "web"
	}
	return accesstoken.Actor{ID: c.ID, Name: name, Groups: c.Groups, Surface: surface, Platform: s.has(c, authz.PlatformEngineer)}, nil
}

func accessStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, accesstoken.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, accesstoken.ErrPermission):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return toStatus(err)
}

var (
	tokenScopeToProto = map[string]wb.AccessScope{store.ScopeRead: wb.AccessScope_ACCESS_SCOPE_READ, store.ScopeRun: wb.AccessScope_ACCESS_SCOPE_RUN}
	tokenKindToProto  = map[string]wb.AccessTokenKind{store.TokenPersonal: wb.AccessTokenKind_ACCESS_TOKEN_KIND_PERSONAL,
		store.TokenCI: wb.AccessTokenKind_ACCESS_TOKEN_KIND_CI}
	tokenStatusToProto = map[string]wb.AccessTokenStatus{"active": wb.AccessTokenStatus_ACCESS_TOKEN_STATUS_ACTIVE,
		"expired": wb.AccessTokenStatus_ACCESS_TOKEN_STATUS_EXPIRED, "revoked": wb.AccessTokenStatus_ACCESS_TOKEN_STATUS_REVOKED}
)

func fromProto[K comparable](m map[string]K, v K) string {
	for k, x := range m {
		if x == v {
			return k
		}
	}
	return ""
}

func (p people) accessToken(v accesstoken.View, now func() string) *wb.AccessToken {
	out := &wb.AccessToken{Id: v.ID, Kind: tokenKindToProto[v.Kind], Name: v.Name, Scope: tokenScopeToProto[v.Scope], Person: p.person(v.PersonID),
		CrewId: v.CrewID, CrewSlug: v.CrewSlug, CrewName: v.CrewName, Hint: v.Hint, CreatedAt: timestamppb.New(v.CreatedAt),
		ExpiresAt: timestamppb.New(v.ExpiresAt), Status: tokenStatusToProto[now()], CanRevoke: v.CanRevoke}
	if v.LastUsedAt != nil {
		out.LastUsedAt = timestamppb.New(*v.LastUsedAt)
	}
	if v.RevokedAt != nil {
		out.RevokedAt = timestamppb.New(*v.RevokedAt)
	}
	return out
}

func (s *Server) accessToken(ctx context.Context, v accesstoken.View) *wb.AccessToken {
	return s.people(ctx, v.PersonID).accessToken(v, func() string { return accesstoken.Status(v.AccessToken, s.Tokens.NowTime()) })
}

// GetAccess implements AccessService.
func (s *Server) GetAccess(ctx context.Context, _ *wb.GetAccessRequest) (*wb.GetAccessResponse, error) {
	a, err := s.accessActor(ctx)
	if err != nil {
		return nil, err
	}
	out := &wb.GetAccessResponse{MaxDays: int32(accesstoken.MaxLifetime.Hours() / 24)}
	for _, t := range s.PersonTools {
		out.Tools = append(out.Tools, &wb.PersonTool{Name: t.Name, Title: t.Title, Description: t.Description, Scope: tokenScopeToProto[t.Scope]})
	}
	crews, err := s.Tokens.KeyCrews(ctx, a)
	if err != nil {
		return nil, accessStatus(err)
	}
	for _, c := range crews {
		out.KeyCrews = append(out.KeyCrews, &wb.CrewRef{Id: c.ID, Slug: c.Slug, Name: c.Name})
	}
	return out, nil
}

// ListAccessTokens implements AccessService.
func (s *Server) ListAccessTokens(ctx context.Context, _ *wb.ListAccessTokensRequest) (*wb.ListAccessTokensResponse, error) {
	a, err := s.accessActor(ctx)
	if err != nil {
		return nil, err
	}
	views, err := s.Tokens.List(ctx, a)
	if err != nil {
		return nil, accessStatus(err)
	}
	ids := make([]string, 0, len(views))
	for _, v := range views {
		ids = append(ids, v.PersonID)
	}
	p := s.people(ctx, ids...)
	out := &wb.ListAccessTokensResponse{}
	for _, v := range views {
		out.Tokens = append(out.Tokens, p.accessToken(v, func() string { return accesstoken.Status(v.AccessToken, s.Tokens.NowTime()) }))
	}
	return out, nil
}

// CreateAccessToken implements AccessService.
func (s *Server) CreateAccessToken(ctx context.Context, req *wb.CreateAccessTokenRequest) (*wb.CreateAccessTokenResponse, error) {
	a, err := s.accessActor(ctx)
	if err != nil {
		return nil, err
	}
	v, secret, err := s.Tokens.Create(ctx, a, accesstoken.Request{Kind: fromProto(tokenKindToProto, req.GetKind()), Name: req.GetName(),
		Scope: fromProto(tokenScopeToProto, req.GetScope()), Crew: req.GetCrew(), Days: int(req.GetDays())})
	if err != nil {
		return nil, accessStatus(err)
	}
	return &wb.CreateAccessTokenResponse{Token: s.accessToken(ctx, v), Secret: secret}, nil
}

// RevokeAccessToken implements AccessService.
func (s *Server) RevokeAccessToken(ctx context.Context, req *wb.RevokeAccessTokenRequest) (*wb.RevokeAccessTokenResponse, error) {
	a, err := s.accessActor(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	v, err := s.Tokens.Revoke(ctx, a, req.GetId())
	if err != nil {
		return nil, accessStatus(err)
	}
	return &wb.RevokeAccessTokenResponse{Token: s.accessToken(ctx, v)}, nil
}

// ListRecentCalls implements AccessService: the caller's own person-facing
// tool calls, from the audit trail.
func (s *Server) ListRecentCalls(ctx context.Context, req *wb.ListRecentCallsRequest) (*wb.ListRecentCallsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = 20
	}
	events, err := s.Store.ListAudit(ctx, store.AuditFilter{ActorID: c.ID, TypePrefix: mcptools.EventToolCalled}, store.Page{Size: min(limit, 100)})
	if err != nil {
		return nil, toStatus(err)
	}
	out := &wb.ListRecentCallsResponse{}
	for _, e := range events {
		call := &wb.RecentCall{Time: timestamppb.New(e.Time), Surface: e.Surface}
		call.Tool, _ = e.Detail["tool"].(string)
		call.TokenName, _ = e.Detail["tokenName"].(string)
		call.Ok, _ = e.Detail["ok"].(bool)
		if k, _ := e.Detail["tokenKind"].(string); k != "" {
			call.TokenKind = tokenKindToProto[k]
		}
		out.Calls = append(out.Calls, call)
	}
	sort.SliceStable(out.Calls, func(i, j int) bool { return out.Calls[i].Time.AsTime().After(out.Calls[j].Time.AsTime()) })
	return out, nil
}

var _ wb.AccessServiceServer = (*Server)(nil)
