package api

import (
	"context"
	"strings"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/accesstoken"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/mcptools"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type tokenSession struct{ p auth.Principal }

func (s tokenSession) Principal() auth.Principal { return s.p }

func TestAccessTokensOverAPI(t *testing.T) {
	srv, s, current := newServer(t)
	ctx := context.Background()
	srv.Tokens = &accesstoken.Service{Store: s, Audit: srv.Audit}
	srv.PersonTools = []mcptools.PersonTool{{Name: mcptools.ToolWhoAmI, Title: "Who am I", Scope: store.ScopeRead}}
	_ = s.UpsertPerson(ctx, store.Person{ID: "mallory", DisplayName: "Mallory"})
	if _, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}}); err != nil {
		t.Fatal(err)
	}

	if _, err := srv.ListAccessTokens(ctx, &wb.ListAccessTokensRequest{}); code(err) != codes.Unauthenticated {
		t.Fatalf("%v", err)
	}
	*current = identity.Caller{ID: "alice", Name: "Alice"}
	info, err := srv.GetAccess(ctx, &wb.GetAccessRequest{})
	if err != nil || len(info.Tools) != 1 || info.Tools[0].Scope != wb.AccessScope_ACCESS_SCOPE_READ || info.MaxDays != 90 || len(info.KeyCrews) != 0 {
		t.Fatalf("%v %v", info, err)
	}
	made, err := srv.CreateAccessToken(ctx, &wb.CreateAccessTokenRequest{Kind: wb.AccessTokenKind_ACCESS_TOKEN_KIND_PERSONAL, Name: "laptop",
		Scope: wb.AccessScope_ACCESS_SCOPE_READ, Days: 30})
	if err != nil || !strings.HasPrefix(made.Secret, identity.PersonalTokenPrefix) || made.Token.Status != wb.AccessTokenStatus_ACCESS_TOKEN_STATUS_ACTIVE ||
		made.Token.Person.GetId() != "alice" || !made.Token.CanRevoke {
		t.Fatalf("%v %v", made, err)
	}
	if _, err := srv.CreateAccessToken(ctx, &wb.CreateAccessTokenRequest{Name: "x"}); code(err) != codes.InvalidArgument {
		t.Fatalf("%v", err)
	}
	if _, err := srv.CreateAccessToken(ctx, &wb.CreateAccessTokenRequest{Kind: wb.AccessTokenKind_ACCESS_TOKEN_KIND_CI, Name: "ci",
		Scope: wb.AccessScope_ACCESS_SCOPE_RUN, Crew: "apps"}); code(err) != codes.PermissionDenied {
		t.Fatalf("a member cannot make a CI key: %v", err)
	}

	*current = identity.Caller{ID: "mallory", Name: "Mallory"}
	if info, _ := srv.GetAccess(ctx, &wb.GetAccessRequest{}); len(info.GetKeyCrews()) != 1 || info.KeyCrews[0].Slug != "apps" {
		t.Fatalf("%v", info)
	}
	key, err := srv.CreateAccessToken(ctx, &wb.CreateAccessTokenRequest{Kind: wb.AccessTokenKind_ACCESS_TOKEN_KIND_CI, Name: "ci",
		Scope: wb.AccessScope_ACCESS_SCOPE_RUN, Crew: "apps"})
	if err != nil || key.Token.CrewSlug != "apps" || !strings.HasPrefix(key.Secret, identity.CIKeyPrefix) {
		t.Fatalf("%v %v", key, err)
	}
	if _, err := srv.RevokeAccessToken(ctx, &wb.RevokeAccessTokenRequest{Id: made.Token.Id}); code(err) != codes.NotFound {
		t.Fatalf("alice's own token is not mallory's to revoke: %v", err)
	}

	*current = identity.Caller{ID: "alice", Name: "Alice"}
	list, err := srv.ListAccessTokens(ctx, &wb.ListAccessTokensRequest{})
	if err != nil || len(list.Tokens) != 2 {
		t.Fatalf("her token and her crew's key: %v %v", list, err)
	}
	for _, tok := range list.Tokens {
		if strings.Contains(tok.String(), made.Secret[8:]) || (tok.Kind == wb.AccessTokenKind_ACCESS_TOKEN_KIND_CI && tok.CanRevoke) {
			t.Fatalf("%v", tok)
		}
	}
	if _, err := srv.RevokeAccessToken(ctx, &wb.RevokeAccessTokenRequest{Id: key.Token.Id}); code(err) != codes.PermissionDenied {
		t.Fatalf("%v", err)
	}
	gone, err := srv.RevokeAccessToken(ctx, &wb.RevokeAccessTokenRequest{Id: made.Token.Id})
	if err != nil || gone.Token.Status != wb.AccessTokenStatus_ACCESS_TOKEN_STATUS_REVOKED || gone.Token.RevokedAt == nil {
		t.Fatalf("%v %v", gone, err)
	}

	// Her calls on /mcp, newest first; nobody else's.
	db := audit.StoreRecorder{Store: s}
	for _, tool := range []string{"workbench_whoami", "read_board"} {
		db.Record(ctx, store.AuditEvent{Type: mcptools.EventToolCalled, ActorID: "alice", Surface: "mcp",
			Detail: map[string]any{"tool": tool, "ok": tool != "read_board", "tokenName": "laptop", "tokenKind": store.TokenPersonal}})
	}
	db.Record(ctx, store.AuditEvent{Type: mcptools.EventToolCalled, ActorID: "mallory", Surface: "wb", Detail: map[string]any{"tool": "x", "ok": true}})
	calls, err := srv.ListRecentCalls(ctx, &wb.ListRecentCallsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls.Calls) != 2 || calls.Calls[0].Tool != "read_board" || calls.Calls[0].Ok || calls.Calls[1].TokenName != "laptop" ||
		calls.Calls[1].TokenKind != wb.AccessTokenKind_ACCESS_TOKEN_KIND_PERSONAL || calls.Calls[1].Surface != "mcp" {
		t.Fatalf("%v", calls)
	}
}

// A token works on /mcp only: the API refuses a caller that holds one,
// even for the person's own things, so a token cannot mint another.
func TestAPIRefusesAccessTokens(t *testing.T) {
	srv, s, _ := newServer(t)
	srv.callerFrom = nil
	srv.Tokens = &accesstoken.Service{Store: s, Audit: srv.Audit}
	p := auth.Principal{ID: "alice", Claims: map[string]any{identity.ClaimToken: "tok_1", identity.ClaimTokenScope: store.ScopeRun}}
	ctx := auth.AuthSessionTo(context.Background(), tokenSession{p})
	if _, err := srv.CreateAccessToken(ctx, &wb.CreateAccessTokenRequest{Kind: wb.AccessTokenKind_ACCESS_TOKEN_KIND_PERSONAL, Name: "again",
		Scope: wb.AccessScope_ACCESS_SCOPE_RUN}); code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "/mcp only") {
		t.Fatalf("%v", err)
	}
	if _, err := srv.GetMe(ctx, &wb.GetMeRequest{}); code(err) != codes.PermissionDenied {
		t.Fatalf("%v", err)
	}
	if _, err := srv.ListApps(ctx, &wb.ListAppsRequest{}); code(err) != codes.PermissionDenied {
		t.Fatalf("%v", err)
	}
}
