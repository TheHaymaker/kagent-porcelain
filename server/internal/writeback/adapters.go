package writeback

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Secret returns a credential. FileSecret reads it on every call, so a
// rotated Kubernetes Secret is picked up without a restart (the tools/
// convention).
type Secret func() (string, error)

// FileSecret reads a secret from a mounted file.
func FileSecret(path string) Secret {
	return func() (string, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		s := strings.TrimSpace(string(b))
		if s == "" {
			return "", fmt.Errorf("%s is empty", path)
		}
		return s, nil
	}
}

func postJSON(ctx context.Context, c *http.Client, u string, h http.Header, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range h {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		msg := string(b)
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return fmt.Errorf("%s: %s", resp.Status, msg)
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// GitLab posts notes through the GitLab REST API v4, with the token in the
// PRIVATE-TOKEN header as gitlab-mcp does. The token needs the api scope on
// the projects bots reply in, and nothing more.
type GitLab struct {
	BaseURL string
	Token   Secret
	Client  *http.Client
}

// Base is the GitLab server the adapter posts to.
func (g GitLab) Base() string { return g.BaseURL }

// Post implements Adapter: a merge request note, an issue note, or a commit
// comment (a pipeline that ran outside a merge request).
func (g GitLab) Post(ctx context.Context, ref map[string]string, text string) (string, error) {
	project := ref["project"]
	if project == "" {
		return "", fmt.Errorf("%w: gitlab needs a project", ErrNoTarget)
	}
	base := strings.TrimRight(g.BaseURL, "/") + "/api/v4/projects/" + url.PathEscape(project)
	var u string
	in := map[string]any{"body": text}
	switch {
	case ref["mergeRequest"] != "":
		u = base + "/merge_requests/" + url.PathEscape(ref["mergeRequest"]) + "/notes"
	case ref["issue"] != "":
		u = base + "/issues/" + url.PathEscape(ref["issue"]) + "/notes"
	case ref["commit"] != "":
		u = base + "/repository/commits/" + url.PathEscape(ref["commit"]) + "/comments"
		in = map[string]any{"note": text}
	default:
		return "", fmt.Errorf("%w: gitlab needs a merge request, issue or commit", ErrNoTarget)
	}
	tok, err := g.Token()
	if err != nil {
		return "", err
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := postJSON(ctx, g.Client, u, http.Header{"Private-Token": {tok}}, in, &out); err != nil {
		return "", fmt.Errorf("gitlab: %w", err)
	}
	if out.ID == 0 {
		return u, nil
	}
	return fmt.Sprintf("%s#note_%d", u, out.ID), nil
}

// Jira posts comments through the Jira Cloud REST API v3 with basic
// authentication (an account's email and API token).
type Jira struct {
	BaseURL string
	Email   string
	Token   Secret
	Client  *http.Client
}

// Base is the Jira site the adapter posts to.
func (j Jira) Base() string { return j.BaseURL }

// Post implements Adapter.
func (j Jira) Post(ctx context.Context, ref map[string]string, text string) (string, error) {
	key := ref["issue"]
	if key == "" {
		return "", fmt.Errorf("%w: jira needs an issue key", ErrNoTarget)
	}
	tok, err := j.Token()
	if err != nil {
		return "", err
	}
	u := strings.TrimRight(j.BaseURL, "/") + "/rest/api/3/issue/" + url.PathEscape(key) + "/comment"
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(j.Email+":"+tok))
	var out struct {
		ID   string `json:"id"`
		Self string `json:"self"`
	}
	if err := postJSON(ctx, j.Client, u, http.Header{"Authorization": {auth}}, map[string]any{"body": adf(text)}, &out); err != nil {
		return "", fmt.Errorf("jira: %w", err)
	}
	return out.Self, nil
}

// adf turns plain text into an Atlassian Document: one paragraph per blank-
// line-separated block, line breaks kept. Markdown is posted as written.
func adf(text string) map[string]any {
	var content []any
	for _, para := range strings.Split(text, "\n\n") {
		var inline []any
		for i, line := range strings.Split(para, "\n") {
			if i > 0 {
				inline = append(inline, map[string]any{"type": "hardBreak"})
			}
			if line != "" {
				inline = append(inline, map[string]any{"type": "text", "text": line})
			}
		}
		if len(inline) > 0 {
			content = append(content, map[string]any{"type": "paragraph", "content": inline})
		}
	}
	return map[string]any{"type": "doc", "version": 1, "content": content}
}

// TeamsReplier sends a reply into a Teams conversation. The messaging layer
// (its Bot Framework transport) implements it; write-back only addresses.
type TeamsReplier interface {
	Reply(ctx context.Context, ref map[string]string, text string) (string, error)
}

// Teams posts thread replies through the messaging layer.
type Teams struct{ Replier TeamsReplier }

// Post implements Adapter.
func (t Teams) Post(ctx context.Context, ref map[string]string, text string) (string, error) {
	if t.Replier == nil {
		return "", errors.New("teams: no messaging transport is configured")
	}
	if ref["conversation"] == "" {
		return "", fmt.Errorf("%w: teams needs a conversation", ErrNoTarget)
	}
	return t.Replier.Reply(ctx, ref, text)
}

// Recorder is an Adapter that keeps what it was given, for tests.
type Recorder struct {
	Posts []RecordedPost
	Err   error
	// BaseURL, when set, is the server it stands for, so a test can use it
	// as a server-wide adapter for an integration's replies (see Binding).
	BaseURL string
}

// Base implements baseURLer.
func (r *Recorder) Base() string { return r.BaseURL }

// RecordedPost is one call to Recorder.Post.
type RecordedPost struct {
	Ref  map[string]string
	Text string
}

// Post implements Adapter.
func (r *Recorder) Post(_ context.Context, ref map[string]string, text string) (string, error) {
	if r.Err != nil {
		return "", r.Err
	}
	r.Posts = append(r.Posts, RecordedPost{Ref: ref, Text: text})
	return fmt.Sprintf("recorded-%d", len(r.Posts)), nil
}
