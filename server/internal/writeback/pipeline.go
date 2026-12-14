package writeback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// A bot's reply that says checks passed is only posted as written when the
// latest GitLab pipeline on the head commit of the merge request it is
// about succeeded (P1.30). Otherwise the claim is struck through and the
// pipeline's real state follows it. The same check runs in gitlab-mcp's
// gitlab_comment_merge_request (tools/internal/gitlab), the other way bots
// comment on merge requests; the claim patterns match.

// checksClaim matches "all checks passed", "checks pass", "pipeline passed",
// "CI is green" and the like, in any case.
var checksClaim = regexp.MustCompile(`(?i)\b(?:` +
	`all\s+(?:the\s+)?(?:ci\s+)?(?:checks|tests|jobs)\s+(?:have\s+|are\s+)?(?:passed|pass|passing|green|succeeded)` +
	`|(?:ci\s+)?checks?\s+(?:have\s+|has\s+|are\s+|is\s+)?(?:passed|pass|passing|green|succeeded)` +
	`|pipelines?\s+(?:has\s+|have\s+|is\s+|are\s+)?(?:passed|succeeded|green|passing)` +
	`|ci\s+(?:is\s+|was\s+|has\s+)?(?:green|passed|passing)` +
	`)\b`)

// ClaimsChecksPassed reports whether text says checks passed.
func ClaimsChecksPassed(text string) bool { return checksClaim.MatchString(text) }

// Pipeline is the latest GitLab pipeline on a merge request's (or a
// branch's) head commit.
type Pipeline struct {
	// MergeRequest is the IID of the merge request it was read for, if any.
	MergeRequest string
	SHA          string
	Found        bool
	ID           int64
	Status       string
	FailedJobs   []string
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// String is the pipeline's state in one phrase, e.g. "GitLab pipeline #12
// on 2c3a18e8: failed (jobs: test)".
func (p Pipeline) String() string {
	on := short(p.SHA)
	if on == "" {
		on = "the head commit"
	}
	if !p.Found {
		return "no GitLab pipeline has run on " + on + " yet"
	}
	s := fmt.Sprintf("GitLab pipeline #%d on %s: %s", p.ID, on, p.Status)
	if len(p.FailedJobs) > 0 {
		s += " (jobs: " + strings.Join(p.FailedJobs, ", ") + ")"
	}
	return s
}

// Succeeded reports whether the pipeline ran and passed.
func (p Pipeline) Succeeded() bool { return p.Found && p.Status == "success" }

// CorrectChecksClaims rewrites the claims that checks passed in text unless
// p succeeded. With lookupErr the pipeline could not be read, and the claim
// is marked unconfirmed. Text without a claim comes back unchanged; nothing
// is ever dropped.
func CorrectChecksClaims(text string, p Pipeline, lookupErr error) string {
	if !ClaimsChecksPassed(text) {
		return text
	}
	var note string
	switch {
	case lookupErr != nil:
		on := short(p.SHA)
		if on == "" {
			on = "the head commit"
		}
		note = "Workbench could not read the GitLab pipeline on " + on + " to confirm this"
	case p.Succeeded():
		return text
	default:
		note = "not so: " + p.String()
	}
	return checksClaim.ReplaceAllStringFunc(text, func(m string) string { return "~~" + m + "~~ **(" + note + ")**" })
}

// PipelineReader is an adapter that can read CI state for a target: GitLab.
// ok is false when the target names no merge request, branch or commit to
// read it for.
type PipelineReader interface {
	HeadPipeline(ctx context.Context, ref map[string]string, text string) (p Pipeline, ok bool, err error)
}

// HeadPipeline reads the pipeline state for a work item's target with the
// credential its replies would post with (the integration's, or the
// server-wide one). ok is false when the source has no CI to read or the
// target names nothing to read it for.
func (w *Writer) HeadPipeline(ctx context.Context, integrationID string, t Target, text string) (Pipeline, bool, error) {
	if w == nil {
		return Pipeline{}, false, nil
	}
	a, ref, _, err := w.adapter(ctx, Message{Target: t, IntegrationID: integrationID})
	if errors.Is(err, ErrNoTarget) {
		return Pipeline{}, false, nil
	}
	if err != nil {
		return Pipeline{}, false, err
	}
	r, ok := a.(PipelineReader)
	if !ok {
		return Pipeline{}, false, nil
	}
	return r.HeadPipeline(ctx, ref, text)
}

// mrMention finds a merge request a reply names: "!12" or a
// …/merge_requests/12 link.
var mrMention = regexp.MustCompile(`(?:^|[\s(\[])!([0-9]+)\b|/-/merge_requests/([0-9]+)\b`)

// HeadPipeline implements PipelineReader. The merge request is the
// target's own, else one the text names, else, for an issue, the open
// merge request from a bot's branch for it (bot/<bot>/<issue>-…). A
// pipeline outside a merge request is read by its commit.
func (g GitLab) HeadPipeline(ctx context.Context, ref map[string]string, text string) (Pipeline, bool, error) {
	project := ref["project"]
	if project == "" {
		return Pipeline{}, false, nil
	}
	base := "/projects/" + url.PathEscape(project)
	iid := ref["mergeRequest"]
	if iid == "" {
		for _, m := range mrMention.FindAllStringSubmatch(text, -1) {
			if iid = m[1] + m[2]; iid != "" {
				break
			}
		}
	}
	if iid == "" && ref["issue"] != "" {
		var mrs []struct {
			IID          int64  `json:"iid"`
			SourceBranch string `json:"source_branch"`
		}
		if err := g.get(ctx, base+"/merge_requests", url.Values{"state": {"opened"}, "per_page": {"100"}}, &mrs); err != nil {
			return Pipeline{}, true, err
		}
		branch := regexp.MustCompile(`^bot/[a-z0-9][a-z0-9-]*/` + regexp.QuoteMeta(ref["issue"]) + `-`)
		for _, mr := range mrs {
			if branch.MatchString(mr.SourceBranch) {
				iid = strconv.FormatInt(mr.IID, 10)
				break
			}
		}
	}
	type apiPipeline struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
		SHA    string `json:"sha"`
	}
	var p Pipeline
	var pl *apiPipeline
	switch {
	case iid != "":
		var mr struct {
			SHA          string       `json:"sha"`
			HeadPipeline *apiPipeline `json:"head_pipeline"`
		}
		if err := g.get(ctx, base+"/merge_requests/"+url.PathEscape(iid), nil, &mr); err != nil {
			return Pipeline{MergeRequest: iid}, true, err
		}
		p = Pipeline{MergeRequest: iid, SHA: mr.SHA}
		if h := mr.HeadPipeline; h != nil && h.ID != 0 && (h.SHA == "" || mr.SHA == "" || h.SHA == mr.SHA) {
			pl = h
		} else {
			var pls []apiPipeline
			if err := g.get(ctx, base+"/merge_requests/"+url.PathEscape(iid)+"/pipelines", url.Values{"per_page": {"20"}}, &pls); err != nil {
				return p, true, err
			}
			for i := range pls {
				if mr.SHA == "" || pls[i].SHA == mr.SHA {
					pl = &pls[i]
					break
				}
			}
		}
	case ref["commit"] != "":
		p = Pipeline{SHA: ref["commit"]}
		var pls []apiPipeline
		if err := g.get(ctx, base+"/pipelines", url.Values{"sha": {ref["commit"]}, "per_page": {"1"}, "order_by": {"id"}, "sort": {"desc"}}, &pls); err != nil {
			return p, true, err
		}
		if len(pls) > 0 {
			pl = &pls[0]
		}
	default:
		return Pipeline{}, false, nil
	}
	if pl == nil {
		return p, true, nil
	}
	p.Found, p.ID, p.Status = true, pl.ID, pl.Status
	if p.SHA == "" {
		p.SHA = pl.SHA
	}
	if p.Succeeded() {
		return p, true, nil
	}
	var jobs []struct {
		Name string `json:"name"`
	}
	if err := g.get(ctx, base+"/pipelines/"+strconv.FormatInt(pl.ID, 10)+"/jobs", url.Values{"scope[]": {"failed"}, "per_page": {"20"}}, &jobs); err == nil {
		for _, j := range jobs {
			p.FailedJobs = append(p.FailedJobs, j.Name)
		}
	}
	return p, true, nil
}

// get reads a GitLab API path (after /api/v4) into out.
func (g GitLab) get(ctx context.Context, path string, q url.Values, out any) error {
	u := strings.TrimRight(g.BaseURL, "/") + "/api/v4" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	tok, err := g.Token()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Private-Token", tok)
	req.Header.Set("Accept", "application/json")
	c := g.Client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("gitlab: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("gitlab: %s", resp.Status)
	}
	return json.Unmarshal(b, out)
}
