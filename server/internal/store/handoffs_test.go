package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

// The chain of a work item's sessions is derived from its bot runs and
// routing decisions: a handoff's next session goes from starting to
// running to finished as its run does, and a replay's rows change none of
// it.
func TestWorkItemChain(t *testing.T) {
	s := testdb.New(t)
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	bots := map[string]store.Bot{}
	for _, b := range []store.Bot{
		{Name: "triage", DisplayName: "Triage", CrewID: crew.ID, Goal: "t", AgentRef: "crew-apps/triage", Status: store.BotActive, OwnerID: "bob", Handoff: true},
		{Name: "implementer", CrewID: crew.ID, Goal: "f", AgentRef: "crew-apps/implementer", Status: store.BotActive, OwnerID: "bob"},
	} {
		created, err := s.CreateBot(ctx, b)
		if err != nil {
			t.Fatal(err)
		}
		bots[b.Name] = created
	}
	thread := "gitlab:issue:7:21"
	it, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", ExternalID: "g/s#21", DedupeKey: thread + ":open", ThreadKey: thread,
		CrewID: crew.ID, Bot: "triage", Status: store.WorkStarted}, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := func(bot, session string) store.BotRun {
		t.Helper()
		r, err := s.StartBotRun(ctx, store.BotRun{BotID: bots[bot].ID, Trigger: store.RunWorkItem, TriggerRef: thread, SessionID: session})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	decide := func(d store.RoutingDecision) {
		t.Helper()
		d.WorkItemID, d.CrewID = it.ID, crew.ID
		if _, err := s.AddRoutingDecision(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	chain := func() store.SessionChain {
		t.Helper()
		c, err := s.WorkItemChain(ctx, it)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	decide(store.RoutingDecision{Rule: "default", Outcome: store.RouteRouted, Bot: "triage", Code: "integration.default_bot"})
	start("triage", "sess-triage")
	if c := chain(); len(c.Sessions) != 1 || c.Sessions[0].State != store.ChainRunning || c.Sessions[0].BotDisplayName != "Triage" || len(c.Handoffs) != 0 {
		t.Fatalf("Triage alone: %+v", c)
	}

	// Handed off, before the implementer's run is recorded: starting.
	time.Sleep(2 * time.Millisecond)
	decide(store.RoutingDecision{Rule: "handoff:triage", Outcome: store.RouteRouted, Bot: "implementer", Code: "bot.handoff", Reason: "a fix"})
	c := chain()
	if len(c.Sessions) != 2 || c.Sessions[1].SessionID != "" || c.Sessions[1].State != store.ChainStarting || c.Sessions[1].BotDisplayName != "implementer" {
		t.Fatalf("not started yet: %+v", c.Sessions)
	}
	if n := c.Find("sess-triage").Next; n == nil || n.ToBot != "implementer" || n.ToState != store.ChainStarting || n.Note != "a fix" || n.FromSessionID != "sess-triage" {
		t.Fatalf("Triage's next: %+v", n)
	}

	// The run is recorded and kagent is being asked: still starting.
	run := start("implementer", "")
	if n := chain().Find("sess-triage").Next; n.ToState != store.ChainStarting || n.ToSessionID != "" {
		t.Fatalf("run without a session: %+v", n)
	}
	if _, err := s.SetBotRunSession(ctx, run.ID, "sess-impl", "task-1"); err != nil {
		t.Fatal(err)
	}
	c = chain()
	if n := c.Find("sess-triage").Next; n.ToState != store.ChainRunning || n.ToSessionID != "sess-impl" {
		t.Fatalf("running: %+v", n)
	}
	if p := c.Find("sess-impl").HandedOver; p == nil || p.FromBot != "triage" || p.FromBotDisplayName != "Triage" || p.FromSessionID != "sess-triage" {
		t.Fatalf("the implementer's previous: %+v", p)
	}
	if _, err := s.FinishBotRun(ctx, run.ID, store.RunTimedOut, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := chain().Find("sess-triage").Next; n.ToState != store.ChainFailed {
		t.Fatalf("timed out: %+v", n)
	}

	// A replay routes it to Triage again, which resumes its session.
	decide(store.RoutingDecision{Rule: "default", Outcome: store.RouteRouted, Bot: "triage", Replay: true})
	start("triage", "sess-triage")
	c = chain()
	if len(c.Sessions) != 2 || c.Sessions[0].SessionID != "sess-triage" || c.Sessions[1].SessionID != "sess-impl" ||
		c.Find("sess-triage").Next.ToSessionID != "sess-impl" || c.Find("sess-impl").HandedOver.FromSessionID != "sess-triage" {
		t.Fatalf("after a replay: %+v", c.Sessions)
	}

	// Each session finds the item, whichever session the item holds now.
	for _, sess := range []string{"sess-triage", "sess-impl"} {
		got, c, err := s.SessionWorkItem(ctx, sess)
		if err != nil || got.ID != it.ID || c.Find(sess) == nil {
			t.Fatalf("%s: %+v %v", sess, got, err)
		}
	}
	if _, _, err := s.SessionWorkItem(ctx, "sess-other"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
}

// Review/fix rounds on a merge request are counted under a lock: a wake
// after the merge request changed is a new round, one before it is the
// same round, and past the limit nothing is recorded. Wakes at once are
// counted one after the other.
func TestReviewRounds(t *testing.T) {
	s := testdb.New(t)
	thread := "gitlab:mr:7:1"
	n := 0
	item := func(kind string) store.WorkItem {
		t.Helper()
		n++
		it, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: kind, ExternalID: "g/s!1", DedupeKey: thread + ":" + string(rune('a'+n)),
			ThreadKey: thread, Status: store.WorkRouted, ReceivedAt: time.Now()}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return it
	}
	wake := func(it store.WorkItem, how string) (int, error) {
		t.Helper()
		d, round, err := s.AddReviewRound(ctx, thread, 2, how, store.RoutingDecision{WorkItemID: it.ID, Outcome: store.RouteRouted, Bot: "implementer"})
		if err == nil && d.Rule == "" {
			t.Fatalf("no rule: %+v", d)
		}
		return round, err
	}
	mr := item("merge_request")
	if r, err := wake(mr, store.ReviewHandBack+"mr-reviewer"); r != 1 || err != nil {
		t.Fatalf("first wake: %d %v", r, err)
	}
	if handed, _ := s.WorkItemHandedOff(ctx, mr.ID); !handed {
		t.Fatal("a hand-back is the item's one hop")
	}
	if r, err := wake(item("comment"), store.ReviewComment); r != 1 || err != nil {
		t.Fatalf("before the merge request changed, the same round: %d %v", r, err)
	}
	if _, err := s.ThreadHandedOff(ctx, thread, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a round holds no thread: %v", err)
	}
	update := item("merge_request")
	results := make(chan int, 2)
	for range 2 {
		go func() {
			r, err := wake(update, store.ReviewHandBack+"mr-reviewer")
			if err != nil {
				r = -1
			}
			results <- r
		}()
	}
	if a, b := <-results, <-results; a != 2 || b != 2 {
		t.Fatalf("two wakes at once after one change are both round 2: %d %d", a, b)
	}
	item("merge_request")
	if r, err := wake(item("comment"), store.ReviewComment); !errors.Is(err, store.ErrLimit) || r != 3 {
		t.Fatalf("the third round is refused: %d %v", r, err)
	}
}
