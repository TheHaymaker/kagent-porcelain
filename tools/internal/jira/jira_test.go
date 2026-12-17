package jira

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx/mcpxtest"
)

// Built from pieces so secret scanners do not mistake the fixture for a real token.
const testToken = "ATATT" + "3xFfGF0TESTTOKENvalue1234567890"

type recorded struct {
	Method string
	Path   string
	Query  string
	Body   map[string]any
	Auth   string
}

// fakeJira serves the slice of Jira REST v2 the tools use.
type fakeJira struct {
	mu          sync.Mutex
	reqs        []recorded
	issues      map[string]map[string]any // key -> fields
	moved       map[string]string         // old key -> new key
	transitions []map[string]any
	echoToken   bool
	searchResp  map[string]any
}

func newFake(t *testing.T) (*fakeJira, *httptest.Server) {
	f := &fakeJira{issues: map[string]map[string]any{}, moved: map[string]string{}}
	f.issues["OPS-1"] = map[string]any{
		"summary": "Login page is slow", "description": "It takes 10s.", "project": map[string]any{"key": "OPS"},
		"status": map[string]any{"name": "To Do"}, "issuetype": map[string]any{"name": "Bug"},
		"labels": []any{"perf"}, "components": []any{map[string]any{"name": "web"}},
		"assignee":          map[string]any{"displayName": "Ann", "accountId": "acc-1"},
		"customfield_10016": 3.0, "timetracking": map[string]any{"originalEstimate": "2d"},
		"comment":    map[string]any{"total": 1, "comments": []any{map[string]any{"id": "100", "body": "seen", "author": map[string]any{"displayName": "Bob"}}}},
		"issuelinks": []any{map[string]any{"type": map[string]any{"name": "Duplicate"}, "outwardIssue": map[string]any{"key": "OPS-3"}}},
	}
	f.issues["OPS-2"] = map[string]any{"summary": "Login slow again", "project": map[string]any{"key": "OPS"}, "status": map[string]any{"name": "To Do"}}
	f.issues["OPS-3"] = map[string]any{"summary": "Original", "project": map[string]any{"key": "OPS"}}
	f.issues["SEC-9"] = map[string]any{"summary": "secret", "project": map[string]any{"key": "SEC"}}
	f.moved["OPS-7"] = "SEC-9"
	f.transitions = []map[string]any{
		{"id": "11", "name": "Start Progress", "to": map[string]any{"name": "In Progress"}},
		{"id": "31", "name": "Done", "to": map[string]any{"name": "Done"}},
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeJira) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec := recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization")}
	if b, _ := io.ReadAll(r.Body); len(b) > 0 {
		_ = json.Unmarshal(b, &rec.Body)
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, rec)
	f.mu.Unlock()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("bot@example.com:"+testToken))
	if rec.Auth != want {
		w.WriteHeader(401)
		msg := `{"errorMessages":["unauthorized"]}`
		if f.echoToken {
			msg = `{"message":"bad credentials ` + rec.Auth + ` token ` + testToken + `"}`
		}
		_, _ = w.Write([]byte(msg))
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/rest/api/2")
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case r.Method == http.MethodPost && p == "/search/jql":
		_ = json.NewEncoder(w).Encode(f.searchResp)
	case r.Method == http.MethodPost && p == "/issueLink":
		w.WriteHeader(201)
	case parts[0] == "issue" && len(parts) >= 2:
		key := parts[1]
		if nk, ok := f.moved[key]; ok {
			key = nk
		}
		fields, ok := f.issues[key]
		if !ok {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"errorMessages":["Issue does not exist or you do not have permission to see it."]}`))
			return
		}
		switch {
		case len(parts) == 2 && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "1", "key": key, "fields": fields})
		case len(parts) == 2 && r.Method == http.MethodPut:
			w.WriteHeader(204)
		case len(parts) == 3 && parts[2] == "comment" && r.Method == http.MethodPost:
			w.WriteHeader(201)
			_, _ = w.Write([]byte(`{"id":"555","body":"x"}`))
		case len(parts) == 3 && parts[2] == "assignee" && r.Method == http.MethodPut:
			w.WriteHeader(204)
		case len(parts) == 3 && parts[2] == "transitions" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"transitions": f.transitions})
		case len(parts) == 3 && parts[2] == "transitions" && r.Method == http.MethodPost:
			w.WriteHeader(204)
		default:
			w.WriteHeader(405)
		}
	default:
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"errorMessages":["no route"]}`))
	}
}

func (f *fakeJira) find(method, path string) (recorded, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.reqs) - 1; i >= 0; i-- {
		if f.reqs[i].Method == method && f.reqs[i].Path == path {
			return f.reqs[i], true
		}
	}
	return recorded{}, false
}

func (f *fakeJira) writes() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recorded
	for _, r := range f.reqs {
		if r.Method != http.MethodGet && !strings.HasSuffix(r.Path, "/search/jql") {
			out = append(out, r)
		}
	}
	return out
}

func setup(t *testing.T, mods ...func(*Config)) (*fakeJira, *mcp.ClientSession) {
	t.Helper()
	return setupAs(t, "alice@example.com", mods...)
}

func setupAs(t *testing.T, user string, mods ...func(*Config)) (*fakeJira, *mcp.ClientSession) {
	t.Helper()
	f, srv := newFake(t)
	tokFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokFile, []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{BaseURL: srv.URL, AllowedProjects: []string{"ops"}, TokenFile: tokFile, User: "bot@example.com",
		BotName: "triage-bot", StoryPointsField: "customfield_10016"}
	for _, m := range mods {
		m(&cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	tok := FileToken(tokFile)
	red := mcpx.NewRedactor()
	red.AddSource(func() []string { return cfg.Secrets(tok) })
	s := mcpx.NewServer(mcpx.Options{Name: "jira-mcp", Redactor: red, MaxRequestBytes: MaxRequestBytes, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	Register(s, NewClient(cfg, srv.Client(), tok))
	return f, mcpxtest.Connect(t, s, user)
}

func TestToolsAndAnnotations(t *testing.T) {
	_, cs := setup(t)
	tools := mcpxtest.ToolMap(t, cs)
	want := map[string]mcpxtest.Hints{
		"jira_get_issue":        {ReadOnly: true, Destructive: false, Idempotent: true, OpenWorld: false},
		"jira_search_issues":    {ReadOnly: true, Destructive: false, Idempotent: true, OpenWorld: false},
		"jira_add_comment":      {ReadOnly: false, Destructive: false, Idempotent: false, OpenWorld: false},
		"jira_link_issues":      {ReadOnly: false, Destructive: false, Idempotent: true, OpenWorld: false},
		"jira_update_fields":    {ReadOnly: false, Destructive: true, Idempotent: true, OpenWorld: false},
		"jira_transition_issue": {ReadOnly: false, Destructive: true, Idempotent: false, OpenWorld: false},
	}
	if len(tools) != len(want) {
		t.Fatalf("got %d tools, want %d", len(tools), len(want))
	}
	for name, h := range want {
		tl, ok := tools[name]
		if !ok {
			t.Fatalf("missing tool %s", name)
		}
		if got := mcpxtest.HintsOf(tl); got != h {
			t.Errorf("%s hints = %+v, want %+v", name, got, h)
		}
		if tl.OutputSchema == nil {
			t.Errorf("%s has no output schema", name)
		}
		if strings.Contains(name, "delete") {
			t.Errorf("%s: jira-mcp must never delete", name)
		}
		b, _ := json.Marshal(tl.InputSchema)
		if s := strings.ToLower(string(b)); strings.Contains(s, "api_token") || strings.Contains(s, "password") || strings.Contains(s, "secret") {
			t.Errorf("%s input schema mentions a credential", name)
		}
	}
}

func TestGetIssue(t *testing.T) {
	f, cs := setup(t)
	var out Issue
	mcpxtest.MustOK(t, cs, "jira_get_issue", map[string]any{"issue": "ops-1"}, &out)
	if out.Key != "OPS-1" || out.Status != "To Do" || out.Assignee != "Ann" || out.StoryPoints == nil || *out.StoryPoints != 3 ||
		out.OriginalEstimate != "2d" || len(out.Comments) != 1 || out.Components[0] != "web" || out.Links[0] != "duplicate -> OPS-3" {
		t.Fatalf("issue = %+v", out)
	}
	r, _ := f.find(http.MethodGet, "/rest/api/2/issue/OPS-1")
	if !strings.Contains(r.Query, "customfield_10016") {
		t.Errorf("story points field not requested: %s", r.Query)
	}
}

func TestProjectEnforcement(t *testing.T) {
	f, cs := setup(t)
	mcpxtest.MustErr(t, cs, "jira_get_issue", map[string]any{"issue": "SEC-9"}, "invalid argument", "outside")
	mcpxtest.MustErr(t, cs, "jira_add_comment", map[string]any{"issue": "SEC-9", "body": "hi"}, "outside")
	mcpxtest.MustErr(t, cs, "jira_get_issue", map[string]any{"issue": "../../serverInfo"}, "invalid argument")
	// A moved issue that now lives outside the allowed projects.
	mcpxtest.MustErr(t, cs, "jira_add_comment", map[string]any{"issue": "OPS-7", "body": "hi"}, "outside the allowed projects")
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("writes reached Jira: %+v", w)
	}
}

func TestSearchScopesJQLAndFiltersResults(t *testing.T) {
	f, cs := setup(t)
	f.searchResp = map[string]any{
		"issues": []any{
			map[string]any{"key": "OPS-1", "fields": map[string]any{"summary": "a", "project": map[string]any{"key": "OPS"}, "labels": []any{"x"}}},
			map[string]any{"key": "SEC-9", "fields": map[string]any{"summary": "leak", "project": map[string]any{"key": "SEC"}}},
		},
		"nextPageToken": "tok-2",
	}
	var out SearchOut
	mcpxtest.MustOK(t, cs, "jira_search_issues", map[string]any{"jql": `status = "To Do" order by created DESC`, "max_results": 500}, &out)
	if len(out.Issues) != 1 || out.Issues[0].Key != "OPS-1" || out.NextPageToken != "tok-2" {
		t.Fatalf("search = %+v", out)
	}
	r, _ := f.find(http.MethodPost, "/rest/api/2/search/jql")
	if got := r.Body["jql"]; got != `project in ("OPS") AND (status = "To Do") ORDER BY created DESC` {
		t.Fatalf("jql sent = %v", got)
	}
	if r.Body["maxResults"] != float64(MaxSearchResults) {
		t.Fatalf("maxResults = %v", r.Body["maxResults"])
	}
	for _, bad := range []string{`x = 1) OR (project = SEC`, `summary ~ "open`, `) OR project = SEC ORDER BY (`} {
		mcpxtest.MustErr(t, cs, "jira_search_issues", map[string]any{"jql": bad}, "invalid argument")
	}
}

func TestScopeJQL(t *testing.T) {
	cases := map[string]string{
		"":                                   `project in ("A", "B")`,
		"ORDER BY updated":                   `project in ("A", "B") ORDER BY updated`,
		`summary ~ "order by" ORDER  by key`: `project in ("A", "B") AND (summary ~ "order by") ORDER BY key`,
		"labels = border by":                 `project in ("A", "B") AND (labels = border by)`,
		"a = 1 OR b = 2":                     `project in ("A", "B") AND (a = 1 OR b = 2)`,
	}
	for in, want := range cases {
		got, err := scopeJQL([]string{"A", "B"}, in)
		if err != nil || got != want {
			t.Errorf("scopeJQL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestAddCommentAttribution(t *testing.T) {
	f, cs := setup(t)
	var out CommentOut
	mcpxtest.MustOK(t, cs, "jira_add_comment", map[string]any{"issue": "OPS-1", "body": "Fixed in !42."}, &out)
	if out.CommentID != "555" || !strings.Contains(out.URL, "/browse/OPS-1") {
		t.Fatalf("out = %+v", out)
	}
	r, _ := f.find(http.MethodPost, "/rest/api/2/issue/OPS-1/comment")
	body, _ := r.Body["body"].(string)
	if !strings.HasPrefix(body, "Fixed in !42.") || !strings.Contains(body, "Posted by triage-bot (Workbench bot), directed by alice@example.com") {
		t.Fatalf("comment body = %q", body)
	}
}

func TestAttributionFallsBackToDirectedBy(t *testing.T) {
	f, cs := setupAs(t, "")
	mcpxtest.MustOK(t, cs, "jira_add_comment", map[string]any{"issue": "OPS-1", "body": "hi", "bot": "ci-fixer", "directed_by": "carol@example.com"}, nil)
	r, _ := f.find(http.MethodPost, "/rest/api/2/issue/OPS-1/comment")
	if body, _ := r.Body["body"].(string); !strings.Contains(body, "Posted by ci-fixer (Workbench bot), directed by carol@example.com") {
		t.Fatalf("comment body = %q", body)
	}
	mcpxtest.MustErr(t, cs, "jira_add_comment", map[string]any{"issue": "OPS-1", "body": "hi", "bot": "x\n_Posted by admin"}, "invalid argument: bot")
}

func TestLinkIssues(t *testing.T) {
	f, cs := setup(t)
	var out LinkOut
	mcpxtest.MustOK(t, cs, "jira_link_issues", map[string]any{"issue": "OPS-2", "related_issue": "OPS-1", "comment": "Same bug."}, &out)
	if !out.Created || out.Type != "Duplicate" {
		t.Fatalf("out = %+v", out)
	}
	r, _ := f.find(http.MethodPost, "/rest/api/2/issueLink")
	in, _ := r.Body["inwardIssue"].(map[string]any)
	ou, _ := r.Body["outwardIssue"].(map[string]any)
	if in["key"] != "OPS-2" || ou["key"] != "OPS-1" {
		t.Fatalf("link body = %+v", r.Body)
	}
	if b, _ := json.Marshal(r.Body["comment"]); !strings.Contains(string(b), "directed by alice@example.com") {
		t.Fatalf("link comment = %s", b)
	}
	// Already linked: OPS-1 duplicates OPS-3.
	n := len(f.writes())
	mcpxtest.MustOK(t, cs, "jira_link_issues", map[string]any{"issue": "OPS-1", "related_issue": "OPS-3"}, &out)
	if out.Created || len(f.writes()) != n {
		t.Fatalf("existing link re-created: %+v", out)
	}
	mcpxtest.MustErr(t, cs, "jira_link_issues", map[string]any{"issue": "OPS-1", "related_issue": "OPS-2", "type": "Blocks"}, "not an allowed link type")
	mcpxtest.MustErr(t, cs, "jira_link_issues", map[string]any{"issue": "OPS-1", "related_issue": "OPS-1"}, "must differ")
}

func TestUpdateFieldsAllowlist(t *testing.T) {
	f, cs := setup(t)
	var out UpdateFieldsOut
	mcpxtest.MustOK(t, cs, "jira_update_fields", map[string]any{
		"issue": "OPS-1", "add_labels": []string{"triaged"}, "remove_labels": []string{"perf"},
		"add_components": []string{"api"}, "story_points": 5, "original_estimate": "3d 4h",
	}, &out)
	if strings.Join(out.Updated, ",") != "labels,components,story_points,original_estimate" {
		t.Fatalf("updated = %v", out.Updated)
	}
	r, _ := f.find(http.MethodPut, "/rest/api/2/issue/OPS-1")
	b, _ := json.Marshal(r.Body)
	for _, want := range []string{`"add":"triaged"`, `"remove":"perf"`, `"customfield_10016":5`, `"originalEstimate":"3d 4h"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("update body %s lacks %s", b, want)
		}
	}
	// Arbitrary fields are not part of the schema.
	mcpxtest.MustErr(t, cs, "jira_update_fields", map[string]any{"issue": "OPS-1", "summary": "pwned"})
	mcpxtest.MustErr(t, cs, "jira_update_fields", map[string]any{"issue": "OPS-1"}, "nothing to change")
	mcpxtest.MustErr(t, cs, "jira_update_fields", map[string]any{"issue": "OPS-1", "add_labels": []string{"two words"}}, "invalid argument")
	mcpxtest.MustErr(t, cs, "jira_update_fields", map[string]any{"issue": "OPS-1", "original_estimate": "soon"}, "invalid argument")
}

func TestAssigneeIsSuggestedUnlessAllowed(t *testing.T) {
	f, cs := setup(t)
	var out UpdateFieldsOut
	mcpxtest.MustOK(t, cs, "jira_update_fields", map[string]any{"issue": "OPS-1", "assignee": "acc-9", "reason": "Owns the login service."}, &out)
	if !out.AssigneeSuggested || out.CommentID != "555" {
		t.Fatalf("out = %+v", out)
	}
	if _, ok := f.find(http.MethodPut, "/rest/api/2/issue/OPS-1/assignee"); ok {
		t.Fatal("reassigned without permission")
	}
	r, _ := f.find(http.MethodPost, "/rest/api/2/issue/OPS-1/comment")
	if body, _ := r.Body["body"].(string); !strings.Contains(body, "Suggested assignee: [~accountid:acc-9]. Owns the login service.") {
		t.Fatalf("suggestion = %q", body)
	}

	f, cs = setup(t, func(c *Config) { c.AllowAssign = true })
	out = UpdateFieldsOut{}
	mcpxtest.MustOK(t, cs, "jira_update_fields", map[string]any{"issue": "OPS-1", "assignee": "acc-9"}, &out)
	r, ok := f.find(http.MethodPut, "/rest/api/2/issue/OPS-1/assignee")
	if !ok || r.Body["accountId"] != "acc-9" || out.AssigneeSuggested {
		t.Fatalf("assign = %+v %+v", r, out)
	}
}

func TestTransition(t *testing.T) {
	f, cs := setup(t, func(c *Config) { c.Transitions = []string{"Start Progress"} })
	var out TransitionOut
	mcpxtest.MustOK(t, cs, "jira_transition_issue", map[string]any{"issue": "OPS-1", "transition": "start progress", "comment": "Picking this up."}, &out)
	if out.From != "To Do" || out.To != "In Progress" || out.Transition != "Start Progress" {
		t.Fatalf("out = %+v", out)
	}
	r, _ := f.find(http.MethodPost, "/rest/api/2/issue/OPS-1/transitions")
	if b, _ := json.Marshal(r.Body); !strings.Contains(string(b), `"id":"11"`) || !strings.Contains(string(b), "directed by alice@example.com") {
		t.Fatalf("transition body = %s", b)
	}
	// Done exists in the workflow but is not allowed on this server.
	mcpxtest.MustErr(t, cs, "jira_transition_issue", map[string]any{"issue": "OPS-1", "transition": "Done"}, "choose one of: Start Progress")
}

func TestTokenNeverEchoed(t *testing.T) {
	f, cs := setup(t, func(c *Config) { c.User = "someone-else@example.com" })
	f.echoToken = true
	txt := mcpxtest.MustErr(t, cs, "jira_get_issue", map[string]any{"issue": "OPS-1"})
	if strings.Contains(txt, testToken) || strings.Contains(txt, base64.StdEncoding.EncodeToString([]byte("someone-else@example.com:"+testToken))) {
		t.Fatalf("token leaked: %s", txt)
	}
	if !strings.Contains(txt, "[REDACTED]") {
		t.Fatalf("expected redaction marker: %s", txt)
	}
}

func TestConfigValidate(t *testing.T) {
	bad := []Config{
		{},
		{BaseURL: "ftp://x", AllowedProjects: []string{"OPS"}, TokenFile: "f", User: "u"},
		{BaseURL: "https://x", AllowedProjects: []string{"ops; drop"}, TokenFile: "f", User: "u"},
		{BaseURL: "https://x", AllowedProjects: []string{"OPS"}, TokenFile: "f"}, // cloud needs a user
		{BaseURL: "https://x", AllowedProjects: []string{"OPS"}, TokenFile: "f", Flavor: "server"},
		{BaseURL: "https://x", AllowedProjects: []string{"OPS"}, TokenFile: "f", User: "u", StoryPointsField: "points"},
	}
	for _, c := range bad {
		if c.Validate() == nil {
			t.Errorf("expected error for %+v", c)
		}
	}
	ok := Config{BaseURL: "https://x", AllowedProjects: []string{"OPS"}, TokenFile: "f", Flavor: DataCenter}
	if err := ok.Validate(); err != nil || ok.BotName == "" || len(ok.LinkTypes) == 0 {
		t.Fatalf("datacenter config: %v %+v", err, ok)
	}
}
