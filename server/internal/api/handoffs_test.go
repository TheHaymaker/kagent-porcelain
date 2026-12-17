package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// botSessions stands in for kagent: every start is a session, except for
// the agents told to fail.
type botSessions struct {
	mu   sync.Mutex
	n    int
	fail map[string]bool
}

func (f *botSessions) Start(_ context.Context, s bot.StartSpec) (bot.Started, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail[s.Agent] {
		return bot.Started{}, errors.New("kagent unavailable")
	}
	f.n++
	id := s.SessionID
	if id == "" {
		id = fmt.Sprintf("sess-%d", f.n)
	}
	return bot.Started{SessionID: id, TaskID: fmt.Sprintf("task-%d", f.n)}, nil
}

type handoffWorld struct {
	srv      *Server
	s        *store.Store
	as       *identity.Caller
	consumer *ingest.Consumer
	sessions *botSessions
	ig       store.Integration
	bots     map[string]store.Bot
}

func newHandoffWorld(t *testing.T) handoffWorld {
	t.Helper()
	srv, s, as := newServer(t)
	ctx := context.Background()
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	bots := map[string]store.Bot{}
	for _, b := range []store.Bot{
		{Name: "triage", DisplayName: "Triage", CrewID: crew.ID, Goal: "triage", AgentRef: "crew-apps/triage", Status: store.BotActive, OwnerID: "bob", Handoff: true},
		{Name: "implementer", DisplayName: "Implementer", CrewID: crew.ID, Goal: "fix", AgentRef: "crew-apps/implementer", Status: store.BotActive, OwnerID: "bob"},
	} {
		created, err := s.CreateBot(ctx, b)
		if err != nil {
			t.Fatal(err)
		}
		bots[b.Name] = created
	}
	ig, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", BaseURL: "https://gitlab.com", Target: "g/s",
		CrewID: crew.ID, DefaultBot: "triage", Enabled: true, CreatedBy: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	sessions := &botSessions{fail: map[string]bool{}}
	starter := &bot.Service{Store: s, Sessions: sessions, Audit: &audit.Memory{}}
	consumer := &ingest.Consumer{Store: s, Starter: starter, Audit: &audit.Memory{}}
	srv.Ingest = consumer
	srv.WorkCrews = crewsOf{"alice": {crew.ID}, "bob": {crew.ID}}
	return handoffWorld{srv: srv, s: s, as: as, consumer: consumer, sessions: sessions, ig: ig, bots: bots}
}

// issue brings GitLab issue n in; Triage, the integration's default bot,
// takes it.
func (w handoffWorld) issue(t *testing.T, n int) store.WorkItem {
	t.Helper()
	ctx := context.Background()
	item := ingest.WorkItem{Source: ingest.SourceGitLab, Kind: ingest.KindIssue, State: "open", Project: "g/s", ExternalID: fmt.Sprintf("g/s#%d", n),
		DedupeKey: fmt.Sprintf("gitlab:issue:7:%d:open", n), ThreadKey: fmt.Sprintf("gitlab:issue:7:%d", n), Title: fmt.Sprintf("Issue %d", n),
		ReceivedAt: time.Now(), IntegrationID: w.ig.ID, IntegrationGeneration: 1}
	if err := w.consumer.Handle(ctx, item); err != nil {
		t.Fatal(err)
	}
	items, err := w.s.ListWorkItems(ctx, store.WorkItemFilter{IntegrationID: w.ig.ID}, store.Page{Size: 1})
	if err != nil || len(items) != 1 {
		t.Fatalf("%v %v", items, err)
	}
	if items[0].Status != store.WorkStarted || items[0].Bot != "triage" || items[0].SessionID == "" {
		t.Fatalf("Triage takes the issue: %+v", items[0])
	}
	return items[0]
}

// triage acts as Triage from the session holding rec.
func (w handoffWorld) triage(rec store.WorkItem) ingest.Actor {
	b := w.bots["triage"]
	return ingest.Actor{ID: writeback.BotPrincipal(b.ID), Name: b.Name, Surface: "mcp", Bot: &ingest.ActingBot{ID: b.ID, Name: b.Name,
		DisplayName: b.DisplayName, CrewID: b.CrewID, OwnerID: b.OwnerID, SessionID: rec.SessionID, Handoff: b.Handoff}}
}

func (w handoffWorld) links(t *testing.T, sessionID string) *wb.GetSessionHandoffsResponse {
	t.Helper()
	got, err := w.srv.GetSessionHandoffs(context.Background(), &wb.GetSessionHandoffsRequest{SessionId: sessionID})
	if err != nil {
		t.Fatalf("handoffs of %s: %v", sessionID, err)
	}
	return got
}

// A Triage→Implementer handoff links both sessions, each to the other; the
// chain survives a Replay, which sends the item back to Triage's session.
func TestSessionHandoffsTriageToImplementer(t *testing.T) {
	w := newHandoffWorld(t)
	ctx := context.Background()
	it := w.issue(t, 21)
	triageSession := it.SessionID
	*w.as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}

	before := w.links(t, triageSession)
	if before.WorkItemId != it.ID || before.Previous != nil || before.Next != nil || before.Session.GetState() != store.ChainRunning {
		t.Fatalf("before the handoff: %v", before)
	}

	handed, err := w.consumer.Direct(ctx, w.triage(it), it.ID, ingest.Action{Kind: ingest.DirectHandoff, Bot: "implementer",
		Reason: "The export job drops rows since 2.3."})
	if err != nil {
		t.Fatal(err)
	}
	implSession := handed.SessionID
	if implSession == "" || implSession == triageSession {
		t.Fatalf("the implementer starts its own session: %+v", handed)
	}

	out := w.links(t, triageSession)
	n := out.Next
	if out.WorkItemId != it.ID || out.Previous != nil || n == nil || n.ToBot != "implementer" || n.ToBotDisplayName != "Implementer" ||
		n.ToSessionId != implSession || n.ToState != store.ChainRunning || n.Note != "The export job drops rows since 2.3." ||
		n.FromSessionId != triageSession || n.LeftForPerson || n.At == nil {
		t.Fatalf("Triage's next link: %v", out)
	}
	back := w.links(t, implSession)
	p := back.Previous
	if back.WorkItemId != it.ID || back.Next != nil || p == nil || p.FromBot != "triage" || p.FromBotDisplayName != "Triage" ||
		p.FromSessionId != triageSession || p.ToSessionId != implSession || p.Note != n.Note {
		t.Fatalf("the implementer's link back: %v", back)
	}

	// The next session's live state follows its run.
	run, err := w.s.BotRunForSession(ctx, implSession)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.FinishBotRun(ctx, run.ID, store.RunSucceeded, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := w.links(t, triageSession).Next.ToState; got != store.ChainSucceeded {
		t.Fatalf("after the run: %s", got)
	}

	chain := func() []*wb.WorkItemSession {
		t.Helper()
		got, err := w.srv.GetWorkItem(ctx, &wb.GetWorkItemRequest{Id: it.ID})
		if err != nil {
			t.Fatal(err)
		}
		return got.Sessions
	}
	if c := chain(); len(c) != 2 || c[0].SessionId != triageSession || c[0].Bot != "triage" || c[0].Next.GetToBot() != "implementer" ||
		c[1].SessionId != implSession || c[1].HandedOver.GetFromBot() != "triage" || c[1].State != store.ChainSucceeded {
		t.Fatalf("chain, oldest first: %v", c)
	}

	// A platform engineer replays the item: it goes back to Triage, which
	// continues its own session. The chain and both links stay.
	*w.as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	rep, err := w.srv.ReplayWorkItem(ctx, &wb.ReplayWorkItemRequest{Id: it.ID})
	if err != nil || rep.Item.SessionId != triageSession || rep.Item.Bot != "triage" {
		t.Fatalf("replay: %v %v", rep, err)
	}
	*w.as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if c := chain(); len(c) != 2 || c[0].SessionId != triageSession || c[1].SessionId != implSession || c[1].HandedOver.GetFromSessionId() != triageSession {
		t.Fatalf("chain after the replay: %v", c)
	}
	if n := w.links(t, triageSession).Next; n.GetToSessionId() != implSession || n.ToState != store.ChainSucceeded {
		t.Fatalf("Triage's link after the replay: %v", n)
	}
	if p := w.links(t, implSession).Previous; p.GetFromSessionId() != triageSession {
		t.Fatalf("the implementer's link after the replay: %v", p)
	}

	// Whoever may not read the item may not read its links.
	*w.as = identity.Caller{ID: "carol", Groups: []string{"requesters"}}
	if _, err := w.srv.GetSessionHandoffs(ctx, &wb.GetSessionHandoffsRequest{SessionId: triageSession}); code(err) != codes.NotFound {
		t.Fatalf("outsider: %v", err)
	}
	if _, err := w.srv.GetSessionHandoffs(ctx, &wb.GetSessionHandoffsRequest{}); code(err) != codes.InvalidArgument {
		t.Fatalf("no session: %v", err)
	}
	// A session that worked on no item has no handoffs.
	if got := w.links(t, "sess-unknown"); got.WorkItemId != "" || got.Next != nil || got.Previous != nil {
		t.Fatalf("unknown session: %v", got)
	}
	if p := MethodPolicies()["/workbench.v1.WorkItemService/GetSessionHandoffs"]; p == "" {
		t.Fatal("GetSessionHandoffs has no policy")
	}
}

// A handoff whose bot could not start, and an item left for a person, both
// say so, with the work item to open in the Inbox.
func TestSessionHandoffsWithoutNextSession(t *testing.T) {
	w := newHandoffWorld(t)
	ctx := context.Background()
	*w.as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}

	it := w.issue(t, 22)
	w.sessions.fail["crew-apps/implementer"] = true
	if _, err := w.consumer.Direct(ctx, w.triage(it), it.ID, ingest.Action{Kind: ingest.DirectHandoff, Bot: "implementer",
		Reason: "needs a fix"}); !errors.Is(err, ingest.ErrStartFailed) {
		t.Fatalf("the start fails: %v", err)
	}
	out := w.links(t, it.SessionID)
	n := out.Next
	if out.WorkItemId != it.ID || n == nil || n.ToBot != "implementer" || n.ToSessionId != "" || n.ToState != store.ChainCouldNotStart ||
		!strings.Contains(n.ToError, "kagent unavailable") || n.Note != "needs a fix" {
		t.Fatalf("could not start: %v", out)
	}
	got, err := w.srv.GetWorkItem(ctx, &wb.GetWorkItemRequest{Id: it.ID})
	if err != nil {
		t.Fatal(err)
	}
	if c := got.Sessions; len(c) != 2 || c[1].SessionId != "" || c[1].State != store.ChainCouldNotStart || c[1].HandedOver.GetNote() != "needs a fix" {
		t.Fatalf("chain with a start that failed: %v", c)
	}

	left := w.issue(t, 23)
	if _, err := w.consumer.Direct(ctx, w.triage(left), left.ID, ingest.Action{Kind: ingest.DirectWait,
		Reason: "Is this a bug or a feature request?"}); err != nil {
		t.Fatal(err)
	}
	out = w.links(t, left.SessionID)
	n = out.Next
	if out.WorkItemId != left.ID || n == nil || !n.LeftForPerson || n.ToBot != "" || n.ToSessionId != "" || n.ToState != "" ||
		n.Note != "Is this a bug or a feature request?" || n.FromBot != "triage" {
		t.Fatalf("left for a person: %v", out)
	}
	got, _ = w.srv.GetWorkItem(ctx, &wb.GetWorkItemRequest{Id: left.ID})
	if c := got.Sessions; len(c) != 1 || !c[0].Next.GetLeftForPerson() {
		t.Fatalf("chain left for a person: %v", c)
	}
}
