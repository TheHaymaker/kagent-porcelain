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
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

// runStarter starts a session per item and records a running bot run for
// it, as the bots component does, so the slots a session holds can be
// counted and freed.
type runStarter struct {
	s     *store.Store
	mu    sync.Mutex
	calls []string
	runs  map[string]string // work item ID → bot run ID
	err   error
}

func (r *runStarter) StartWork(ctx context.Context, req StartRequest) (StartResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, req.WorkItemID)
	if r.err != nil {
		return StartResult{}, r.err
	}
	b, err := r.s.FindBot(ctx, req.Crew, req.Bot)
	if err != nil {
		return StartResult{}, err
	}
	session := "session-" + req.WorkItemID
	run, err := r.s.StartBotRun(ctx, store.BotRun{BotID: b.ID, Trigger: store.RunWorkItem, TriggerRef: req.Item.DedupeKey, SessionID: session})
	if err != nil {
		return StartResult{}, err
	}
	if r.runs == nil {
		r.runs = map[string]string{}
	}
	r.runs[req.WorkItemID] = run.ID
	return StartResult{SessionID: session, BotID: b.ID}, nil
}

type directFixture struct {
	c       *Consumer
	s       *store.Store
	st      *runStarter
	rec     *audit.Memory
	crew    string
	other   string
	ig      store.Integration
	maint   Actor
	member  Actor
	outside Actor
	plat    Actor
}

func newDirectFixture(t *testing.T, defaultBot string) directFixture {
	t.Helper()
	s := testdb.New(t)
	ctx := context.Background()
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateCrew(ctx, store.Crew{Slug: "other", Name: "Other", Namespace: "crew-other", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "oscar", Role: store.CrewRoleMaint}})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []store.Bot{
		{Name: "triage", CrewID: crew.ID, Goal: "triage", AgentRef: "crew-apps/triage", Status: store.BotActive, OwnerID: "mallory"},
		{Name: "fixer", CrewID: crew.ID, Goal: "fix", AgentRef: "crew-apps/fixer", Status: store.BotDraft, OwnerID: "mallory"},
		{Name: "elsewhere", CrewID: other.ID, Goal: "x", AgentRef: "crew-other/x", Status: store.BotActive, OwnerID: "oscar"},
	} {
		if _, err := s.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	ig, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", BaseURL: "https://gitlab.com",
		Target: "g/sample", CrewID: crew.ID, DefaultBot: defaultBot, Enabled: true, CreatedBy: "mallory"})
	if err != nil {
		t.Fatal(err)
	}
	st, rec := &runStarter{s: s}, &audit.Memory{}
	c := &Consumer{Store: s, Starter: st, Audit: rec, MaxAttempts: 3}
	r, err := ParseRules([]byte(testRules))
	if err != nil {
		t.Fatal(err)
	}
	c.SetRules(r)
	return directFixture{c: c, s: s, st: st, rec: rec, crew: crew.ID, other: other.ID, ig: ig,
		maint: Actor{ID: "mallory", Name: "Mallory"}, member: Actor{ID: "alice", Name: "Alice"}, outside: Actor{ID: "oscar", Name: "Oscar"},
		plat: Actor{ID: "pat", Name: "Pat", Platform: true}}
}

// issues brings n GitLab issues in through the fixture's integration, as an
// import would (imported says so) or as the webhook would.
func (f directFixture) issues(t *testing.T, n int, imported bool) []store.WorkItem {
	t.Helper()
	ctx := context.Background()
	var out []store.WorkItem
	for i := 1; i <= n; i++ {
		w := WorkItem{Source: SourceGitLab, Kind: KindIssue, State: "open", Project: "g/sample", ExternalID: fmt.Sprintf("g/sample#%d", i),
			DedupeKey: fmt.Sprintf("gitlab:issue:7:%d:open:%v", i, imported), ThreadKey: fmt.Sprintf("gitlab:issue:7:%d:%v", i, imported),
			Title: fmt.Sprintf("Issue %d", i), ReceivedAt: fixed.Add(time.Duration(i) * time.Second), IntegrationID: f.ig.ID,
			IntegrationGeneration: 1, Imported: imported}
		if err := f.c.Handle(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	items, err := f.s.ListWorkItems(ctx, store.WorkItemFilter{IntegrationID: f.ig.ID}, store.Page{Size: 200})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if strings.HasSuffix(it.DedupeKey, fmt.Sprint(imported)) {
			out = append(out, it)
		}
	}
	slices.SortFunc(out, func(a, b store.WorkItem) int { return a.ReceivedAt.Compare(b.ReceivedAt) })
	return out
}

func lastDecision(t *testing.T, s *store.Store, id string) store.RoutingDecision {
	t.Helper()
	ds, err := s.ListRoutingDecisions(context.Background(), store.RoutingFilter{WorkItemID: id}, store.Page{})
	if err != nil || len(ds) == 0 {
		t.Fatalf("decisions %v %v", ds, err)
	}
	return ds[0]
}

func TestIntegrationFallbackSaysWhy(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, defaultBot, crew string
		status, code, reason   string
	}{
		{name: "no default bot", status: store.WorkUnrouted, code: CodeNoDefaultBot,
			reason: "no rule matched, and integration sample has no default bot"},
		{name: "draft default bot", defaultBot: "fixer", status: store.WorkUnrouted, code: CodeDefaultBotInactive,
			reason: "no rule matched, and default bot fixer of integration sample is not active (it is draft)"},
		{name: "missing default bot", defaultBot: "ghost", status: store.WorkUnrouted, code: CodeDefaultBotInactive,
			reason: "no rule matched, and default bot ghost of integration sample no longer exists in its crew"},
		{name: "no crew", crew: "none", status: store.WorkUnrouted, code: CodeNoCrew,
			reason: "no rule matched, and integration sample has no crew"},
		{name: "active default bot", defaultBot: "triage", status: store.WorkStarted, code: CodeDefaultBot,
			reason: "no rule matched; default bot triage of integration sample chosen"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDirectFixture(t, tc.defaultBot)
			if tc.crew == "none" {
				f.ig.CrewID = ""
				if _, err := f.s.UpdateIntegration(ctx, f.ig); err != nil {
					t.Fatal(err)
				}
			}
			it := f.issues(t, 1, false)[0]
			d := lastDecision(t, f.s, it.ID)
			if it.Status != tc.status || d.Code != tc.code || d.Reason != tc.reason {
				t.Fatalf("item %s, decision %q %q", it.Status, d.Code, d.Reason)
			}
			if tc.status == store.WorkUnrouted && len(f.st.calls) != 0 {
				t.Fatalf("an inactive default bot was started: %v", f.st.calls)
			}
		})
	}
}

func TestDirectOneItem(t *testing.T) {
	f := newDirectFixture(t, "")
	ctx := context.Background()
	items := f.issues(t, 3, false)
	one, two, three := items[0], items[1], items[2]

	// Outside the crew: not even found. Inside: start needs an active bot
	// of the item's crew, and the integration has no default.
	if _, err := f.c.Direct(ctx, f.outside, one.ID, Action{Kind: DirectStart, Bot: "triage"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("outsider: %v", err)
	}
	if _, err := f.c.Direct(ctx, f.member, one.ID, Action{Kind: DirectStart}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "choose a bot") {
		t.Fatalf("no bot: %v", err)
	}
	if _, err := f.c.Direct(ctx, f.member, one.ID, Action{Kind: DirectStart, Bot: "fixer"}); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "activate it first") {
		t.Fatalf("draft bot: %v", err)
	}
	if _, err := f.c.Direct(ctx, f.member, one.ID, Action{Kind: DirectStart, Bot: "elsewhere"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("another crew's bot: %v", err)
	}
	if len(f.st.calls) != 0 {
		t.Fatalf("refused starts reached the starter: %v", f.st.calls)
	}

	// Any member starts it.
	got, err := f.c.Direct(ctx, f.member, one.ID, Action{Kind: DirectStart, Bot: "triage"})
	if err != nil || got.Status != store.WorkStarted || got.Bot != "triage" || got.DirectedBy != "alice" || got.SessionID == "" {
		t.Fatalf("member start %+v %v", got, err)
	}
	if d := lastDecision(t, f.s, one.ID); d.Rule != RuleManual || d.Code != CodeManualStart || d.Reason != "started by Alice" || d.Outcome != store.RouteRouted {
		t.Fatalf("decision %+v", d)
	}
	if _, err := f.c.Direct(ctx, f.member, one.ID, Action{Kind: DirectStart, Bot: "triage"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second start: %v", err)
	}
	if _, err := f.c.Direct(ctx, f.member, one.ID, Action{Kind: DirectIgnore, Reason: "dup"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("ignore a started item: %v", err)
	}

	// Assign records the bot without starting; a platform engineer, in no
	// crew, may do it.
	before := len(f.st.calls)
	got, err = f.c.Direct(ctx, f.plat, two.ID, Action{Kind: DirectAssign, Bot: "triage"})
	if err != nil || got.Status != store.WorkRouted || got.SessionID != "" || got.Bot != "triage" || len(f.st.calls) != before {
		t.Fatalf("assign %+v %v", got, err)
	}

	// Ignore needs a reason, changes nothing at the source, and can be undone.
	if _, err := f.c.Direct(ctx, f.member, three.ID, Action{Kind: DirectIgnore, Reason: "  "}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("ignore without reason: %v", err)
	}
	got, err = f.c.Direct(ctx, f.member, three.ID, Action{Kind: DirectIgnore, Reason: "duplicate of #1"})
	if err != nil || got.Status != store.WorkIgnored || len(f.st.calls) != before {
		t.Fatalf("ignore %+v %v", got, err)
	}
	if d := lastDecision(t, f.s, three.ID); d.Code != CodeManualIgnore || d.Reason != "ignored by Alice: duplicate of #1" || d.Outcome != store.RouteIgnored {
		t.Fatalf("ignore decision %+v", d)
	}
	got, err = f.c.Direct(ctx, f.member, three.ID, Action{Kind: DirectUnignore})
	if err != nil || got.Status != store.WorkUnrouted {
		t.Fatalf("undo %+v %v", got, err)
	}
	if _, err := f.c.Direct(ctx, f.member, three.ID, Action{Kind: DirectUnignore}); !errors.Is(err, ErrConflict) {
		t.Fatalf("undo twice: %v", err)
	}

	// A start that fails is on the item, and the person hears why.
	f.st.err = errors.New("agent crew-apps/triage not found")
	got, err = f.c.Direct(ctx, f.member, three.ID, Action{Kind: DirectStart, Bot: "triage"})
	if !errors.Is(err, ErrStartFailed) || got.Status != store.WorkFailed || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("failed start %+v %v", got, err)
	}

	// Every action is audited, as the person.
	var mine []string
	for _, e := range f.rec.Events {
		if e.ActorID == "alice" || e.ActorID == "pat" {
			mine = append(mine, e.Type+":"+e.ActorID)
		}
	}
	want := []string{ItemDirected + ":alice", ItemDirected + ":pat", ItemIgnored + ":alice", ItemIgnoreUndone + ":alice", ItemDirected + ":alice"}
	if !slices.Equal(mine, want) {
		t.Fatalf("audit %v", mine)
	}
}

func TestDirectUsesTheDefaultBot(t *testing.T) {
	f := newDirectFixture(t, "fixer") // a draft default: items wait unrouted
	ctx := context.Background()
	it := f.issues(t, 1, false)[0]
	if it.Status != store.WorkUnrouted {
		t.Fatalf("draft default routed %+v", it)
	}
	if _, err := f.c.Direct(ctx, f.member, it.ID, Action{Kind: DirectStart}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "activate it first") {
		t.Fatalf("start with a draft default: %v", err)
	}
	b, _ := f.s.FindBot(ctx, f.crew, "fixer")
	if _, err := f.s.SetBotStatus(ctx, b.ID, []string{store.BotDraft}, store.BotActive); err != nil {
		t.Fatal(err)
	}
	got, err := f.c.Direct(ctx, f.member, it.ID, Action{Kind: DirectStart})
	if err != nil || got.Bot != "fixer" || got.Status != store.WorkStarted {
		t.Fatalf("default start %+v %v", got, err)
	}
}

func TestBulkShowsTheCountFirstAndIsForMaintainers(t *testing.T) {
	f := newDirectFixture(t, "")
	ctx := context.Background()
	items := f.issues(t, 3, false)
	ids := []string{items[0].ID, items[1].ID, items[2].ID}
	act := Action{Kind: DirectIgnore, Reason: "not ours"}

	if _, err := f.c.DirectMany(ctx, f.member, ids, act, 0); !errors.Is(err, ErrPermission) {
		t.Fatalf("member bulk: %v", err)
	}
	if _, err := f.c.DirectMany(ctx, f.outside, ids, act, 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("outsider bulk: %v", err)
	}
	r, err := f.c.DirectMany(ctx, f.maint, ids, act, 0)
	if err != nil || r.Count != 3 || r.Applied {
		t.Fatalf("preview %+v %v", r, err)
	}
	if got, _ := f.s.GetWorkItem(ctx, ids[0]); got.Status != store.WorkUnrouted {
		t.Fatalf("a preview changed an item: %+v", got)
	}
	if _, err := f.c.DirectMany(ctx, f.maint, ids, act, 2); !errors.Is(err, ErrCountChanged) {
		t.Fatalf("wrong count: %v", err)
	}
	r, err = f.c.DirectMany(ctx, f.maint, ids, act, 3)
	if err != nil || !r.Applied || r.Done != 3 || len(r.Problems) != 0 {
		t.Fatalf("bulk ignore %+v %v", r, err)
	}
	if types := f.rec.Types(); types[len(types)-1] != ItemBulk {
		t.Fatalf("bulk not audited: %v", types)
	}
	// Platform engineers may too; items that cannot take the action are
	// reported, not fatal.
	if _, err := f.c.Direct(ctx, f.member, ids[0], Action{Kind: DirectUnignore}); err != nil {
		t.Fatal(err)
	}
	r, err = f.c.DirectMany(ctx, f.plat, ids, act, 3)
	if err != nil || r.Done != 1 || len(r.Problems) != 2 || !strings.Contains(r.Problems[ids[1]], "already ignored") {
		t.Fatalf("platform bulk %+v %v", r, err)
	}
}

// The heart of decision 11: a bulk start runs at most five sessions at a
// time per integration, and the sixth waits for a free slot.
func TestSixthStartWaitsForAFreeSlot(t *testing.T) {
	f := newDirectFixture(t, "")
	ctx := context.Background()
	items := f.issues(t, 6, false)

	r, err := f.c.StartWaiting(ctx, f.maint, f.ig.ID, "triage", 0)
	if err != nil || r.Count != 6 || r.Applied {
		t.Fatalf("preview %+v %v", r, err)
	}
	if _, err := f.c.StartWaiting(ctx, f.member, f.ig.ID, "triage", 6); !errors.Is(err, ErrPermission) {
		t.Fatalf("member: %v", err)
	}
	r, err = f.c.StartWaiting(ctx, f.maint, f.ig.ID, "triage", 6)
	if err != nil || !r.Applied || r.Queued != 6 || len(f.st.calls) != 0 {
		t.Fatalf("start all %+v %v (starts %v)", r, err, f.st.calls)
	}

	n, err := f.c.Dispatch(ctx)
	if err != nil || n != 5 {
		t.Fatalf("first pass started %d, %v", n, err)
	}
	sixth, _ := f.s.GetWorkItem(ctx, items[5].ID)
	if sixth.Status != store.WorkRouted || sixth.StartQueuedAt == nil || sixth.SessionID != "" {
		t.Fatalf("the sixth did not wait: %+v", sixth)
	}
	// Still five running: another pass starts nothing.
	if n, err := f.c.Dispatch(ctx); err != nil || n != 0 {
		t.Fatalf("second pass started %d, %v", n, err)
	}
	// One session finishes; its slot goes to the sixth.
	if _, err := f.s.FinishBotRun(ctx, f.st.runs[items[0].ID], store.RunSucceeded, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, err := f.c.Dispatch(ctx); err != nil || n != 1 {
		t.Fatalf("third pass started %d, %v", n, err)
	}
	sixth, _ = f.s.GetWorkItem(ctx, items[5].ID)
	if sixth.Status != store.WorkStarted || sixth.StartQueuedAt != nil || sixth.DirectedBy != "mallory" {
		t.Fatalf("the sixth did not start: %+v", sixth)
	}
	if d := lastDecision(t, f.s, sixth.ID); d.Code != CodeBulkStart || d.Reason != "started by Mallory" {
		t.Fatalf("decision %+v", d)
	}
	// Nothing waits any more.
	if r, _ := f.c.StartWaiting(ctx, f.maint, f.ig.ID, "triage", 0); r.Count != 0 {
		t.Fatalf("still waiting %d", r.Count)
	}
}

func TestImportedIssuesStartFiveAtATime(t *testing.T) {
	f := newDirectFixture(t, "triage")
	ctx := context.Background()
	items := f.issues(t, 7, true)
	for _, it := range items {
		if it.Status != store.WorkRouted || it.StartQueuedAt == nil {
			t.Fatalf("imported issue did not wait: %+v", it)
		}
	}
	// A redelivery of a waiting item does not jump the queue.
	if err := f.c.Handle(ctx, WorkItem{Project: "g/sample", Source: SourceGitLab, Kind: KindIssue, ExternalID: items[6].ExternalID, DedupeKey: items[6].DedupeKey,
		IntegrationID: f.ig.ID, IntegrationGeneration: 1, Imported: true}); err != nil || len(f.st.calls) != 0 {
		t.Fatalf("redelivery %v %v", err, f.st.calls)
	}
	if n, err := f.c.Dispatch(ctx); err != nil || n != 5 {
		t.Fatalf("started %d, %v", n, err)
	}
	// A webhook delivery is not queued: it starts at once.
	if it := f.issues(t, 1, false)[0]; it.Status != store.WorkStarted {
		t.Fatalf("webhook item %+v", it)
	}
}

func TestQueuedStartRetriesWhenThePoolIsWaking(t *testing.T) {
	f := newDirectFixture(t, "")
	ctx := context.Background()
	items := f.issues(t, 2, false)
	if _, err := f.c.DirectMany(ctx, f.maint, []string{items[0].ID, items[1].ID}, Action{Kind: DirectStart, Bot: "triage"}, 2); err != nil {
		t.Fatal(err)
	}
	f.st.err = errors.New("pool starting")
	if n, err := f.c.Dispatch(ctx); err != nil || n != 0 || len(f.st.calls) != 1 {
		t.Fatalf("waking pass: %d %v %v", n, err, f.st.calls)
	}
	for _, it := range items {
		got, _ := f.s.GetWorkItem(ctx, it.ID)
		if got.Status != store.WorkRouted || got.StartQueuedAt == nil {
			t.Fatalf("not waiting again: %+v", got)
		}
	}
	f.st.err = nil
	if n, err := f.c.Dispatch(ctx); err != nil || n != 2 {
		t.Fatalf("next pass: %d %v", n, err)
	}
}

// A start refused for a known reason is not retried: the item fails at once
// with the reason and waits for a person, and holds no slot.
func TestRefusedStartWaitsForAPerson(t *testing.T) {
	f := newDirectFixture(t, "triage")
	ctx := context.Background()
	capped := errors.New("run cap reached for this merge request")
	f.c.Refused = func(err error) bool { return errors.Is(err, capped) }
	f.st.err = capped
	it := f.issues(t, 1, false)[0]
	if it.Status != store.WorkFailed || it.LastError != capped.Error() || it.Attempts != 1 {
		t.Fatalf("refused webhook start %+v", it)
	}
	f.st.err = fmt.Errorf("%w: crew budget spent", ErrStartRefused)
	items := f.issues(t, 2, true)
	if n, err := f.c.Dispatch(ctx); err != nil || n != 0 {
		t.Fatalf("dispatch %d %v", n, err)
	}
	for _, it := range items {
		got, _ := f.s.GetWorkItem(ctx, it.ID)
		if got.Status != store.WorkFailed || got.StartQueuedAt != nil || !strings.Contains(got.LastError, "crew budget spent") {
			t.Fatalf("refused queued start %+v", got)
		}
	}
}
