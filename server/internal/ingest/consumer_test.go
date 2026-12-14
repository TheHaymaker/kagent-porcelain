package ingest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

type countWaker struct{ n int }

func (c *countWaker) Wake(context.Context) error { c.n++; return errors.New("waker unreachable") }

const testRules = `
rules:
  - name: quiet
    match: {source: gitlab, kind: pipeline, state: success}
    action: ignore
  - name: ci
    match: {source: gitlab, kind: [pipeline, merge_request]}
    bot: ci-watcher
    crew: platform
`

func newConsumer(t *testing.T) (*Consumer, *store.Store, *FakeStarter, *countWaker, *audit.Memory) {
	s := testdb.New(t)
	st, wk, rec := &FakeStarter{}, &countWaker{}, &audit.Memory{}
	c := &Consumer{Store: s, Starter: st, Waker: wk, Audit: rec, MaxAttempts: 3}
	r, err := ParseRules([]byte(testRules))
	if err != nil {
		t.Fatal(err)
	}
	c.SetRules(r)
	return c, s, st, wk, rec
}

func pipeline(id, state string) WorkItem {
	return WorkItem{Source: SourceGitLab, Kind: KindPipeline, State: state, ExternalID: id, DedupeKey: "gitlab:pipeline:42:" + id + ":" + state,
		ThreadKey: "gitlab:mr:42:7", Title: "Pipeline " + id, Labels: []string{"x"}, ReplyTo: map[string]string{"project": "42", "mergeRequest": "7"},
		Raw: []byte(`{"object_kind":"pipeline"}`), ReceivedAt: fixed}
}

func TestConsumerRoutesStartsAndDedupes(t *testing.T) {
	c, s, st, wk, rec := newConsumer(t)
	ctx := context.Background()
	if err := c.Handle(ctx, pipeline("31", "failed")); err != nil {
		t.Fatal(err)
	}
	// A redelivery of the same event does nothing.
	if err := c.Handle(ctx, pipeline("31", "failed")); err != nil {
		t.Fatal(err)
	}
	if len(st.Calls) != 1 || wk.n != 1 {
		t.Fatalf("starts %d wakes %d", len(st.Calls), wk.n)
	}
	items, _ := s.ListWorkItems(ctx, store.WorkItemFilter{}, store.Page{})
	if len(items) != 1 {
		t.Fatalf("items %d", len(items))
	}
	it := items[0]
	if it.Status != store.WorkStarted || it.Bot != "ci-watcher" || it.CrewID != "platform" || it.SessionID != "session-"+it.ID ||
		it.ReplyTo["mergeRequest"] != "7" || it.RawPayloadRef == "" || it.Attempts != 1 {
		t.Fatalf("item %+v", it)
	}
	if raw, err := s.WorkItemPayload(ctx, it.RawPayloadRef); err != nil || string(raw) != `{"object_kind": "pipeline"}` {
		t.Fatalf("payload %q %v", raw, err)
	}
	if !slices.Equal(rec.Types(), []string{ItemReceived, ItemRouted, ItemStarted}) {
		t.Fatalf("audit %v", rec.Types())
	}
	started := rec.Events[2]
	if started.ActorID != "bot:ci-watcher" || started.SessionID != it.SessionID {
		t.Fatalf("started event %+v", started)
	}

	// A later event on the same merge request resumes the same session.
	if err := c.Handle(ctx, pipeline("32", "failed")); err != nil {
		t.Fatal(err)
	}
	if st.Calls[1].ResumeSessionID != it.SessionID {
		t.Fatalf("resume %+v", st.Calls[1])
	}

	// An ignored item is recorded with its decision, and starts nothing.
	if err := c.Handle(ctx, pipeline("33", "success")); err != nil {
		t.Fatal(err)
	}
	ignored, _ := s.ListWorkItems(ctx, store.WorkItemFilter{Status: store.WorkIgnored}, store.Page{})
	if len(ignored) != 1 || len(st.Calls) != 2 {
		t.Fatalf("ignored %d starts %d", len(ignored), len(st.Calls))
	}
	ds, _ := s.ListRoutingDecisions(ctx, store.RoutingFilter{WorkItemID: ignored[0].ID}, store.Page{})
	if len(ds) != 1 || ds[0].Rule != "quiet" || ds[0].Outcome != store.RouteIgnored || ds[0].RulesVersion == "" {
		t.Fatalf("decisions %+v", ds)
	}

	// Unknown sources and missing keys are dropped, not retried.
	if err := c.Handle(ctx, WorkItem{Source: "github", DedupeKey: "x", ExternalID: "x"}); err != nil {
		t.Fatal(err)
	}
}

func TestConsumerRetriesThenFails(t *testing.T) {
	c, s, st, _, rec := newConsumer(t)
	ctx := context.Background()
	st.Err = errors.New("pool starting")
	w := pipeline("40", "failed")
	for i := 0; i < 2; i++ {
		if err := c.Handle(ctx, w); err == nil {
			t.Fatalf("delivery %d should ask for redelivery", i)
		}
	}
	items, _ := s.ListWorkItems(ctx, store.WorkItemFilter{}, store.Page{})
	if items[0].Status != store.WorkRouted || items[0].Attempts != 2 || items[0].LastError != "pool starting" {
		t.Fatalf("after two tries %+v", items[0])
	}
	// The redeliveries do not route again.
	ds, _ := s.ListRoutingDecisions(ctx, store.RoutingFilter{WorkItemID: items[0].ID}, store.Page{})
	if len(ds) != 1 {
		t.Fatalf("decisions %d", len(ds))
	}
	// The third failure is the last: the item is failed and acknowledged.
	if err := c.Handle(ctx, w); err != nil {
		t.Fatalf("third: %v", err)
	}
	it, _ := s.GetWorkItem(ctx, items[0].ID)
	if it.Status != store.WorkFailed || it.Attempts != 3 || rec.Types()[len(rec.Types())-1] != ItemFailed {
		t.Fatalf("failed %+v %v", it, rec.Types())
	}
	if err := c.Handle(ctx, w); err != nil || len(st.Calls) != 3 {
		t.Fatalf("failed items are not retried by redelivery: %v %d", err, len(st.Calls))
	}

	// A platform engineer fixes the bot and replays it.
	st.Err = nil
	got, err := c.Replay(ctx, identity.Caller{ID: "pat"}, it.ID)
	if err != nil || got.Status != store.WorkStarted || got.SessionID == "" {
		t.Fatalf("replay %+v %v", got, err)
	}
	ds, _ = s.ListRoutingDecisions(ctx, store.RoutingFilter{WorkItemID: it.ID}, store.Page{})
	if len(ds) != 2 || !ds[0].Replay {
		t.Fatalf("replay decision %+v", ds)
	}
	if !slices.Contains(rec.Types(), ItemReplayed) {
		t.Fatal("replay not audited")
	}
}

func TestConsumerUnroutedAndLogStarter(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	c := &Consumer{Store: s, Starter: LogStarter{}}
	if err := c.Handle(ctx, pipeline("50", "failed")); err != nil {
		t.Fatal(err)
	}
	items, _ := s.ListWorkItems(ctx, store.WorkItemFilter{}, store.Page{})
	if items[0].Status != store.WorkUnrouted {
		t.Fatalf("no rules: %+v", items[0])
	}
	r, _ := ParseRules([]byte(testRules))
	c.SetRules(r)
	got, err := c.Replay(ctx, identity.Caller{ID: "pat"}, items[0].ID)
	// The logging starter starts nothing: the item stays routed, without a session.
	if err != nil || got.Status != store.WorkRouted || got.SessionID != "" || got.Bot != "ci-watcher" {
		t.Fatalf("log starter %+v %v", got, err)
	}
}

func TestMemoryQueueRedelivers(t *testing.T) {
	q := &Memory{Retry: 1}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seen := make(chan int, 10)
	n := 0
	go func() {
		_ = q.Subscribe(ctx, func(_ context.Context, w WorkItem) error {
			n++
			seen <- n
			if n < 3 {
				return errors.New("again")
			}
			return nil
		})
	}()
	if err := q.Publish(ctx, pipeline("1", "failed")); err != nil {
		t.Fatal(err)
	}
	for want := 1; want <= 3; want++ {
		if got := <-seen; got != want {
			t.Fatalf("delivery %d, want %d", got, want)
		}
	}
}
