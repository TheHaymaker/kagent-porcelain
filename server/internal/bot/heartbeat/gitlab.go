package heartbeat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Pipeline is the newest pipeline on a ref.
type Pipeline struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	SHA    string `json:"sha"`
	WebURL string `json:"web_url"`
}

// MergeRequest is an open merge request.
type MergeRequest struct {
	IID       int64  `json:"iid"`
	Title     string `json:"title"`
	SHA       string `json:"sha"`
	UpdatedAt string `json:"updated_at"`
	WebURL    string `json:"web_url"`
}

// GitLab is the part of GitLab's API the watchers read.
type GitLab interface {
	LatestPipeline(ctx context.Context, project, ref string) (Pipeline, bool, error)
	OpenMergeRequests(ctx context.Context, project, targetBranch string) ([]MergeRequest, error)
}

// PipelineWatcher reports when the newest pipeline on a ref reaches a new
// status. With Notify set (e.g. ["failed"]) it reports only those statuses,
// but still tracks every other one so it never reports the same one twice.
type PipelineWatcher struct {
	GitLab  GitLab
	Project string
	Ref     string
	Notify  []string
}

type pipelineState struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
}

// Check implements Watcher.
func (w PipelineWatcher) Check(ctx context.Context, state json.RawMessage) (bool, json.RawMessage, string, error) {
	p, ok, err := w.GitLab.LatestPipeline(ctx, w.Project, w.Ref)
	if err != nil {
		return false, state, "", err
	}
	if !ok {
		return false, state, "", nil
	}
	now := pipelineState{ID: p.ID, Status: p.Status}
	prev, had := decode[pipelineState](state)
	if !had || prev == now {
		return false, encode(now), "", nil
	}
	if len(w.Notify) > 0 && !slices.Contains(w.Notify, p.Status) {
		return false, encode(now), "", nil
	}
	summary := fmt.Sprintf("Pipeline %d on %s %s is now %s (was %s). Commit %s. %s",
		p.ID, w.Project, w.Ref, p.Status, describePrev(prev, p.ID), short(p.SHA), p.WebURL)
	return true, encode(now), summary, nil
}

func describePrev(prev pipelineState, id int64) string {
	if prev.ID != id {
		return fmt.Sprintf("pipeline %d %s", prev.ID, prev.Status)
	}
	return prev.Status
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// MergeRequestWatcher reports merge requests opened or updated since the
// last check. One that closes simply drops out.
type MergeRequestWatcher struct {
	GitLab       GitLab
	Project      string
	TargetBranch string
}

type mrState struct {
	// MRs maps IID to "updated_at sha".
	MRs map[string]string `json:"mrs"`
}

// Check implements Watcher.
func (w MergeRequestWatcher) Check(ctx context.Context, state json.RawMessage) (bool, json.RawMessage, string, error) {
	mrs, err := w.GitLab.OpenMergeRequests(ctx, w.Project, w.TargetBranch)
	if err != nil {
		return false, state, "", err
	}
	now := mrState{MRs: map[string]string{}}
	for _, m := range mrs {
		now.MRs[strconv.FormatInt(m.IID, 10)] = m.UpdatedAt + " " + m.SHA
	}
	prev, had := decode[mrState](state)
	if !had {
		return false, encode(now), "", nil
	}
	sort.Slice(mrs, func(i, j int) bool { return mrs[i].IID < mrs[j].IID })
	var lines []string
	for _, m := range mrs {
		key := strconv.FormatInt(m.IID, 10)
		old, seen := prev.MRs[key]
		switch {
		case !seen:
			lines = append(lines, fmt.Sprintf("!%d opened: %s %s", m.IID, m.Title, m.WebURL))
		case old != now.MRs[key]:
			lines = append(lines, fmt.Sprintf("!%d updated: %s %s", m.IID, m.Title, m.WebURL))
		}
	}
	if len(lines) == 0 {
		return false, encode(now), "", nil
	}
	return true, encode(now), "Merge requests in " + w.Project + ":\n" + strings.Join(lines, "\n"), nil
}

// HTTPDoer sends HTTP requests; *http.Client implements it.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// GitLabClient reads GitLab's REST API with a read-only token the server
// holds. It is deliberately small: two list calls.
type GitLabClient struct {
	BaseURL string // https://gitlab.example.com
	Token   string
	HTTP    HTTPDoer
}

func (c GitLabClient) get(ctx context.Context, path string, q url.Values, out any) error {
	u := strings.TrimRight(c.BaseURL, "/") + "/api/v4" + path + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if c.Token != "" {
		req.Header.Set("PRIVATE-TOKEN", c.Token)
	}
	doer := c.HTTP
	if doer == nil {
		doer = http.DefaultClient
	}
	resp, err := doer.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("gitlab %s: %s", path, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

// LatestPipeline implements GitLab.
func (c GitLabClient) LatestPipeline(ctx context.Context, project, ref string) (Pipeline, bool, error) {
	var out []Pipeline
	q := url.Values{"ref": {ref}, "per_page": {"1"}, "order_by": {"id"}, "sort": {"desc"}}
	if err := c.get(ctx, "/projects/"+url.PathEscape(project)+"/pipelines", q, &out); err != nil {
		return Pipeline{}, false, err
	}
	if len(out) == 0 {
		return Pipeline{}, false, nil
	}
	return out[0], true, nil
}

// OpenMergeRequests implements GitLab.
func (c GitLabClient) OpenMergeRequests(ctx context.Context, project, targetBranch string) ([]MergeRequest, error) {
	var out []MergeRequest
	q := url.Values{"state": {"opened"}, "per_page": {"100"}}
	if targetBranch != "" {
		q.Set("target_branch", targetBranch)
	}
	err := c.get(ctx, "/projects/"+url.PathEscape(project)+"/merge_requests", q, &out)
	return out, err
}
