package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePubSub is enough of the Pub/Sub REST API for one topic and one
// subscription: published messages are pulled once, then redelivered only
// when their ack deadline is modified (a nack).
type fakePubSub struct {
	mu      sync.Mutex
	pending []pubsubMessage
	out     map[string]pubsubMessage
	acked   []string
	nacked  []string
	nackDur int
	n       int
}

func (f *fakePubSub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var in map[string]json.RawMessage
	_ = json.NewDecoder(r.Body).Decode(&in)
	switch {
	case r.URL.Path == "/v1/projects/p/topics/t:publish":
		var msgs []pubsubMessage
		_ = json.Unmarshal(in["messages"], &msgs)
		f.pending = append(f.pending, msgs...)
		_ = json.NewEncoder(w).Encode(map[string]any{"messageIds": []string{"1"}})
	case r.URL.Path == "/v1/projects/p/subscriptions/s:pull":
		var got []map[string]any
		for _, m := range f.pending {
			f.n++
			id := "ack" + string(rune('0'+f.n))
			f.out[id] = m
			got = append(got, map[string]any{"ackId": id, "message": m})
		}
		f.pending = nil
		_ = json.NewEncoder(w).Encode(map[string]any{"receivedMessages": got})
	case r.URL.Path == "/v1/projects/p/subscriptions/s:acknowledge":
		var ids []string
		_ = json.Unmarshal(in["ackIds"], &ids)
		f.acked = append(f.acked, ids...)
	case r.URL.Path == "/v1/projects/p/subscriptions/s:modifyAckDeadline":
		var ids []string
		_ = json.Unmarshal(in["ackIds"], &ids)
		_ = json.Unmarshal(in["ackDeadlineSeconds"], &f.nackDur)
		f.nacked = append(f.nacked, ids...)
		for _, id := range ids {
			f.pending = append(f.pending, f.out[id])
		}
	default:
		http.Error(w, "no such path "+r.URL.Path, http.StatusNotFound)
	}
}

func TestPubSub(t *testing.T) {
	fake := &fakePubSub{out: map[string]pubsubMessage{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ps := &PubSub{Config: PubSubConfig{Project: "p", Topic: "t", Subscription: "s", Endpoint: srv.URL}, Client: srv.Client(),
		Idle: time.Millisecond, NackDelay: 45 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := ps.Publish(ctx, pipeline("1", "failed")); err != nil {
		t.Fatal(err)
	}
	if fake.pending[0].Attributes["dedupeKey"] != "gitlab:pipeline:42:1:failed" {
		t.Fatalf("attributes %+v", fake.pending[0].Attributes)
	}
	fake.pending = append(fake.pending, pubsubMessage{Data: []byte("not json")})
	calls := 0
	done := make(chan struct{})
	go func() {
		_ = ps.Subscribe(ctx, func(_ context.Context, w WorkItem) error {
			calls++
			if calls == 1 {
				return errors.New("pool starting")
			}
			if w.DedupeKey != "gitlab:pipeline:42:1:failed" || w.Title != "Pipeline 1" {
				t.Errorf("item %+v", w)
			}
			close(done)
			return nil
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("not redelivered")
	}
	cancel()
	var acked, nacked, dur int
	for i := 0; i < 200 && acked < 2; i++ {
		time.Sleep(10 * time.Millisecond)
		fake.mu.Lock()
		acked, nacked, dur = len(fake.acked), len(fake.nacked), fake.nackDur
		fake.mu.Unlock()
	}
	if nacked != 1 || dur != 45 || acked != 2 {
		t.Fatalf("acked %d nacked %d (%ds)", acked, nacked, dur)
	}

	bad := &PubSub{Config: PubSubConfig{Project: "p", Topic: "missing", Endpoint: srv.URL}, Client: srv.Client()}
	if err := bad.Publish(context.Background(), pipeline("1", "failed")); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("publish to a missing topic: %v", err)
	}
}

type fakeJira struct {
	jql   []string
	pages map[string][]JiraIssue
	next  map[string]string
}

func (f *fakeJira) SearchIssues(_ context.Context, jql, token string) ([]JiraIssue, string, error) {
	f.jql = append(f.jql, jql)
	return f.pages[token], f.next[token], nil
}

func jiraIssue(key, updated string) JiraIssue {
	var i JiraIssue
	i.Key, i.Self = key, "https://acme.atlassian.net/rest/api/3/issue/1"
	i.Fields.Summary, i.Fields.Updated = "Thing", updated
	return i
}

func TestJiraPoller(t *testing.T) {
	pub := &capture{}
	fj := &fakeJira{pages: map[string][]JiraIssue{"": {jiraIssue("OPS-1", "u1")}, "p2": {jiraIssue("OPS-2", "u2"), {}}},
		next: map[string]string{"": "p2"}}
	now := fixed
	p := &JiraPoller{Search: fj, JQL: "project = OPS", Publisher: pub, Interval: 5 * time.Minute, now: func() time.Time { return now }}
	if err := p.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(pub.items) != 2 || pub.items[0].State != "polled" || pub.items[1].DedupeKey != "jira:OPS-2:u2" || len(pub.items[0].Raw) == 0 {
		t.Fatalf("published %+v", pub.items)
	}
	// First window: the interval plus the overlap.
	if fj.jql[0] != "(project = OPS) AND updated >= -7m ORDER BY updated ASC" || len(fj.jql) != 2 {
		t.Fatalf("jql %v", fj.jql)
	}
	// Later windows run from the last poll.
	now = now.Add(10 * time.Minute)
	_ = p.Poll(context.Background())
	if fj.jql[2] != "(project = OPS) AND updated >= -12m ORDER BY updated ASC" {
		t.Fatalf("second jql %v", fj.jql[2])
	}
	// The webhook and the poll agree on the dedupe key.
	hook, _ := parseJira([]byte(jiraEvent), fixed)
	var polled JiraIssue
	_ = json.Unmarshal([]byte(jiraEvent[strings.Index(jiraEvent, `"issue":`)+8:len(jiraEvent)-1]), &polled)
	if hook[0].DedupeKey != polled.workItem("polled", fixed).DedupeKey {
		t.Fatal("webhook and poll disagree")
	}
}

func TestJiraREST(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		if r.URL.Path != "/rest/api/3/search/jql" || user != "bot@example.com" || pass != "tok" || r.URL.Query().Get("jql") != "project = OPS" ||
			r.URL.Query().Get("nextPageToken") != "p2" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"issues":[{"key":"OPS-3","fields":{"updated":"u3","summary":"S"}}],"nextPageToken":"p3"}`))
	}))
	defer srv.Close()
	j := JiraREST{BaseURL: srv.URL, Email: "bot@example.com", Token: func() (string, error) { return "tok", nil }, Client: srv.Client()}
	issues, next, err := j.SearchIssues(context.Background(), "project = OPS", "p2")
	if err != nil || len(issues) != 1 || issues[0].Key != "OPS-3" || next != "p3" {
		t.Fatalf("%+v %q %v", issues, next, err)
	}
}

func TestHTTPWaker(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/activity" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := (HTTPWaker{URL: srv.URL + "/activity", Client: srv.Client()}).Wake(context.Background()); err != nil || hits != 1 {
		t.Fatalf("wake: %v %d", err, hits)
	}
	if err := (HTTPWaker{URL: srv.URL + "/nope", Client: srv.Client()}).Wake(context.Background()); err == nil {
		t.Fatal("a 404 is an error")
	}
}
