package heartbeat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeGitLab struct {
	pipeline Pipeline
	mrs      []MergeRequest
	calls    int
}

func (f *fakeGitLab) LatestPipeline(context.Context, string, string) (Pipeline, bool, error) {
	f.calls++
	return f.pipeline, f.pipeline.ID != 0, nil
}
func (f *fakeGitLab) OpenMergeRequests(context.Context, string, string) ([]MergeRequest, error) {
	f.calls++
	return f.mrs, nil
}

type fakeJira struct{ issues []Issue }

func (f *fakeJira) Search(context.Context, string, int) ([]Issue, error) { return f.issues, nil }

// memTargets keeps targets in memory.
type memTargets struct {
	targets []Target
	saved   map[string]json.RawMessage
}

func (m *memTargets) HeartbeatTargets(context.Context) ([]Target, error) { return m.targets, nil }
func (m *memTargets) SaveHeartbeat(_ context.Context, id string, state json.RawMessage, at time.Time) error {
	if m.saved == nil {
		m.saved = map[string]json.RawMessage{}
	}
	m.saved[id] = state
	for i := range m.targets {
		if m.targets[i].ID == id {
			m.targets[i].State = state
			m.targets[i].LastBeat = &at
		}
	}
	return nil
}

// fakeStarter stands in for the model: every call is a session started.
type fakeStarter struct {
	summaries []string
	fail      bool
}

func (f *fakeStarter) StartHeartbeatSession(_ context.Context, t Target, summary string) (string, error) {
	if f.fail {
		return "", errors.New("kagent unavailable")
	}
	f.summaries = append(f.summaries, t.Name+": "+summary)
	return "sess-" + t.ID, nil
}

func newScheduler(gl *fakeGitLab, targets ...Target) (*Scheduler, *memTargets, *fakeStarter, *time.Time) {
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	mt := &memTargets{targets: targets}
	st := &fakeStarter{}
	s := &Scheduler{Targets: mt, Watchers: Factory{GitLab: gl, Jira: &fakeJira{}, HTTP: http.DefaultClient}, Starter: st,
		Now: func() time.Time { return now }}
	return s, mt, st, &now
}

func TestQuietBotStartsNoSession(t *testing.T) {
	gl := &fakeGitLab{pipeline: Pipeline{ID: 7, Status: "success", SHA: "abcdef1234"}}
	s, _, st, now := newScheduler(gl, Target{ID: "b1", Name: "ci-watcher", Kind: KindGitLabPipeline,
		Config: map[string]any{"project": "apps/cat", "ref": "main"}, Interval: 5 * time.Minute})
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		if _, err := s.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		*now = now.Add(5 * time.Minute)
	}
	if len(st.summaries) != 0 {
		t.Fatalf("nothing changed, yet %d sessions started: %v", len(st.summaries), st.summaries)
	}
	if gl.calls != 20 {
		t.Fatalf("expected one check per interval, got %d", gl.calls)
	}
}

func TestNotDueIsNotChecked(t *testing.T) {
	gl := &fakeGitLab{pipeline: Pipeline{ID: 7, Status: "success"}}
	s, _, _, now := newScheduler(gl, Target{ID: "b1", Kind: KindGitLabPipeline,
		Config: map[string]any{"project": "p", "ref": "main"}, Interval: 10 * time.Minute})
	ctx := context.Background()
	_, _ = s.RunOnce(ctx)
	*now = now.Add(9 * time.Minute)
	r, _ := s.RunOnce(ctx)
	if r.Checked != 0 || gl.calls != 1 {
		t.Fatalf("checked before due: %+v, calls %d", r, gl.calls)
	}
	*now = now.Add(time.Minute)
	if r, _ := s.RunOnce(ctx); r.Checked != 1 {
		t.Fatal("due target not checked")
	}
}

func TestChangeStartsOneSession(t *testing.T) {
	gl := &fakeGitLab{pipeline: Pipeline{ID: 7, Status: "success", SHA: "abcdef1234"}}
	s, _, st, now := newScheduler(gl, Target{ID: "b1", Name: "ci", Kind: KindGitLabPipeline,
		Config: map[string]any{"project": "apps/cat", "ref": "main", "notifyOn": []any{"failed"}}, Interval: time.Minute})
	ctx := context.Background()
	step := func() Report {
		r, err := s.RunOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		*now = now.Add(time.Minute)
		return r
	}
	step() // baseline
	gl.pipeline = Pipeline{ID: 8, Status: "running"}
	if r := step(); len(r.Started) != 0 {
		t.Fatal("running is not in notifyOn")
	}
	gl.pipeline = Pipeline{ID: 8, Status: "failed", SHA: "1234567890", WebURL: "https://gitlab/p/8"}
	if r := step(); len(r.Started) != 1 || r.Started[0] != "sess-b1" {
		t.Fatalf("failure should start a session: %+v", r)
	}
	if !strings.Contains(st.summaries[0], "is now failed") || !strings.Contains(st.summaries[0], "https://gitlab/p/8") {
		t.Fatalf("summary: %s", st.summaries[0])
	}
	step()
	if len(st.summaries) != 1 {
		t.Fatal("the same failure must not start a second session")
	}
}

func TestFailedStartIsRetried(t *testing.T) {
	gl := &fakeGitLab{pipeline: Pipeline{ID: 1, Status: "success"}}
	s, _, st, now := newScheduler(gl, Target{ID: "b1", Kind: KindGitLabPipeline, Config: map[string]any{"project": "p", "ref": "main"}})
	ctx := context.Background()
	_, _ = s.RunOnce(ctx)
	*now = now.Add(time.Minute)
	gl.pipeline.Status = "failed"
	st.fail = true
	if r, _ := s.RunOnce(ctx); r.Failures != 1 {
		t.Fatalf("%+v", r)
	}
	st.fail = false
	*now = now.Add(time.Minute)
	if r, _ := s.RunOnce(ctx); len(r.Started) != 1 {
		t.Fatal("a change whose session failed to start must be reported again")
	}
}

func TestMergeRequestWatcher(t *testing.T) {
	gl := &fakeGitLab{mrs: []MergeRequest{{IID: 1, Title: "a", UpdatedAt: "t1", SHA: "s1"}}}
	w := MergeRequestWatcher{GitLab: gl, Project: "p"}
	ctx := context.Background()
	changed, st, _, _ := w.Check(ctx, nil)
	if changed {
		t.Fatal("baseline")
	}
	if changed, st, _, _ = w.Check(ctx, st); changed {
		t.Fatal("no change")
	}
	gl.mrs = append(gl.mrs, MergeRequest{IID: 2, Title: "b", UpdatedAt: "t1", SHA: "s2"})
	gl.mrs[0].SHA = "s1b"
	changed, st, sum, _ := w.Check(ctx, st)
	if !changed || !strings.Contains(sum, "!2 opened") || !strings.Contains(sum, "!1 updated") {
		t.Fatalf("%v %s", changed, sum)
	}
	gl.mrs = gl.mrs[1:]
	if changed, _, _, _ = w.Check(ctx, st); changed {
		t.Fatal("a closed merge request is not news")
	}
}

func TestJQLWatcher(t *testing.T) {
	j := &fakeJira{issues: []Issue{{Key: "OPS-1", Updated: "u1"}}}
	w := JQLWatcher{Jira: j, JQL: "project = OPS"}
	ctx := context.Background()
	_, st, _, _ := w.Check(ctx, nil)
	j.issues = []Issue{{Key: "OPS-2", Summary: "Login broken", Updated: "u1"}}
	changed, st, sum, _ := w.Check(ctx, st)
	if !changed || !strings.Contains(sum, "OPS-2 new: Login broken") || !strings.Contains(sum, "OPS-1 no longer matches") {
		t.Fatalf("%s", sum)
	}
	if changed, _, _, _ := w.Check(ctx, st); changed {
		t.Fatal("same set")
	}
}

func TestAlertWatcher(t *testing.T) {
	state := "OPEN"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"incident":{"state":"` + state + `"}}`))
	}))
	defer srv.Close()
	w := AlertWatcher{HTTP: srv.Client(), URL: srv.URL, Field: "incident.state"}
	ctx := context.Background()
	_, st, _, _ := w.Check(ctx, nil)
	if changed, _, _, _ := w.Check(ctx, st); changed {
		t.Fatal("no change")
	}
	state = "CLOSED"
	changed, _, sum, err := w.Check(ctx, st)
	if err != nil || !changed || !strings.Contains(sum, `"OPEN" to "CLOSED"`) {
		t.Fatalf("%v %s %v", changed, sum, err)
	}
	plain := AlertWatcher{HTTP: srv.Client(), URL: srv.URL}
	if _, st, _, _ := plain.Check(ctx, nil); string(st) != `{"status":"ok"}` {
		t.Fatalf("%s", st)
	}
}

func TestGitLabClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.EscapedPath(), "/projects/apps%2Fcat/pipelines") && r.URL.Query().Get("ref") == "main":
			_, _ = w.Write([]byte(`[{"id":9,"status":"failed","sha":"abc","web_url":"u"}]`))
		case strings.HasSuffix(r.URL.EscapedPath(), "/merge_requests") && r.URL.Query().Get("state") == "opened":
			_, _ = w.Write([]byte(`[{"iid":3,"title":"t","sha":"s","updated_at":"x"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := GitLabClient{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	p, ok, err := c.LatestPipeline(context.Background(), "apps/cat", "main")
	if err != nil || !ok || p.ID != 9 || p.Status != "failed" {
		t.Fatalf("%+v %v %v", p, ok, err)
	}
	mrs, err := c.OpenMergeRequests(context.Background(), "apps/cat", "")
	if err != nil || len(mrs) != 1 || mrs[0].IID != 3 {
		t.Fatalf("%+v %v", mrs, err)
	}
}

func TestJiraClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "bot@example.com" || p != "tok" || r.URL.Query().Get("jql") != "project = OPS" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"issues":[{"key":"OPS-1","fields":{"summary":"s","updated":"u"}}]}`))
	}))
	defer srv.Close()
	c := JiraClient{BaseURL: srv.URL, Email: "bot@example.com", Token: "tok", HTTP: srv.Client()}
	got, err := c.Search(context.Background(), "project = OPS", 10)
	if err != nil || len(got) != 1 || got[0].Key != "OPS-1" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestValidateConfig(t *testing.T) {
	if err := ValidateConfig(KindJiraJQL, map[string]any{"jql": "x", "apiToken": "secret"}); err == nil {
		t.Fatal("a credential in watcher config must be refused")
	}
	if err := ValidateConfig(KindGitLabPipeline, map[string]any{"project": "p"}); err == nil {
		t.Fatal("ref is required")
	}
	if err := ValidateConfig("cron", nil); err == nil {
		t.Fatal("unknown kind")
	}
	if err := ValidateConfig(KindHTTPAlert, map[string]any{"url": "file:///etc/passwd"}); err == nil {
		t.Fatal("non-http url")
	}
}
