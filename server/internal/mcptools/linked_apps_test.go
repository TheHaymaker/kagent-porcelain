package mcptools

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/registry"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// In chat, a linked app is its crew's: any member's conversation may read
// its board and plan its goals, a stranger's may not, and nobody's may
// deploy it (ADR 0021 decisions 9 and 10).
func TestLinkedAppTools(t *testing.T) {
	tools, s, _ := setup(t)
	ctx := context.Background()
	tools.Work = &ledger.Conductor{Store: s, Sessions: workSessions{}, Audit: &audit.Memory{}}
	_ = s.UpsertPerson(ctx, store.Person{ID: "gina", Groups: []string{"e2e-team"}})
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "e2e", Name: "E2E", Namespace: "crew-e2e", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: "person", Subject: "alice", Role: store.CrewRoleMember, AddedBy: "pat"},
		{Kind: "group", Subject: "e2e-team", Role: store.CrewRoleMember, AddedBy: "pat"}})
	if err != nil {
		t.Fatal(err)
	}
	gl, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", URL: "https://gitlab.com/acme/sample",
		BaseURL: "https://gitlab.com", Target: "acme/sample", CrewID: crew.ID, Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	app, err := tools.Registry.Link(ctx, registry.LinkSpec{IntegrationID: gl.ID, ContactID: "cara", ActorID: "cara"})
	if err != nil {
		t.Fatal(err)
	}

	// alice is a member, though not the contact.
	cs := connect(t, tools, runtime)
	out, isErr := call(t, cs, ToolWorkPlan, map[string]any{"title": "Fix flaky tests", "appId": app.ID,
		"tasks": []any{map[string]any{"key": "fix", "title": "Fix them", "assignee": "workbench/builder"}}})
	if isErr {
		t.Fatal(out)
	}
	g, _ := s.GetGoal(ctx, out["goalId"].(string))
	if g.AppID != app.ID || g.CrewID != crew.ID || g.RequesterID != "alice" {
		t.Fatalf("a linked app's goal is its crew's: %+v", g)
	}
	if out, isErr := call(t, cs, ToolWorkBoard, map[string]any{"appId": app.ID}); isErr || len(out["goals"].([]any)) != 1 {
		t.Fatalf("a member's board: %v", out)
	}
	if out, isErr := call(t, cs, ToolGetApp, map[string]any{"appId": app.ID}); isErr || out["name"] != "sample" {
		t.Fatalf("a member reading the app: %v", out)
	}
	// No deploys, even for a member.
	for tool, args := range map[string]map[string]any{
		ToolRecordDeployment: {"appId": app.ID, "environment": "preview", "url": "https://p", "revision": "r1", "image": "img@sha256:abc"},
		ToolRequestPromotion: {"appId": app.ID},
	} {
		if out, isErr := call(t, cs, tool, args); !isErr || !strings.Contains(out["error"].(string), "does not deploy linked apps") {
			t.Fatalf("%s on a linked app: %v", tool, out)
		}
	}
	if deps, _ := s.ListDeployments(ctx, app.ID); len(deps) != 0 {
		t.Fatalf("a linked app has no deployments: %v", deps)
	}

	// Membership through a group counts; a stranger gets nothing.
	_ = s.WatchSession(ctx, store.WatchedSession{SessionID: "g", Agent: "workbench/builder", RequesterID: "gina"})
	gs := connect(t, tools, identity.Caller{ID: "runtime:g", RuntimeSessionID: "g", CreatorID: "gina"})
	if out, isErr := call(t, gs, ToolWorkBoard, map[string]any{"appId": app.ID}); isErr {
		t.Fatalf("a group member's board: %v", out)
	}
	_ = s.WatchSession(ctx, store.WatchedSession{SessionID: "b", Agent: "workbench/builder", RequesterID: "bob"})
	bs := connect(t, tools, identity.Caller{ID: "runtime:b", RuntimeSessionID: "b", CreatorID: "bob"})
	for _, tool := range []string{ToolWorkBoard, ToolGetApp} {
		if out, isErr := call(t, bs, tool, map[string]any{"appId": app.ID}); !isErr {
			t.Fatalf("a stranger's %s: %v", tool, out)
		}
	}
	if out, isErr := call(t, bs, ToolWorkPlan, map[string]any{"title": "x", "appId": app.ID}); !isErr {
		t.Fatalf("a stranger planning a linked app's work: %v", out)
	}
}

// work_items_list shows a conversation its requester's crews' items, and
// takes an app by name or ID (ADR 0020 §6, P5.2).
func TestWorkItemsListByApp(t *testing.T) {
	tools, s, _ := setup(t)
	ctx := context.Background()
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "e2e", Name: "E2E", Namespace: "crew-e2e", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: "person", Subject: "alice", Role: store.CrewRoleMember, AddedBy: "pat"}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateCrew(ctx, store.Crew{Slug: "other", Name: "Other", Namespace: "crew-other", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	integration := func(name string, crewID string) store.Integration {
		i, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: name, URL: "https://gitlab.com/acme/" + name,
			BaseURL: "https://gitlab.com", Target: "acme/" + name, CrewID: crewID, Enabled: true, CreatedBy: "pat"})
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	gl, loose, theirs := integration("sample", crew.ID), integration("loose", crew.ID), integration("theirs", other.ID)
	app, err := tools.Registry.Link(ctx, registry.LinkSpec{IntegrationID: gl.ID, ContactID: "cara", ActorID: "cara"})
	if err != nil {
		t.Fatal(err)
	}
	theirApp, err := tools.Registry.Link(ctx, registry.LinkSpec{IntegrationID: theirs.ID, ContactID: "cara", ActorID: "cara"})
	if err != nil {
		t.Fatal(err)
	}
	receive := func(key, title string, i store.Integration, status string) {
		t.Helper()
		if _, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "issue", DedupeKey: key, Title: title,
			IntegrationID: i.ID, CrewID: i.CrewID, Status: status}, nil); err != nil {
			t.Fatal(err)
		}
	}
	receive("k1", "Flaky login", gl, store.WorkUnrouted)
	receive("k2", "Slow page", gl, store.WorkIgnored)
	receive("k3", "Not an app's", loose, store.WorkUnrouted)
	receive("k4", "Another crew's", theirs, store.WorkUnrouted)

	titles := func(out map[string]any) string {
		var got []string
		for _, it := range out["items"].([]any) {
			got = append(got, it.(map[string]any)["title"].(string))
		}
		slices.Sort(got)
		return strings.Join(got, ", ")
	}
	cs := connect(t, tools, runtime) // alice
	out, isErr := call(t, cs, ToolWorkItemsList, map[string]any{})
	if isErr || titles(out) != "Flaky login, Not an app's, Slow page" {
		t.Fatalf("a member sees their crews' items and no one else's: %v", out)
	}
	for _, ref := range []string{"sample", "SAMPLE", app.ID} {
		out, isErr = call(t, cs, ToolWorkItemsList, map[string]any{"app": ref})
		if isErr || titles(out) != "Flaky login, Slow page" || out["app"] != "sample" || out["appId"] != app.ID {
			t.Fatalf("by app %q: %v", ref, out)
		}
	}
	if out, isErr = call(t, cs, ToolWorkItemsList, map[string]any{"app": "sample", "status": "unrouted"}); isErr || titles(out) != "Flaky login" {
		t.Fatalf("by app and status: %v", out)
	}
	if out, isErr = call(t, cs, ToolWorkItemsList, map[string]any{"integrationId": loose.ID}); isErr || titles(out) != "Not an app's" {
		t.Fatalf("by integration: %v", out)
	}
	if out, isErr = call(t, cs, ToolWorkItemsList, map[string]any{"limit": 1}); isErr || len(out["items"].([]any)) != 1 || out["more"] != true {
		t.Fatalf("a limit says there is more: %v", out)
	}
	// Another crew's work stays out, whatever is asked for.
	if out, isErr = call(t, cs, ToolWorkItemsList, map[string]any{"integrationId": theirs.ID}); isErr || len(out["items"].([]any)) != 0 {
		t.Fatalf("another crew's integration: %v", out)
	}
	if out, isErr = call(t, cs, ToolWorkItemsList, map[string]any{"app": theirApp.ID}); !isErr {
		t.Fatalf("another crew's app by ID: %v", out)
	}
	// A name only matches the requester's own apps, and a miss lists them.
	if out, isErr = call(t, cs, ToolWorkItemsList, map[string]any{"app": "theirs"}); !isErr ||
		!strings.Contains(out["error"].(string), "sample ("+app.ID+")") || strings.Contains(out["error"].(string), theirApp.ID) {
		t.Fatalf("an unknown name: %v", out)
	}
	if out, isErr = call(t, cs, ToolWorkItemsList, map[string]any{"status": "bogus"}); !isErr || !strings.Contains(out["error"].(string), "unrouted") {
		t.Fatalf("an unknown status: %v", out)
	}
	// Someone in no crew sees nothing.
	_ = s.WatchSession(ctx, store.WatchedSession{SessionID: "b", Agent: "workbench/builder", RequesterID: "bob"})
	bs := connect(t, tools, identity.Caller{ID: "runtime:b", RuntimeSessionID: "b", CreatorID: "bob"})
	if out, isErr = call(t, bs, ToolWorkItemsList, map[string]any{}); isErr || len(out["items"].([]any)) != 0 {
		t.Fatalf("a stranger's list: %v", out)
	}
}
