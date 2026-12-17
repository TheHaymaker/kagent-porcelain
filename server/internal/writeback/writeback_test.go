package writeback

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestAttributionLine(t *testing.T) {
	for _, tc := range []struct {
		a    Attribution
		want string
	}{
		{Attribution{Bot: "ci-watcher", Crew: "platform", PersonID: "alice", PersonName: "Alice Smith"},
			"Posted via Workbench by ci-watcher for crew platform, directed by Alice Smith."},
		{Attribution{Bot: "ci-watcher", PersonID: "alice"}, "Posted via Workbench by ci-watcher, directed by alice."},
		{Attribution{Bot: "ci-watcher", Trigger: "gitlab pipeline 31 failed"},
			"Posted via Workbench by ci-watcher, acting on its own on: gitlab pipeline 31 failed. No person directed this."},
	} {
		if got := tc.a.Line(); got != tc.want {
			t.Errorf("got %q\nwant %q", got, tc.want)
		}
	}
}

func TestWriterAuditsWithTheSameAttribution(t *testing.T) {
	rec := &audit.Memory{}
	gl := &Recorder{}
	w := &Writer{Adapters: map[string]Adapter{"gitlab": gl}, Audit: rec}
	item := store.WorkItem{ID: "wi_1", Source: "gitlab", Kind: "pipeline", ExternalID: "31", State: "failed", Bot: "ci-watcher", CrewID: "platform",
		DirectedBy: "alice", SessionID: "s1", ReplyTo: map[string]string{"project": "42", "mergeRequest": "7"}}
	ref, err := w.Write(context.Background(), ForWorkItem(item, "The unit tests fail on a flaky clock.", "Alice Smith"))
	if err != nil || ref != "recorded-1" {
		t.Fatal(ref, err)
	}
	text := gl.Posts[0].Text
	line := "Posted via Workbench by ci-watcher for crew platform, directed by Alice Smith."
	if !strings.HasPrefix(text, "The unit tests fail") || !strings.Contains(text, line) || gl.Posts[0].Ref["mergeRequest"] != "7" {
		t.Fatalf("posted %q", text)
	}
	e := rec.Events[0]
	if e.Type != Posted || e.ActorID != "bot:ci-watcher" || e.OnBehalfOfID != "alice" || e.SessionID != "s1" ||
		e.Detail["attribution"] != line || e.Detail["workItemId"] != "wi_1" || e.Detail["ref"] != "recorded-1" {
		t.Fatalf("audit %+v", e)
	}

	// No adapter for the source: refused, and the refusal is recorded.
	item.Source = "grafana"
	if _, err := w.Write(context.Background(), ForWorkItem(item, "x", "")); !errors.Is(err, ErrNoTarget) || rec.Events[1].Type != Failed {
		t.Fatalf("no adapter: %v %v", err, rec.Types())
	}
	// Adapter failure is recorded too.
	gl.Err = errors.New("boom")
	item.Source = "gitlab"
	if _, err := w.Write(context.Background(), ForWorkItem(item, "x", "")); err == nil || rec.Events[2].Detail["error"] != "boom" {
		t.Fatalf("adapter failure: %v", err)
	}
	if _, err := w.Write(context.Background(), Message{Body: "x"}); err == nil {
		t.Fatal("a message must name its bot")
	}
}

func TestGitLabAdapter(t *testing.T) {
	var paths []string
	var bodies []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Private-Token") != "glpat" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		paths = append(paths, r.URL.EscapedPath())
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		_, _ = w.Write([]byte(`{"id": 99}`))
	}))
	defer srv.Close()
	g := GitLab{BaseURL: srv.URL + "/", Token: func() (string, error) { return "glpat", nil }, Client: srv.Client()}
	ctx := context.Background()
	ref, err := g.Post(ctx, map[string]string{"project": "group/app", "mergeRequest": "7"}, "hello")
	if err != nil || !strings.HasSuffix(ref, "#note_99") {
		t.Fatal(ref, err)
	}
	_, _ = g.Post(ctx, map[string]string{"project": "42", "issue": "3"}, "hi")
	_, _ = g.Post(ctx, map[string]string{"project": "42", "commit": "abc"}, "yo")
	want := []string{"/api/v4/projects/group%2Fapp/merge_requests/7/notes", "/api/v4/projects/42/issues/3/notes", "/api/v4/projects/42/repository/commits/abc/comments"}
	for i := range want {
		if paths[i] != want[i] {
			t.Errorf("path %d: %s", i, paths[i])
		}
	}
	if bodies[0]["body"] != "hello" || bodies[2]["note"] != "yo" {
		t.Fatalf("bodies %v", bodies)
	}
	if _, err := g.Post(ctx, map[string]string{"project": "42"}, "x"); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("no target: %v", err)
	}
	bad := GitLab{BaseURL: srv.URL, Token: func() (string, error) { return "wrong", nil }, Client: srv.Client()}
	if _, err := bad.Post(ctx, map[string]string{"project": "42", "issue": "1"}, "x"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("unauthorized: %v", err)
	}
}

func TestJiraAdapter(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		if r.URL.Path != "/rest/api/3/issue/OPS-12/comment" || user != "bot@example.com" || pass != "tok" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"1","self":"https://acme.atlassian.net/rest/api/3/issue/1/comment/1"}`))
	}))
	defer srv.Close()
	j := Jira{BaseURL: srv.URL, Email: "bot@example.com", Token: func() (string, error) { return "tok", nil }, Client: srv.Client()}
	ref, err := j.Post(context.Background(), map[string]string{"issue": "OPS-12"}, "Line one\nline two\n\nSecond para")
	if err != nil || !strings.HasSuffix(ref, "/comment/1") {
		t.Fatal(ref, err)
	}
	doc := got["body"].(map[string]any)
	paras := doc["content"].([]any)
	if doc["type"] != "doc" || len(paras) != 2 || len(paras[0].(map[string]any)["content"].([]any)) != 3 {
		t.Fatalf("adf %v", doc)
	}
}

type teamsFake struct{ ref map[string]string }

func (f *teamsFake) Reply(_ context.Context, ref map[string]string, _ string) (string, error) {
	f.ref = ref
	return "activity-1", nil
}

func TestTeamsAdapterAndConfig(t *testing.T) {
	tf := &teamsFake{}
	w := New(Config{}, nil, tf, nil)
	if _, ok := w.Adapters["gitlab"]; ok {
		t.Fatal("gitlab without config")
	}
	ref, err := w.Write(context.Background(), Message{Target: Target{Source: "teams", Ref: map[string]string{"conversation": "19:abc", "replyTo": "m1"}},
		Body: "done", By: Attribution{Bot: "concierge", PersonID: "dana"}})
	if err != nil || ref != "activity-1" || tf.ref["replyTo"] != "m1" {
		t.Fatal(ref, err)
	}
	if _, err := (Teams{Replier: tf}).Post(context.Background(), map[string]string{}, "x"); !errors.Is(err, ErrNoTarget) {
		t.Fatal(err)
	}
	var c Config
	_ = json.Unmarshal([]byte(`{"gitlab":{"baseUrl":"not a url"},"jira":{"baseUrl":"https://x.atlassian.net"}}`), &c)
	if errs := c.Validate(); len(errs) != 2 {
		t.Fatalf("validate %v", errs)
	}
}

type fakeIntegrations struct {
	bindings map[string]Binding
	own      map[string]Adapter
}

func (f fakeIntegrations) WriteBackBinding(_ context.Context, id string) (Binding, error) {
	return f.bindings[id], nil
}

func (f fakeIntegrations) WriteBackAdapter(_ context.Context, id, _ string) (Adapter, bool, error) {
	a, ok := f.own[id]
	return a, ok, nil
}

// A reply to an integration's work item goes to that integration's project
// and server only, whatever the webhook body said (review H5).
func TestWriteBackIsBoundToTheIntegration(t *testing.T) {
	ctx := context.Background()
	own := &Recorder{}
	server := &Recorder{BaseURL: "https://gitlab.com"}
	jiraServer := &Recorder{BaseURL: "https://acme.atlassian.net"}
	ints := fakeIntegrations{
		bindings: map[string]Binding{
			"gl-own":   {Found: true, Name: "own", Kind: "gitlab", BaseURL: "https://gitlab.example", Target: "g/own"},
			"gl-same":  {Found: true, Name: "same", Kind: "gitlab", BaseURL: "https://GitLab.com/", Target: "acme/app"},
			"gl-other": {Found: true, Name: "other", Kind: "gitlab", BaseURL: "https://gitlab.evil.example", Target: "acme/app"},
			"jira":     {Found: true, Name: "ops", Kind: "jira", BaseURL: "https://acme.atlassian.net", Target: "OPS"},
			"alerts":   {Found: true, Name: "alerts", Kind: "cloudmonitoring"},
		},
		own: map[string]Adapter{"gl-own": own},
	}
	w := &Writer{Adapters: map[string]Adapter{"gitlab": server, "jira": jiraServer}, Integrations: ints, Audit: &audit.Memory{}}
	item := func(integration, source string, ref map[string]string) store.WorkItem {
		return store.WorkItem{ID: "wi_" + integration, Source: source, Kind: "issue", Bot: "triage", CrewID: "ops", ReplyTo: ref,
			IntegrationID: integration}
	}
	write := func(it store.WorkItem) error {
		_, err := w.Write(ctx, ForWorkItem(it, "Looked at it.", ""))
		return err
	}
	// Own credential: the project is the integration's, not the body's.
	if err := write(item("gl-own", "gitlab", map[string]string{"project": "999", "issue": "4"})); err != nil {
		t.Fatal(err)
	}
	if len(own.Posts) != 1 || own.Posts[0].Ref["project"] != "g/own" || own.Posts[0].Ref["issue"] != "4" {
		t.Fatalf("own credential: %+v", own.Posts)
	}
	// No credential, same server as the server-wide adapter: allowed, still
	// on the integration's project.
	if err := write(item("gl-same", "gitlab", map[string]string{"project": "platform/secret", "issue": "4"})); err != nil {
		t.Fatal(err)
	}
	if len(server.Posts) != 1 || server.Posts[0].Ref["project"] != "acme/app" {
		t.Fatalf("server-wide on the same server: %+v", server.Posts)
	}
	// No credential, another server: the server-wide token is not used.
	for name, it := range map[string]store.WorkItem{
		"another server":       item("gl-other", "gitlab", map[string]string{"project": "acme/app", "issue": "4"}),
		"jira outside project": item("jira", "jira", map[string]string{"issue": "PLAT-1"}),
		"jira no issue":        item("jira", "jira", map[string]string{}),
		"gone":                 item("deleted", "gitlab", map[string]string{"project": "acme/app", "issue": "4"}),
		"wrong source":         item("gl-same", "jira", map[string]string{"issue": "OPS-1"}),
		"alert kind":           item("alerts", "cloudmonitoring", map[string]string{"x": "y"}),
	} {
		if err := write(it); !errors.Is(err, ErrNoTarget) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(server.Posts) != 1 || len(jiraServer.Posts) != 0 {
		t.Fatalf("refused replies were posted: %+v %+v", server.Posts, jiraServer.Posts)
	}
	// A Jira issue in the project goes through on the same server.
	if err := write(item("jira", "jira", map[string]string{"issue": "ops-7"})); err != nil || len(jiraServer.Posts) != 1 {
		t.Fatalf("jira in project: %v %+v", err, jiraServer.Posts)
	}
}

func TestSameServer(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"https://gitlab.com", "https://GITLAB.com/", true},
		{"https://gitlab.com/gl", "https://gitlab.com/gl/", true},
		{"https://gitlab.com", "http://gitlab.com", false},
		{"https://gitlab.com", "https://gitlab.com.evil.example", false},
		{"https://gitlab.com/a", "https://gitlab.com/b", false},
		{"", "https://gitlab.com", false},
	} {
		if got := sameServer(tc.a, tc.b); got != tc.want {
			t.Errorf("sameServer(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
}
