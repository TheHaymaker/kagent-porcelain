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
