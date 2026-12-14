package mcptools

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// personFixture is the chat fixture with the work ledger running.
func personFixture(t *testing.T) *chatFixture {
	t.Helper()
	f := newChatFixture(t)
	f.tools.Work = &ledger.Conductor{Store: f.s, Sessions: workSessions{}, Audit: f.rec}
	return f
}

func person(id, name string) identity.Caller {
	return identity.Caller{ID: id, Name: name, Surface: identity.SurfaceMCP}
}

func crewID(t *testing.T, f *chatFixture, slug string) string {
	t.Helper()
	crews, err := f.s.ListCrews(context.Background(), store.CrewFilter{}, store.Page{Size: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range crews {
		if c.Slug == slug {
			return c.ID
		}
	}
	t.Fatalf("no crew %s", slug)
	return ""
}

func itemIDsOf(out map[string]any) []string {
	ids := []string{}
	items, _ := out["items"].([]any)
	for _, it := range items {
		ids = append(ids, fmt.Sprint(it.(map[string]any)["id"]))
	}
	return ids
}

// TestPersonToolsActAsThePerson: on /mcp a person sees and starts what
// they could in the Inbox, in their own crews and nowhere else, and each
// act is on the record with the /mcp surface.
func TestPersonToolsActAsThePerson(t *testing.T) {
	f := personFixture(t)
	item := f.issue(t)

	alice := connect(t, f.tools, person("alice", "Alice"))
	out, isErr := call(t, alice, ToolListWorkItems, map[string]any{"status": "unrouted"})
	if isErr || !slices.Equal(itemIDsOf(out), []string{item.ID}) || out["items"].([]any)[0].(map[string]any)["crew"] != "apps" {
		t.Fatalf("a member lists their crew's items: %v", out)
	}
	if out, isErr := call(t, alice, ToolListWorkItems, map[string]any{"crew": "other"}); !isErr || !strings.Contains(fmt.Sprint(out["error"]), `no crew "other" among yours`) {
		t.Fatalf("another crew's Inbox is not theirs to list: %v", out)
	}
	if out, isErr := call(t, alice, ToolListWorkItems, map[string]any{"status": "lost"}); !isErr {
		t.Fatalf("an unknown status is refused, not ignored: %v", out)
	}

	// Someone outside the crew sees nothing and cannot start, and learns
	// nothing about the item; so does a platform engineer who is not a
	// member, since /mcp acts within a person's crews.
	for _, outsider := range []identity.Caller{person("oscar", "Oscar"), {ID: "pat", Name: "Pat", Groups: []string{"platform"}, Surface: "mcp"}} {
		cs := connect(t, f.tools, outsider)
		if out, isErr := call(t, cs, ToolListWorkItems, nil); isErr || len(itemIDsOf(out)) != 0 {
			t.Fatalf("%s: %v", outsider.ID, out)
		}
		if out, isErr := call(t, cs, ToolStartBot, map[string]any{"workItemId": item.ID, "bot": "triage"}); !isErr ||
			!strings.Contains(fmt.Sprint(out["error"]), "no such work item in your crews") {
			t.Fatalf("%s: %v", outsider.ID, out)
		}
	}
	if got, _ := f.s.GetWorkItem(context.Background(), item.ID); got.Status != store.WorkUnrouted {
		t.Fatalf("a refused start changes nothing: %s", got.Status)
	}

	alice = connect(t, f.tools, person("alice", "Alice"))
	if out, isErr := call(t, alice, ToolStartBot, map[string]any{"workItemId": item.ID, "bot": "nobody"}); !isErr {
		t.Fatalf("an unknown bot is refused: %v", out)
	}
	out, isErr = call(t, alice, ToolStartBot, map[string]any{"workItemId": item.ID, "bot": "triage"})
	if isErr || out["status"] != store.WorkStarted || out["bot"] != "triage" {
		t.Fatalf("a member starts a bot: %v", out)
	}

	var called, acted bool
	for _, e := range f.rec.Events {
		if e.ActorID != "alice" {
			continue
		}
		if e.Surface != identity.SurfaceMCP {
			t.Fatalf("%s was recorded with surface %q", e.Type, e.Surface)
		}
		if e.Type == EventToolCalled && e.Detail["tool"] == ToolStartBot && e.Detail["ok"] == true {
			called = true
		} else if e.Type != EventToolCalled {
			acted = true
		}
	}
	if !called || !acted {
		t.Fatalf("the call and the start are both on the record: called=%v acted=%v", called, acted)
	}
}

// TestPersonStartFollowsTheCrewsPolicy: start_bot allows exactly what the
// Inbox allows the same person, under each start policy (P5.13).
func TestPersonStartFollowsTheCrewsPolicy(t *testing.T) {
	for _, policy := range []ingest.StartPolicies{nil, fixedStarts{"maintainers", "platform"}, fixedStarts{"platform", "platform"}} {
		f := personFixture(t)
		f.consumer.Starts = policy
		for _, who := range []string{"alice", "mallory"} {
			item := f.issue(t)
			_, _, want := f.consumer.StartPreview(context.Background(), f.webActor(t, who), item.ID, "triage")
			out, isErr := call(t, connect(t, f.tools, person(who, who)), ToolStartBot, map[string]any{"workItemId": item.ID, "bot": "triage"})
			if isErr != (want != nil) {
				t.Fatalf("policy %v, %s: the Inbox says %v, /mcp says %v", policy, who, want, out)
			}
		}
	}
}

// TestTokensLimitPersonWorkTools: a read token reads and cannot start or
// create; a CI key acts in its one crew, whatever else its maker belongs to.
func TestTokensLimitPersonWorkTools(t *testing.T) {
	f := personFixture(t)
	ctx := context.Background()
	item := f.issue(t)
	other := crewID(t, f, "other")
	if err := f.s.AddCrewMember(ctx, other, store.CrewMember{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint}); err != nil {
		t.Fatal(err)
	}
	with := func(g identity.Grant) identity.Caller {
		c := person("mallory", "Mallory")
		c.Token = &g
		return c
	}

	read := connect(t, f.tools, with(identity.Grant{TokenID: "t1", Kind: store.TokenPersonal, Name: "laptop", Scope: store.ScopeRead}))
	if got := toolNames(t, read); !slices.Equal(got, []string{ToolListWorkItems, ToolReadBoard, ToolWhoAmI}) {
		t.Fatalf("a read token is offered the reading tools: %v", got)
	}
	if out, isErr := call(t, read, ToolListWorkItems, nil); isErr || !slices.Equal(itemIDsOf(out), []string{item.ID}) {
		t.Fatalf("%v", out)
	}
	for tool, args := range map[string]map[string]any{ToolStartBot: {"workItemId": item.ID, "bot": "triage"}, ToolCreateGoal: {"title": "x", "crew": "apps"}} {
		if out, isErr := call(t, read, tool, args); !isErr ||
			!strings.Contains(fmt.Sprint(out["error"]), "needs a token with the run scope") {
			t.Fatalf("%s with a read token: %v", tool, out)
		}
	}

	key := connect(t, f.tools, with(identity.Grant{TokenID: "t2", Kind: store.TokenCI, Name: "pipeline", Scope: store.ScopeRun, CrewID: other}))
	if out, isErr := call(t, key, ToolListWorkItems, nil); isErr || len(itemIDsOf(out)) != 0 {
		t.Fatalf("a key for one crew does not list another's items: %v", out)
	}
	if out, isErr := call(t, key, ToolStartBot, map[string]any{"workItemId": item.ID, "bot": "triage"}); !isErr {
		t.Fatalf("nor start them: %v", out)
	}
	if out, isErr := call(t, key, ToolCreateGoal, map[string]any{"title": "Ship it", "crew": "apps"}); !isErr {
		t.Fatalf("nor set another crew's goals: %v", out)
	}
	if out, isErr := call(t, key, ToolReadBoard, map[string]any{"crew": "apps"}); !isErr {
		t.Fatalf("nor read its board: %v", out)
	}
	out, isErr := call(t, key, ToolCreateGoal, map[string]any{"title": "Ship it"})
	if isErr || out["crew"] != "other" {
		t.Fatalf("in its own crew it works, and needs no crew argument: %v", out)
	}
	if got, _ := f.s.GetWorkItem(ctx, item.ID); got.Status != store.WorkUnrouted {
		t.Fatalf("status %s", got.Status)
	}

	run := connect(t, f.tools, with(identity.Grant{TokenID: "t3", Kind: store.TokenPersonal, Name: "runner", Scope: store.ScopeRun}))
	if out, isErr := call(t, run, ToolStartBot, map[string]any{"workItemId": item.ID, "bot": "triage"}); isErr || out["status"] != store.WorkStarted {
		t.Fatalf("a run token starts what its person may: %v", out)
	}
}

// TestPersonGoalsAndBoards: create_goal makes a crew's goal as New goal
// does, and read_board shows a crew's board to its members only.
func TestPersonGoalsAndBoards(t *testing.T) {
	f := personFixture(t)
	ctx := context.Background()
	item := f.issue(t)
	alice := connect(t, f.tools, person("alice", "Alice"))

	for name, args := range map[string]map[string]any{
		"no title":        {"title": " "},
		"unknown plan":    {"title": "x", "plan": "magic"},
		"bot without one": {"title": "x", "plan": "bot"},
		"unknown bot":     {"title": "x", "plan": "bot", "bot": "nobody"},
		"bot, no plan":    {"title": "x", "bot": "triage"},
		"another's crew":  {"title": "x", "crew": "other"},
		"unknown item":    {"title": "x", "workItemId": "wi_nope"},
	} {
		if out, isErr := call(t, alice, ToolCreateGoal, args); !isErr {
			t.Fatalf("%s: %v", name, out)
		}
	}
	out, isErr := call(t, alice, ToolCreateGoal, map[string]any{"title": "Sort the backlog", "description": "Every issue has an owner",
		"plan": "bot", "bot": "triage", "workItemId": item.ID})
	if isErr {
		t.Fatal(out)
	}
	goalID := fmt.Sprint(out["goal"].(map[string]any)["id"])
	g, err := f.s.GetGoal(ctx, goalID)
	if err != nil || g.RequesterID != "alice" || g.CreatedBy != "alice" || g.CrewID != crewID(t, f, "apps") || g.SourceWorkItemID != item.ID {
		t.Fatalf("the goal is the person's, in their crew: %+v %v", g, err)
	}
	tasks, _ := out["tasks"].([]any)
	if len(tasks) != 1 || tasks[0].(map[string]any)["assignee"] != "bot:triage" && tasks[0].(map[string]any)["assignee"] != "triage" {
		t.Fatalf("one task, for the bot: %v", tasks)
	}

	for _, args := range []map[string]any{nil, {"crew": "apps"}, {"goalId": goalID}} {
		out, isErr := call(t, alice, ToolReadBoard, args)
		goals, _ := out["goals"].([]any)
		if isErr || len(goals) != 1 || goals[0].(map[string]any)["id"] != goalID || len(out["tasks"].([]any)) != 1 || out["crew"] != "apps" {
			t.Fatalf("%v: %v", args, out)
		}
	}
	oscar := connect(t, f.tools, person("oscar", "Oscar"))
	for _, args := range []map[string]any{{"goalId": goalID}, {"crew": "apps"}} {
		if out, isErr := call(t, oscar, ToolReadBoard, args); !isErr {
			t.Fatalf("another crew's board is not theirs to read: %v", out)
		}
	}
	if out, isErr := call(t, oscar, ToolReadBoard, nil); isErr || len(out["goals"].([]any)) != 0 {
		t.Fatalf("their own crew's board is empty: %v", out)
	}
}

// TestPersonToolsAreNotForAgents: an agent runtime is refused the person
// tools, and keeps its own, which act for the conversation's requester.
func TestPersonToolsAreNotForAgents(t *testing.T) {
	f := personFixture(t)
	item := f.issue(t)
	if err := f.s.WatchSession(context.Background(), store.WatchedSession{SessionID: "chat-1", Agent: "workbench/concierge", RequesterID: "alice"}); err != nil {
		t.Fatal(err)
	}
	agent := f.chat(t, "chat-1", "alice")
	for tool, args := range map[string]map[string]any{ToolListWorkItems: nil, ToolReadBoard: nil,
		ToolStartBot: {"workItemId": item.ID, "bot": "triage"}, ToolCreateGoal: {"title": "x"}} {
		out, isErr := call(t, agent, tool, args)
		if !isErr || !strings.Contains(fmt.Sprint(out["error"]), "for a person") {
			t.Fatalf("%s from an agent: %v", tool, out)
		}
	}
	if out, isErr := call(t, agent, ToolWorkItemsList, nil); isErr || !slices.Equal(itemIDsOf(out), []string{item.ID}) {
		t.Fatalf("the agent's own list still answers for its requester: %v", out)
	}
	if got, _ := f.s.GetWorkItem(context.Background(), item.ID); got.Status != store.WorkUnrouted {
		t.Fatalf("status %s", got.Status)
	}
	for _, e := range f.rec.Events {
		if e.Type == EventToolCalled {
			t.Fatalf("an agent's refused call is not a person's call: %+v", e)
		}
	}
}
