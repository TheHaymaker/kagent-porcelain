package mcptools

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/workflow"
)

type storeCrews struct{ s *store.Store }

func (d storeCrews) Crew(ctx context.Context, id string) (library.Crew, error) {
	c, err := d.s.GetCrew(ctx, id)
	if err != nil {
		return library.Crew{}, library.ErrInvalid
	}
	return library.Crew{ID: c.ID, Namespace: c.Namespace}, nil
}

func (d storeCrews) IsMember(ctx context.Context, crew, person string) bool {
	rows, _ := d.s.MembershipsFor(ctx, person, nil)
	return slices.ContainsFunc(rows, func(m store.CrewMember) bool { return m.CrewID == crew })
}

// workflowTools is the tools with a crew (Payments: bob maintains it,
// alice is a member) that has the bots the plan's sentence needs.
func workflowTools(t *testing.T) (*Tools, *store.Store, store.Crew) {
	t.Helper()
	tools, s, approvals := setup(t)
	ctx := context.Background()
	_ = s.UpsertPerson(ctx, store.Person{ID: "mallory"})
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "bob"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint, AddedBy: "bob"},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember, AddedBy: "bob"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCrewToolGrants(ctx, crew.ID, "bob", []store.CrewToolGrant{{Server: "gitlab-mcp", Tool: "*"}}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []store.Bot{
		{Name: "triage", DisplayName: "Triage", Autonomy: store.AutonomySuggest},
		{Name: "implementer", DisplayName: "Implementer", Autonomy: store.AutonomyDraft},
		{Name: "mr-reviewer", DisplayName: "MR reviewer", Autonomy: store.AutonomySuggest},
		{Name: "review-panel", DisplayName: "Review panel", Autonomy: store.AutonomySuggest},
	} {
		b.CrewID, b.Status, b.OwnerID, b.AgentRef, b.Goal, b.MemoryScope = crew.ID, store.BotActive, "bob", "crew-payments/"+b.Name, "Help the crew", "bot"
		if _, err := s.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	rec := &audit.Memory{}
	lib := &library.Service{Store: s, Audit: rec, Crews: storeCrews{s}, IsPlatform: func([]string) bool { return false }, ForbiddenTool: bot.Forbidden}
	tools.Library = lib
	tools.Bots = &bot.Service{Store: s, Audit: rec}
	tools.Workflows = &workflow.Service{Store: s, Checker: lib, Approvals: approvals, Bots: tools.Bots, Audit: rec,
		IsPlatform: func([]string) bool { return false },
		Role: func(ctx context.Context, person string, groups []string, crewID string) (string, error) {
			rows, err := s.MembershipsFor(ctx, person, groups)
			for _, m := range rows {
				if m.CrewID == crewID {
					return m.Role, err
				}
			}
			return "", err
		}}
	approvals.Appliers = map[policy.Kind]approval.Applier{policy.WorkflowPublish: tools.Workflows}
	return tools, s, crew
}

// bugDraft is what the Concierge makes of "when a GitLab bug comes in, fix
// it and have it reviewed": Triage, Implementer and MR reviewer in a row,
// and the Review panel as a step that runs on request.
func bugDraft() map[string]any {
	return map[string]any{
		"name":        "gitlab-bug-fix",
		"description": "When a GitLab bug comes in, fix it and have it reviewed",
		"nodes": []map[string]any{
			{"id": "bugs", "kind": "source", "label": "GitLab bugs", "trigger": map[string]any{"source": "gitlab", "events": []string{"issue_opened"}}, "match": map[string]string{"label": "bug"},
				"position": map[string]any{"x": 5, "y": 5}},
			{"id": "triage", "kind": "bot", "label": "Triage", "bot": "triage", "instruction": "Work out what is wrong and where"},
			{"id": "fix", "kind": "bot", "label": "Implementer", "bot": "implementer", "instruction": "Fix the bug"},
			{"id": "review", "kind": "bot", "label": "MR reviewer", "bot": "mr-reviewer", "instruction": "Review the fix"},
			{"id": "panel", "kind": "bot", "label": "Review panel", "bot": "review-panel", "instruction": "Give a second opinion"},
			{"id": "mr", "kind": "output", "label": "Draft merge request", "target": "draft_merge_request"},
		},
		"edges": []map[string]any{
			{"from": "bugs", "to": "triage"}, {"from": "triage", "to": "fix"}, {"from": "fix", "to": "review"},
			{"from": "review", "to": "fix", "retry": 2}, {"from": "review", "to": "mr"},
			{"from": "review", "to": "panel", "onRequest": true},
		},
	}
}

func TestWorkflowDraftFromASentence(t *testing.T) {
	tools, s, crew := workflowTools(t)
	ctx := context.Background()
	cs := connect(t, tools, runtime)

	blocks, isErr := call(t, cs, ToolWorkflowBlocks, nil)
	if isErr {
		t.Fatal(blocks)
	}
	var names []string
	for _, b := range blocks["bots"].([]any) {
		names = append(names, b.(map[string]any)["name"].(string))
	}
	slices.Sort(names)
	if blocks["crewId"] != crew.ID || !slices.Equal(names, []string{"implementer", "mr-reviewer", "review-panel", "triage"}) {
		t.Fatalf("blocks: %v", blocks)
	}

	out, isErr := call(t, cs, ToolWorkflowDraft, bugDraft())
	if isErr {
		t.Fatal(out)
	}
	id, _ := out["workflowId"].(string)
	if out["status"] != "draft" || out["valid"] != true || out["openAt"] != "/crews/"+crew.ID+"/workflows/"+id {
		t.Fatalf("draft: %v", out)
	}
	w, err := tools.Workflows.Get(ctx, identity.Caller{ID: "alice"}, id)
	if err != nil {
		t.Fatal(err)
	}
	// It is the person's draft, and only a draft: nothing was asked of a
	// reviewer and no bot or rule changed.
	if w.Status != store.WorkflowDraft || w.CreatedBy != "alice" || w.ApprovalID != "" {
		t.Fatalf("saved: %+v", w.Workflow)
	}
	var approvals int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM approval WHERE kind = 'workflow_publish'`).Scan(&approvals); err != nil || approvals != 0 {
		t.Fatalf("drafting asked for %d reviews (%v)", approvals, err)
	}
	var m library.WorkflowManifest
	if err := json.Unmarshal(w.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	g := m.Graph()
	var bots []string
	for _, n := range g.Nodes {
		if n.Position != nil {
			t.Fatalf("the canvas lays the draft out, not the agent: %+v", n)
		}
		if n.Bot != "" {
			bots = append(bots, n.Bot)
		}
	}
	if !slices.Equal(bots, []string{"triage", "implementer", "mr-reviewer", "review-panel"}) {
		t.Fatalf("bots: %v", bots)
	}
	if !slices.ContainsFunc(g.Edges, func(e library.WorkflowEdge) bool { return e.To == "panel" && e.OnRequest }) {
		t.Fatalf("the review panel must be on request: %+v", g.Edges)
	}

	// Revising replaces the same draft.
	again := bugDraft()
	again["workflowId"], again["description"] = id, "Fix GitLab bugs and have each fix reviewed"
	delete(again, "name")
	out, isErr = call(t, cs, ToolWorkflowDraft, again)
	if isErr || out["workflowId"] != id {
		t.Fatalf("revise: %v", out)
	}
	if list, _ := tools.Workflows.List(ctx, identity.Caller{ID: "alice"}, crew.ID); len(list) != 1 {
		t.Fatalf("revising made %d workflows", len(list))
	}

	// Once the person has sent it for review, the agent leaves it alone.
	if _, err := tools.Workflows.Publish(ctx, identity.Caller{ID: "alice"}, id); err != nil {
		t.Fatal(err)
	}
	out, isErr = call(t, cs, ToolWorkflowDraft, again)
	if !isErr || !strings.Contains(out["error"].(string), "in review") {
		t.Fatalf("changed a workflow in review: %v", out)
	}
}

func TestWorkflowDraftSaysWhatIsWrong(t *testing.T) {
	tools, _, _ := workflowTools(t)
	cs := connect(t, tools, runtime)
	d := bugDraft()
	d["nodes"].([]map[string]any)[2]["bot"] = "fixer"
	out, isErr := call(t, cs, ToolWorkflowDraft, d)
	if isErr {
		t.Fatal(out)
	}
	// Saved all the same, so the person can put it right on the canvas.
	if out["workflowId"] == "" || out["valid"] != false {
		t.Fatalf("draft: %v", out)
	}
	issues := out["issues"].([]any)
	if !slices.ContainsFunc(issues, func(i any) bool {
		m := i.(map[string]any)
		return m["severity"] == "error" && m["nodeId"] == "fix" && strings.Contains(m["message"].(string), "fixer")
	}) {
		t.Fatalf("issues: %v", issues)
	}
}

func TestWorkflowDraftIsForTheCrewsOwnPeople(t *testing.T) {
	tools, s, crew := workflowTools(t)
	ctx := context.Background()
	_ = s.WatchSession(ctx, store.WatchedSession{SessionID: "ctx-m", Agent: "workbench/concierge", RequesterID: "mallory"})
	cs := connect(t, tools, identity.Caller{ID: "runtime:ctx-m", RuntimeSessionID: "ctx-m", CreatorID: "mallory"})
	for _, ref := range []string{"", crew.ID, "payments"} {
		d := bugDraft()
		d["crew"] = ref
		if out, isErr := call(t, cs, ToolWorkflowDraft, d); !isErr {
			t.Fatalf("an outsider drafted in %q: %v", ref, out)
		}
		if out, isErr := call(t, cs, ToolWorkflowBlocks, map[string]any{"crew": ref}); !isErr {
			t.Fatalf("an outsider read %q: %v", ref, out)
		}
	}
	if list, _ := tools.Workflows.List(ctx, identity.Caller{ID: "bob"}, crew.ID); len(list) != 0 {
		t.Fatalf("an outsider left %d workflows", len(list))
	}

	// Someone in two crews is asked which.
	if _, err := s.CreateCrew(ctx, store.Crew{Slug: "search", Name: "Search", Namespace: "crew-search", CreatedBy: "alice"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMaint, AddedBy: "alice"}}); err != nil {
		t.Fatal(err)
	}
	cs = connect(t, tools, runtime)
	out, isErr := call(t, cs, ToolWorkflowDraft, bugDraft())
	if !isErr || !strings.Contains(out["error"].(string), "payments, search") {
		t.Fatalf("two crews: %v", out)
	}
	d := bugDraft()
	d["crew"] = "payments"
	if out, isErr := call(t, cs, ToolWorkflowDraft, d); isErr {
		t.Fatal(out)
	}

	// A crew they name that is not theirs, or does not exist yet, is
	// answered with their own crews to pick from and how a crew is made,
	// never with whether someone else's crew exists.
	if _, err := s.CreateCrew(ctx, store.Crew{Slug: "secret-ops", Name: "Secret ops", Namespace: "crew-secret-ops", CreatedBy: "bob"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint, AddedBy: "bob"}}); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"office-tools", "secret-ops"} {
		d := bugDraft()
		d["crew"] = ref
		out, isErr := call(t, cs, ToolWorkflowDraft, d)
		msg, _ := out["error"].(string)
		if !isErr || !strings.Contains(msg, `no crew called "`+ref+`"`) || !strings.Contains(msg, "(payments, search)") ||
			!strings.Contains(msg, "Crews page") || strings.Contains(msg, "Secret ops") {
			t.Fatalf("crew %q: %v", ref, out)
		}
	}
	// A crew's display name works as well as its short name.
	if out, isErr := call(t, cs, ToolWorkflowBlocks, map[string]any{"crew": "Payments"}); isErr || out["crewId"] != crew.ID {
		t.Fatalf("display name: %v", out)
	}
}
