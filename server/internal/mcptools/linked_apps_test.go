package mcptools

import (
	"context"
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
