package ingest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// botStarter gives each bot its own session per item, and continues a
// session it is asked to, recording what it was asked.
type botStarter struct {
	mu    sync.Mutex
	calls []StartRequest
	err   error
}

func (b *botStarter) StartWork(_ context.Context, r StartRequest) (StartResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, r)
	if b.err != nil {
		return StartResult{}, b.err
	}
	if r.ResumeSessionID != "" {
		return StartResult{SessionID: r.ResumeSessionID, Resumed: true}, nil
	}
	return StartResult{SessionID: r.Bot + "-" + r.WorkItemID}, nil
}

func (b *botStarter) last() StartRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[len(b.calls)-1]
}

type notices struct {
	to []string
	n  []notify.Notice
}

func (n *notices) Notify(_ context.Context, to []string, x notify.Notice) {
	n.to = append(n.to, to...)
	n.n = append(n.n, x)
}

type handoffFixture struct {
	c     *Consumer
	s     *store.Store
	st    *botStarter
	rec   *audit.Memory
	posts *writeback.Recorder
	note  *notices
	crew  string
	ig    store.Integration
	bots  map[string]store.Bot
}

func newHandoffFixture(t *testing.T) handoffFixture {
	t.Helper()
	s := testdb.New(t)
	ctx := context.Background()
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateCrew(ctx, store.Crew{Slug: "other", Name: "Other", Namespace: "crew-other", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	bots := map[string]store.Bot{}
	for _, b := range []store.Bot{
		{Name: "triage", DisplayName: "Triage", CrewID: crew.ID, Goal: "triage", AgentRef: "crew-apps/triage", Status: store.BotActive, OwnerID: "mallory", Handoff: true},
		{Name: "sorter", CrewID: crew.ID, Goal: "sort", AgentRef: "crew-apps/sorter", Status: store.BotActive, OwnerID: "mallory", Handoff: true},
		{Name: "implementer", DisplayName: "Implementer", CrewID: crew.ID, Goal: "fix", AgentRef: "crew-apps/implementer", Status: store.BotActive, OwnerID: "mallory"},
		{Name: "docs", CrewID: crew.ID, Goal: "docs", AgentRef: "crew-apps/docs", Status: store.BotDraft, OwnerID: "mallory"},
		{Name: "elsewhere", CrewID: other.ID, Goal: "x", AgentRef: "crew-other/x", Status: store.BotActive, OwnerID: "oscar"},
	} {
		created, err := s.CreateBot(ctx, b)
		if err != nil {
			t.Fatal(err)
		}
		bots[b.Name] = created
	}
	ig, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", BaseURL: "https://gitlab.com",
		Target: "g/sample", CrewID: crew.ID, DefaultBot: "triage", Enabled: true, CreatedBy: "mallory"})
	if err != nil {
		t.Fatal(err)
	}
	if !ig.HandoffComments || len(ig.LabelFilter) != 0 {
		t.Fatalf("a new integration comments on handoffs and filters nothing: %+v", ig)
	}
	posts, rec, note := &writeback.Recorder{}, &audit.Memory{}, &notices{}
	st := &botStarter{}
	c := &Consumer{Store: s, Starter: st, Audit: rec, MaxAttempts: 3, Notify: note,
		WriteBack: &writeback.Writer{Adapters: map[string]writeback.Adapter{"gitlab": posts}, Audit: rec}}
	r, err := ParseRules([]byte(testRules))
	if err != nil {
		t.Fatal(err)
	}
	c.SetRules(r)
	return handoffFixture{c: c, s: s, st: st, rec: rec, posts: posts, note: note, crew: crew.ID, ig: ig, bots: bots}
}

// issue brings a GitLab issue event in through the integration.
func (f handoffFixture) issue(t *testing.T, n int, state string, labels ...string) store.WorkItem {
	t.Helper()
	ctx := context.Background()
	w := WorkItem{Source: SourceGitLab, Kind: KindIssue, State: state, ExternalID: fmt.Sprintf("g/sample#%d", n),
		DedupeKey: fmt.Sprintf("gitlab:issue:7:%d:%s", n, state), ThreadKey: fmt.Sprintf("gitlab:issue:7:%d", n), Labels: labels,
		Title: fmt.Sprintf("Issue %d", n), ReceivedAt: time.Now(), IntegrationID: f.ig.ID, IntegrationGeneration: 1,
		ReplyTo: map[string]string{"project": "g/sample", "issue": fmt.Sprint(n)}}
	if err := f.c.Handle(ctx, w); err != nil {
		t.Fatal(err)
	}
	it, err := f.s.ListWorkItems(ctx, store.WorkItemFilter{IntegrationID: f.ig.ID}, store.Page{Size: 1})
	if err != nil || len(it) != 1 {
		t.Fatalf("%v %v", it, err)
	}
	return it[0]
}

// as is the bot acting from the session that holds rec.
func (f handoffFixture) as(name string, rec store.WorkItem) Actor {
	b := f.bots[name]
	return Actor{ID: writeback.BotPrincipal(b.ID), Name: b.Name, Surface: "mcp", Bot: &ActingBot{ID: b.ID, Name: b.Name,
		DisplayName: b.DisplayName, CrewID: b.CrewID, OwnerID: b.OwnerID, SessionID: rec.SessionID, Handoff: b.Handoff}}
}

func TestTriageHandsOffOnce(t *testing.T) {
	f := newHandoffFixture(t)
	ctx := context.Background()
	it := f.issue(t, 1, "open")
	if it.Status != store.WorkStarted || it.Bot != "triage" || it.SessionID != "triage-"+it.ID {
		t.Fatalf("Triage, the default bot, takes the issue: %+v", it)
	}
	triage := f.as("triage", it)

	// What the server refuses, whatever the prompt says.
	for _, tc := range []struct {
		name string
		a    Actor
		act  Action
		want error
		text string
	}{
		{"no reason", triage, Action{Kind: DirectHandoff, Bot: "implementer"}, ErrInvalid, "one line"},
		{"itself", triage, Action{Kind: DirectHandoff, Bot: "Triage", Reason: "x"}, ErrInvalid, "itself"},
		{"draft target", triage, Action{Kind: DirectHandoff, Bot: "docs", Reason: "x"}, ErrInvalid, "docs is draft"},
		{"another crew's bot", triage, Action{Kind: DirectHandoff, Bot: "elsewhere", Reason: "x"}, ErrInvalid, "no bot named elsewhere"},
		{"long reason", triage, Action{Kind: DirectHandoff, Bot: "implementer", Reason: strings.Repeat("x", MaxReason+1)}, ErrInvalid, "one line"},
		{"not the holder", f.as("implementer", it), Action{Kind: DirectHandoff, Bot: "docs", Reason: "x"}, ErrPermission, "not implementer's"},
		{"a person", Actor{ID: "mallory", Name: "Mallory"}, Action{Kind: DirectHandoff, Bot: "implementer", Reason: "x"}, ErrPermission, "only a bot"},
	} {
		if _, err := f.c.Direct(ctx, tc.a, it.ID, tc.act); !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}

	got, err := f.c.Direct(ctx, triage, it.ID, Action{Kind: DirectHandoff, Bot: "implementer",
		Reason: "The export job drops\nrows since 2.3."})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.WorkStarted || got.Bot != "implementer" || got.SessionID != "implementer-"+it.ID {
		t.Fatalf("the implementer starts a session of its own: %+v", got)
	}
	if r := f.st.last(); r.ResumeSessionID != "" || r.Bot != "implementer" || r.Rule != "handoff:triage" {
		t.Fatalf("not given Triage's session: %+v", r)
	}
	d := lastDecision(t, f.s, it.ID)
	if d.Rule != "handoff:triage" || d.Outcome != store.RouteRouted || d.Bot != "implementer" || d.Code != CodeHandoff ||
		d.Reason != "The export job drops rows since 2.3." {
		t.Fatalf("decision %+v", d)
	}
	ev := f.rec.Events[slices.Index(f.rec.Types(), ItemHandedOff)]
	if ev.ActorID != "bot:"+f.bots["triage"].ID || ev.OnBehalfOfID != "mallory" || ev.Detail["to"] != "implementer" {
		t.Fatalf("audit %+v", ev)
	}
	if i := slices.Index(f.rec.Types(), ItemHandedOff); !slices.Contains(f.rec.Types()[i:], ItemStarted) {
		t.Fatalf("handed off, then started: %v", f.rec.Types())
	}
	want := "Triage (Workbench): handed to Implementer, because the export job drops rows since 2.3. A draft merge request will link here. " +
		"Anyone on the crew can take it back from the Workbench Inbox."
	if len(f.posts.Posts) != 1 || f.posts.Posts[0].Ref["issue"] != "1" || !strings.HasPrefix(f.posts.Posts[0].Text, want) ||
		!strings.Contains(f.posts.Posts[0].Text, "Posted by Workbench bot triage (crew apps)") {
		t.Fatalf("one comment on the issue: %+v", f.posts.Posts)
	}

	// Triage holds it no more, and the implementer cannot hand it on.
	if _, err := f.c.Direct(ctx, triage, it.ID, Action{Kind: DirectHandoff, Bot: "sorter", Reason: "x"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("Triage after the handoff: %v", err)
	}
	if _, err := f.c.Direct(ctx, f.as("implementer", got), it.ID, Action{Kind: DirectHandoff, Bot: "sorter", Reason: "x"}); !errors.Is(err, ErrPermission) ||
		!strings.Contains(err.Error(), "only a bot whose definition allows handoff") {
		t.Fatalf("a bot without handoff: %v", err)
	}

	// A second hop is refused even for a bot that may hand off.
	two := f.issue(t, 2, "open")
	moved, err := f.c.Direct(ctx, f.as("triage", two), two.ID, Action{Kind: DirectHandoff, Bot: "sorter", Reason: "needs sorting"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.c.Direct(ctx, f.as("sorter", moved), two.ID, Action{Kind: DirectHandoff, Bot: "implementer", Reason: "x"}); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "handed off once already") {
		t.Fatalf("second hop: %v", err)
	}
	if len(f.posts.Posts) != 2 {
		t.Fatalf("one comment per handoff: %d", len(f.posts.Posts))
	}
}

func TestHandoffCommentSwitch(t *testing.T) {
	f := newHandoffFixture(t)
	ctx := context.Background()
	f.ig.HandoffComments = false
	if _, err := f.s.UpdateIntegration(ctx, f.ig); err != nil {
		t.Fatal(err)
	}
	it := f.issue(t, 1, "open")
	if _, err := f.c.Direct(ctx, f.as("triage", it), it.ID, Action{Kind: DirectHandoff, Bot: "implementer", Reason: "a bug"}); err != nil {
		t.Fatal(err)
	}
	if len(f.posts.Posts) != 0 {
		t.Fatalf("comments are off for the integration: %+v", f.posts.Posts)
	}
	if lastDecision(t, f.s, it.ID).Code != CodeHandoff {
		t.Fatal("the handoff happened all the same")
	}
}

func TestHandoffWhoseTargetCannotStart(t *testing.T) {
	f := newHandoffFixture(t)
	ctx := context.Background()
	it := f.issue(t, 1, "open")
	f.st.err = fmt.Errorf("%w: implementer has had its 2 runs", ErrStartRefused)
	got, err := f.c.Direct(ctx, f.as("triage", it), it.ID, Action{Kind: DirectHandoff, Bot: "implementer", Reason: "a bug"})
	if !errors.Is(err, ErrStartFailed) || !strings.Contains(err.Error(), "a person takes it from here") {
		t.Fatalf("%v", err)
	}
	if got.Status != store.WorkFailed || got.Bot != "implementer" || len(f.posts.Posts) != 0 {
		t.Fatalf("the item waits for a person, and nothing is promised on the issue: %+v %+v", got, f.posts.Posts)
	}
}

func TestTriageIgnoresWithoutClosing(t *testing.T) {
	f := newHandoffFixture(t)
	ctx := context.Background()
	it := f.issue(t, 1, "open")
	if _, err := f.c.Direct(ctx, f.as("triage", it), it.ID, Action{Kind: DirectIgnore}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a reason is required: %v", err)
	}
	got, err := f.c.Direct(ctx, f.as("triage", it), it.ID, Action{Kind: DirectIgnore, Reason: "spam"})
	if err != nil {
		t.Fatal(err)
	}
	d := lastDecision(t, f.s, it.ID)
	if got.Status != store.WorkIgnored || d.Code != CodeBotIgnore || d.Rule != "bot:triage" || d.Reason != "ignored by Triage: spam" {
		t.Fatalf("%+v %+v", got, d)
	}
	// Nothing is posted or changed at the source: the GitLab issue stays open.
	if len(f.posts.Posts) != 0 {
		t.Fatalf("posted %+v", f.posts.Posts)
	}
	// A person can take it back.
	if _, err := f.c.Direct(ctx, Actor{ID: "alice", Name: "Alice"}, it.ID, Action{Kind: DirectUnignore}); err != nil {
		t.Fatal(err)
	}

	// Only a bot that may hand off sets items aside.
	two := f.issue(t, 2, "open")
	two, err = f.c.Direct(ctx, f.as("triage", two), two.ID, Action{Kind: DirectHandoff, Bot: "implementer", Reason: "a bug"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.c.Direct(ctx, f.as("implementer", two), two.ID, Action{Kind: DirectIgnore, Reason: "x"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("a plain bot: %v", err)
	}
}

func TestTriageLeavesItForAPerson(t *testing.T) {
	f := newHandoffFixture(t)
	ctx := context.Background()
	it := f.issue(t, 1, "open")
	got, err := f.c.Direct(ctx, f.as("triage", it), it.ID, Action{Kind: DirectWait, Reason: "can't tell whether this is docs or code"})
	if err != nil {
		t.Fatal(err)
	}
	d := lastDecision(t, f.s, it.ID)
	if got.Status != store.WorkUnrouted || got.Bot != "" || got.CrewID != f.crew || d.Code != CodeBotUndecided ||
		d.Reason != "Triage left it for a person: can't tell whether this is docs or code" {
		t.Fatalf("%+v %+v", got, d)
	}
	if len(f.note.n) != 1 || !slices.Equal(f.note.to, []string{"mallory"}) || f.note.n[0].Link != "/work-items/"+it.ID {
		t.Fatalf("the crew's maintainers are told: %v %+v", f.note.to, f.note.n)
	}
	// Triage's hold ended: no handoff after the fact.
	if _, err := f.c.Direct(ctx, f.as("triage", it), it.ID, Action{Kind: DirectHandoff, Bot: "implementer", Reason: "x"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("%v", err)
	}
	// It is waiting work: Start all waiting covers it.
	waiting, err := f.s.WaitingWorkItems(ctx, f.ig.ID, 10)
	if err != nil || len(waiting) != 1 {
		t.Fatalf("%v %v", waiting, err)
	}
}

func TestTriageRunThatEndsWithoutHandoff(t *testing.T) {
	f := newHandoffFixture(t)
	ctx := context.Background()
	b := f.bots["triage"]
	ab := ActingBot{ID: b.ID, Name: b.Name, DisplayName: b.DisplayName, CrewID: b.CrewID, OwnerID: b.OwnerID, Handoff: true}

	handed := f.issue(t, 1, "open")
	if _, err := f.c.Direct(ctx, f.as("triage", handed), handed.ID, Action{Kind: DirectHandoff, Bot: "implementer", Reason: "a bug"}); err != nil {
		t.Fatal(err)
	}
	if err := f.c.RunFinished(ctx, ab, handed.SessionID, store.RunSucceeded); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.s.GetWorkItem(ctx, handed.ID); got.Bot != "implementer" || got.Status != store.WorkStarted {
		t.Fatalf("a handed-off item stays with its bot: %+v", got)
	}

	silent := f.issue(t, 2, "open")
	if err := f.c.RunFinished(ctx, ab, silent.SessionID, store.RunSucceeded); err != nil {
		t.Fatal(err)
	}
	got, _ := f.s.GetWorkItem(ctx, silent.ID)
	if got.Status != store.WorkUnrouted || lastDecision(t, f.s, silent.ID).Code != CodeBotUndecided || len(f.note.n) != 1 {
		t.Fatalf("an item Triage said nothing about waits for a person: %+v %d", got, len(f.note.n))
	}
	// A plain bot's finished run changes nothing.
	impl := f.bots["implementer"]
	if err := f.c.RunFinished(ctx, ActingBot{ID: impl.ID, Name: impl.Name, CrewID: impl.CrewID}, "implementer-"+handed.ID, store.RunSucceeded); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.s.GetWorkItem(ctx, handed.ID); got.Status != store.WorkStarted {
		t.Fatalf("%+v", got)
	}
}

// A later event on a handed-off thread goes to the bot that holds it, which
// continues its own session, never Triage's.
func TestThreadStaysWithItsHolder(t *testing.T) {
	f := newHandoffFixture(t)
	ctx := context.Background()
	it := f.issue(t, 1, "open")
	held, err := f.c.Direct(ctx, f.as("triage", it), it.ID, Action{Kind: DirectHandoff, Bot: "implementer", Reason: "a bug"})
	if err != nil {
		t.Fatal(err)
	}
	again := f.issue(t, 1, "reopen")
	d := lastDecision(t, f.s, again.ID)
	if again.Bot != "implementer" || d.Rule != "thread:"+it.ID || d.Code != CodeThread {
		t.Fatalf("the reopened issue goes to the holder: %+v %+v", again, d)
	}
	if r := f.st.last(); r.ResumeSessionID != held.SessionID || again.SessionID != held.SessionID {
		t.Fatalf("the holder continues its own session: %+v", r)
	}

	// And so does the event after that.
	if more := f.issue(t, 1, "update"); more.Bot != "implementer" || more.SessionID != held.SessionID {
		t.Fatalf("the thread stays with its holder: %+v", more)
	}

	// An issue no one handed off is routed as before, and Triage gets no
	// other bot's session to continue.
	other := f.issue(t, 2, "open")
	if _, err := f.s.UpdateWorkItem(ctx, other.ID, store.WorkItemUpdate{Status: store.WorkStarted, CrewID: f.crew, Bot: "implementer",
		SessionID: "implementer-session"}); err != nil {
		t.Fatal(err)
	}
	next := f.issue(t, 2, "reopen")
	if next.Bot != "triage" || f.st.last().ResumeSessionID != "" {
		t.Fatalf("Triage starts afresh: %+v %+v", next, f.st.last())
	}

	// Once the holder is paused, the thread is routed as usual.
	if _, err := f.s.SetBotStatus(ctx, f.bots["implementer"].ID, []string{store.BotActive}, store.BotPaused); err != nil {
		t.Fatal(err)
	}
	third := f.issue(t, 1, "close_reopen")
	if third.Bot != "triage" {
		t.Fatalf("a paused holder does not take the thread: %+v", third)
	}
}

func TestLabelFilter(t *testing.T) {
	f := newHandoffFixture(t)
	ctx := context.Background()
	f.ig.LabelFilter = []string{"workbench", "bug"}
	if _, err := f.s.UpdateIntegration(ctx, f.ig); err != nil {
		t.Fatal(err)
	}
	skipped := f.issue(t, 1, "open", "question")
	d := lastDecision(t, f.s, skipped.ID)
	if skipped.Status != store.WorkUnrouted || skipped.CrewID != f.crew || d.Code != CodeFilteredByLabel ||
		!strings.HasPrefix(d.Reason, "filtered by label") || len(f.st.calls) != 0 {
		t.Fatalf("stored, not routed: %+v %+v", skipped, d)
	}
	routed := f.issue(t, 2, "open", "Workbench")
	if routed.Status != store.WorkStarted || routed.Bot != "triage" {
		t.Fatalf("a matching label, in any case, routes: %+v", routed)
	}
	// Merge requests and pipelines are not filtered.
	mr := WorkItem{Source: SourceGitLab, Kind: KindMergeRequest, State: "open", ExternalID: "g/sample!3", DedupeKey: "gitlab:mr:7:3:open",
		ThreadKey: "gitlab:mr:7:3", Title: "MR", ReceivedAt: time.Now(), IntegrationID: f.ig.ID, IntegrationGeneration: 1}
	if !labelsMatch(f.ig.LabelFilter, mr.record()) {
		t.Fatal("a merge request passes the filter")
	}
}

func TestHandoffCommentText(t *testing.T) {
	for reason, want := range map[string]string{
		"The export job drops rows.": "because the export job drops rows. A draft",
		"API keys leak in the logs":  "because API keys leak in the logs. A draft",
		"a typo in the README":       "because a typo in the README. A draft",
	} {
		got := HandoffComment("Triage", "Implementer", reason)
		if !strings.HasPrefix(got, "Triage (Workbench): handed to Implementer, ") || !strings.Contains(got, want) ||
			!strings.HasSuffix(got, "Anyone on the crew can take it back from the Workbench Inbox.") {
			t.Errorf("%q: %s", reason, got)
		}
	}
}
