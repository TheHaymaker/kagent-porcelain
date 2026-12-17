package gitlab

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx/mcpxtest"
)

// Built from pieces so secret scanners do not mistake the fixture for a real token.
const testToken = "glpat" + "-" + "TESTTOKENvalue123456"

type recorded struct {
	Method string
	Path   string // escaped path
	Query  string
	Body   map[string]any
	Token  string
}

type fakeGitLab struct {
	t        *testing.T
	mu       sync.Mutex
	reqs     []recorded
	projects map[string]map[string]any // escaped full path -> project
	handlers map[string]http.HandlerFunc
}

func newFake(t *testing.T) (*fakeGitLab, *httptest.Server) {
	f := &fakeGitLab{t: t, projects: map[string]map[string]any{}, handlers: map[string]http.HandlerFunc{}}
	f.addProject(10, "workbench/templates/node-app", "main")
	f.addProject(42, "workbench/apps/my-app", "main")
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeGitLab) addProject(id int, path, def string) {
	f.projects["/api/v4/projects/"+strings.ReplaceAll(path, "/", "%2F")] = map[string]any{
		"id": id, "name": path[strings.LastIndex(path, "/")+1:], "path_with_namespace": path,
		"web_url": "https://gitlab.example.com/" + path, "default_branch": def, "visibility": "private",
	}
}

func (f *fakeGitLab) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec := recorded{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Token: r.Header.Get("Private-Token")}
	if b, _ := io.ReadAll(r.Body); len(b) > 0 {
		_ = json.Unmarshal(b, &rec.Body)
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, rec)
	f.mu.Unlock()
	if rec.Token != testToken {
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"message":"401 Unauthorized"}`))
		return
	}
	if h, ok := f.handlers[r.Method+" "+rec.Path]; ok {
		h(w, r)
		return
	}
	if p, ok := f.projects[rec.Path]; ok && r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(p)
		return
	}
	w.WriteHeader(404)
	_, _ = w.Write([]byte(`{"message":"404 Project Not Found"}`))
}

func (f *fakeGitLab) last() recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[len(f.reqs)-1]
}

func (f *fakeGitLab) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func setup(t *testing.T) (*fakeGitLab, *mcp.ClientSession) {
	t.Helper()
	return setupWith(t, map[string]string{mcpx.UserIDHeader: "alice@example.com"})
}

// setupWith is setup with the caller's request headers.
func setupWith(t *testing.T, headers map[string]string) (*fakeGitLab, *mcp.ClientSession) {
	t.Helper()
	f, srv := newFake(t)
	dir := t.TempDir()
	tokFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokFile, []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{BaseURL: srv.URL, AllowedGroup: "workbench/apps", TemplateGroup: "workbench/templates", TokenFile: tokFile}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	tok := FileToken(tokFile)
	red := mcpx.NewRedactor()
	red.AddSource(func() []string { v, _ := tok(); return []string{v} })
	s := mcpx.NewServer(mcpx.Options{Name: "gitlab-mcp", Redactor: red, MaxRequestBytes: MaxRequestBytes, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	Register(s, NewClient(cfg, srv.Client(), tok))
	return f, mcpxtest.ConnectWith(t, s, headers)
}

func TestToolsAndAnnotations(t *testing.T) {
	_, cs := setup(t)
	tools := mcpxtest.ToolMap(t, cs)
	want := map[string]mcpxtest.Hints{
		"gitlab_list_templates":             {ReadOnly: true, Destructive: false, Idempotent: true, OpenWorld: false},
		"gitlab_create_project":             {ReadOnly: false, Destructive: false, Idempotent: false, OpenWorld: false},
		"gitlab_get_project":                {ReadOnly: true, Destructive: false, Idempotent: true, OpenWorld: false},
		"gitlab_list_branches":              {ReadOnly: true, Destructive: false, Idempotent: true, OpenWorld: false},
		"gitlab_list_files":                 {ReadOnly: true, Destructive: false, Idempotent: true, OpenWorld: false},
		"gitlab_get_file":                   {ReadOnly: true, Destructive: false, Idempotent: true, OpenWorld: false},
		"gitlab_create_branch":              {ReadOnly: false, Destructive: false, Idempotent: false, OpenWorld: false},
		"gitlab_commit_files":               {ReadOnly: false, Destructive: true, Idempotent: false, OpenWorld: false},
		"gitlab_create_merge_request":       {ReadOnly: false, Destructive: false, Idempotent: false, OpenWorld: false},
		"gitlab_create_draft_merge_request": {ReadOnly: false, Destructive: false, Idempotent: false, OpenWorld: false},
		"gitlab_list_merge_requests":        {ReadOnly: true, Destructive: false, Idempotent: true, OpenWorld: false},
		"gitlab_get_merge_request":          {ReadOnly: true, Destructive: false, Idempotent: true, OpenWorld: false},
		"gitlab_comment_merge_request":      {ReadOnly: false, Destructive: false, Idempotent: false, OpenWorld: false},
		"gitlab_mark_merge_request_ready":   {ReadOnly: false, Destructive: false, Idempotent: true, OpenWorld: false},
		"gitlab_restore_from_template":      {ReadOnly: false, Destructive: true, Idempotent: false, OpenWorld: false},
		"gitlab_get_pipeline_status":        {ReadOnly: true, Destructive: false, Idempotent: true, OpenWorld: false},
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
	}
}

func TestCreateProjectForksTemplateIntoGroup(t *testing.T) {
	f, cs := setup(t)
	f.handlers["POST /api/v4/projects/10/fork"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 99, "name": "new-app", "path_with_namespace": "workbench/apps/new-app",
			"web_url": "https://gitlab.example.com/workbench/apps/new-app", "import_status": "scheduled",
			"forked_from_project": map[string]any{"path_with_namespace": "workbench/templates/node-app"},
		})
	}
	var out Project
	mcpxtest.MustOK(t, cs, "gitlab_create_project", map[string]any{"name": "new-app", "template": "node-app", "description": "Expense tracker"}, &out)
	if out.ID != 99 || out.Path != "workbench/apps/new-app" || out.ImportStatus != "scheduled" || out.ForkedFrom != "workbench/templates/node-app" {
		t.Fatalf("unexpected %+v", out)
	}
	req := f.last()
	if req.Body["namespace_path"] != "workbench/apps" || req.Body["visibility"] != "private" || req.Body["path"] != "new-app" || req.Body["mr_default_target_self"] != true {
		t.Fatalf("fork body %+v", req.Body)
	}
	if !strings.Contains(req.Body["description"].(string), "alice@example.com") {
		t.Fatalf("requester not recorded: %v", req.Body["description"])
	}
}

func TestCreateProjectValidation(t *testing.T) {
	f, cs := setup(t)
	mcpxtest.MustErr(t, cs, "gitlab_create_project", map[string]any{"name": "Bad_Name", "template": "node-app"}, "invalid argument", "name")
	mcpxtest.MustErr(t, cs, "gitlab_create_project", map[string]any{"name": "ok", "template": "../../etc"}, "invalid argument", "template")
	if f.count() != 0 {
		t.Fatalf("validation errors must not reach GitLab (%d requests)", f.count())
	}
	// An unknown template names the ones there are.
	f.handlers["GET /api/v4/groups/workbench%2Ftemplates/projects"] = templatesHandler([]map[string]any{
		{"path_with_namespace": "workbench/templates/node-app", "default_branch": "main"},
		{"path_with_namespace": "workbench/templates/python-app", "default_branch": "main"},
	})
	mcpxtest.MustErr(t, cs, "gitlab_create_project", map[string]any{"name": "ok", "template": "missing"}, "template \"missing\" not found", "node-app, python-app")
	// No templates at all is a platform problem, and says so.
	f.handlers["GET /api/v4/groups/workbench%2Ftemplates/projects"] = templatesHandler(nil)
	mcpxtest.MustErr(t, cs, "gitlab_create_project", map[string]any{"name": "ok", "template": "missing"}, "has no templates", "gitlab-setup")
	// A path outside the template group is still refused before GitLab.
	n := f.count()
	mcpxtest.MustErr(t, cs, "gitlab_create_project", map[string]any{"name": "ok", "template": "workbench/scaffolds/node-app"}, "invalid argument", "template")
	mcpxtest.MustErr(t, cs, "gitlab_create_project", map[string]any{"name": "other/group/ok", "template": "node-app"}, "invalid argument", "name")
	if f.count() != n {
		t.Fatal("paths outside the groups must be rejected before calling GitLab")
	}
}

func templatesHandler(ps []map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ps == nil {
			ps = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(ps)
	}
}

func TestCreateProjectAcceptsFullPaths(t *testing.T) {
	f, cs := setup(t)
	f.handlers["POST /api/v4/projects/10/fork"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 99, "path_with_namespace": "workbench/apps/new-app"})
	}
	var out Project
	mcpxtest.MustOK(t, cs, "gitlab_create_project", map[string]any{"name": "workbench/apps/new-app", "template": "workbench/templates/node-app"}, &out)
	if req := f.last(); req.Body["path"] != "new-app" || req.Body["namespace_path"] != "workbench/apps" {
		t.Fatalf("fork body %+v", req.Body)
	}
}

func TestCreateProjectRefusesUnpublishedTemplate(t *testing.T) {
	f, cs := setup(t)
	f.addProject(11, "workbench/templates/empty-app", "")
	mcpxtest.MustErr(t, cs, "gitlab_create_project", map[string]any{"name": "x", "template": "empty-app"}, "has no files yet", "gitlab-setup")
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.reqs {
		if r.Method == http.MethodPost {
			t.Fatalf("an unpublished template must not be forked: %+v", r)
		}
	}
}

func TestListTemplates(t *testing.T) {
	f, cs := setup(t)
	f.handlers["GET /api/v4/groups/workbench%2Ftemplates/projects"] = templatesHandler([]map[string]any{
		{"name": "node-app", "path_with_namespace": "workbench/templates/node-app", "default_branch": "main", "description": "React"},
		{"name": "empty", "path_with_namespace": "workbench/templates/empty", "empty_repo": true},
		{"name": "nested", "path_with_namespace": "workbench/templates/sub/nested", "default_branch": "main"},
		{"name": "other", "path_with_namespace": "elsewhere/other", "default_branch": "main"},
	})
	var out ListTemplatesOut
	mcpxtest.MustOK(t, cs, "gitlab_list_templates", map[string]any{}, &out)
	if out.Group != "workbench/templates" || len(out.Templates) != 2 {
		t.Fatalf("unexpected %+v", out)
	}
	if got := out.Templates[0]; got.Name != "node-app" || !got.Published || got.Description != "React" {
		t.Fatalf("unexpected %+v", got)
	}
	if got := out.Templates[1]; got.Name != "empty" || got.Published {
		t.Fatalf("unexpected %+v", got)
	}
	if q := f.last().Query; !strings.Contains(q, "archived=false") || !strings.Contains(q, "per_page=100") {
		t.Fatalf("query %s", q)
	}
	delete(f.handlers, "GET /api/v4/groups/workbench%2Ftemplates/projects")
	mcpxtest.MustErr(t, cs, "gitlab_list_templates", map[string]any{}, "template group workbench/templates not found", "gitlab-setup")
}

func TestCreateProjectRejectsForkOutsideGroup(t *testing.T) {
	f, cs := setup(t)
	f.handlers["POST /api/v4/projects/10/fork"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "path_with_namespace": "someone/else"})
	}
	mcpxtest.MustErr(t, cs, "gitlab_create_project", map[string]any{"name": "x", "template": "node-app"}, "outside the Workbench group")
}

func TestGetProjectGroupEnforcement(t *testing.T) {
	f, cs := setup(t)
	var out Project
	mcpxtest.MustOK(t, cs, "gitlab_get_project", map[string]any{"project": "my-app"}, &out)
	if out.ID != 42 || out.DefaultBranch != "main" {
		t.Fatalf("unexpected %+v", out)
	}
	mcpxtest.MustOK(t, cs, "gitlab_get_project", map[string]any{"project": "workbench/apps/my-app"}, &out)

	n := f.count()
	for _, p := range []string{"workbench/templates/node-app", "other/group/app", "workbench/apps-evil/x", "workbench/apps/../x", "workbench/apps/a b", ""} {
		mcpxtest.MustErr(t, cs, "gitlab_get_project", map[string]any{"project": p}, "invalid argument")
	}
	if f.count() != n {
		t.Fatal("out-of-group projects must be rejected before calling GitLab")
	}
	// A path inside the group that GitLab redirects elsewhere is rejected.
	f.projects["/api/v4/projects/workbench%2Fapps%2Fmoved"] = map[string]any{"id": 7, "path_with_namespace": "elsewhere/moved"}
	mcpxtest.MustErr(t, cs, "gitlab_get_project", map[string]any{"project": "moved"}, "outside the Workbench group")
}

func TestListBranchesPagination(t *testing.T) {
	f, cs := setup(t)
	f.handlers["GET /api/v4/projects/42/repository/branches"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("X-Next-Page", "2")
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "main", "default": true, "protected": true, "commit": map[string]any{"id": "abc", "title": "init"}}})
	}
	var out ListBranchesOut
	mcpxtest.MustOK(t, cs, "gitlab_list_branches", map[string]any{"project": "my-app", "per_page": 1000}, &out)
	if out.NextPage != 2 || len(out.Branches) != 1 || out.Branches[0].CommitSHA != "abc" || !out.Branches[0].Default {
		t.Fatalf("unexpected %+v", out)
	}
	if q := f.last().Query; !strings.Contains(q, "per_page=100") || !strings.Contains(q, "page=1") {
		t.Fatalf("per_page not clamped: %s", q)
	}
	out = ListBranchesOut{}
	mcpxtest.MustOK(t, cs, "gitlab_list_branches", map[string]any{"project": "my-app", "page": 2}, &out)
	if out.NextPage != 0 {
		t.Fatalf("expected last page, got %+v", out)
	}
}

func TestCreateBranchDefaultsRef(t *testing.T) {
	f, cs := setup(t)
	f.handlers["POST /api/v4/projects/42/repository/branches"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"name": r.URL.Query().Get("branch"), "commit": map[string]any{"id": "def"}})
	}
	var out Branch
	mcpxtest.MustOK(t, cs, "gitlab_create_branch", map[string]any{"project": "my-app", "branch": "wb/feature-1"}, &out)
	if out.Name != "wb/feature-1" {
		t.Fatalf("unexpected %+v", out)
	}
	if q := f.last().Query; q != "branch=wb%2Ffeature-1&ref=main" {
		t.Fatalf("query %s", q)
	}
	mcpxtest.MustErr(t, cs, "gitlab_create_branch", map[string]any{"project": "my-app", "branch": "a..b"}, "invalid argument")
}

func TestCommitFiles(t *testing.T) {
	f, cs := setup(t)
	f.handlers["POST /api/v4/projects/42/repository/commits"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "0123456789abcdef", "short_id": "01234567", "title": "Add app"})
	}
	var out Commit
	mcpxtest.MustOK(t, cs, "gitlab_commit_files", map[string]any{
		"project": "my-app", "branch": "wb/feature-1", "start_branch": "main", "message": "Add app",
		"actions": []map[string]any{
			{"action": "create", "file_path": "src/main.go", "content": "package main"},
			{"action": "update", "file_path": "README.md", "content": "aGk=", "encoding": "base64"},
			{"action": "delete", "file_path": "old.txt"},
			{"action": "move", "file_path": "b.txt", "previous_path": "a.txt"},
		},
	}, &out)
	if out.SHA != "0123456789abcdef" || out.Files != 4 {
		t.Fatalf("unexpected %+v", out)
	}
	body := f.last().Body
	if msg := body["commit_message"].(string); msg != "Add app\n\nWorkbench-Requester: alice@example.com" {
		t.Fatalf("message %q", msg)
	}
	acts := body["actions"].([]any)
	if a := acts[0].(map[string]any); a["encoding"] != "text" || a["content"] != "package main" {
		t.Fatalf("action 0 %+v", a)
	}
	if a := acts[2].(map[string]any); a["content"] != nil {
		t.Fatalf("delete must not carry content: %+v", a)
	}
	if body["start_branch"] != "main" {
		t.Fatalf("start_branch missing")
	}
}

func TestCommitFilesValidation(t *testing.T) {
	f, cs := setup(t)
	base := func(actions any) map[string]any {
		return map[string]any{"project": "my-app", "branch": "b", "message": "m", "actions": actions}
	}
	cases := map[string]any{
		"empty":      []map[string]any{},
		"traversal":  []map[string]any{{"action": "create", "file_path": "../../etc/passwd", "content": "x"}},
		"absolute":   []map[string]any{{"action": "create", "file_path": "/etc/passwd", "content": "x"}},
		"dotgit":     []map[string]any{{"action": "update", "file_path": ".git/hooks/pre-commit", "content": "x"}},
		"badaction":  []map[string]any{{"action": "chmod", "file_path": "a"}},
		"delcontent": []map[string]any{{"action": "delete", "file_path": "a", "content": "x"}},
		"movenoprev": []map[string]any{{"action": "move", "file_path": "a"}},
		"badenc":     []map[string]any{{"action": "create", "file_path": "a", "encoding": "gzip"}},
		"dup":        []map[string]any{{"action": "create", "file_path": "a"}, {"action": "update", "file_path": "a"}},
	}
	for name, acts := range cases {
		t.Run(name, func(t *testing.T) {
			mcpxtest.MustErr(t, cs, "gitlab_commit_files", base(acts), "invalid argument")
		})
	}
	many := make([]map[string]any, MaxCommitActions+1)
	for i := range many {
		many[i] = map[string]any{"action": "create", "file_path": fmt.Sprintf("f%d", i)}
	}
	mcpxtest.MustErr(t, cs, "gitlab_commit_files", base(many), "at most 100 actions")
	big := []map[string]any{{"action": "create", "file_path": "big", "content": strings.Repeat("x", MaxCommitBytes+1)}}
	mcpxtest.MustErr(t, cs, "gitlab_commit_files", base(big), "limit is")
	if f.count() != 0 {
		t.Fatalf("validation errors must not reach GitLab (%d requests)", f.count())
	}
}

func TestCreateMergeRequest(t *testing.T) {
	f, cs := setup(t)
	f.handlers["POST /api/v4/projects/42/merge_requests"] = func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		_ = json.NewEncoder(w).Encode(map[string]any{"iid": 3, "title": "x", "state": "opened", "web_url": "u", "source_branch": "wb/f", "target_branch": "main", "detailed_merge_status": "checking"})
	}
	var out MergeRequest
	mcpxtest.MustOK(t, cs, "gitlab_create_merge_request", map[string]any{"project": "my-app", "source_branch": "wb/f", "title": "Add app", "description": "Does things", "draft": true}, &out)
	if out.IID != 3 || out.MergeStatus != "checking" {
		t.Fatalf("unexpected %+v", out)
	}
	b := f.last().Body
	if b["target_project_id"] != float64(42) || b["target_branch"] != "main" || b["title"] != "Draft: Add app" {
		t.Fatalf("body %+v", b)
	}
	if !strings.Contains(b["description"].(string), "alice@example.com") {
		t.Fatalf("description lacks requester: %v", b["description"])
	}
	mcpxtest.MustErr(t, cs, "gitlab_create_merge_request", map[string]any{"project": "my-app", "source_branch": "main", "title": "x"}, "must differ")
}

func TestPipelineStatus(t *testing.T) {
	f, cs := setup(t)
	f.handlers["GET /api/v4/projects/42/pipelines"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") == "none" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 500, "status": "failed", "ref": "main", "sha": "abc"}})
	}
	f.handlers["GET /api/v4/projects/42/pipelines/500/jobs"] = func(w http.ResponseWriter, r *http.Request) {
		jobs := make([]map[string]any, MaxJobs+1)
		for i := range jobs {
			jobs[i] = map[string]any{"id": i, "name": fmt.Sprintf("job%d", i), "stage": "test", "status": "failed", "failure_reason": "script_failure"}
		}
		_ = json.NewEncoder(w).Encode(jobs)
	}
	var out PipelineOut
	mcpxtest.MustOK(t, cs, "gitlab_get_pipeline_status", map[string]any{"project": "my-app"}, &out)
	if !out.Found || out.ID != 500 || out.Status != "failed" || len(out.Jobs) != MaxJobs || !out.JobsTruncated || out.Jobs[0].FailureReason != "script_failure" {
		t.Fatalf("unexpected %+v", out)
	}
	mcpxtest.MustOK(t, cs, "gitlab_get_pipeline_status", map[string]any{"project": "my-app", "ref": "none"}, &out)
	if out.Found {
		t.Fatalf("expected not found: %+v", out)
	}
}

func TestTokenNeverEchoed(t *testing.T) {
	f, cs := setup(t)
	// A hostile or buggy upstream echoes request headers back in its error.
	f.handlers["POST /api/v4/projects/42/repository/branches"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = fmt.Fprintf(w, `{"message":"bad request, your token was %s"}`, r.Header.Get("Private-Token"))
	}
	txt := mcpxtest.MustErr(t, cs, "gitlab_create_branch", map[string]any{"project": "my-app", "branch": "x"}, "[REDACTED]")
	if strings.Contains(txt, testToken) {
		t.Fatalf("token leaked: %s", txt)
	}
	if f.last().Token != testToken {
		t.Fatal("token not sent in PRIVATE-TOKEN header")
	}
	// No tool accepts a token argument.
	for _, tl := range mcpxtest.ToolMap(t, cs) {
		b, _ := json.Marshal(tl.InputSchema)
		if strings.Contains(strings.ToLower(string(b)), "token") {
			t.Errorf("%s input schema mentions a token", tl.Name)
		}
	}
}

func TestMissingTokenFile(t *testing.T) {
	_, srv := newFake(t)
	cfg := Config{BaseURL: srv.URL, AllowedGroup: "workbench/apps", TemplateGroup: "workbench/templates", TokenFile: "/nonexistent/token"}
	s := mcpx.NewServer(mcpx.Options{Name: "gitlab-mcp", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	Register(s, NewClient(cfg, srv.Client(), FileToken(cfg.TokenFile)))
	cs := mcpxtest.Connect(t, s, "bob")
	mcpxtest.MustErr(t, cs, "gitlab_get_project", map[string]any{"project": "my-app"}, "token file")
}

func TestConfigValidate(t *testing.T) {
	bad := []Config{
		{},
		{BaseURL: "ftp://x", AllowedGroup: "a", TemplateGroup: "b", TokenFile: "f"},
		{BaseURL: "https://x", AllowedGroup: "a/../b", TemplateGroup: "b", TokenFile: "f"},
	}
	for _, c := range bad {
		if c.Validate() == nil {
			t.Errorf("expected error for %+v", c)
		}
	}
}

func TestStripTopDir(t *testing.T) {
	var in bytes.Buffer
	zw := gzip.NewWriter(&in)
	tw := tar.NewWriter(zw)
	add := func(name string, typ byte, body string) {
		_ = tw.WriteHeader(&tar.Header{Name: name, Typeflag: typ, Mode: 0o644, Size: int64(len(body))})
		if body != "" {
			_, _ = tw.Write([]byte(body))
		}
	}
	add("app-abc123/", tar.TypeDir, "")
	add("app-abc123/Dockerfile", tar.TypeReg, "FROM scratch\n")
	add("app-abc123/src/main.py", tar.TypeReg, "print(1)\n")
	add("app-abc123/link", tar.TypeSymlink, "")
	add("app-abc123/../escape", tar.TypeReg, "x")
	_ = tw.Close()
	_ = zw.Close()

	out, err := stripTopDir(&in)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	want := []string{"Dockerfile", "src/main.py"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("entries %v, want %v", names, want)
	}
}

func TestListAndReadFiles(t *testing.T) {
	f, cs := setup(t)
	f.handlers["GET /api/v4/projects/42/repository/tree"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"path": "app", "type": "tree"}, {"path": "app/main.py", "type": "blob"}, {"path": "Dockerfile", "type": "blob"},
		})
	}
	var files ListFilesOut
	mcpxtest.MustOK(t, cs, "gitlab_list_files", map[string]any{"project": "my-app"}, &files)
	if strings.Join(files.Files, ",") != "app/main.py,Dockerfile" {
		t.Fatalf("files %v", files.Files)
	}
	if q := f.last().Query; !strings.Contains(q, "recursive=true") {
		t.Fatalf("not recursive: %s", q)
	}

	f.handlers["GET /api/v4/projects/42/repository/files/app%2Fmain.py"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"size": 9, "encoding": "base64", "content": "cHJpbnQoMSkK"})
	}
	var file GetFileOut
	mcpxtest.MustOK(t, cs, "gitlab_get_file", map[string]any{"project": "my-app", "path": "app/main.py", "ref": "main"}, &file)
	if file.Content != "print(1)\n" {
		t.Fatalf("content %q", file.Content)
	}

	f.handlers["GET /api/v4/projects/42/repository/files/logo.png"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"size": 4, "encoding": "base64", "content": "iVBORw=="})
	}
	mcpxtest.MustErr(t, cs, "gitlab_get_file", map[string]any{"project": "my-app", "path": "logo.png", "ref": "main"}, "not a text file")
	mcpxtest.MustErr(t, cs, "gitlab_get_file", map[string]any{"project": "my-app", "path": "../secrets", "ref": "main"}, "path")
}

func TestRestoreFromTemplate(t *testing.T) {
	f, cs := setup(t)
	f.projects["/api/v4/projects/workbench%2Fapps%2Fmy-app"]["forked_from_project"] = map[string]any{"path_with_namespace": "workbench/templates/node-app"}
	f.handlers["GET /api/v4/projects/10/repository/files/uv.lock"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") != "main" {
			t.Errorf("template ref %q", r.URL.Query().Get("ref"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"size": 4, "encoding": "base64", "content": "bG9jaw=="})
	}
	f.handlers["GET /api/v4/projects/10/repository/files/pyproject.toml"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"size": 4, "encoding": "base64", "content": "cHJvag=="})
	}
	// pyproject.toml is still in the app; uv.lock was deleted.
	f.handlers["HEAD /api/v4/projects/42/repository/files/pyproject.toml"] = func(w http.ResponseWriter, r *http.Request) {}
	f.handlers["POST /api/v4/projects/42/repository/commits"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "abc123", "short_id": "abc", "title": "Restore"})
	}
	var out RestoreOut
	mcpxtest.MustOK(t, cs, "gitlab_restore_from_template", map[string]any{"project": "my-app", "paths": []string{"uv.lock", "pyproject.toml"}}, &out)
	if out.SHA != "abc123" || out.Template != "workbench/templates/node-app" || len(out.Restored) != 2 {
		t.Fatalf("unexpected %+v", out)
	}
	body := f.last().Body
	if body["branch"] != "main" || !strings.Contains(body["commit_message"].(string), "Workbench-Requester: alice@example.com") {
		t.Fatalf("commit %+v", body)
	}
	acts := body["actions"].([]any)
	a0, a1 := acts[0].(map[string]any), acts[1].(map[string]any)
	if a0["action"] != "create" || a0["content"] != "bG9jaw==" || a0["encoding"] != "base64" || a1["action"] != "update" {
		t.Fatalf("actions %+v", acts)
	}

	mcpxtest.MustErr(t, cs, "gitlab_restore_from_template", map[string]any{"project": "my-app", "paths": []string{"missing.txt"}}, "has no missing.txt")
	mcpxtest.MustErr(t, cs, "gitlab_restore_from_template", map[string]any{"project": "my-app", "paths": []string{"../etc"}}, "paths")
	mcpxtest.MustErr(t, cs, "gitlab_restore_from_template", map[string]any{"project": "my-app", "paths": []string{}}, "paths")

	// Forked from somewhere else: refused.
	f.projects["/api/v4/projects/workbench%2Fapps%2Fmy-app"]["forked_from_project"] = map[string]any{"path_with_namespace": "elsewhere/evil"}
	mcpxtest.MustErr(t, cs, "gitlab_restore_from_template", map[string]any{"project": "my-app", "paths": []string{"uv.lock"}}, "not a Workbench template")
	delete(f.projects["/api/v4/projects/workbench%2Fapps%2Fmy-app"], "forked_from_project")
	mcpxtest.MustErr(t, cs, "gitlab_restore_from_template", map[string]any{"project": "my-app", "paths": []string{"uv.lock"}}, "not created from a template")
}

func TestCreateDraftMergeRequestIsAlwaysADraftAndLinksTheIssue(t *testing.T) {
	f, cs := setup(t)
	f.handlers["POST /api/v4/projects/42/merge_requests"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"iid": 4, "project_id": 42, "title": "Draft: Fix export", "state": "opened", "draft": true,
			"source_branch": "wb/fix-export", "target_branch": "main"})
	}
	var out MergeRequest
	mcpxtest.MustOK(t, cs, "gitlab_create_draft_merge_request", map[string]any{"project": "my-app", "source_branch": "wb/fix-export",
		"title": "Fix export", "description": "Fixes the CSV export.", "issue_iid": 12}, &out)
	if out.IID != 4 || !out.Draft {
		t.Fatalf("unexpected %+v", out)
	}
	b := f.last().Body
	if b["title"] != "Draft: Fix export" || b["target_project_id"] != float64(42) {
		t.Fatalf("body %+v", b)
	}
	if d := b["description"].(string); !strings.Contains(d, "Closes #12") || !strings.Contains(d, "Opened via Workbench for alice@example.com.") {
		t.Fatalf("description %q", d)
	}
	// There is no way to ask for a non-draft: an unknown argument is refused.
	mcpxtest.MustErr(t, cs, "gitlab_create_draft_merge_request", map[string]any{"project": "my-app", "source_branch": "wb/x", "title": "x", "draft": false})
	mcpxtest.MustErr(t, cs, "gitlab_create_draft_merge_request", map[string]any{"project": "other/group/app", "source_branch": "wb/x", "title": "x"}, "outside the Workbench group")
}

func TestListMergeRequests(t *testing.T) {
	f, cs := setup(t)
	f.handlers["GET /api/v4/projects/42/merge_requests"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Next-Page", "2")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"iid": 7, "project_id": 42, "title": "Draft: Bump deps", "state": "opened", "draft": true, "source_branch": "wb/deps",
				"target_branch": "main", "author": map[string]any{"id": 5, "username": "workbench-bot"}},
			{"iid": 8, "project_id": 99, "title": "from elsewhere", "state": "opened"},
		})
	}
	var out ListMergeRequestsOut
	mcpxtest.MustOK(t, cs, "gitlab_list_merge_requests", map[string]any{"project": "my-app", "source_branch": "wb/deps", "per_page": 500}, &out)
	if len(out.MergeRequests) != 1 || out.NextPage != 2 || !out.MergeRequests[0].Draft || out.MergeRequests[0].Author != "workbench-bot" {
		t.Fatalf("unexpected %+v", out)
	}
	q := f.last().Query
	for _, want := range []string{"state=opened", "source_branch=wb%2Fdeps", "per_page=100", "page=1"} {
		if !strings.Contains(q, want) {
			t.Errorf("query %q lacks %s", q, want)
		}
	}
	mcpxtest.MustOK(t, cs, "gitlab_list_merge_requests", map[string]any{"project": "my-app", "state": "merged"}, &out)
	if !strings.Contains(f.last().Query, "state=merged") {
		t.Fatalf("query %q", f.last().Query)
	}
	n := f.count()
	mcpxtest.MustErr(t, cs, "gitlab_list_merge_requests", map[string]any{"project": "my-app", "state": "deleted"}, "invalid argument")
	mcpxtest.MustErr(t, cs, "gitlab_list_merge_requests", map[string]any{"project": "workbench/templates/node-app"}, "invalid argument")
	if f.count() != n {
		t.Fatal("bad arguments and out-of-group projects must be refused before calling GitLab")
	}
}

func TestGetMergeRequest(t *testing.T) {
	f, cs := setup(t)
	f.handlers["GET /api/v4/projects/42/merge_requests/7"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"iid": 7, "project_id": 42, "title": "Fix", "description": "Why", "state": "opened",
			"sha": "abc", "labels": []string{"bug"}, "head_pipeline": map[string]any{"id": 900, "status": "failed"}})
	}
	f.handlers["GET /api/v4/projects/42/merge_requests/7/diffs"] = func(w http.ResponseWriter, r *http.Request) {
		diffs := make([]map[string]any, MaxDiffFiles+1)
		for i := range diffs {
			diffs[i] = map[string]any{"old_path": fmt.Sprintf("f%d", i), "new_path": fmt.Sprintf("f%d", i), "diff": "+x\n"}
		}
		diffs[0]["diff"] = strings.Repeat("é", MaxDiffBytes) // two bytes each: cut, on a character boundary
		_ = json.NewEncoder(w).Encode(diffs)
	}
	f.handlers["GET /api/v4/projects/42/merge_requests/8"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"iid": 8, "project_id": 7, "title": "elsewhere"})
	}
	var out MergeRequestDetail
	mcpxtest.MustOK(t, cs, "gitlab_get_merge_request", map[string]any{"project": "my-app", "merge_request_iid": 7}, &out)
	if out.IID != 7 || out.Description != "Why" || out.PipelineStatus != "failed" || out.PipelineID != 900 || len(out.Diffs) != 0 {
		t.Fatalf("unexpected %+v", out)
	}
	mcpxtest.MustOK(t, cs, "gitlab_get_merge_request", map[string]any{"project": "my-app", "merge_request_iid": 7, "include_diffs": true}, &out)
	if len(out.Diffs) != MaxDiffFiles || !out.DiffsTruncated || !out.Diffs[0].Truncated || len(out.Diffs[0].Diff) > MaxDiffBytes ||
		!utf8.ValidString(out.Diffs[0].Diff) || out.Diffs[1].Truncated {
		t.Fatalf("diffs: %d truncated=%v first=%d", len(out.Diffs), out.DiffsTruncated, len(out.Diffs[0].Diff))
	}
	mcpxtest.MustErr(t, cs, "gitlab_get_merge_request", map[string]any{"project": "my-app", "merge_request_iid": 8}, "another project")
	mcpxtest.MustErr(t, cs, "gitlab_get_merge_request", map[string]any{"project": "my-app", "merge_request_iid": 9}, "not found")
	mcpxtest.MustErr(t, cs, "gitlab_get_merge_request", map[string]any{"project": "my-app"}, "merge_request_iid")
}

func TestCommentMergeRequest(t *testing.T) {
	f, cs := setup(t)
	f.handlers["GET /api/v4/projects/42/merge_requests/7"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"iid": 7, "project_id": 42, "state": "opened", "web_url": "https://gitlab.example.com/x/-/merge_requests/7"})
	}
	f.handlers["POST /api/v4/projects/42/merge_requests/7/notes"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 55})
	}
	var out Comment
	mcpxtest.MustOK(t, cs, "gitlab_comment_merge_request", map[string]any{"project": "my-app", "merge_request_iid": 7, "body": "The export test is flaky."}, &out)
	if out.ID != 55 || out.WebURL != "https://gitlab.example.com/x/-/merge_requests/7#note_55" {
		t.Fatalf("unexpected %+v", out)
	}
	if body := f.last().Body["body"].(string); !strings.HasPrefix(body, "The export test is flaky.") || !strings.Contains(body, "Workbench for alice@example.com") {
		t.Fatalf("body %q", body)
	}
	n := f.count()
	mcpxtest.MustErr(t, cs, "gitlab_comment_merge_request", map[string]any{"project": "my-app", "merge_request_iid": 7, "body": "  "}, "body")
	mcpxtest.MustErr(t, cs, "gitlab_comment_merge_request", map[string]any{"project": "my-app", "merge_request_iid": 7, "body": strings.Repeat("x", MaxCommentBytes+1)}, "body")
	mcpxtest.MustErr(t, cs, "gitlab_comment_merge_request", map[string]any{"project": "other/app", "merge_request_iid": 7, "body": "x"}, "invalid argument")
	if f.count() != n {
		t.Fatal("bad comments must be refused before calling GitLab")
	}
}

func TestMarkMergeRequestReady(t *testing.T) {
	f, cs := setup(t)
	mr := map[string]any{"iid": 7, "project_id": 42, "title": "Draft: Fix export", "state": "opened", "draft": true,
		"description": "Fix.\n\n---\nOpened via Workbench for alice@example.com.", "author": map[string]any{"id": 5},
		"head_pipeline": map[string]any{"id": 900, "status": "success"}}
	f.handlers["GET /api/v4/projects/42/merge_requests/7"] = func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(mr) }
	f.handlers["GET /api/v4/user"] = func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"id":5}`)) }
	f.handlers["PUT /api/v4/projects/42/merge_requests/7"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"iid": 7, "project_id": 42, "title": f.last().Body["title"], "state": "opened", "draft": false})
	}
	set := func(k string, v any) func() {
		old := mr[k]
		mr[k] = v
		return func() { mr[k] = old }
	}
	puts := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 0
		for _, r := range f.reqs {
			if r.Method == http.MethodPut {
				n++
			}
		}
		return n
	}
	args := map[string]any{"project": "my-app", "merge_request_iid": 7}

	undo := set("head_pipeline", map[string]any{"id": 901, "status": "failed"})
	mcpxtest.MustErr(t, cs, "gitlab_mark_merge_request_ready", args, "is failed")
	undo()
	undo = set("head_pipeline", nil)
	mcpxtest.MustErr(t, cs, "gitlab_mark_merge_request_ready", args, "no pipeline")
	undo()
	undo = set("author", map[string]any{"id": 6})
	mcpxtest.MustErr(t, cs, "gitlab_mark_merge_request_ready", args, "only its own")
	undo()
	undo = set("description", "Opened via Workbench for bob@example.com.")
	mcpxtest.MustErr(t, cs, "gitlab_mark_merge_request_ready", args, "only its own")
	undo()
	undo = set("state", "merged")
	mcpxtest.MustErr(t, cs, "gitlab_mark_merge_request_ready", args, "not open")
	undo()
	if puts() != 0 {
		t.Fatal("a refused call changed the merge request")
	}

	var out MergeRequest
	mcpxtest.MustOK(t, cs, "gitlab_mark_merge_request_ready", args, &out)
	if f.last().Body["title"] != "Fix export" || out.Draft || out.Title != "Fix export" {
		t.Fatalf("unexpected %+v, body %+v", out, f.last().Body)
	}
	undo = set("draft", false)
	mcpxtest.MustOK(t, cs, "gitlab_mark_merge_request_ready", args, &out)
	undo()
	if puts() != 1 {
		t.Fatal("an already-ready merge request is left alone")
	}
}

// The footer names who the bot works for: the crew Workbench's copy of
// this server sends, the bot when it is sent, and the person kagent
// forwards. A call with none of them no longer says "for unknown".
func TestCommentFooterNamesBotAndCrew(t *testing.T) {
	for _, c := range []struct {
		headers map[string]string
		want    string
	}{
		{map[string]string{mcpx.CrewHeader: "e2e", mcpx.BotHeader: "implementer"}, "<sub>Posted via Workbench by implementer for crew e2e.</sub>"},
		{map[string]string{mcpx.CrewHeader: "e2e", mcpx.BotHeader: "implementer", mcpx.UserIDHeader: "brett"},
			"<sub>Posted via Workbench by implementer for crew e2e, directed by brett.</sub>"},
		{map[string]string{mcpx.CrewHeader: "e2e"}, "<sub>Posted via Workbench for crew e2e.</sub>"},
		{map[string]string{mcpx.UserIDHeader: "alice@example.com"}, "<sub>Posted via Workbench for alice@example.com.</sub>"},
		{map[string]string{mcpx.CrewHeader: "<b>x</b>"}, "<sub>Posted via Workbench for crew bx/b.</sub>"},
		{nil, "<sub>Posted via Workbench.</sub>"},
	} {
		f, cs := setupWith(t, c.headers)
		f.handlers["GET /api/v4/projects/42/merge_requests/7"] = func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"iid": 7, "project_id": 42, "state": "opened", "sha": "abc",
				"head_pipeline": map[string]any{"id": 1, "status": "success", "sha": "abc"}})
		}
		f.handlers["POST /api/v4/projects/42/merge_requests/7/notes"] = func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 55})
		}
		mcpxtest.MustOK(t, cs, "gitlab_comment_merge_request", map[string]any{"project": "my-app", "merge_request_iid": 7, "body": "Done."}, nil)
		if body := f.last().Body["body"].(string); body != "Done.\n\n"+c.want || strings.Contains(body, "unknown") {
			t.Errorf("%v: %q", c.headers, body)
		}
	}
}

// A merge request comment is posted with the head commit's pipeline as it
// really is, whatever its wording (L13): unless the pipeline succeeded, the
// real state follows the comment, and a claim that checks passed is struck
// through. A comment on a merge request whose pipeline succeeded is left as
// written, and no comment is ever dropped.
func TestCommentChecksClaimIsCorrected(t *testing.T) {
	const head = "2c3a18e8aa11bb22cc33dd44ee55ff6677889900"
	const state = "**Checks, as Workbench read them:** "
	for _, c := range []struct {
		name     string
		pipeline any    // the merge request's head_pipeline
		list     string // GET .../merge_requests/7/pipelines
		body     string
		want     []string
		keep     bool
	}{
		{name: "failed", pipeline: map[string]any{"id": 900, "status": "failed", "sha": head}, body: "Fixed the date. All checks passed.",
			want: []string{"~~All checks passed~~", "not so: GitLab pipeline #900 on 2c3a18e8: failed (jobs: test, lint)", "Fixed the date.",
				state + "GitLab pipeline #900 on 2c3a18e8: failed (jobs: test, lint)."}},
		{name: "reworded", pipeline: map[string]any{"id": 900, "status": "failed", "sha": head},
			body: "Everything is green ✅ and the suite came back clean. Ready to merge.",
			want: []string{"Everything is green ✅ and the suite came back clean. Ready to merge.\n\n" + state +
				"GitLab pipeline #900 on 2c3a18e8: failed (jobs: test, lint)."}},
		{name: "reworded, pipeline succeeded", pipeline: map[string]any{"id": 902, "status": "success", "sha": head},
			body: "Everything is green ✅. Ready to merge.", keep: true},
		{name: "running", pipeline: map[string]any{"id": 901, "status": "running", "sha": head}, body: "CI is green now.",
			want: []string{"~~CI is green~~", "GitLab pipeline #901 on 2c3a18e8: running", state + "GitLab pipeline #901 on 2c3a18e8: running."}},
		{name: "older head pipeline, none on the head commit", pipeline: map[string]any{"id": 800, "status": "success", "sha": "0ld"}, list: `[]`,
			body: "the pipeline passed", want: []string{"~~pipeline passed~~", "no GitLab pipeline has run on 2c3a18e8 yet", state + "no GitLab pipeline has run on 2c3a18e8 yet."}},
		{name: "found among the MR's pipelines", pipeline: nil, list: `[{"id":905,"status":"success","sha":"` + head + `"}]`,
			body: "Checks pass.", keep: true},
		{name: "succeeded", pipeline: map[string]any{"id": 902, "status": "success", "sha": head}, body: "All checks passed.", keep: true},
		{name: "lookup fails", pipeline: nil, list: "", body: "All checks passed.",
			want: []string{"~~All checks passed~~", "Workbench could not read the GitLab pipeline on 2c3a18e8 to confirm this",
				state + "Workbench could not read the GitLab pipeline on 2c3a18e8."}},
		{name: "no claim", pipeline: map[string]any{"id": 903, "status": "failed", "sha": head}, body: "The checks failed on test.",
			want: []string{"The checks failed on test.\n\n" + state + "GitLab pipeline #903 on 2c3a18e8: failed."}},
	} {
		f, cs := setup(t)
		f.handlers["GET /api/v4/projects/42/merge_requests/7"] = func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"iid": 7, "project_id": 42, "state": "opened", "sha": head, "head_pipeline": c.pipeline})
		}
		if c.list != "" {
			f.handlers["GET /api/v4/projects/42/merge_requests/7/pipelines"] = func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(c.list)) }
		}
		f.handlers["GET /api/v4/projects/42/pipelines/900/jobs"] = func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("scope[]") != "failed" {
				t.Errorf("%s: only failed jobs are read: %s", c.name, r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`[{"id":1,"name":"test","status":"failed"},{"id":2,"name":"lint","status":"failed"}]`))
		}
		f.handlers["GET /api/v4/projects/42/pipelines/901/jobs"] = func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`[]`)) }
		f.handlers["POST /api/v4/projects/42/merge_requests/7/notes"] = func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 55})
		}
		mcpxtest.MustOK(t, cs, "gitlab_comment_merge_request", map[string]any{"project": "my-app", "merge_request_iid": 7, "body": c.body}, nil)
		body := f.last().Body["body"].(string)
		posted, _, _ := strings.Cut(body, "\n\n<sub>")
		if c.keep && posted != c.body {
			t.Errorf("%s: left as written: %q", c.name, body)
		}
		for _, w := range c.want {
			if !strings.Contains(posted, w) {
				t.Errorf("%s: want %q in %q", c.name, w, posted)
			}
		}
	}
}

func TestClaimsChecksPassed(t *testing.T) {
	for body, want := range map[string]bool{
		"All checks passed.": true, "all checks pass": true, "Checks pass": true, "The pipeline passed.": true,
		"CI is green": true, "Pipeline succeeded": true, "all tests passed": true, "checks are passing": true,
		"The checks failed.": false, "The pipeline is still running.": false, "I passed the date through.": false, "": false,
	} {
		if got := ClaimsChecksPassed(body); got != want {
			t.Errorf("%q: %v", body, got)
		}
	}
}

// A bot's branch must be named bot/<bot>/<issue>-<short-name>; when the
// caller says which bot it is, after itself. Other branches are not
// checked.
func TestBotBranchNames(t *testing.T) {
	for _, c := range []struct {
		bot, branch, err string
	}{
		{"", "bot/ci-watcher/21-fix-timezone-tests", ""},
		{"", "bot/implementer/21-next-meeting-date", ""},
		{"", "feature/x", ""},
		{"", "bot/ci-fix/fix-timezone-tests", "bot/<bot>/<issue number>-<short-name>"},
		{"", "bot/ci-watcher/0-x", "bot/<bot>/<issue number>-<short-name>"},
		{"", "bot/CI/21-x", "bot/<bot>/<issue number>-<short-name>"},
		{"ci-watcher", "bot/ci-fix/fix-timezone-tests", "bot/ci-watcher/<issue number>-<short-name>"},
		{"ci-watcher", "bot/ci-watcher/21-fix", ""},
		{"ci-watcher", "bot/implementer/21-fix", "after itself: bot/ci-watcher/21-"},
	} {
		f, cs := setupWith(t, map[string]string{mcpx.BotHeader: c.bot})
		f.handlers["POST /api/v4/projects/42/repository/branches"] = func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"name": r.URL.Query().Get("branch")})
		}
		f.handlers["POST /api/v4/projects/42/repository/commits"] = func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "abc"})
		}
		create := map[string]any{"project": "my-app", "branch": c.branch}
		commit := map[string]any{"project": "my-app", "branch": c.branch, "start_branch": "main", "message": "fix",
			"actions": []map[string]any{{"action": "update", "file_path": "a.txt", "content": "x"}}}
		if c.err == "" {
			mcpxtest.MustOK(t, cs, "gitlab_create_branch", create, nil)
			mcpxtest.MustOK(t, cs, "gitlab_commit_files", commit, nil)
			continue
		}
		n := f.count()
		mcpxtest.MustErr(t, cs, "gitlab_create_branch", create, c.err)
		mcpxtest.MustErr(t, cs, "gitlab_commit_files", commit, c.err)
		if f.count() != n {
			t.Errorf("%s: refused before calling GitLab", c.branch)
		}
	}
	// Committing to an existing branch (no start_branch) is not creating one.
	f, cs := setupWith(t, map[string]string{mcpx.BotHeader: "ci-watcher"})
	f.handlers["POST /api/v4/projects/42/repository/commits"] = func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "abc"})
	}
	mcpxtest.MustOK(t, cs, "gitlab_commit_files", map[string]any{"project": "my-app", "branch": "bot/implementer/21-next-meeting-date", "message": "fix CI",
		"actions": []map[string]any{{"action": "update", "file_path": "a.txt", "content": "x"}}}, nil)
}
