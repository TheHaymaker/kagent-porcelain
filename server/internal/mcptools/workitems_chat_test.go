package mcptools

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// fixedStarts is a crew start policy (P5.13).
type fixedStarts struct{ single, bulk string }

func (f fixedStarts) StartRoles(context.Context, string) (string, string, error) {
	return f.single, f.bulk, nil
}

// chatFixture is a crew with a maintainer (mallory), a member (alice), an
// outsider (oscar, of another crew) and a platform engineer (pat), a Triage
// bot, and an integration whose issues wait for a person.
type chatFixture struct {
	tools    *Tools
	s        *store.Store
	consumer *ingest.Consumer
	rec      *audit.Memory
	ig       store.Integration
	n        int
}

func newChatFixture(t *testing.T) *chatFixture {
	t.Helper()
	tools, s, svc := setup(t)
	ctx := context.Background()
	for _, p := range []store.Person{{ID: "alice", DisplayName: "Alice"}, {ID: "mallory", DisplayName: "Mallory"},
		{ID: "oscar", DisplayName: "Oscar"}, {ID: "pat", DisplayName: "Pat", Groups: []string{"platform"}}} {
		if err := s.UpsertPerson(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	crews := &crew.Service{Store: s, Audit: &audit.Memory{}, Org: svc.Policy}
	cr, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: crew.Namespace("apps"), CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateCrew(ctx, store.Crew{Slug: "other", Name: "Other", Namespace: crew.Namespace("other"), CreatedBy: "pat"},
		[]store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "oscar", Role: store.CrewRoleMaint}}); err != nil {
		t.Fatal(err)
	}
	bots := &bot.Service{Store: s, Audit: &audit.Memory{}, Approvals: svc, Sessions: &countingSessions{}}
	owner := bot.Person{ID: "mallory"}
	b, err := bots.Create(ctx, owner, cr.ID, bot.Definition{APIVersion: bot.APIVersion, Kind: bot.KindBot,
		Metadata: bot.Metadata{Name: "triage", DisplayName: "Triage"},
		Spec:     bot.Spec{Goal: "Hand each item to the right bot", Agent: "crew-apps/triage", Handoff: true}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bots.SetStatus(ctx, owner, b.ID, store.BotActive, ""); err != nil {
		t.Fatal(err)
	}
	ig, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", BaseURL: "https://gitlab.example",
		Target: "g/sample", CrewID: cr.ID, Enabled: true, CreatedBy: "mallory"})
	if err != nil {
		t.Fatal(err)
	}
	rec := &audit.Memory{}
	consumer := &ingest.Consumer{Store: s, Starter: bots, Crews: crews, Audit: rec}
	consumer.SetRules(&ingest.Rules{})
	tools.Bots, tools.Ingest, tools.Audit = bots, consumer, rec
	tools.IsPlatform = func(g []string) bool { return slices.Contains(g, "platform") }
	return &chatFixture{tools: tools, s: s, consumer: consumer, rec: rec, ig: ig}
}

// issue brings one GitLab issue in; with no default bot it waits for a person.
func (f *chatFixture) issue(t *testing.T) store.WorkItem {
	t.Helper()
	f.n++
	w := ingest.WorkItem{Source: ingest.SourceGitLab, Kind: ingest.KindIssue, State: "open", Project: "g/sample", ExternalID: fmt.Sprintf("g/sample#%d", f.n),
		DedupeKey: fmt.Sprintf("gitlab:issue:1:%d:open", f.n), ThreadKey: fmt.Sprintf("gitlab:issue:1:%d", f.n), Title: fmt.Sprintf("Issue %d", f.n),
		ReceivedAt: time.Now(), IntegrationID: f.ig.ID, IntegrationGeneration: 1}
	if err := f.consumer.Handle(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	items, err := f.s.ListWorkItems(context.Background(), store.WorkItemFilter{IntegrationID: f.ig.ID}, store.Page{Size: 500})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.ExternalID == w.ExternalID && it.Status == store.WorkUnrouted {
			return it
		}
	}
	t.Fatalf("issue %d should wait for a person", f.n)
	return store.WorkItem{}
}

// chat connects as an agent runtime in a conversation for that person.
func (f *chatFixture) chat(t *testing.T, session, person string) *mcp.ClientSession {
	t.Helper()
	return connect(t, f.tools, identity.Caller{ID: "runtime:" + session, RuntimeSessionID: session, CreatorID: person})
}

// webActor is the person as the web app's Inbox actions see them
// (api.itemActor).
func (f *chatFixture) webActor(t *testing.T, person string) ingest.Actor {
	t.Helper()
	p, err := f.s.GetPerson(context.Background(), person)
	if err != nil {
		t.Fatal(err)
	}
	return ingest.Actor{ID: p.ID, Name: p.DisplayName, Groups: p.Groups, Surface: "web", Platform: f.tools.IsPlatform(p.Groups)}
}

// TestChatStartAsksOncePerConversation: the first start in a conversation
// changes nothing until the requester agreed; later starts go ahead; a new
// conversation asks again (ADR 0021 decision 8).
func TestChatStartAsksOncePerConversation(t *testing.T) {
	f := newChatFixture(t)
	ctx := context.Background()
	one, two, three := f.issue(t), f.issue(t), f.issue(t)

	cs := f.chat(t, "chat-1", "alice")
	out, isErr := call(t, cs, ToolWorkItemStart, map[string]any{"workItemId": one.ID, "bot": "triage"})
	if isErr || out["status"] != StatusNeedsConfirmation || out["bot"] != "triage" || !strings.Contains(fmt.Sprint(out["message"]), "Issue 1") {
		t.Fatalf("the first start asks: %v", out)
	}
	if got, _ := f.s.GetWorkItem(ctx, one.ID); got.Status != store.WorkUnrouted {
		t.Fatalf("asking changes nothing: %+v", got)
	}
	// What would be refused is refused before anyone is asked.
	if out, isErr := call(t, cs, ToolWorkItemStart, map[string]any{"workItemId": one.ID, "bot": "nobody"}); !isErr ||
		!strings.Contains(fmt.Sprint(out["error"]), "no bot named nobody") {
		t.Fatalf("an unknown bot is an error, not a question: %v", out)
	}
	if out, isErr := call(t, cs, ToolWorkItemStart, map[string]any{"workItemId": "wi_missing", "confirmed": true}); !isErr ||
		!strings.Contains(fmt.Sprint(out["error"]), "no such work item") {
		t.Fatalf("%v", out)
	}
	if ok, _ := f.s.HasChatConsent(ctx, "chat-1", store.ConsentBotStart, "alice"); ok {
		t.Fatal("a refused start records no agreement")
	}

	out, isErr = call(t, cs, ToolWorkItemStart, map[string]any{"workItemId": one.ID, "bot": "triage", "confirmed": true})
	if isErr || out["status"] != store.WorkStarted || out["bot"] != "triage" {
		t.Fatalf("%v", out)
	}
	got, _ := f.s.GetWorkItem(ctx, one.ID)
	if got.DirectedBy != "alice" || got.SessionID == "" {
		t.Fatalf("started as the requester: %+v", got)
	}
	// The agreement holds for this conversation.
	out, isErr = call(t, cs, ToolWorkItemStart, map[string]any{"workItemId": two.ID, "bot": "triage"})
	if isErr || out["status"] != store.WorkStarted {
		t.Fatalf("the second start does not ask: %v", out)
	}
	// Another conversation of the same person asks again.
	out, isErr = call(t, f.chat(t, "chat-2", "alice"), ToolWorkItemStart, map[string]any{"workItemId": three.ID, "bot": "triage"})
	if isErr || out["status"] != StatusNeedsConfirmation {
		t.Fatalf("a new conversation asks: %v", out)
	}

	var directed, agreed int
	for _, e := range f.rec.Events {
		switch e.Type {
		case ingest.ItemDirected:
			directed++
			if e.ActorID != "alice" {
				t.Fatalf("the requester is the actor: %+v", e)
			}
		case ItemChatStartAgreed:
			agreed++
			if e.ActorID != "alice" || e.SessionID != "chat-1" {
				t.Fatalf("%+v", e)
			}
		}
	}
	if directed != 2 || agreed != 1 {
		t.Fatalf("two starts and one agreement are on the record: %d %d", directed, agreed)
	}
}

// TestChatAndInboxPermissionsMatch runs each action from chat for each kind
// of person and, on an item in the same state, through the call the web
// app's Inbox makes: both allow it or both refuse it, with the same reason.
func TestChatAndInboxPermissionsMatch(t *testing.T) {
	f := newChatFixture(t)
	ctx := context.Background()
	n := 0
	for _, policy := range []ingest.StartPolicies{nil, fixedStarts{"maintainers", "platform"}, fixedStarts{"platform", "platform"}} {
		f.consumer.Starts = policy
		for _, person := range []string{"alice", "mallory", "oscar", "pat"} {
			web := f.webActor(t, person)
			n++
			cs := f.chat(t, fmt.Sprintf("parity-%d", n), person)
			name := fmt.Sprintf("%s under %+v", person, policy)

			same := func(what string, webErr error, out map[string]any, isErr bool) {
				t.Helper()
				if (webErr != nil) != isErr {
					t.Fatalf("%s, %s: the Inbox says %v and chat says %v", name, what, webErr, out)
				}
				if webErr != nil && !strings.Contains(requesterError(webErr).Error(), fmt.Sprint(out["error"])) {
					t.Fatalf("%s, %s: reasons differ: %q and %q", name, what, requesterError(webErr), out["error"])
				}
			}

			// Start one item.
			a, b := f.issue(t), f.issue(t)
			_, webErr := f.consumer.Direct(ctx, web, a.ID, ingest.Action{Kind: ingest.DirectStart, Bot: "triage"})
			out, isErr := call(t, cs, ToolWorkItemStart, map[string]any{"workItemId": b.ID, "bot": "triage", "confirmed": true})
			same("start", webErr, out, isErr)
			// Without the requester's yes, chat refuses the same people and
			// only asks the rest.
			c := f.issue(t)
			out, isErr = call(t, f.chat(t, fmt.Sprintf("parity-%d-ask", n), person), ToolWorkItemStart, map[string]any{"workItemId": c.ID, "bot": "triage"})
			same("start, unconfirmed", webErr, out, isErr)
			if !isErr && out["status"] != StatusNeedsConfirmation {
				t.Fatalf("%s: an unconfirmed start only asks: %v", name, out)
			}

			// Ignore one item.
			a, b = f.issue(t), f.issue(t)
			_, webErr = f.consumer.Direct(ctx, web, a.ID, ingest.Action{Kind: ingest.DirectIgnore, Reason: "noise"})
			out, isErr = call(t, cs, ToolIgnore, map[string]any{"workItemId": b.ID, "reason": "noise"})
			same("ignore", webErr, out, isErr)

			// Several at once: the preview, then the action with its count.
			for _, kind := range []string{ingest.DirectStart, ingest.DirectIgnore} {
				tool, args := ToolWorkItemStart, map[string]any{"bot": "triage"}
				act := ingest.Action{Kind: kind, Bot: "triage"}
				if kind == ingest.DirectIgnore {
					tool, args, act = ToolIgnore, map[string]any{"reason": "noise"}, ingest.Action{Kind: kind, Reason: "noise"}
				}
				w1, w2, c1, c2 := f.issue(t), f.issue(t), f.issue(t), f.issue(t)
				args["workItemIds"] = []string{c1.ID, c2.ID}
				for _, confirm := range []int{0, 2} {
					_, webErr = f.consumer.DirectMany(ctx, web, []string{w1.ID, w2.ID}, act, confirm)
					args["confirmCount"] = confirm
					out, isErr = call(t, cs, tool, args)
					same(fmt.Sprintf("bulk %s, confirm %d", kind, confirm), webErr, out, isErr)
				}
			}
		}
	}
}

// TestChatBulkAlwaysAsks: several items never go ahead on the
// conversation's earlier yes, only on the count the requester agreed to.
func TestChatBulkAlwaysAsks(t *testing.T) {
	f := newChatFixture(t)
	ctx := context.Background()
	first, a, b, c := f.issue(t), f.issue(t), f.issue(t), f.issue(t)
	cs := f.chat(t, "chat-bulk", "mallory")
	if out, isErr := call(t, cs, ToolWorkItemStart, map[string]any{"workItemId": first.ID, "bot": "triage", "confirmed": true}); isErr {
		t.Fatal(out)
	}
	ids := []string{a.ID, b.ID}
	// confirmed: true is not the count.
	out, isErr := call(t, cs, ToolWorkItemStart, map[string]any{"workItemIds": ids, "bot": "triage", "confirmed": true})
	if isErr || out["status"] != StatusNeedsConfirmation || out["count"] != float64(2) {
		t.Fatalf("bulk asks with the count: %v", out)
	}
	for _, id := range ids {
		if got, _ := f.s.GetWorkItem(ctx, id); got.Status != store.WorkUnrouted {
			t.Fatalf("the preview changes nothing: %+v", got)
		}
	}
	if out, isErr := call(t, cs, ToolWorkItemStart, map[string]any{"workItemIds": ids, "bot": "triage", "confirmCount": 3}); !isErr ||
		!strings.Contains(fmt.Sprint(out["error"]), "look again") {
		t.Fatalf("a wrong count is refused: %v", out)
	}
	out, isErr = call(t, cs, ToolWorkItemStart, map[string]any{"workItemIds": ids, "bot": "triage", "confirmCount": 2})
	if isErr || out["status"] != "done" || out["queued"] != float64(2) {
		t.Fatalf("%v", out)
	}
	// Ignoring several asks too, and needs a reason.
	ids = []string{b.ID, c.ID}
	out, isErr = call(t, cs, ToolIgnore, map[string]any{"workItemIds": ids, "reason": "duplicates"})
	if isErr || out["status"] != StatusNeedsConfirmation || out["count"] != float64(2) {
		t.Fatalf("%v", out)
	}
	out, isErr = call(t, cs, ToolIgnore, map[string]any{"workItemIds": ids, "reason": "duplicates", "confirmCount": 2})
	if isErr || out["status"] != "done" {
		t.Fatalf("%v", out)
	}
	if got, _ := f.s.GetWorkItem(ctx, c.ID); got.Status != store.WorkIgnored {
		t.Fatalf("%+v", got)
	}
	// A member cannot act on several at once, as in the Inbox.
	d, e := f.issue(t), f.issue(t)
	if out, isErr := call(t, f.chat(t, "chat-member", "alice"), ToolIgnore, map[string]any{"workItemIds": []string{d.ID, e.ID}, "reason": "x"}); !isErr ||
		!strings.Contains(fmt.Sprint(out["error"]), "maintainers") {
		t.Fatalf("%v", out)
	}
}

// TestBotSessionsCannotActAsTheirOwner: a bot's conversation carries a
// person too (who it works for), but its tools act as the bot: it cannot
// start bots, or set aside any item but the one it holds.
func TestBotSessionsCannotActAsTheirOwner(t *testing.T) {
	f := newChatFixture(t)
	ctx := context.Background()
	held, other := f.issue(t), f.issue(t)
	started, err := f.consumer.Direct(ctx, f.webActor(t, "mallory"), held.ID, ingest.Action{Kind: ingest.DirectStart, Bot: "triage"})
	if err != nil {
		t.Fatal(err)
	}
	triage := f.chat(t, started.SessionID, "mallory")
	if out, isErr := call(t, triage, ToolWorkItemStart, map[string]any{"workItemId": other.ID, "bot": "triage", "confirmed": true}); !isErr ||
		!strings.Contains(fmt.Sprint(out["error"]), "bot's conversation") {
		t.Fatalf("a bot does not start bots: %v", out)
	}
	if out, isErr := call(t, triage, ToolIgnore, map[string]any{"workItemId": other.ID, "reason": "spam"}); !isErr {
		t.Fatalf("a bot ignores only its own item: %v", out)
	}
	if got, _ := f.s.GetWorkItem(ctx, other.ID); got.Status != store.WorkUnrouted {
		t.Fatalf("%+v", got)
	}
	// Its own item, named or not, is still its to set aside.
	out, isErr := call(t, triage, ToolIgnore, map[string]any{"workItemId": held.ID, "reason": "spam"})
	if isErr || out["status"] != store.WorkIgnored {
		t.Fatalf("%v", out)
	}
	// A person's conversation must say which item.
	if out, isErr := call(t, f.chat(t, "chat-x", "alice"), ToolIgnore, map[string]any{"reason": "spam"}); !isErr ||
		!strings.Contains(fmt.Sprint(out["error"]), "workItemId") {
		t.Fatalf("%v", out)
	}
	// Only agent runtimes call these tools.
	person := connect(t, f.tools, identity.Caller{ID: "alice"})
	if _, isErr := call(t, person, ToolWorkItemStart, map[string]any{"workItemId": other.ID}); !isErr {
		t.Fatal("a person's token is refused here")
	}
}
