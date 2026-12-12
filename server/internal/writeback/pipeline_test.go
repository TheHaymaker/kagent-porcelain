package writeback

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const headSHA = "2c3a18e8aa11bb22cc33dd44ee55ff6677889900"

// fakeGitLab answers the reads the pipeline check makes and records notes.
type fakeGitLab struct {
	mu       sync.Mutex
	pipeline map[string]any // MR 1's head_pipeline
	notes    []string
	paths    []string
}

func (f *fakeGitLab) lastNote() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.notes[len(f.notes)-1]
}

func (f *fakeGitLab) reads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.paths)
}

func (f *fakeGitLab) set(p map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pipeline = p
}

func (f *fakeGitLab) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, r.Method+" "+r.URL.Path)
	if r.Header.Get("Private-Token") != "tok" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v4/projects/7/merge_requests":
		_, _ = w.Write([]byte(`[{"iid":3,"source_branch":"feature/x"},{"iid":1,"source_branch":"bot/implementer/21-next-meeting-date"}]`))
	case "GET /api/v4/projects/7/merge_requests/1":
		_ = json.NewEncoder(w).Encode(map[string]any{"iid": 1, "sha": headSHA, "head_pipeline": f.pipeline})
	case "GET /api/v4/projects/7/merge_requests/1/pipelines":
		_, _ = w.Write([]byte(`[]`))
	case "GET /api/v4/projects/7/pipelines/900/jobs":
		_, _ = w.Write([]byte(`[{"name":"test"}]`))
	case "POST /api/v4/projects/7/merge_requests/1/notes", "POST /api/v4/projects/7/issues/21/notes":
		var in struct {
			Body string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.notes = append(f.notes, in.Body)
		_, _ = w.Write([]byte(`{"id":5}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestReplyClaimingChecksPassedIsChecked(t *testing.T) {
	f := &fakeGitLab{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	rec := &audit.Memory{}
	w := &Writer{Adapters: map[string]Adapter{"gitlab": GitLab{BaseURL: srv.URL, Token: func() (string, error) { return "tok", nil }, Client: srv.Client()}}, Audit: rec}
	mrItem := store.WorkItem{ID: "wi_1", Source: "gitlab", Kind: "merge_request", Bot: "implementer", CrewID: "e2e",
		ReplyTo: map[string]string{"project": "7", "mergeRequest": "1"}}
	issueItem := store.WorkItem{ID: "wi_2", Source: "gitlab", Kind: "issue", Bot: "implementer", CrewID: "e2e",
		ReplyTo: map[string]string{"project": "7", "issue": "21"}}
	post := func(item store.WorkItem, body string) string {
		t.Helper()
		if _, err := w.Write(context.Background(), ForWorkItem(item, body, "")); err != nil {
			t.Fatal(err)
		}
		return f.lastNote()
	}

	// MR !1's pipeline on its head commit failed: the claim is corrected.
	f.set(map[string]any{"id": 900, "status": "failed", "sha": headSHA})
	got := post(mrItem, "Fixed the time zone. All checks passed.")
	if !strings.HasPrefix(got, "Fixed the time zone. ~~All checks passed~~ **(not so: GitLab pipeline #900 on 2c3a18e8: failed (jobs: test))**") ||
		!strings.Contains(got, "Posted via Workbench by implementer for crew e2e") {
		t.Fatalf("corrected: %q", got)
	}
	if e := rec.Events[len(rec.Events)-1]; e.Detail["checksCorrected"] != "GitLab pipeline #900 on 2c3a18e8: failed (jobs: test)" {
		t.Fatalf("audited: %+v", e.Detail)
	}

	// An issue reply about the bot's merge request: the open MR from
	// bot/implementer/21-… is found and checked.
	f.set(map[string]any{"id": 901, "status": "running", "sha": headSHA})
	if got := post(issueItem, "Opened !1; CI is green."); !strings.Contains(got, "~~CI is green~~ **(not so: GitLab pipeline #901 on 2c3a18e8: running)**") {
		t.Fatalf("issue reply: %q", got)
	}

	// No pipeline on the head commit (the head pipeline ran on an older one).
	f.set(map[string]any{"id": 800, "status": "success", "sha": "0ldc0mm1t"})
	if got := post(mrItem, "The pipeline passed."); !strings.Contains(got, "no GitLab pipeline has run on 2c3a18e8 yet") {
		t.Fatalf("none: %q", got)
	}

	// It succeeded: the reply is posted as written.
	f.set(map[string]any{"id": 902, "status": "success", "sha": headSHA})
	if got := post(mrItem, "All checks passed."); !strings.HasPrefix(got, "All checks passed.\n\n---\n") {
		t.Fatalf("as written: %q", got)
	}

	// A reply without the claim reads nothing.
	n := f.reads()
	if got := post(mrItem, "Pushed a fix; the pipeline is running."); !strings.HasPrefix(got, "Pushed a fix; the pipeline is running.") || f.reads() != n+1 {
		t.Fatalf("no claim: %q", got)
	}

	// GitLab cannot be read: the reply still goes out, the claim marked.
	bad := &Writer{Adapters: map[string]Adapter{"gitlab": GitLab{BaseURL: srv.URL, Token: func() (string, error) { return "tok", nil }, Client: srv.Client()}}}
	gone := mrItem
	gone.ReplyTo = map[string]string{"project": "7", "mergeRequest": "1"}
	f.set(nil)
	srvDown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			f.ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srvDown.Close()
	bad.Adapters["gitlab"] = GitLab{BaseURL: srvDown.URL, Token: func() (string, error) { return "tok", nil }, Client: srvDown.Client()}
	if _, err := bad.Write(context.Background(), ForWorkItem(gone, "All checks passed.", "")); err != nil {
		t.Fatal(err)
	}
	if got := f.lastNote(); !strings.Contains(got, "~~All checks passed~~ **(Workbench could not read the GitLab pipeline on the head commit to confirm this)**") {
		t.Fatalf("unconfirmed: %q", got)
	}
}

func TestHeadPipelineForTheBotsPrompt(t *testing.T) {
	f := &fakeGitLab{pipeline: map[string]any{"id": 900, "status": "failed", "sha": headSHA}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	w := &Writer{Adapters: map[string]Adapter{"gitlab": GitLab{BaseURL: srv.URL, Token: func() (string, error) { return "tok", nil }, Client: srv.Client()}}}
	p, ok, err := w.HeadPipeline(context.Background(), "", Target{Source: "gitlab", Ref: map[string]string{"project": "7", "mergeRequest": "1"}}, "")
	if err != nil || !ok || p.String() != "GitLab pipeline #900 on 2c3a18e8: failed (jobs: test)" || p.MergeRequest != "1" {
		t.Fatalf("%+v %v %v", p, ok, err)
	}
	// Sources without CI, and targets naming nothing, have nothing to read.
	if _, ok, err := w.HeadPipeline(context.Background(), "", Target{Source: "jira", Ref: map[string]string{"issue": "OPS-1"}}, ""); ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, ok, err := w.HeadPipeline(context.Background(), "", Target{Source: "gitlab", Ref: map[string]string{"project": "7"}}, ""); ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestClaimsChecksPassed(t *testing.T) {
	for text, want := range map[string]bool{
		"All checks passed.": true, "all checks pass": true, "Checks pass": true, "The pipeline passed.": true,
		"CI is green": true, "Pipeline succeeded": true, "all tests passed": true, "checks are passing": true,
		"The checks failed.": false, "The pipeline is still running.": false, "I passed the date through.": false, "": false,
	} {
		if got := ClaimsChecksPassed(text); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}
