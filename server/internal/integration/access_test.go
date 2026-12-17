package integration

import (
	"strings"
	"testing"
)

func TestAccess(t *testing.T) {
	f := newFixture(t)
	const tok = "glpat-access-token-0001"
	gl := newFakeGitLab(t, tok, "g/p")
	v, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/g/p", CrewID: f.crew,
		Credential: &Credential{Token: tok}})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name                  string
		scopes                []string
		access, group, member int
		ok                    bool
		want                  []string
	}{
		{"api and developer", []string{"api"}, 30, 0, 0, true, []string{"Token scopes: api", "Role on g/p: Developer"}},
		{"group maintainer", []string{"api", "read_repository"}, 0, 40, 0, true, []string{"Role on g/p: Maintainer"}},
		{"read only", []string{"read_api"}, 20, 0, 0, false, []string{"bots need api", "Role on g/p: Reporter", "needs Developer"}},
		{"inherited membership", []string{"api"}, 0, 0, 30, true, []string{"Role on g/p: Developer"}},
		{"no role", []string{"api"}, 0, 0, 0, false, []string{"needs at least Reporter"}},
		{"scopes hidden", nil, 30, 0, 0, true, []string{"would not list the token's scopes"}},
	}
	for _, c := range cases {
		gl.mu.Lock()
		gl.scopes, gl.access, gl.group, gl.member = c.scopes, c.access, c.group, c.member
		gl.mu.Unlock()
		r, err := f.svc.Access(ctx, v.ID)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		out := strings.Join(r.Lines(), "\n")
		if r.OK() != c.ok {
			t.Errorf("%s: ok = %v, want %v:\n%s", c.name, r.OK(), c.ok, out)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: missing %q in:\n%s", c.name, w, out)
			}
		}
		if strings.Contains(out, tok) {
			t.Fatalf("%s: token in the report", c.name)
		}
	}

	// A wrong token: the project is not visible.
	gl.mu.Lock()
	gl.token = "other"
	gl.mu.Unlock()
	if r, err := f.svc.Access(ctx, v.ID); err != nil || r.OK() || !strings.Contains(strings.Join(r.Lines(), "\n"), "not visible") {
		t.Fatalf("wrong token: %v %v", r.Lines(), err)
	}
	// No token stored.
	none, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/g/p", CrewID: f.crew})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := f.svc.Access(ctx, none.ID); err != nil || r.OK() {
		t.Fatalf("no token: %v %v", r.Lines(), err)
	}
	// Not GitLab.
	if _, err := f.svc.Access(ctx, "int_nonexistent"); err == nil {
		t.Fatal("unknown integration accepted")
	}
}
