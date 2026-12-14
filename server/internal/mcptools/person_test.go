package mcptools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/accesstoken"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// storeLinks answers the authenticator from the people table, as the
// server's own does.
type storeLinks struct{ s *store.Store }

func (l storeLinks) ResolveLink(context.Context, string, string) (string, error) {
	return "", store.ErrNotFound
}

func (l storeLinks) PersonGroups(ctx context.Context, id string) (string, string, []string, error) {
	p, err := l.s.GetPerson(ctx, id)
	return p.Email, p.DisplayName, p.Groups, err
}

func (l storeLinks) Seen(context.Context, string, string, string, []string) {}

// bearer adds a token, and a surface, to every request.
type bearer struct{ token, surface string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	if b.surface != "" {
		r.Header.Set(identity.SurfaceHeader, b.surface)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// mcpFixture serves Workbench's tools the way the server does: behind
// kagent's authentication with Workbench's authenticator, after a tool and
// a middleware of kagent's own.
type mcpFixture struct {
	url     string
	s       *store.Store
	tokens  *accesstoken.Service
	rec     *audit.Memory
	invoked *int
	apps    store.Crew
}

func newMCPFixture(t *testing.T) mcpFixture {
	t.Helper()
	tools, s, _ := setup(t)
	ctx := context.Background()
	for _, p := range []store.Person{{ID: "alice", DisplayName: "Alice", Email: "alice@example.com"}, {ID: "mallory", DisplayName: "Mallory"}} {
		if err := s.UpsertPerson(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	apps, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: crew.Namespace("apps"), CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateCrew(ctx, store.Crew{Slug: "data", Name: "Data", Namespace: crew.Namespace("data"), CreatedBy: "pat"},
		[]store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint}}); err != nil {
		t.Fatal(err)
	}
	rec := &audit.Memory{}
	tools.Audit = rec
	tokens := &accesstoken.Service{Store: s, Audit: rec}
	authn, err := identity.New([]identity.Issuer{{Kind: identity.Company, URL: "https://id.example.com", Audiences: []string{"workbench"}}},
		nil, storeLinks{s}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	authn.Tokens = tokens

	server := mcp.NewServer(&mcp.Implementation{Name: "kagent"}, nil)
	invoked := new(int)
	// kagent's invoke_agent, and its middleware that answers that tool
	// before the handler chain: the gate must come before both.
	mcp.AddTool(server, &mcp.Tool{Name: "invoke_agent"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
		*invoked++
		return nil, struct{}{}, nil
	})
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if call, ok := req.(*mcp.ServerRequest[*mcp.CallToolParamsRaw]); ok && call.Params.Name == "invoke_agent" {
				*invoked++
			}
			return next(ctx, method, req)
		}
	})
	if err := tools.Register(server); err != nil {
		t.Fatal(err)
	}
	// A person-facing tool that changes things, as P5.8's start_bot will.
	addPersonTool(tools, server, store.ScopeRun, &mcp.Tool{Name: "test_run"},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, struct{}, error) {
			_, err := tools.person(ctx, store.ScopeRun)
			return nil, struct{}{}, err
		})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
	srv := httptest.NewServer(auth.AuthnMiddleware(authn)(h))
	t.Cleanup(srv.Close)
	return mcpFixture{url: srv.URL, s: s, tokens: tokens, rec: rec, invoked: invoked, apps: apps}
}

func (f mcpFixture) connect(ctx context.Context, token, surface string) (*mcp.ClientSession, error) {
	return mcp.NewClient(&mcp.Implementation{Name: "a person's agent"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: f.url,
		HTTPClient: &http.Client{Transport: bearer{token, surface}}, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
}

func (f mcpFixture) token(t *testing.T, person string, r accesstoken.Request) (accesstoken.View, string) {
	t.Helper()
	v, secret, err := f.tokens.Create(context.Background(), accesstoken.Actor{ID: person, Name: person, Surface: "web"}, r)
	if err != nil {
		t.Fatal(err)
	}
	return v, secret
}

func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// TestTokenScopeLimitsTools: a token reaches the person-facing tools its
// scope allows and nothing else on /mcp: not the agents' tools, and not
// kagent's.
func TestTokenScopeLimitsTools(t *testing.T) {
	f := newMCPFixture(t)
	ctx := context.Background()
	_, read := f.token(t, "alice", accesstoken.Request{Kind: store.TokenPersonal, Name: "laptop", Scope: store.ScopeRead})
	_, run := f.token(t, "alice", accesstoken.Request{Kind: store.TokenPersonal, Name: "runner", Scope: store.ScopeRun})

	cs, err := f.connect(ctx, read, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := toolNames(t, cs); !slices.Equal(got, []string{ToolListWorkItems, ToolWhoAmI}) {
		t.Fatalf("a read token sees only what it may call: %v", got)
	}
	out, isErr := call(t, cs, ToolWhoAmI, nil)
	tok, _ := out["token"].(map[string]any)
	if isErr || out["personId"] != "alice" || out["email"] != "alice@example.com" || tok["scope"] != "read" || tok["name"] != "laptop" ||
		fmt.Sprint(out["crews"]) != fmt.Sprint([]any{map[string]any{"id": f.apps.ID, "slug": "apps", "name": "Apps", "role": store.CrewRoleMember}}) {
		t.Fatalf("%v", out)
	}
	for tool, want := range map[string]string{
		"test_run":      "needs a token with the run scope",
		ToolShow:        "not available to a personal token",
		ToolRegisterApp: "not available to a personal token",
		"invoke_agent":  "not available to a personal token",
		"no_such_tool":  "not available to a personal token",
	} {
		if out, isErr := call(t, cs, tool, map[string]any{}); !isErr || !strings.Contains(fmt.Sprint(out["error"]), want) {
			t.Fatalf("%s: %v", tool, out)
		}
	}
	if *f.invoked != 0 {
		t.Fatal("the gate runs before kagent's own middleware and tools")
	}
	if _, err := cs.ListPrompts(ctx, nil); err == nil {
		t.Fatal("a token lists tools and calls them, nothing more")
	}

	cs, err = f.connect(ctx, run, identity.SurfaceCLI)
	if err != nil {
		t.Fatal(err)
	}
	if got := toolNames(t, cs); !slices.Equal(got, []string{ToolListWorkItems, "test_run", ToolWhoAmI}) {
		t.Fatalf("%v", got)
	}
	if out, isErr := call(t, cs, "test_run", nil); isErr {
		t.Fatalf("a run token may: %v", out)
	}
	if out, isErr := call(t, cs, "invoke_agent", map[string]any{}); !isErr {
		t.Fatalf("but not kagent's tools: %v", out)
	}

	// Each person-facing call is on the record, with its surface and token.
	var calls []string
	for _, e := range f.rec.Events {
		if e.Type == EventToolCalled {
			calls = append(calls, fmt.Sprintf("%s %s %s %v %v", e.ActorID, e.Surface, e.Detail["tool"], e.Detail["tokenName"], e.Detail["ok"]))
		}
	}
	want := []string{"alice mcp workbench_whoami laptop true", "alice mcp test_run laptop false", "alice wb test_run runner true"}
	for _, w := range want {
		if !slices.Contains(calls, w) {
			t.Fatalf("missing %q in %v", w, calls)
		}
	}
}

// TestRevokedTokenIsRefusedAtOnce: the very next request with a revoked
// token is unauthenticated, on a connection that was working.
func TestRevokedTokenIsRefusedAtOnce(t *testing.T) {
	f := newMCPFixture(t)
	ctx := context.Background()
	v, secret := f.token(t, "alice", accesstoken.Request{Kind: store.TokenPersonal, Name: "laptop", Scope: store.ScopeRead})
	cs, err := f.connect(ctx, secret, "")
	if err != nil {
		t.Fatal(err)
	}
	if out, isErr := call(t, cs, ToolWhoAmI, nil); isErr {
		t.Fatal(out)
	}
	if used, _ := f.s.GetAccessToken(ctx, v.ID); used.LastUsedAt == nil {
		t.Fatal("using a token notes when")
	}
	if _, err := f.tokens.Revoke(ctx, accesstoken.Actor{ID: "alice"}, v.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolWhoAmI}); err == nil {
		t.Fatal("a revoked token is refused on the next request")
	}
	if _, err := f.connect(ctx, secret, ""); err == nil {
		t.Fatal("and cannot connect again")
	}
	for _, bad := range []string{"wbp_notatoken", "wbk_" + secret[4:], "", "not-a-token"} {
		if _, err := f.connect(ctx, bad, ""); err == nil {
			t.Fatalf("%q is no token", bad)
		}
	}
}

// TestCIKeyWorksInOneCrew: a CI key acts as the maintainer who made it, in
// its crew only, and stops working when they stop maintaining it.
func TestCIKeyWorksInOneCrew(t *testing.T) {
	f := newMCPFixture(t)
	ctx := context.Background()
	_, key := f.token(t, "mallory", accesstoken.Request{Kind: store.TokenCI, Name: "pipeline", Scope: store.ScopeRead, Crew: "apps"})
	cs, err := f.connect(ctx, key, "")
	if err != nil {
		t.Fatal(err)
	}
	out, isErr := call(t, cs, ToolWhoAmI, nil)
	crews, _ := out["crews"].([]any)
	if isErr || out["personId"] != "mallory" || len(crews) != 1 || crews[0].(map[string]any)["slug"] != "apps" {
		t.Fatalf("mallory maintains two crews, the key works in one: %v", out)
	}
	if err := f.s.AddCrewMember(ctx, f.apps.ID, store.CrewMember{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMember}); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolWhoAmI}); err == nil {
		t.Fatal("the key stops when its maker no longer maintains the crew")
	}
}

// TestSignedInPeopleAndAgentsKeepTheirTools: the gate changes nothing for
// a signed-in person or an agent runtime, and people's tools are not agents'.
func TestSignedInPeopleAndAgentsKeepTheirTools(t *testing.T) {
	tools, _, _ := setup(t)
	person := connect(t, tools, identity.Caller{ID: "alice", Name: "Alice", Surface: "mcp"})
	if got := toolNames(t, person); !slices.Contains(got, ToolWhoAmI) || !slices.Contains(got, ToolShow) {
		t.Fatalf("a sign-in sees the whole list: %v", got)
	}
	if out, isErr := call(t, person, ToolWhoAmI, nil); isErr || out["personId"] != "alice" || out["token"] != nil {
		t.Fatalf("%v", out)
	}
	agent := connect(t, tools, runtime)
	if out, isErr := call(t, agent, ToolWhoAmI, nil); !isErr || !strings.Contains(fmt.Sprint(out["error"]), "for a person") {
		t.Fatalf("an agent is not a person: %v", out)
	}
	// setup's requester has no email yet: the tool itself answers, not the gate.
	if out, _ := call(t, agent, ToolGetRequester, nil); !strings.Contains(fmt.Sprint(out["error"]), "email address is not known") {
		t.Fatalf("agents keep their tools: %v", out)
	}
}
