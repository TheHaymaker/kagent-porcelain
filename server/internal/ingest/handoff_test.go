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
	w := WorkItem{Project: "g/sample", Source: SourceGitLab, Kind: KindIssue, State: state, ExternalID: fmt.Sprintf("g/sample#%d", n),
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
		!strings.Contains(f.posts.Posts[0].Text, "Posted via Workbench by triage for crew apps") {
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
	mr := WorkItem{Project: "g/sample", Source: SourceGitLab, Kind: KindMergeRequest, State: "open", ExternalID: "g/sample!3", DedupeKey: "gitlab:mr:7:3:open",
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

// A merge request or pipeline on a bot's own branch stays with the crew
// holding the issue the branch was made for (P1.24): the rule still picks
// the bot, the issue's crew runs it.
func TestBotBranchStaysWithIssueCrew(t *testing.T) {
	f := newHandoffFixture(t)
	ctx := context.Background()
	f.issue(t, 21, "open")
	watcher, err := f.s.CreateBot(ctx, store.Bot{Name: "ci-watcher", DisplayName: "CI watcher", CrewID: f.crew, Goal: "fix CI",
		AgentRef: "crew-apps/ci-watcher", Status: store.BotActive, OwnerID: "mallory"})
	if err != nil {
		t.Fatal(err)
	}
	newest := func() store.WorkItem {
		t.Helper()
		it, err := f.s.ListWorkItems(ctx, store.WorkItemFilter{}, store.Page{Size: 1})
		if err != nil || len(it) != 1 {
			t.Fatalf("%v %v", it, err)
		}
		return it[0]
	}
	mr := func(n int, issue string) store.WorkItem {
		t.Helper()
		w := WorkItem{Source: SourceGitLab, Kind: KindMergeRequest, State: "open", ExternalID: fmt.Sprintf("g/sample!%d", n),
			DedupeKey: fmt.Sprintf("gitlab:mr:7:%d:open", n), ThreadKey: fmt.Sprintf("gitlab:mr:7:%d", n), Title: "Draft", ReceivedAt: time.Now(),
			ReplyTo: map[string]string{"project": "7", "mergeRequest": fmt.Sprint(n)}}
		if issue != "" {
			w.ReplyTo[ReplyOriginIssue] = issue
		}
		if err := f.c.Handle(ctx, w); err != nil {
			t.Fatal(err)
		}
		return newest()
	}

	got := mr(1, "21")
	d := lastDecision(t, f.s, got.ID)
	if got.CrewID != f.crew || got.Bot != "ci-watcher" || d.Rule != RuleBotBranch+"ci" || d.Code != CodeBotBranch ||
		!strings.Contains(d.Reason, "issue #21") || got.Status != store.WorkStarted {
		t.Fatalf("the issue's crew takes its bot branch's MR: %+v %+v", got, d)
	}

	// Not a bot branch, or a branch for an issue no crew holds: the rule's
	// own crew, as before.
	for _, issue := range []string{"", "99"} {
		got := mr(2+len(issue), issue)
		if d := lastDecision(t, f.s, got.ID); d.Code == CodeBotBranch || got.CrewID == f.crew {
			t.Fatalf("issue %q: the rule stands: %+v %+v", issue, got, d)
		}
	}

	// The issue's crew without that bot active: the rule stands.
	if _, err := f.s.SetBotStatus(ctx, watcher.ID, []string{store.BotActive}, store.BotPaused); err != nil {
		t.Fatal(err)
	}
	if got := mr(5, "21"); lastDecision(t, f.s, got.ID).Code == CodeBotBranch {
		t.Fatalf("a paused bot does not take it: %+v", got)
	}
}

func TestBotBranchIssue(t *testing.T) {
	for branch, want := range map[string]int64{
		"bot/implementer/21-next-meeting-date": 21, "refs/heads/bot/ci-watcher/7-fix": 7,
		"bot/implementer/next": 0, "feature/21-x": 0, "bot/Implementer/21-x": 0, "bot/implementer/0-x": 0, "": 0,
	} {
		got, ok := BotBranchIssue(branch)
		if got != want || ok != (want > 0) {
			t.Errorf("%q: %d %v", branch, got, ok)
		}
	}
}

func TestBotBranchOriginFromGitLab(t *testing.T) {
	for name, body := range map[string]string{
		"branch pipeline": `{"object_kind":"pipeline","object_attributes":{"id":5,"ref":"bot/implementer/21-next","status":"failed"},"project":{"id":7,"path_with_namespace":"g/sample"}}`,
		"MR pipeline":     `{"object_kind":"pipeline","object_attributes":{"id":6,"ref":"refs/merge-requests/1/head","status":"failed"},"merge_request":{"iid":1,"source_branch":"bot/implementer/21-next"},"project":{"id":7,"path_with_namespace":"g/sample"}}`,
		"merge request":   `{"object_kind":"merge_request","object_attributes":{"iid":1,"action":"open","source_branch":"bot/implementer/21-next"},"project":{"id":7,"path_with_namespace":"g/sample"}}`,
	} {
		items, err := parseGitLab([]byte(body), time.Now())
		if err != nil || len(items) != 1 || items[0].ReplyTo[ReplyOriginIssue] != "21" || items[0].ReplyTo["project"] != "7" {
			t.Errorf("%s: %+v %v", name, items, err)
		}
	}
	items, err := parseGitLab([]byte(`{"object_kind":"merge_request","object_attributes":{"iid":2,"action":"open","source_branch":"feature/x"},"project":{"id":7}}`), time.Now())
	if err != nil || len(items) != 1 || items[0].ReplyTo[ReplyOriginIssue] != "" {
		t.Errorf("not a bot branch: %+v %v", items, err)
	}
}

func TestOriginIssueFromStoredText(t *testing.T) {
	for _, c := range []struct {
		rec  store.WorkItem
		want int64
	}{
		{store.WorkItem{Kind: KindMergeRequest, Body: "bot/implementer/21-next-meeting-date → main\n\nCloses #21"}, 21},
		{store.WorkItem{Kind: KindPipeline, Title: "Pipeline 3189721033 failed on bot/implementer/21-next-meeting-date in g/sample"}, 21},
		{store.WorkItem{Kind: KindMergeRequest, Body: "feature/x → main"}, 0},
		{store.WorkItem{Kind: KindMergeRequest, ReplyTo: map[string]string{ReplyOriginIssue: "4"}, Body: "bot/implementer/21-x → main"}, 4},
	} {
		if got := originIssue(c.rec); got != c.want {
			t.Errorf("%+v: %d", c.rec, got)
		}
	}
}

// The CI watcher's own fix branch, bot/ci-watcher/<issue>-…, is a bot
// branch like the Implementer's (P1.30): its merge request goes to the MR
// reviewer, and its failed pipeline to the CI watcher, of the crew holding
// the issue, not to the rules' crew (which, as in deploy/routing/rules.yaml,
// does not exist).
func TestCIWatcherBranchRoutesToTheIssuesCrew(t *testing.T) {
	f := newHandoffFixture(t)
	ctx := context.Background()
	for _, n := range []string{"ci-watcher", "mr-reviewer"} {
		if _, err := f.s.CreateBot(ctx, store.Bot{Name: n, CrewID: f.crew, Goal: n, AgentRef: "crew-apps/" + n, Status: store.BotActive, OwnerID: "mallory"}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := ParseRules([]byte(`
rules:
  - name: failed-pipelines
    match: {source: gitlab, kind: pipeline, state: failed}
    bot: ci-watcher
    crew: platform
  - name: merge-request-review
    match: {source: gitlab, kind: merge_request, state: [open, reopen, update]}
    bot: mr-reviewer
    crew: platform
`))
	if err != nil {
		t.Fatal(err)
	}
	f.c.SetRules(r)
	f.issue(t, 21, "open")
	const branch = "bot/ci-watcher/21-fix-timezone-tests"
	deliver := func(body string) store.WorkItem {
		t.Helper()
		items, err := parseGitLab([]byte(body), time.Now())
		if err != nil || len(items) != 1 {
			t.Fatalf("%v %v", items, err)
		}
		w := items[0]
		w.IntegrationID, w.IntegrationGeneration = f.ig.ID, 1
		if err := f.c.Handle(ctx, w); err != nil {
			t.Fatal(err)
		}
		it, err := f.s.ListWorkItems(ctx, store.WorkItemFilter{}, store.Page{Size: 1})
		if err != nil || len(it) != 1 {
			t.Fatalf("%v %v", it, err)
		}
		return it[0]
	}
	mr := deliver(`{"object_kind":"merge_request","user":{"username":"workbench-bot"},"project":{"id":7,"path_with_namespace":"g/sample"},
"object_attributes":{"iid":2,"title":"Draft: CI fix: time zone tests","action":"open","source_branch":"` + branch + `",
"target_branch":"bot/implementer/21-next-meeting-date","last_commit":{"id":"aaa"}}}`)
	d := lastDecision(t, f.s, mr.ID)
	if mr.CrewID != f.crew || mr.Bot != "mr-reviewer" || mr.Status != store.WorkStarted || d.Code != CodeBotBranch ||
		d.Rule != RuleBotBranch+"merge-request-review" || mr.ReplyTo[ReplyBranchBot] != "ci-watcher" || mr.ReplyTo[ReplyOriginIssue] != "21" {
		t.Fatalf("the issue's crew's MR reviewer reviews the CI watcher's MR: %+v %+v", mr, d)
	}
	pl := deliver(`{"object_kind":"pipeline","object_attributes":{"id":55,"ref":"` + branch + `","sha":"aaa","status":"failed"},
"merge_request":{"iid":2,"source_branch":"` + branch + `"},"project":{"id":7,"path_with_namespace":"g/sample"}}`)
	d = lastDecision(t, f.s, pl.ID)
	if pl.CrewID != f.crew || pl.Bot != "ci-watcher" || d.Code != CodeBotBranch || d.Rule != RuleBotBranch+"failed-pipelines" {
		t.Fatalf("the issue's crew's CI watcher takes its pipeline: %+v %+v", pl, d)
	}
	// The branch that went unrouted on MR !1's test run is not a bot
	// branch: the rules' crew, which does not exist, so it waits.
	lost := deliver(`{"object_kind":"merge_request","user":{"username":"workbench-bot"},"project":{"id":7,"path_with_namespace":"g/sample"},
"object_attributes":{"iid":3,"title":"CI fix","action":"open","source_branch":"bot/ci-fix/fix-timezone-tests","target_branch":"main"}}`)
	if d := lastDecision(t, f.s, lost.ID); lost.Status != store.WorkIgnored || d.Code != CodeBadBotBranch ||
		d.Rule != RuleBadBotBranch || lost.ReplyTo[ReplyBadBotBranch] != "bot/ci-fix/fix-timezone-tests" {
		t.Fatalf("a branch under bot/ that breaks the naming rule is ignored: %+v %+v", lost, d)
	}
	lostPl := deliver(`{"object_kind":"pipeline","object_attributes":{"id":56,"ref":"bot/ci-fix/fix-timezone-tests","sha":"bbb","status":"failed"},
"project":{"id":7,"path_with_namespace":"g/sample"}}`)
	if d := lastDecision(t, f.s, lostPl.ID); lostPl.Status != store.WorkIgnored || d.Code != CodeBadBotBranch || lostPl.Bot != "" {
		t.Fatalf("its failed pipeline wakes no CI watcher: %+v %+v", lostPl, d)
	}
	// A person's branch is untouched by the check: the rules decide.
	theirs := deliver(`{"object_kind":"pipeline","object_attributes":{"id":57,"ref":"feature/x","sha":"ccc","status":"failed"},
"project":{"id":7,"path_with_namespace":"g/sample"}}`)
	if d := lastDecision(t, f.s, theirs.ID); d.Code == CodeBadBotBranch || theirs.ReplyTo[ReplyBadBotBranch] != "" {
		t.Fatalf("a person's branch is routed by the rules: %+v %+v", theirs, d)
	}
}

// An event for a closed or merged merge request wakes no bot (the closed
// draft MRs that Triage handed to a CI watcher, which opened new fix MRs):
// it is ignored before the rules, a thread holder, a bot branch's crew or
// the integration's default bot see it. Comments on it, and a reopened
// merge request, route as before.
func TestClosedMergeRequestsAreIgnored(t *testing.T) {
	f := newHandoffFixture(t)
	ctx := context.Background()
	for _, n := range []string{"ci-watcher", "mr-reviewer"} {
		if _, err := f.s.CreateBot(ctx, store.Bot{Name: n, CrewID: f.crew, Goal: n, AgentRef: "crew-apps/" + n, Status: store.BotActive, OwnerID: "mallory"}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := ParseRules([]byte(`
rules:
  - name: merge-request-review
    match: {source: gitlab, kind: merge_request, state: [open, reopen, update]}
    bot: mr-reviewer
    crew: apps
`))
	if err != nil {
		t.Fatal(err)
	}
	f.c.SetRules(r)
	f.issue(t, 21, "open")
	deliver := func(body string) (store.WorkItem, store.RoutingDecision) {
		t.Helper()
		items, err := parseGitLab([]byte(body), time.Now())
		if err != nil || len(items) != 1 {
			t.Fatalf("%v %v", items, err)
		}
		w := items[0]
		w.IntegrationID, w.IntegrationGeneration = f.ig.ID, 1
		if err := f.c.Handle(ctx, w); err != nil {
			t.Fatal(err)
		}
		it, err := f.s.ListWorkItems(ctx, store.WorkItemFilter{}, store.Page{Size: 1})
		if err != nil || len(it) != 1 {
			t.Fatalf("%v %v", it, err)
		}
		return it[0], lastDecision(t, f.s, it[0].ID)
	}
	n := 0
	mrEvent := func(iid int, branch, action, state string) string {
		n++
		return fmt.Sprintf(`{"object_kind":"merge_request","user":{"username":"pat"},"project":{"id":7,"path_with_namespace":"g/sample"},
"object_attributes":{"iid":%d,"title":"Draft: fix","action":%q,"state":%q,"source_branch":%q,"target_branch":"main",
"updated_at":"2026-12-12T10:00:%02dZ","last_commit":{"id":"c%d"}}}`, iid, action, state, branch, n, n)
	}
	note := func(iid int, branch, state string) string {
		n++
		return fmt.Sprintf(`{"object_kind":"note","user":{"username":"alice"},"project":{"id":7,"path_with_namespace":"g/sample"},
"object_attributes":{"id":%d,"note":"please look again","noteable_type":"MergeRequest"},
"merge_request":{"iid":%d,"title":"Draft: fix","state":%q,"source_branch":%q,"target_branch":"main"}}`, 900+n, iid, state, branch)
	}
	for _, tc := range []struct {
		name, branch string
		iid          int
	}{
		{"a person's branch", "feature/x", 12},
		{"a bot's branch", "bot/ci-watcher/21-fix-timezone-tests", 13},
	} {
		for _, c := range []struct{ action, state, code, word string }{
			{"close", "closed", CodeClosedMergeRequest, "closed"},
			{"update", "closed", CodeClosedMergeRequest, "closed"},
			{"merge", "merged", CodeMergedMergeRequest, "merged"},
			{"close", "", CodeClosedMergeRequest, "closed"},
		} {
			got, d := deliver(mrEvent(tc.iid, tc.branch, c.action, c.state))
			want := fmt.Sprintf("merge request !%d is %s; events for closed or merged merge requests are ignored", tc.iid, c.word)
			if got.Status != store.WorkIgnored || d.Outcome != store.RouteIgnored || d.Rule != RuleClosedMergeRequest || d.Code != c.code ||
				d.Reason != want || got.Bot != "" || f.st.last().WorkItemID == got.ID {
				t.Fatalf("%s: %s with state %q is ignored: %+v %+v", tc.name, c.action, c.state, got, d)
			}
		}
		// A comment on the closed merge request routes as it did.
		got, d := deliver(note(tc.iid, tc.branch, "closed"))
		if tc.branch == "feature/x" {
			if d.Code != CodeCommentNotBotBranch {
				t.Fatalf("%s: a comment is set aside as before: %+v %+v", tc.name, got, d)
			}
		} else if d.Code != CodeReviewComment || got.Bot != "ci-watcher" || got.CrewID != f.crew {
			t.Fatalf("%s: a comment wakes the branch's bot as before: %+v %+v", tc.name, got, d)
		}
		// Reopened and open merge requests route.
		for _, c := range []struct{ action, state string }{{"reopen", "opened"}, {"open", "opened"}, {"update", "opened"}} {
			got, d := deliver(mrEvent(tc.iid, tc.branch, c.action, c.state))
			if d.Code == CodeClosedMergeRequest || d.Code == CodeMergedMergeRequest || got.Status == store.WorkIgnored || got.Bot != "mr-reviewer" {
				t.Fatalf("%s: %s routes: %+v %+v", tc.name, c.action, got, d)
			}
			if tc.branch != "feature/x" && d.Code != CodeBotBranch {
				t.Fatalf("%s: %s stays with the issue's crew: %+v %+v", tc.name, c.action, got, d)
			}
		}
	}
	// A pipeline is not touched by the rule.
	pl, d := deliver(`{"object_kind":"pipeline","object_attributes":{"id":77,"ref":"feature/x","sha":"ddd","status":"failed"},
"merge_request":{"iid":12,"source_branch":"feature/x","state":"closed"},"project":{"id":7,"path_with_namespace":"g/sample"}}`)
	if d.Rule == RuleClosedMergeRequest || pl.ReplyTo[ReplyMergeRequestState] != "" {
		t.Fatalf("a pipeline is routed as before: %+v %+v", pl, d)
	}
}
