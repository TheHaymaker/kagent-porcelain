package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	workbenchv1 "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
)

var laptop = &workbenchv1.AccessToken{Id: "tok_1", Kind: workbenchv1.AccessTokenKind_ACCESS_TOKEN_KIND_PERSONAL, Name: "laptop",
	Scope: workbenchv1.AccessScope_ACCESS_SCOPE_READ, Status: workbenchv1.AccessTokenStatus_ACCESS_TOKEN_STATUS_ACTIVE, Hint: "wbp_abcd",
	ExpiresAt: timestamppb.New(time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC))}

func (f *fakeAPI) ListAccessTokens(context.Context, *workbenchv1.ListAccessTokensRequest) (*workbenchv1.ListAccessTokensResponse, error) {
	return &workbenchv1.ListAccessTokensResponse{Tokens: []*workbenchv1.AccessToken{laptop, {Id: "tok_2",
		Kind: workbenchv1.AccessTokenKind_ACCESS_TOKEN_KIND_CI, Name: "pipeline", Scope: workbenchv1.AccessScope_ACCESS_SCOPE_RUN,
		CrewSlug: "payments", Status: workbenchv1.AccessTokenStatus_ACCESS_TOKEN_STATUS_REVOKED}}}, nil
}

func (f *fakeAPI) CreateAccessToken(_ context.Context, r *workbenchv1.CreateAccessTokenRequest) (*workbenchv1.CreateAccessTokenResponse, error) {
	f.mu.Lock()
	f.tokenReq = r
	f.mu.Unlock()
	if r.GetName() == "" {
		return nil, status.Error(codes.InvalidArgument, "give the token a name")
	}
	return &workbenchv1.CreateAccessTokenResponse{Secret: "wbp_secretsecret", Token: &workbenchv1.AccessToken{Id: "tok_9", Kind: r.GetKind(),
		Name: r.GetName(), Scope: r.GetScope(), CrewSlug: r.GetCrew(), ExpiresAt: laptop.GetExpiresAt()}}, nil
}

func (f *fakeAPI) RevokeAccessToken(_ context.Context, r *workbenchv1.RevokeAccessTokenRequest) (*workbenchv1.RevokeAccessTokenResponse, error) {
	if r.GetId() != laptop.GetId() {
		return nil, status.Error(codes.NotFound, "not found")
	}
	f.mu.Lock()
	f.revoked = r.GetId()
	f.mu.Unlock()
	return &workbenchv1.RevokeAccessTokenResponse{Token: laptop}, nil
}

func (f *fakeAPI) ListCrews(_ context.Context, r *workbenchv1.ListCrewsRequest) (*workbenchv1.ListCrewsResponse, error) {
	if !r.GetMine() {
		return nil, status.Error(codes.InvalidArgument, "wb asks for the caller's own crews")
	}
	return &workbenchv1.ListCrewsResponse{Crews: []*workbenchv1.Crew{{Id: "crew_1", Slug: "payments", Name: "Payments"},
		{Id: "crew_2", Slug: "apps", Name: "Apps"}}}, nil
}

func TestTokens(t *testing.T) {
	forEachTransport(t, func(t *testing.T, env *testEnv) {
		out := env.mustRun("tokens", "list")
		for _, want := range []string{"tok_1", "personal", "laptop", "read", "active", "CI key", "pipeline", "payments", "revoked"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in\n%s", want, out)
			}
		}

		// The secret alone is on stdout; the rest is said on stderr.
		out = env.mustRun("tokens", "create", "--name", "laptop", "--scope", "run", "--days", "30")
		if out != "wbp_secretsecret\n" || !strings.Contains(env.errOut.String(), "only time it is shown") {
			t.Fatalf("stdout %q stderr %q", out, env.errOut.String())
		}
		if r := env.api.tokenReq; r.GetKind() != workbenchv1.AccessTokenKind_ACCESS_TOKEN_KIND_PERSONAL || r.GetName() != "laptop" ||
			r.GetScope() != workbenchv1.AccessScope_ACCESS_SCOPE_RUN || r.GetDays() != 30 || r.GetCrew() != "" {
			t.Fatalf("%v", r)
		}
		env.mustRun("tokens", "create", "--name", "ci", "--ci", "--crew", "payments")
		if r := env.api.tokenReq; r.GetKind() != workbenchv1.AccessTokenKind_ACCESS_TOKEN_KIND_CI || r.GetCrew() != "payments" ||
			r.GetScope() != workbenchv1.AccessScope_ACCESS_SCOPE_READ {
			t.Fatalf("a key is read-only unless asked: %v", r)
		}
		for _, bad := range [][]string{
			{"tokens", "create", "--name", "x", "--scope", "admin"},
			{"tokens", "create", "--name", "x", "--ci"},
			{"tokens", "create", "--name", "x", "--crew", "payments"},
			{"tokens", "revoke"},
		} {
			if _, err := env.run(bad...); err == nil {
				t.Fatalf("wb %s should fail", strings.Join(bad, " "))
			}
		}
		if _, err := env.run("tokens", "create"); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("the server's reason is passed on: %v", err)
		}

		if out := env.mustRun("tokens", "revoke", "tok_1"); !strings.Contains(out, `Revoked "laptop"`) || env.api.revoked != "tok_1" {
			t.Fatalf("%q", out)
		}
		if _, err := env.run("tokens", "revoke", "tok_404"); status.Code(err) != codes.NotFound {
			t.Fatalf("%v", err)
		}
	})
}

// `wb auth login --crew` signs in and remembers one of the person's crews;
// `wb auth` also carries logout, status and token.
func TestAuthLoginWithCrew(t *testing.T) {
	f := newFakeIssuer(t)
	env := newTestEnv(t, transportGRPCWeb, false)
	env.app.http = f.Client()
	env.api.acceptAny = true
	if _, err := env.run("auth", "login", "--server", env.server, "--issuer", f.URL, "--client-id", "wb-cli", "--crew", "nope"); err == nil ||
		!strings.Contains(err.Error(), "your crews: apps, payments") {
		t.Fatalf("a crew that is not theirs is refused, by name: %v", err)
	}
	var s Settings
	if _, err := readJSON(env.app.dir, settingsFile, &s); err != nil || s.Crew != "" {
		t.Fatalf("%+v %v", s, err)
	}
	out := env.mustRun("auth", "login", "--server", env.server, "--issuer", f.URL, "--client-id", "wb-cli", "--crew", "Payments")
	if !strings.Contains(out, "Working in crew payments (Payments) by default.") {
		t.Fatalf("%q", out)
	}
	if _, err := readJSON(env.app.dir, settingsFile, &s); err != nil || s.Crew != "payments" {
		t.Fatalf("%+v %v", s, err)
	}
	// The default crew is where a CI key goes.
	env.mustRun("tokens", "create", "--name", "ci", "--ci")
	if r := env.api.tokenReq; r.GetCrew() != "payments" {
		t.Fatalf("%v", r)
	}
	if out := env.mustRun("auth", "status"); !strings.Contains(out, "Alice <alice@example.com>") {
		t.Fatalf("%q", out)
	}
	if out := env.mustRun("auth", "token"); len(strings.TrimSpace(out)) < 20 {
		t.Fatalf("%q", out)
	}
	env.mustRun("auth", "logout")
	if _, err := env.run("auth", "status"); err == nil {
		t.Fatal("signed out")
	}
}
