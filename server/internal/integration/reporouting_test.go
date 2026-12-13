package integration

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// repoGitLab serves one project's default branch and routing file.
type repoGitLab struct {
	*httptest.Server
	mu     sync.Mutex
	file   string // the routing file's text; "" means the repository has none
	commit string
	branch string
	status int // when set, every answer has this status
}

func newRepoGitLab(t *testing.T) *repoGitLab {
	f := &repoGitLab{branch: "main"}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.status != 0 {
			w.WriteHeader(f.status)
			return
		}
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/acme%2Fsample":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "path_with_namespace": "acme/sample", "default_branch": f.branch})
		case "/api/v4/projects/acme%2Fsample/repository/files/.workbench%2Frouting.yaml":
			if f.file == "" || r.URL.Query().Get("ref") != f.branch {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"404 File Not Found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(f.file)),
				"last_commit_id": f.commit})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *repoGitLab) set(file, commit string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.file, f.commit, f.status = file, commit, 0
}

const goodRouting = "rules:\n  - name: bugs\n    match: {kind: issue, label: bug}\n    bot: triage\n"

// A repository's file is read, validated and put in force; an invalid or
// unreadable newer file keeps the last good rules and says why; a removed
// file hands the repository back to the central rules.
func TestSyncRepoRouting(t *testing.T) {
	f := newFixture(t)
	gl := newRepoGitLab(t)
	i, err := f.s.CreateIntegration(ctx, store.Integration{Kind: KindGitLab, Name: "sample", URL: gl.URL + "/acme/sample", BaseURL: gl.URL,
		Target: "acme/sample", CrewID: f.crew, Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SyncRepoRouting(ctx, i.ID); err == nil {
		t.Fatal("an integration that feeds no app has no routing file to read")
	}
	app, err := f.s.LinkApp(ctx, store.App{Name: "sample", OwnerID: "mallory", RepositoryURL: gl.URL + "/acme/sample", CrewID: f.crew}, i.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := f.svc.RepoRules(ctx, app.ID); err != nil || r != nil {
		t.Fatalf("never read: %v %v", r, err)
	}

	// No file: nothing in force, and nothing wrong.
	rr, err := f.svc.SyncRepoRouting(ctx, i.ID)
	if err != nil || rr.Rules != "" || rr.Problem != "" || rr.CheckedAt.IsZero() {
		t.Fatalf("no file: %+v %v", rr, err)
	}
	if r, _ := f.svc.RepoRules(ctx, app.ID); r != nil {
		t.Fatalf("no file means the central rules: %+v", r)
	}

	// A good file is put in force, with its commit.
	gl.set(goodRouting, "1111111111aaaaaaaaaa")
	rr, err = f.svc.SyncRepoRouting(ctx, i.ID)
	if err != nil || rr.Rules != goodRouting || rr.Commit != "1111111111aaaaaaaaaa" || rr.Version == "" || rr.Problem != "" {
		t.Fatalf("good file: %+v %v", rr, err)
	}
	good := rr
	rules, err := f.svc.RepoRules(ctx, app.ID)
	if err != nil || rules == nil || len(rules.Rules) != 1 || rules.Rules[0].Crew != "payments" || rules.Version != good.Version ||
		rules.Origin != ".workbench/routing.yaml@11111111" {
		t.Fatalf("rules in force: %+v %v", rules, err)
	}
	if d := rules.Route(ingest.WorkItem{Source: "gitlab", Kind: "issue", Labels: []string{"bug"}}); d.Bot != "triage" || d.Crew != "payments" {
		t.Fatalf("routes to the app's crew: %+v", d)
	}

	// An invalid newer file keeps the last good rules and says why, for
	// each way a file can be wrong.
	for name, bad := range map[string]string{
		"another crew": "rules:\n  - name: x\n    match: {kind: issue}\n    bot: triage\n    crew: search\n",
		"no bot":       "rules:\n  - name: x\n    match: {kind: issue}\n",
		"not yaml":     "rules: [",
	} {
		gl.set(bad, "2222222222bbbbbbbbbb")
		rr, err = f.svc.SyncRepoRouting(ctx, i.ID)
		if err != nil || rr.Rules != goodRouting || rr.Commit != good.Commit || rr.Version != good.Version ||
			rr.Problem == "" || rr.ProblemCommit != "2222222222bbbbbbbbbb" {
			t.Fatalf("%s: %+v %v", name, rr, err)
		}
		if r, _ := f.svc.RepoRules(ctx, app.ID); r == nil || r.Version != good.Version {
			t.Fatalf("%s: the last good rules stay in force: %+v", name, r)
		}
	}
	if !strings.Contains(rr.Problem, "yaml") && !strings.Contains(rr.Problem, "rules") {
		t.Fatalf("the problem says why: %q", rr.Problem)
	}

	// GitLab refusing the read keeps them too.
	gl.mu.Lock()
	gl.status = http.StatusUnauthorized
	gl.mu.Unlock()
	rr, err = f.svc.SyncRepoRouting(ctx, i.ID)
	if err != nil || rr.Rules != goodRouting || !strings.Contains(rr.Problem, "could not read") || rr.ProblemCommit != "" {
		t.Fatalf("unreadable: %+v %v", rr, err)
	}

	// A fixed file clears the problem and takes over.
	fixed := goodRouting + "default: {action: ignore}\n"
	gl.set(fixed, "3333333333cccccccccc")
	rr, err = f.svc.SyncRepoRouting(ctx, i.ID)
	if err != nil || rr.Rules != fixed || rr.Commit != "3333333333cccccccccc" || rr.Problem != "" || rr.Version == good.Version {
		t.Fatalf("fixed: %+v %v", rr, err)
	}
	if r, _ := f.svc.RepoRules(ctx, app.ID); r == nil || r.Version != rr.Version || r.Default == nil {
		t.Fatalf("the new file is in force: %+v", r)
	}

	// The syncer reads every linked repository; a removed file hands the
	// repository back to the central rules.
	gl.set("", "")
	(&RepoRoutingSyncer{Service: f.svc}).Round(ctx)
	if got, err := f.s.GetRepoRouting(ctx, app.ID); err != nil || got.Rules != "" || got.Commit != "" || got.Problem != "" {
		t.Fatalf("removed: %+v %v", got, err)
	}
	if r, _ := f.svc.RepoRules(ctx, app.ID); r != nil {
		t.Fatalf("removed file: %+v", r)
	}

	// An archived app's rules are no longer used.
	gl.set(goodRouting, "4444444444dddddddddd")
	if _, err := f.svc.SyncRepoRouting(ctx, i.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetAppStatus(ctx, app.ID, store.AppArchived); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.svc.RepoRules(ctx, app.ID); r != nil {
		t.Fatalf("archived app: %+v", r)
	}
}
