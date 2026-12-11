package identity

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

// TestPublicMCPRoute pins what ADR 0005's amendment relies on: kagent mounts
// /mcp behind auth.AuthnMiddleware with the same authenticator as the gRPC
// API, so exposing it publicly exposes nothing an unauthenticated caller can
// reach, and a CLI sign-in (an ID token whose audience is the CLI's client
// ID) works there once the issuer lists that client among its audiences.
func TestPublicMCPRoute(t *testing.T) {
	c, m := newSigner(t), newSigner(t)
	a, err := New([]Issuer{
		{Kind: Company, URL: company, Audiences: []string{"workbench-web", "workbench-cli"}},
		{Kind: Linked, URL: ms, Audiences: []string{"api://workbench"}, SubjectClaim: "oid"},
	}, staticKeys{company: c.set, ms: m.set}, &fakeLinks{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	var reached Caller
	mcp := auth.AuthnMiddleware(a)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, _ := auth.AuthSessionFrom(r.Context())
		reached = FromPrincipal(s.Principal())
		w.WriteHeader(http.StatusOK)
	}))
	exp := time.Now().Add(time.Hour).Unix()
	call := func(h http.Header) int {
		reached = Caller{}
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/mcp", nil)
		for k, v := range h {
			req.Header[k] = v
		}
		rec := httptest.NewRecorder()
		mcp.ServeHTTP(rec, req)
		return rec.Code
	}

	for name, h := range map[string]http.Header{
		"no token":        {},
		"not a bearer":    {"Authorization": {"Basic YTpi"}},
		"other audience":  header(c.token(t, map[string]any{"iss": company, "sub": "u", "aud": "someone-else", "exp": exp})),
		"expired":         header(c.token(t, map[string]any{"iss": company, "sub": "u", "aud": "workbench-cli", "exp": time.Now().Add(-time.Hour).Unix()})),
		"unknown issuer":  header(c.token(t, map[string]any{"iss": "https://evil.example", "sub": "u", "aud": "workbench-cli", "exp": exp})),
		"forged internal": {"Authorization": {"Bearer wbi.eyJzdWIiOiJ4IiwiZXhwIjo5OTk5OTk5OTk5fQ.bad"}},
		// A Teams identity nobody linked signs no one in.
		"unlinked teams": header(m.token(t, map[string]any{"iss": ms, "oid": "x", "sub": "x", "aud": "api://workbench", "exp": exp})),
	} {
		if code := call(h); code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, code)
		}
	}

	h := header(c.token(t, map[string]any{"iss": company, "sub": "alice", "aud": "workbench-cli", "exp": exp, "email": "alice@example.com"}))
	h.Set(SurfaceHeader, "mcp")
	if code := call(h); code != http.StatusOK {
		t.Fatalf("CLI token: status %d", code)
	}
	if reached.ID != auth.PrincipalID(company, "alice") || reached.Surface != "mcp" || reached.Delegated {
		t.Fatalf("caller %+v", reached)
	}
}
