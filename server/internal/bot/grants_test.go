package bot

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

var deployEvent = store.AuditEvent{ActorID: "workbench-deploy", Surface: "deploy", Summary: "at the platform's request"}

func add(server string, tools []string) []store.ToolGrant {
	return []store.ToolGrant{{Server: server, Tools: tools}}
}

// A bot with two grants, so order and the other grant can be checked.
func twoGrants(t *testing.T, e env) store.Bot {
	t.Helper()
	return twoGrantsNamed(t, e, "ci-watcher")
}

func twoGrantsNamed(t *testing.T, e env, name string) store.Bot {
	t.Helper()
	d := ciWatcher()
	d.Metadata.Name = name
	d.Spec.ToolGrants = []store.ToolGrant{
		{Server: "build-mcp", Tools: []string{"build_get_status"}},
		{Server: "workbench-api", Tools: []string{"workbench_get_work_item", "workbench_list_work_items"}},
	}
	b, err := e.svc.Create(context.Background(), alice, "crew_pilot", d)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAddToolGrantsAddsAndKeepsTheRest(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	b := twoGrants(t, e)
	got, err := e.svc.AddToolGrants(ctx, b.ID, add("workbench-api", []string{"workbench_reply_to_work_item", "workbench_get_work_item"}), false, deployEvent)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.ToolGrant{
		{Server: "build-mcp", Tools: []string{"build_get_status"}},
		{Server: "workbench-api", Tools: []string{"workbench_get_work_item", "workbench_list_work_items", "workbench_reply_to_work_item"}},
	}
	if !reflect.DeepEqual(got.After.ToolGrants, want) || got.Before.Version != 1 || got.After.Version != 2 || got.HandoffOn ||
		!reflect.DeepEqual(got.Added, add("workbench-api", []string{"workbench_reply_to_work_item"})) {
		t.Fatalf("%+v", got)
	}
	stored, _ := e.store.GetBot(ctx, b.ID)
	if !reflect.DeepEqual(stored.ToolGrants, want) || stored.Goal != b.Goal || !reflect.DeepEqual(stored.Schedules, b.Schedules) {
		t.Fatalf("stored %+v", stored)
	}
	ev := e.audit.Events[len(e.audit.Events)-1]
	if ev.Type != AuditUpdated || ev.ActorID != "workbench-deploy" || ev.Surface != "deploy" || ev.OnBehalfOfID != "alice" ||
		ev.Summary != "Changed bot ci-watcher: tool_grants (added workbench-api/workbench_reply_to_work_item at the platform's request)" {
		t.Fatalf("%+v", ev)
	}

	// A server the bot has no grant for gets one, at the end.
	got, err = e.svc.AddToolGrants(ctx, b.ID, add("docs-mcp", []string{"docs_search"}), false, deployEvent)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(got.After.ToolGrants); n != 3 || !reflect.DeepEqual(got.After.ToolGrants[:2], want) ||
		!reflect.DeepEqual(got.After.ToolGrants[2], store.ToolGrant{Server: "docs-mcp", Tools: []string{"docs_search"}}) || got.After.Version != 3 {
		t.Fatalf("%+v", got.After.ToolGrants)
	}
}

func TestAddToolGrantsAlreadyGrantedChangesNothing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	b := twoGrants(t, e)
	events := len(e.audit.Events)
	got, err := e.svc.AddToolGrants(ctx, b.ID, add("workbench-api", []string{"workbench_list_work_items"}), false, deployEvent)
	if err != nil || got.Changed() || got.After.Version != b.Version || got.Before.Version != b.Version {
		t.Fatalf("%+v %v", got, err)
	}
	if len(e.audit.Events) != events {
		t.Fatalf("a no-op was audited: %v", e.audit.Types()[events:])
	}
	stored, _ := e.store.GetBot(ctx, b.ID)
	if stored.Version != b.Version {
		t.Fatalf("version moved: %d", stored.Version)
	}
}

func TestAddToolGrantsRefusesRetiredBotsAndBadTools(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	b := twoGrants(t, e)
	if _, err := e.svc.AddToolGrants(ctx, b.ID, add("gitlab-mcp", []string{"gitlab_merge_merge_request"}), false, deployEvent); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a forbidden tool: %v", err)
	}
	if _, err := e.svc.AddToolGrants(ctx, b.ID, add("gitlab-mcp", []string{"gitlab_commit_files"}), false, deployEvent); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "autonomy") {
		t.Fatalf("a tool above the bot's autonomy: %v", err)
	}
	if _, err := e.svc.AddToolGrants(ctx, b.ID, add("gitlab-mcp", []string{"not a tool"}), false, deployEvent); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a bad tool name: %v", err)
	}
	e.svc.CrewTools = crewTools{"build-mcp/build_get_status": true, "workbench-api/workbench_get_work_item": true,
		"workbench-api/workbench_list_work_items": true}
	if _, err := e.svc.AddToolGrants(ctx, b.ID, add("workbench-api", []string{"workbench_reply_to_work_item"}), false, deployEvent); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a tool the crew may not use: %v", err)
	}
	if _, err := e.svc.AddToolGrants(ctx, "bot_missing", add("workbench-api", []string{"workbench_reply_to_work_item"}), false, deployEvent); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown bot: %v", err)
	}
	if _, err := e.svc.SetStatus(ctx, alice, b.ID, store.BotRetired, ""); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"workbench_reply_to_work_item", "workbench_get_work_item"} {
		if _, err := e.svc.AddToolGrants(ctx, b.ID, add("workbench-api", []string{tool}), false, deployEvent); !errors.Is(err, ErrConflict) {
			t.Fatalf("retired bot, %s: %v", tool, err)
		}
	}
	stored, _ := e.store.GetBot(ctx, b.ID)
	if stored.Version != b.Version {
		t.Fatalf("a refused change was written: version %d", stored.Version)
	}
}

// Tools on several servers and handoff for one bot are one change: one
// version and one audit event naming all of it.
func TestAddToolGrantsGroupsAChangeAndTurnsHandoffOn(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	b := twoGrants(t, e)
	events := len(e.audit.Events)
	adds := []store.ToolGrant{
		{Server: "workbench-api", Tools: []string{"workbench_reply_to_work_item"}},
		{Server: "docs-mcp", Tools: []string{"docs_search"}},
		{Server: "workbench-api", Tools: []string{"work_item_handoff", "workbench_get_work_item"}},
	}
	got, err := e.svc.AddToolGrants(ctx, b.ID, adds, true, deployEvent)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.ToolGrant{
		{Server: "build-mcp", Tools: []string{"build_get_status"}},
		{Server: "workbench-api", Tools: []string{"workbench_get_work_item", "workbench_list_work_items", "workbench_reply_to_work_item", "work_item_handoff"}},
		{Server: "docs-mcp", Tools: []string{"docs_search"}},
	}
	if !reflect.DeepEqual(got.After.ToolGrants, want) || !got.After.Handoff || !got.HandoffOn || got.After.Version != b.Version+1 {
		t.Fatalf("%+v", got)
	}
	if n := len(e.audit.Events) - events; n != 1 {
		t.Fatalf("%d audit events: %v", n, e.audit.Types()[events:])
	}
	ev := e.audit.Events[len(e.audit.Events)-1]
	if ev.Summary != "Changed bot ci-watcher: tool_grants, handoff (added workbench-api/workbench_reply_to_work_item, "+
		"workbench-api/work_item_handoff, docs-mcp/docs_search; turned handoff on at the platform's request)" {
		t.Fatalf("%q", ev.Summary)
	}
	if f, _ := ev.Detail["fields"].([]string); !reflect.DeepEqual(f, []string{"tool_grants", "handoff"}) {
		t.Fatalf("%+v", ev.Detail)
	}

	// Handoff alone; then again, which changes nothing. It is never
	// turned off.
	other := twoGrantsNamed(t, e, "triage-bot")
	got, err = e.svc.AddToolGrants(ctx, other.ID, nil, true, deployEvent)
	if err != nil || !got.HandoffOn || !got.After.Handoff || got.After.Version != other.Version+1 ||
		!reflect.DeepEqual(got.After.ToolGrants, other.ToolGrants) {
		t.Fatalf("%+v %v", got, err)
	}
	if s := e.audit.Events[len(e.audit.Events)-1].Summary; s != "Changed bot triage-bot: handoff (turned handoff on at the platform's request)" {
		t.Fatalf("%q", s)
	}
	again, err := e.svc.AddToolGrants(ctx, other.ID, add("workbench-api", []string{"workbench_get_work_item"}), true, deployEvent)
	if err != nil || again.Changed() || again.After.Version != got.After.Version || !again.After.Handoff {
		t.Fatalf("%+v %v", again, err)
	}
	if _, err := e.svc.AddToolGrants(ctx, other.ID, nil, false, deployEvent); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nothing asked: %v", err)
	}
}
