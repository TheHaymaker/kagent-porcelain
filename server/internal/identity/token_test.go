package identity

import (
	"context"
	"errors"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

type fakeTokens map[string]Grant

func (f fakeTokens) VerifyAccessToken(_ context.Context, raw string) (string, Grant, error) {
	g, ok := f[raw]
	if !ok {
		return "", Grant{}, errors.New("unknown")
	}
	return "alice", g, nil
}

// An access token signs in as its person, marked: Workbench's services do
// not see such a caller unless they ask for one by name.
func TestAccessTokenSignsInMarked(t *testing.T) {
	a, err := New([]Issuer{{Kind: Company, URL: company, Audiences: []string{"workbench-web"}}}, staticKeys{}, &fakeLinks{},
		[]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := a.Authenticate(ctx, header("wbp_good"), nil); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("with no token service every access token is refused: %v", err)
	}
	a.Tokens = fakeTokens{
		"wbp_good": {TokenID: "tok_1", Kind: "personal", Name: "laptop", Scope: "read"},
		"wbk_good": {TokenID: "tok_2", Kind: "ci", Name: "pipeline", Scope: "run", CrewID: "crew_1"},
	}
	for _, bad := range []string{"wbp_bad", "wbk_bad", "wbp_"} {
		if _, err := a.Authenticate(ctx, header(bad), nil); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("%s: %v", bad, err)
		}
	}

	s, err := a.Authenticate(ctx, header("wbp_good"), nil)
	if err != nil {
		t.Fatal(err)
	}
	c := FromPrincipal(s.Principal())
	if c.ID != "alice" || c.Email != "alice@example.com" || c.Surface != SurfaceMCP || c.Delegated || c.IsRuntime() ||
		c.Token == nil || *c.Token != (Grant{TokenID: "tok_1", Kind: "personal", Name: "laptop", Scope: "read"}) {
		t.Fatalf("%+v %+v", c, c.Token)
	}
	if !HasToken(s.Principal()) {
		t.Fatal("the principal says a token was used")
	}
	in := auth.AuthSessionTo(ctx, s)
	if got, ok := FromContext(in); ok || got.ID != "" {
		t.Fatalf("FromContext hides a token caller: %+v", got)
	}
	if got, ok := AnyFromContext(in); !ok || got.Token == nil || got.ID != "alice" {
		t.Fatalf("AnyFromContext returns it: %+v", got)
	}

	// wb says so; any other surface a client claims is an MCP client.
	h := header("wbk_good")
	h.Set(SurfaceHeader, SurfaceCLI)
	s, err = a.Authenticate(ctx, h, nil)
	if c := FromPrincipal(s.Principal()); err != nil || c.Surface != SurfaceCLI || c.Token.CrewID != "crew_1" || c.Token.Scope != "run" {
		t.Fatalf("%+v %v", c, err)
	}
	h.Set(SurfaceHeader, "web")
	s, _ = a.Authenticate(ctx, h, nil)
	if c := FromPrincipal(s.Principal()); c.Surface != SurfaceMCP {
		t.Fatalf("a token cannot pass for the web app: %+v", c)
	}
}
