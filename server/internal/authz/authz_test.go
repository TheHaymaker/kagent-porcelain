package authz

import (
	"context"
	"testing"

	"github.com/kagent-dev/kagent/go/api/authorization"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
)

func principal(groups ...string) auth.Principal {
	g := make([]any, len(groups))
	for i, x := range groups {
		g[i] = x
	}
	return auth.Principal{ID: "p", Claims: map[string]any{"groups": g}}
}

func newAuthz(t *testing.T) *Authorizer {
	a, err := New(Config{PlatformGroups: []string{"platform"}, RequesterGroups: []string{"requesters"},
		AuditorGroups: []string{"audit"}, AgentNamespaces: []string{"workbench"}}, []string{"approvers"})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestRequester(t *testing.T) {
	a := newAuthz(t)
	ctx := context.Background()
	p := principal("requesters")
	allow := []struct {
		v auth.Verb
		r auth.Resource
	}{
		{auth.VerbList, auth.Resource{Type: "Agent", Namespace: "workbench"}},
		{auth.VerbCreate, auth.Resource{Type: "Session", Namespace: "workbench"}},
		{auth.VerbCreate, auth.Resource{Type: "Checkpoint"}},
		{auth.VerbCreate, auth.Resource{Type: "ScheduledRun", Namespace: "workbench"}},
	}
	for _, c := range allow {
		if err := a.Check(ctx, p, c.v, c.r); err != nil {
			t.Errorf("%s %+v: %v", c.v, c.r, err)
		}
	}
	deny := []struct {
		v auth.Verb
		r auth.Resource
	}{
		{auth.VerbCreate, auth.Resource{Type: "Agent", Namespace: "workbench"}},
		{auth.VerbGet, auth.Resource{Type: "Agent", Namespace: "kagent-system"}},
		{auth.VerbCreate, auth.Resource{Type: "Session", Namespace: "platform-agents"}},
		{auth.VerbCreate, auth.Resource{Type: "ToolServer"}},
		{auth.VerbUpdate, auth.Resource{Type: "ModelConfig"}},
		{auth.VerbList, auth.Resource{Type: "SessionAllCreators"}},
		{auth.VerbList, auth.Resource{Type: "SystemNamespaces"}},
		{auth.VerbCreate, auth.Resource{Type: "Sandbox"}},
	}
	for _, c := range deny {
		if err := a.Check(ctx, p, c.v, c.r); err == nil {
			t.Errorf("%s %+v allowed", c.v, c.r)
		}
	}
	if err := a.Check(ctx, principal("marketing"), auth.VerbList, auth.Resource{Type: "Agent", Namespace: "workbench"}); err == nil {
		t.Error("people outside the requester groups must be refused")
	}
	if err := a.Check(ctx, auth.Principal{}, auth.VerbList, auth.Resource{Type: "Agent"}); err == nil {
		t.Error("anonymous principal allowed")
	}
}

func TestPlatformAndAuditor(t *testing.T) {
	a := newAuthz(t)
	ctx := context.Background()
	if err := a.Check(ctx, principal("platform"), auth.VerbCreate, auth.Resource{Type: "ToolServer"}); err != nil {
		t.Error(err)
	}
	if err := a.Check(ctx, principal("audit"), auth.VerbList, auth.Resource{Type: "SessionAllCreators"}); err != nil {
		t.Error(err)
	}
	if err := a.Check(ctx, principal("audit"), auth.VerbCreate, auth.Resource{Type: "Session", Namespace: "workbench"}); err == nil {
		t.Error("auditors are not requesters by default")
	}
}

func TestScope(t *testing.T) {
	a := newAuthz(t)
	ctx := context.Background()
	s, _ := a.Scope(ctx, principal("requesters"), auth.VerbList, "Agent")
	if s.Kind != authorization.ScopeAnyOf || s.AnyOf[0].All[0].Values[0] != "workbench" {
		t.Fatalf("requester agent scope %+v", s)
	}
	s, _ = a.Scope(ctx, principal("platform"), auth.VerbList, "Agent")
	if s.Kind != authorization.ScopeAll {
		t.Fatal("platform sees all")
	}
	s, _ = a.Scope(ctx, principal("requesters"), auth.VerbList, "Harness")
	if s.Kind != authorization.ScopeNone {
		t.Fatal("requesters see no harnesses")
	}
}

func TestRoles(t *testing.T) {
	a := newAuthz(t)
	r := a.Roles([]string{"requesters", "approvers"})
	if !a.Has([]string{"requesters", "approvers"}, Approver) || len(r) != 2 {
		t.Fatalf("roles %v", r)
	}
	open, _ := New(Config{PlatformGroups: []string{"p"}, AgentNamespaces: []string{"w"}}, nil)
	if !open.Has(nil, Requester) {
		t.Fatal("empty requester groups admit everyone signed in")
	}
}

// A caller holding an access token (P5.14) reaches none of kagent's
// resources, whatever the person's groups allow.
func TestAccessTokensReachNothingOfKagents(t *testing.T) {
	a := newAuthz(t)
	ctx := context.Background()
	for _, groups := range [][]string{{"requesters"}, {"platform"}, {"audit"}} {
		p := principal(groups...)
		p.Claims[identity.ClaimToken] = "tok_1"
		for _, r := range []auth.Resource{{Type: "Agent", Namespace: "workbench"}, {Type: "Session", Namespace: "workbench"}, {Type: "SessionAllCreators"}} {
			if err := a.Check(ctx, p, auth.VerbList, r); err == nil {
				t.Errorf("%v may list %s with a token", groups, r.Type)
			}
		}
		if s, _ := a.Scope(ctx, p, auth.VerbList, "Agent"); s.Kind != authorization.ScopeNone {
			t.Errorf("%v: scope %v", groups, s.Kind)
		}
	}
}

// anonymous is a request session with no identity, as an unauthenticated
// caller would present.
type anonymous struct{}

func (anonymous) Principal() auth.Principal { return auth.Principal{} }

// kagent's scheduled-run controller calls as auth.ControlPlaneSession. Those
// calls were denied, so every scheduled run failed with "permission denied"
// on each poll and never finished.
func TestControlPlaneRunsScheduledRuns(t *testing.T) {
	a := newAuthz(t)
	ctx := auth.AuthSessionTo(context.Background(), auth.ControlPlaneSession{})
	p := auth.ControlPlaneSession{}.Principal()
	for _, c := range []struct {
		v auth.Verb
		r auth.Resource
	}{
		{auth.VerbGet, auth.Resource{Type: "Session", Name: "0198c2a1-0000-7000-8000-000000000001"}},
		{auth.VerbCreate, auth.Resource{Type: "Session", Namespace: "crew-e2e"}},
		{auth.VerbUpdate, auth.Resource{Type: "Session", Name: "0198c2a1-0000-7000-8000-000000000001"}},
		{auth.VerbList, auth.Resource{Type: "Session"}},
		{auth.VerbGet, auth.Resource{Type: "Agent", Namespace: "crew-e2e", Name: "builder"}},
		{auth.VerbUpdate, auth.Resource{Type: "ScheduledRun", Namespace: "crew-e2e"}},
	} {
		if err := a.Check(ctx, p, c.v, c.r); err != nil {
			t.Errorf("control plane %s %+v: %v", c.v, c.r, err)
		}
	}
	s, err := a.Scope(ctx, p, auth.VerbList, "Session")
	if err != nil || s.Kind != authorization.ScopeAll {
		t.Errorf("control plane scope = %+v, %v; want all", s, err)
	}
}

// Only kagent's own mark counts: an empty principal on any other session,
// or with no session at all, is still refused, and a person's call is not
// widened by the mark.
func TestEmptyPrincipalIsStillDenied(t *testing.T) {
	a := newAuthz(t)
	r := auth.Resource{Type: "Session", Namespace: "workbench"}
	for name, ctx := range map[string]context.Context{
		"no session":        context.Background(),
		"anonymous session": auth.AuthSessionTo(context.Background(), anonymous{}),
	} {
		if err := a.Check(ctx, auth.Principal{}, auth.VerbGet, r); err == nil {
			t.Errorf("%s: empty principal allowed", name)
		}
		if s, _ := a.Scope(ctx, auth.Principal{}, auth.VerbList, "Session"); s.Kind != authorization.ScopeNone {
			t.Errorf("%s: empty principal scope = %v", name, s.Kind)
		}
	}
	cp := auth.AuthSessionTo(context.Background(), auth.ControlPlaneSession{})
	if err := a.Check(cp, principal("requesters"), auth.VerbCreate, auth.Resource{Type: "ToolServer"}); err == nil {
		t.Error("a person's call was widened by the control-plane mark")
	}
	if err := a.Check(cp, auth.Principal{RuntimeBinding: &auth.RuntimeBinding{SessionID: "s"}}, auth.VerbCreate, auth.Resource{Type: "ToolServer"}); err == nil {
		t.Error("a runtime caller was widened by the control-plane mark")
	}
}
