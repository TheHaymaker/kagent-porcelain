package integration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
)

// SourceError is a refusal from GitLab or Jira, kept short for a person.
type SourceError struct {
	Status  int
	Message string
}

func (e *SourceError) Error() string {
	switch e.Status {
	case http.StatusUnauthorized:
		return "the credential was not accepted (401)"
	case http.StatusForbidden:
		return "the credential is not allowed to do this (403)" + suffix(e.Message)
	case http.StatusNotFound:
		return "not found, or not visible to the credential (404)"
	}
	return fmt.Sprintf("the source answered %d%s", e.Status, suffix(e.Message))
}

func suffix(m string) string {
	if m == "" {
		return ""
	}
	return ": " + m
}

// call sends a JSON request and decodes a JSON answer into out (when not nil).
func call(ctx context.Context, c *http.Client, method, u string, header http.Header, in, out any) error {
	_, err := send(ctx, c, method, u, header, in, out)
	return err
}

// send is call that also returns the answer's headers (GitLab pages with them).
func send(ctx context.Context, c *http.Client, method, u string, header http.Header, in, out any) (http.Header, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return resp.Header, &SourceError{Status: resp.StatusCode, Message: errorMessage(b)}
	}
	if out != nil && len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, out); err != nil {
			return resp.Header, fmt.Errorf("unreadable answer from the source: %w", err)
		}
	}
	return resp.Header, nil
}

// errorMessage pulls a short message out of a GitLab or Jira error body.
func errorMessage(b []byte) string {
	var e struct {
		Message       any      `json:"message"`
		Error         string   `json:"error"`
		ErrorMessages []string `json:"errorMessages"`
	}
	if json.Unmarshal(b, &e) != nil {
		return ""
	}
	var m string
	switch {
	case e.Message != nil:
		if s, ok := e.Message.(string); ok {
			m = s
		} else {
			mb, _ := json.Marshal(e.Message)
			m = string(mb)
		}
	case e.Error != "":
		m = e.Error
	case len(e.ErrorMessages) > 0:
		m = strings.Join(e.ErrorMessages, "; ")
	}
	if r := []rune(m); len(r) > 200 {
		m = string(r[:199]) + "…"
	}
	return m
}

// GitLab is the part of GitLab's REST API integrations use, with a project,
// group or personal access token, sent as PRIVATE-TOKEN (GitLab accepts all
// three there, whatever their prefix). Without a token it reads anonymously,
// which GitLab allows for a public project.
type GitLab struct {
	BaseURL string
	Token   string
	// Bearer sends Token as an OAuth access token (Authorization: Bearer),
	// for the person's own sign-in during setup (ADR 0022).
	Bearer bool
	HTTP   *http.Client
}

// GitLabProject is a project as the API returns it.
type GitLabProject struct {
	ID                int64  `json:"id"`
	PathWithNamespace string `json:"path_with_namespace"`
	WebURL            string `json:"web_url"`
	DefaultBranch     string `json:"default_branch"`
}

func (g GitLab) url(p string) string {
	return strings.TrimRight(g.BaseURL, "/") + "/api/v4" + p
}

func (g GitLab) header() http.Header {
	if g.Token == "" {
		return http.Header{}
	}
	if g.Bearer {
		return http.Header{"Authorization": {"Bearer " + g.Token}}
	}
	return http.Header{"Private-Token": {g.Token}}
}

func (g GitLab) do(ctx context.Context, method, p string, in, out any) error {
	return call(ctx, g.HTTP, method, g.url(p), g.header(), in, out)
}

func projectRef(project string) string { return "/projects/" + url.PathEscape(project) }

// Project checks the project is visible to the token.
func (g GitLab) Project(ctx context.Context, project string) (GitLabProject, error) {
	var p GitLabProject
	err := g.do(ctx, http.MethodGet, projectRef(project), nil, &p)
	return p, err
}

// GitLabFile is a file's content at a ref, and the last commit that
// changed it there.
type GitLabFile struct {
	Content      []byte
	LastCommitID string
}

// File reads one file at a ref (a branch, tag or commit). A file or ref
// that does not exist is a SourceError with status 404.
func (g GitLab) File(ctx context.Context, project, filePath, ref string) (GitLabFile, error) {
	var out struct {
		Content      string `json:"content"`
		Encoding     string `json:"encoding"`
		LastCommitID string `json:"last_commit_id"`
	}
	q := url.Values{"ref": {ref}}
	if err := g.do(ctx, http.MethodGet, projectRef(project)+"/repository/files/"+url.PathEscape(filePath)+"?"+q.Encode(), nil, &out); err != nil {
		return GitLabFile{}, err
	}
	f := GitLabFile{Content: []byte(out.Content), LastCommitID: out.LastCommitID}
	if out.Encoding == "base64" {
		b, err := base64.StdEncoding.DecodeString(out.Content)
		if err != nil {
			return GitLabFile{}, fmt.Errorf("unreadable file content from GitLab: %w", err)
		}
		f.Content = b
	}
	return f, nil
}

// GitLabIssue is an issue as the API lists it.
type GitLabIssue struct {
	IID          int64    `json:"iid"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	State        string   `json:"state"`
	Confidential bool     `json:"confidential"`
	Labels       []string `json:"labels"`
	WebURL       string   `json:"web_url"`
	UpdatedAt    string   `json:"updated_at"`
	Author       struct {
		Username string `json:"username"`
		Name     string `json:"name"`
	} `json:"author"`
}

// CommentAuthor asks GitLab who wrote a merge request comment, and the
// public email that user shows (N1). The merge request and note are read in
// the integration's own project, so a comment elsewhere is not found.
func (g GitLab) CommentAuthor(ctx context.Context, project, mergeRequest, note string) (ingest.CommentAuthor, error) {
	if strings.Trim(mergeRequest, "0123456789") != "" || strings.Trim(note, "0123456789") != "" || mergeRequest == "" || note == "" {
		return ingest.CommentAuthor{}, fmt.Errorf("not a merge request comment: !%s note %s", mergeRequest, note)
	}
	var n struct {
		Author struct {
			ID       int64  `json:"id"`
			Username string `json:"username"`
		} `json:"author"`
	}
	if err := g.do(ctx, http.MethodGet, projectRef(project)+"/merge_requests/"+mergeRequest+"/notes/"+note, nil, &n); err != nil {
		return ingest.CommentAuthor{}, err
	}
	if n.Author.ID == 0 || n.Author.Username == "" {
		return ingest.CommentAuthor{}, fmt.Errorf("GitLab named no author for note %s", note)
	}
	var u struct {
		Username    string `json:"username"`
		PublicEmail string `json:"public_email"`
	}
	if err := g.do(ctx, http.MethodGet, "/users/"+strconv.FormatInt(n.Author.ID, 10), nil, &u); err != nil {
		return ingest.CommentAuthor{}, err
	}
	return ingest.CommentAuthor{Username: n.Author.Username, PublicEmail: strings.TrimSpace(u.PublicEmail)}, nil
}

// gitlabPageSize is the most GitLab lists on one page.
const gitlabPageSize = 100

// OpenIssues lists a project's open issues, oldest first, up to limit.
// capped says GitLab had more (it reads on until it sees one more than
// limit, or the end). The issues API lists issues only, never merge
// requests.
func (g GitLab) OpenIssues(ctx context.Context, project string, limit int) (issues []GitLabIssue, capped bool, err error) {
	for page := 1; ; {
		q := url.Values{"state": {"opened"}, "order_by": {"created_at"}, "sort": {"asc"}, "per_page": {strconv.Itoa(gitlabPageSize)},
			"page": {strconv.Itoa(page)}}
		var got []GitLabIssue
		h, err := send(ctx, g.HTTP, http.MethodGet, g.url(projectRef(project)+"/issues?"+q.Encode()), g.header(), nil, &got)
		if err != nil {
			return nil, false, err
		}
		issues = append(issues, got...)
		// X-Next-Page is empty on the last page; without the header, a
		// full page may have a next one.
		next, ok := h["X-Next-Page"]
		more := len(got) == gitlabPageSize
		if ok {
			more = len(next) > 0 && next[0] != ""
		}
		if len(issues) > limit {
			return issues[:limit], true, nil
		}
		if !more || len(got) == 0 {
			return issues, false, nil
		}
		page++
	}
}

type gitlabHook struct {
	URL                 string `json:"url"`
	Token               string `json:"token"`
	PipelineEvents      bool   `json:"pipeline_events"`
	MergeRequestsEvents bool   `json:"merge_requests_events"`
	IssuesEvents        bool   `json:"issues_events"`
	// NoteEvents brings comments in: a person's comment on a bot's own
	// merge request wakes that bot (P1.28).
	NoteEvents            bool `json:"note_events"`
	PushEvents            bool `json:"push_events"`
	EnableSSLVerification bool `json:"enable_ssl_verification"`
}

func newGitLabHook(hookURL, secret string) gitlabHook {
	return gitlabHook{URL: hookURL, Token: secret, PipelineEvents: true, MergeRequestsEvents: true, IssuesEvents: true,
		NoteEvents: true, EnableSSLVerification: true}
}

// AddHook adds a project webhook for pipeline, merge request, issue and
// comment (note) events and returns its ID.
func (g GitLab) AddHook(ctx context.Context, project, hookURL, secret string) (string, error) {
	var out struct {
		ID int64 `json:"id"`
	}
	if err := g.do(ctx, http.MethodPost, projectRef(project)+"/hooks", newGitLabHook(hookURL, secret), &out); err != nil {
		return "", err
	}
	if out.ID == 0 {
		return "", fmt.Errorf("GitLab did not say which webhook it added")
	}
	return strconv.FormatInt(out.ID, 10), nil
}

// UpdateHook points a webhook at a new address and secret.
func (g GitLab) UpdateHook(ctx context.Context, project, hookID, hookURL, secret string) error {
	return g.do(ctx, http.MethodPut, projectRef(project)+"/hooks/"+url.PathEscape(hookID), newGitLabHook(hookURL, secret), nil)
}

// DeleteHook removes a webhook; one already gone is not an error.
func (g GitLab) DeleteHook(ctx context.Context, project, hookID string) error {
	err := g.do(ctx, http.MethodDelete, projectRef(project)+"/hooks/"+url.PathEscape(hookID), nil, nil)
	if se, ok := err.(*SourceError); ok && se.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// TestHook asks GitLab to send a test pipeline event to the webhook.
func (g GitLab) TestHook(ctx context.Context, project, hookID string) error {
	return g.do(ctx, http.MethodPost, projectRef(project)+"/hooks/"+url.PathEscape(hookID)+"/test/pipeline_events", nil, nil)
}

// Jira is the part of Jira's REST API integrations use. Username set means
// Jira Cloud basic authentication (email and API token); empty means a Data
// Center personal access token (Bearer).
type Jira struct {
	BaseURL  string
	Username string
	Token    string
	// Cloud selects the Cloud search API.
	Cloud bool
	HTTP  *http.Client
}

func (j Jira) header() http.Header {
	if j.Username != "" {
		return http.Header{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte(j.Username+":"+j.Token))}}
	}
	return http.Header{"Authorization": {"Bearer " + j.Token}}
}

func (j Jira) do(ctx context.Context, method, p string, in, out any) error {
	return call(ctx, j.HTTP, method, strings.TrimRight(j.BaseURL, "/")+p, j.header(), in, out)
}

// Myself returns who the credential signs in as.
func (j Jira) Myself(ctx context.Context) (string, error) {
	var me struct {
		DisplayName  string `json:"displayName"`
		EmailAddress string `json:"emailAddress"`
		Name         string `json:"name"`
	}
	if err := j.do(ctx, http.MethodGet, "/rest/api/2/myself", nil, &me); err != nil {
		return "", err
	}
	for _, s := range []string{me.DisplayName, me.EmailAddress, me.Name} {
		if s != "" {
			return s, nil
		}
	}
	return "an unnamed account", nil
}

// Project checks a project is visible and returns its name.
func (j Jira) Project(ctx context.Context, key string) (string, error) {
	var p struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	}
	if err := j.do(ctx, http.MethodGet, "/rest/api/2/project/"+url.PathEscape(key), nil, &p); err != nil {
		return "", err
	}
	return p.Name, nil
}

// JiraEvents are what an integration's Jira webhook sends.
var JiraEvents = []string{"jira:issue_created", "jira:issue_updated", "jira:issue_deleted"}

type jiraWebhook struct {
	Name        string            `json:"name"`
	URL         string            `json:"url"`
	Events      []string          `json:"events"`
	Filters     map[string]string `json:"filters"`
	ExcludeBody bool              `json:"excludeBody"`
	Secret      string            `json:"secret"`
}

func newJiraWebhook(name, hookURL, key, secret string) jiraWebhook {
	return jiraWebhook{Name: name, URL: hookURL, Events: JiraEvents, Secret: secret,
		Filters: map[string]string{"issue-related-events-section": ProjectJQL(key)}}
}

// ProjectJQL selects a project's issues.
func ProjectJQL(key string) string { return "project = " + key }

// CreateWebhook adds a webhook (Jira administrators only) and returns its ID.
func (j Jira) CreateWebhook(ctx context.Context, name, hookURL, key, secret string) (string, error) {
	var out struct {
		Self string `json:"self"`
	}
	if err := j.do(ctx, http.MethodPost, "/rest/webhooks/1.0/webhook", newJiraWebhook(name, hookURL, key, secret), &out); err != nil {
		return "", err
	}
	id := path.Base(strings.TrimRight(out.Self, "/"))
	if out.Self == "" || id == "" || id == "." || id == "/" {
		return "", fmt.Errorf("Jira did not say which webhook it added")
	}
	return id, nil
}

// UpdateWebhook points a webhook at a new address and secret.
func (j Jira) UpdateWebhook(ctx context.Context, id, name, hookURL, key, secret string) error {
	return j.do(ctx, http.MethodPut, "/rest/webhooks/1.0/webhook/"+url.PathEscape(id), newJiraWebhook(name, hookURL, key, secret), nil)
}

// DeleteWebhook removes a webhook; one already gone is not an error.
func (j Jira) DeleteWebhook(ctx context.Context, id string) error {
	err := j.do(ctx, http.MethodDelete, "/rest/webhooks/1.0/webhook/"+url.PathEscape(id), nil, nil)
	if se, ok := err.(*SourceError); ok && se.Status == http.StatusNotFound {
		return nil
	}
	return err
}

const jiraSearchFields = "summary,description,labels,components,project,reporter,updated,status,issuetype"

// SearchIssues implements ingest.JiraSearcher, for the missed-event poll:
// Cloud's /rest/api/3/search/jql (page tokens), Data Center's
// /rest/api/2/search (offsets).
func (j Jira) SearchIssues(ctx context.Context, jql, pageToken string) ([]ingest.JiraIssue, string, error) {
	q := url.Values{"jql": {jql}, "fields": {jiraSearchFields}, "maxResults": {"100"}}
	if j.Cloud {
		if pageToken != "" {
			q.Set("nextPageToken", pageToken)
		}
		var out struct {
			Issues        []ingest.JiraIssue `json:"issues"`
			NextPageToken string             `json:"nextPageToken"`
		}
		err := j.do(ctx, http.MethodGet, "/rest/api/3/search/jql?"+q.Encode(), nil, &out)
		return out.Issues, out.NextPageToken, err
	}
	start, _ := strconv.Atoi(pageToken)
	q.Set("startAt", strconv.Itoa(start))
	var out struct {
		Issues     []ingest.JiraIssue `json:"issues"`
		StartAt    int                `json:"startAt"`
		MaxResults int                `json:"maxResults"`
		Total      int                `json:"total"`
	}
	if err := j.do(ctx, http.MethodGet, "/rest/api/2/search?"+q.Encode(), nil, &out); err != nil {
		return nil, "", err
	}
	next := ""
	if n := out.StartAt + len(out.Issues); len(out.Issues) > 0 && n < out.Total {
		next = strconv.Itoa(n)
	}
	return out.Issues, next, nil
}

var _ ingest.JiraSearcher = Jira{}

// GitLabMergeRequest is a merge request as the API returns it.
type GitLabMergeRequest struct {
	IID    int64  `json:"iid"`
	WebURL string `json:"web_url"`
}

// OpenMergeRequestFrom returns the open merge request from a branch, if
// there is one.
func (g GitLab) OpenMergeRequestFrom(ctx context.Context, project, branch string) (GitLabMergeRequest, bool, error) {
	var out []GitLabMergeRequest
	q := url.Values{"state": {"opened"}, "source_branch": {branch}, "per_page": {"1"}}
	if err := g.do(ctx, http.MethodGet, projectRef(project)+"/merge_requests?"+q.Encode(), nil, &out); err != nil || len(out) == 0 {
		return GitLabMergeRequest{}, false, err
	}
	return out[0], true, nil
}

// CommitFile writes one file on a branch made from another (the branch is
// reset to start if it exists). create says the file is new.
func (g GitLab) CommitFile(ctx context.Context, project, branch, start, filePath, message string, content []byte, create bool) error {
	action := "update"
	if create {
		action = "create"
	}
	in := map[string]any{"branch": branch, "start_branch": start, "force": true, "commit_message": message,
		"actions": []map[string]any{{"action": action, "file_path": filePath, "content": string(content)}}}
	return g.do(ctx, http.MethodPost, projectRef(project)+"/repository/commits", in, nil)
}

// OpenMergeRequest opens a merge request; its source branch is removed
// when it merges.
func (g GitLab) OpenMergeRequest(ctx context.Context, project, source, target, title, description string) (GitLabMergeRequest, error) {
	var out GitLabMergeRequest
	in := map[string]any{"source_branch": source, "target_branch": target, "title": title, "description": description, "remove_source_branch": true}
	err := g.do(ctx, http.MethodPost, projectRef(project)+"/merge_requests", in, &out)
	return out, err
}
