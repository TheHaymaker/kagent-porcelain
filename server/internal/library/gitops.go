package library

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
)

// GitOps changes a crew's GitOps repository only through merge requests.
// Workbench never applies manifests to the cluster itself: a person reviews
// and merges, and the crew's GitOps sync applies them.
type GitOps interface {
	CreateBranch(ctx context.Context, branch string) error
	// Commit writes files (path → content) to the branch in one commit,
	// creating or replacing each.
	Commit(ctx context.Context, branch, message string, files map[string]string) error
	// OpenMergeRequest opens a merge request from branch into the target
	// branch and returns its web URL.
	OpenMergeRequest(ctx context.Context, branch, title, description string) (string, error)
}

// MemoryGitOps records branches, commits and merge requests, for tests and
// development.
type MemoryGitOps struct {
	mu            sync.Mutex
	Branches      map[string]map[string]string // branch → path → content
	MergeRequests []MemoryMergeRequest
	Fail          error
}

// MemoryMergeRequest is one opened merge request.
type MemoryMergeRequest struct {
	Branch, Title, Description, URL string
}

// CreateBranch implements GitOps.
func (m *MemoryGitOps) CreateBranch(_ context.Context, branch string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	if m.Branches == nil {
		m.Branches = map[string]map[string]string{}
	}
	if _, ok := m.Branches[branch]; ok {
		return fmt.Errorf("branch %s exists", branch)
	}
	m.Branches[branch] = map[string]string{}
	return nil
}

// Commit implements GitOps.
func (m *MemoryGitOps) Commit(_ context.Context, branch, _ string, files map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.Branches[branch]
	if !ok {
		return fmt.Errorf("no branch %s", branch)
	}
	for p, c := range files {
		b[p] = c
	}
	return nil
}

// OpenMergeRequest implements GitOps.
func (m *MemoryGitOps) OpenMergeRequest(_ context.Context, branch, title, description string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u := fmt.Sprintf("https://gitlab.example.com/crews/gitops/-/merge_requests/%d", len(m.MergeRequests)+1)
	m.MergeRequests = append(m.MergeRequests, MemoryMergeRequest{Branch: branch, Title: title, Description: description, URL: u})
	return u, nil
}

// GitLab is GitOps over GitLab's REST API (v4), with a project access token
// that may push branches and open merge requests but not merge them.
type GitLab struct {
	// BaseURL is GitLab's address, e.g. https://gitlab.example.com.
	BaseURL string
	// Project is the GitOps project's ID or full path.
	Project string
	// TargetBranch is where merge requests go (default main).
	TargetBranch string
	Token        []byte
	Client       *http.Client
}

func (g *GitLab) target() string {
	if g.TargetBranch == "" {
		return "main"
	}
	return g.TargetBranch
}

func (g *GitLab) api(p string) string {
	return strings.TrimSuffix(g.BaseURL, "/") + "/api/v4/projects/" + url.PathEscape(g.Project) + p
}

func (g *GitLab) call(ctx context.Context, method, u string, body any, out any) (int, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, r)
	if err != nil {
		return 0, err
	}
	req.Header.Set("PRIVATE-TOKEN", string(g.Token))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c := g.Client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("gitlab %s %s: %s: %s", method, req.URL.Path, resp.Status, strings.TrimSpace(string(raw)))
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, fmt.Errorf("gitlab %s: %w", req.URL.Path, err)
		}
	}
	return resp.StatusCode, nil
}

// CreateBranch implements GitOps.
func (g *GitLab) CreateBranch(ctx context.Context, branch string) error {
	q := url.Values{"branch": {branch}, "ref": {g.target()}}
	_, err := g.call(ctx, http.MethodPost, g.api("/repository/branches?"+q.Encode()), nil, nil)
	return err
}

// Commit implements GitOps. GitLab needs to know whether each file is new,
// so each is looked up on the branch first.
func (g *GitLab) Commit(ctx context.Context, branch, message string, files map[string]string) error {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	actions := make([]map[string]string, 0, len(paths))
	for _, p := range paths {
		action := "create"
		status, err := g.call(ctx, http.MethodHead, g.api("/repository/files/"+url.PathEscape(p)+"?ref="+url.QueryEscape(branch)), nil, nil)
		switch {
		case err == nil:
			action = "update"
		case status != http.StatusNotFound:
			return err
		}
		actions = append(actions, map[string]string{"action": action, "file_path": p, "content": files[p]})
	}
	_, err := g.call(ctx, http.MethodPost, g.api("/repository/commits"), map[string]any{
		"branch": branch, "commit_message": message, "actions": actions,
	}, nil)
	return err
}

// OpenMergeRequest implements GitOps.
func (g *GitLab) OpenMergeRequest(ctx context.Context, branch, title, description string) (string, error) {
	var out struct {
		WebURL string `json:"web_url"`
	}
	_, err := g.call(ctx, http.MethodPost, g.api("/merge_requests"), map[string]any{
		"source_branch": branch, "target_branch": g.target(), "title": title, "description": description,
		"remove_source_branch": true,
	}, &out)
	if err == nil && out.WebURL == "" {
		err = fmt.Errorf("gitlab: merge request has no web_url")
	}
	return out.WebURL, err
}
