package integration

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// GitLab access levels, as the API numbers them.
const (
	GitLabGuest      = 10
	GitLabReporter   = 20
	GitLabDeveloper  = 30
	GitLabMaintainer = 40
	GitLabOwner      = 50
)

// GitLabRole names an access level.
func GitLabRole(level int) string {
	switch {
	case level >= GitLabOwner:
		return "Owner"
	case level >= GitLabMaintainer:
		return "Maintainer"
	case level >= GitLabDeveloper:
		return "Developer"
	case level >= GitLabReporter:
		return "Reporter"
	case level >= GitLabGuest:
		return "Guest"
	}
	return "no role"
}

type gitlabAccess struct {
	AccessLevel int `json:"access_level"`
}

// ProjectAccess is the token's role on the project: the higher of its
// project and group membership, as GitLab reports it on the project.
func (g GitLab) ProjectAccess(ctx context.Context, project string) (int, error) {
	var p struct {
		Permissions struct {
			Project *gitlabAccess `json:"project_access"`
			Group   *gitlabAccess `json:"group_access"`
		} `json:"permissions"`
	}
	if err := g.do(ctx, http.MethodGet, projectRef(project), nil, &p); err != nil {
		return 0, err
	}
	level := 0
	for _, a := range []*gitlabAccess{p.Permissions.Project, p.Permissions.Group} {
		if a != nil {
			level = max(level, a.AccessLevel)
		}
	}
	if level > 0 {
		return level, nil
	}
	// GitLab leaves permissions empty for some memberships inherited from a
	// parent group; the member list including inherited members has them.
	var me struct {
		ID int64 `json:"id"`
	}
	if err := g.do(ctx, http.MethodGet, "/user", nil, &me); err != nil {
		return 0, nil
	}
	var m gitlabAccess
	if err := g.do(ctx, http.MethodGet, fmt.Sprintf("%s/members/all/%d", projectRef(project), me.ID), nil, &m); err != nil {
		return 0, nil
	}
	return m.AccessLevel, nil
}

// TokenScopes lists the token's scopes. GitLab answers for personal, group
// and project access tokens alike.
func (g GitLab) TokenScopes(ctx context.Context) ([]string, error) {
	var t struct {
		Scopes []string `json:"scopes"`
	}
	err := g.do(ctx, http.MethodGet, "/personal_access_tokens/self", nil, &t)
	return t.Scopes, err
}

// GitLabTokenSelf is what GitLab says of the token a client holds.
type GitLabTokenSelf struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Scopes    []string `json:"scopes"`
	ExpiresAt string   `json:"expires_at"`
	Active    bool     `json:"active"`
	Revoked   bool     `json:"revoked"`
}

// TokenSelf asks GitLab about the client's own token.
func (g GitLab) TokenSelf(ctx context.Context) (GitLabTokenSelf, error) {
	var t GitLabTokenSelf
	err := g.do(ctx, http.MethodGet, "/personal_access_tokens/self", nil, &t)
	return t, err
}

// RevokeSelf revokes the client's own token.
func (g GitLab) RevokeSelf(ctx context.Context) error {
	return g.do(ctx, http.MethodDelete, "/personal_access_tokens/self", nil, nil)
}

// Access reports what a GitLab integration's stored token may do on its
// project: reading issues needs Reporter; bots that comment and open merge
// requests need the api scope and Developer. It never returns the token. It
// is an operator's check, run from the server itself, so it takes no actor
// and changes nothing.
func (s *Service) Access(ctx context.Context, id string) (TestResult, error) {
	var r TestResult
	i, err := s.Store.GetIntegration(ctx, id)
	if err != nil {
		return r, err
	}
	if i.Kind != KindGitLab {
		return r, fmt.Errorf("%w: integration %s is %s, not GitLab", ErrInvalid, id, label(i.Kind))
	}
	c, ok, err := s.credential(i)
	switch {
	case err != nil:
		r.add(CheckFailed, "The stored credential cannot be read: replace it.")
		return r, nil
	case !ok:
		r.add(CheckFailed, "No token is stored on this integration.")
		return r, nil
	}
	if err := s.Guard.CheckURL(i.BaseURL); err != nil {
		r.add(CheckFailed, "%s", err.Error())
		return r, nil
	}
	g := s.gitlab(i, c)
	p, err := g.Project(ctx, i.Target)
	if err != nil {
		r.add(CheckFailed, "GitLab project %s is not visible to the token: %v", i.Target, err)
		return r, nil
	}
	r.add(CheckPassed, "Project %s is visible", p.PathWithNamespace)

	scopes, err := g.TokenScopes(ctx)
	switch {
	case err != nil:
		r.add(CheckSkipped, "GitLab would not list the token's scopes (%v)", err)
	case slices.Contains(scopes, "api"):
		r.add(CheckPassed, "Token scopes: %s (api: bots can comment and open merge requests)", strings.Join(scopes, ", "))
	case slices.Contains(scopes, "read_api"):
		r.add(CheckFailed, "Token scopes: %s: enough to read issues, but bots need api to comment and open merge requests", strings.Join(scopes, ", "))
	default:
		r.add(CheckFailed, "Token scopes: %s: reading issues needs read_api, and bots need api", strings.Join(scopes, ", "))
	}

	level, err := g.ProjectAccess(ctx, i.Target)
	switch {
	case err != nil:
		r.add(CheckFailed, "GitLab would not say the token's role on %s: %v", p.PathWithNamespace, err)
	case level >= GitLabDeveloper:
		r.add(CheckPassed, "Role on %s: %s (reads issues, comments, pushes branches and opens merge requests)", p.PathWithNamespace, GitLabRole(level))
	case level >= GitLabReporter:
		r.add(CheckFailed, "Role on %s: %s: enough to read issues and comment, but opening merge requests needs Developer", p.PathWithNamespace, GitLabRole(level))
	default:
		r.add(CheckFailed, "Role on %s: %s: reading issues needs at least Reporter on the project or its group", p.PathWithNamespace, GitLabRole(level))
	}
	return r, nil
}
