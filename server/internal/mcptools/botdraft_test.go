package mcptools

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// grantedTools is bot.CrewTools on the crew's tool grants, with the
// default ceiling, as crew.Service answers for a crew with no policy.
type grantedTools struct{ s *store.Store }

func (g grantedTools) Allowed(ctx context.Context, crewID, server, tool string) (bool, error) {
	grants, err := g.s.CrewToolGrants(ctx, crewID)
	return slices.ContainsFunc(grants, func(x store.CrewToolGrant) bool {
		return x.Server == server && (x.Tool == "*" || x.Tool == tool)
	}), err
}

func (grantedTools) MaxAutonomy(context.Context, string) (string, error) { return "", nil }

// draftTools is workflowTools' crew (Payments: bob maintains, alice is a
// member, it may use gitlab-mcp and two workbench-api tools) with a bot
// service that checks grants as the server does.
func draftTools(t *testing.T) (*Tools, *store.Store, store.Crew) {
	t.Helper()
	tools, s, crew := workflowTools(t)
	ctx := context.Background()
	if err := s.SetCrewToolGrants(ctx, crew.ID, "bob", []store.CrewToolGrant{{Server: "gitlab-mcp", Tool: "*"},
		{Server: "workbench-api", Tool: "memory_recall"}, {Server: "workbench-api", Tool: "bot_milestone"}}); err != nil {
		t.Fatal(err)
	}
	tools.Bots = &bot.Service{Store: s, Audit: &audit.Memory{}, CrewTools: grantedTools{s}}
	tools.BotModels = func(context.Context, string) ([]string, string, error) {
		return []string{"gemini-flash", "gemini-pro"}, "gemini-flash", nil
	}
	return tools, s, crew
}

func readOnlyGitLab() []any {
	return []any{map[string]any{"server": "gitlab-mcp", "tools": []any{"gitlab_get_project", "gitlab_list_files", "gitlab_get_file"}},
		map[string]any{"server": "workbench-api", "tools": []any{"memory_recall", "bot_milestone"}}}
}

func TestBotOptionsListsWhatTheCrewAllows(t *testing.T) {
	tools, _, crew := draftTools(t)
	cs := connect(t, tools, runtime)
	out, isErr := call(t, cs, ToolBotOptions, nil)
	if isErr {
		t.Fatal(out)
	}
	if out["crewId"] != crew.ID || out["maxAutonomy"] != store.AutonomyDraft || out["defaultModel"] != "gemini-flash" {
		t.Fatalf("%v", out)
	}
	if len(out["tools"].([]any)) != 3 || len(out["models"].([]any)) != 2 || len(out["bots"].([]any)) != 4 {
		t.Fatalf("tools, models, bots: %v", out)
	}
	var templates []string
	for _, x := range out["templates"].([]any) {
		templates = append(templates, x.(map[string]any)["name"].(string))
	}
	if !slices.Contains(templates, "designer") || slices.Contains(templates, "ticket-triager") {
		t.Fatalf("templates: %v", templates)
	}
}

func TestBotDraftChecksThenSavesADraftThePersonOwns(t *testing.T) {
	tools, s, crew := draftTools(t)
	ctx := context.Background()
	cs := connect(t, tools, runtime)
	args := map[string]any{"name": "release-notes", "displayName": "Release notes writer",
		"goal":       "When asked, read the merged merge requests of a GitLab project since its last tag and draft release notes in plain words as a comment. Never commit.",
		"toolGrants": readOnlyGitLab(), "checkOnly": true}

	out, isErr := call(t, cs, ToolBotDraft, args)
	if isErr || out["status"] != "checked" || out["valid"] != true || out["agent"] != "crew-payments/release-notes" {
		t.Fatalf("%v", out)
	}
	if _, ok := botNamed(t, s, crew.ID, "release-notes"); ok {
		t.Fatal("checkOnly saves nothing")
	}

	delete(args, "checkOnly")
	out, isErr = call(t, cs, ToolBotDraft, args)
	if isErr || out["status"] != store.BotDraft || !strings.HasPrefix(out["openAt"].(string), "/bots/") {
		t.Fatalf("%v", out)
	}
	b, err := s.GetBot(ctx, out["botId"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if b.OwnerID != "alice" || b.Status != store.BotDraft || b.AgentRef != "crew-payments/release-notes" || b.Autonomy != store.AutonomySuggest || len(b.Triggers) != 0 {
		t.Fatalf("%+v", b)
	}

	// The same name again is a problem to fix, not a failure.
	out, isErr = call(t, cs, ToolBotDraft, args)
	if isErr || out["valid"] != false || !strings.Contains(strings.Join(problems(out), " "), "already has a bot called release-notes") {
		t.Fatalf("%v", out)
	}

	// The draft is revised in place while it is a draft.
	out, isErr = call(t, cs, ToolBotDraft, map[string]any{"botId": b.ID, "goal": "Draft release notes for the payments service only."})
	if isErr || out["status"] != store.BotDraft {
		t.Fatalf("%v", out)
	}
	if got, _ := s.GetBot(ctx, b.ID); got.Goal != "Draft release notes for the payments service only." {
		t.Fatalf("goal: %q", got.Goal)
	}

	// Once its owner turns it on, it is theirs to change on its page.
	if _, err := tools.Bots.SetStatus(ctx, bot.Person{ID: "alice"}, b.ID, store.BotActive, ""); err != nil {
		t.Fatal(err)
	}
	if out, isErr := call(t, cs, ToolBotDraft, map[string]any{"botId": b.ID, "goal": "x"}); !isErr {
		t.Fatalf("an active bot is not a draft: %v", out)
	}
}

func problems(out map[string]any) []string {
	var p []string
	for _, x := range out["problems"].([]any) {
		p = append(p, x.(string))
	}
	return p
}

func TestBotDraftRefusesWhatTheCrewMayNotHave(t *testing.T) {
	tools, s, crew := draftTools(t)
	ctx := context.Background()
	cs := connect(t, tools, runtime)
	for name, c := range map[string]struct {
		args map[string]any
		want string
	}{
		"a tool the crew lacks": {map[string]any{"name": "data-helper", "goal": "Answer questions from the warehouse",
			"toolGrants": []any{map[string]any{"server": "bigquery-mcp", "tools": []any{"execute_sql_readonly"}}}}, "may not use execute_sql_readonly on bigquery-mcp"},
		"above the ceiling": {map[string]any{"name": "fixer", "goal": "Fix bugs", "autonomy": "ready", "toolGrants": readOnlyGitLab()}, "above the crew's ceiling"},
		"a forbidden tool": {map[string]any{"name": "merger", "goal": "Merge things",
			"toolGrants": []any{map[string]any{"server": "gitlab-mcp", "tools": []any{"gitlab_merge_merge_request"}}}}, "spec.toolGrants"},
		"a template's name": {map[string]any{"name": "designer", "goal": "Design things"}, "is a template's name"},
		"no such template":  {map[string]any{"name": "helper", "template": "nope", "goal": "Help"}, "no template"},
		"no goal":           {map[string]any{"name": "helper"}, "spec.goal"},
	} {
		out, isErr := call(t, cs, ToolBotDraft, c.args)
		if isErr || out["valid"] != false || !strings.Contains(strings.Join(problems(out), " | "), c.want) {
			t.Errorf("%s: %v", name, out)
		}
	}
	if bots, _ := s.ListBots(ctx, store.BotFilter{CrewID: crew.ID}, store.Page{Size: 50}); len(bots) != 4 {
		t.Fatalf("nothing is saved: %d bots", len(bots))
	}
}

func TestBotDraftFromATemplate(t *testing.T) {
	tools, s, crew := draftTools(t)
	ctx := context.Background()
	cs := connect(t, tools, runtime)
	// The Designer template grants workbench-api tools this crew lacks, so
	// the builder narrows the grants to what the crew may use.
	out, isErr := call(t, cs, ToolBotDraft, map[string]any{"name": "form-reviewer", "template": "designer", "toolGrants": readOnlyGitLab()})
	if isErr || out["status"] != store.BotDraft {
		t.Fatalf("%v", out)
	}
	b, _ := s.GetBot(ctx, out["botId"].(string))
	tpl, _ := bot.Template("designer")
	if b.AgentRef != "crew-payments/designer" || b.Goal != tpl.Spec.Goal || b.CrewID != crew.ID {
		t.Fatalf("%+v", b)
	}
}

func TestBotDraftIsForPeopleInTheCrew(t *testing.T) {
	tools, s, _ := draftTools(t)
	ctx := context.Background()
	outsider := connect(t, tools, identity.Caller{ID: "runtime:m", RuntimeSessionID: "m", CreatorID: "mallory"})
	if out, isErr := call(t, outsider, ToolBotDraft, map[string]any{"crew": "payments", "name": "sneaky", "goal": "x", "toolGrants": readOnlyGitLab()}); !isErr {
		t.Fatalf("not in the crew: %v", out)
	}

	// A bot's own conversation (the crew's Agent builder) may look and
	// check, in its own crew only, and never saves: bots do not make bots.
	tools.Bots.Sessions = oneSession{}
	sid, err := tools.Bots.StartOrResume(ctx, "triage", crewIDOf(t, s), bot.WorkItemRef{Source: "gitlab", ExternalID: "1", Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	cs := connect(t, tools, identity.Caller{ID: "runtime:" + sid, RuntimeSessionID: sid, CreatorID: "alice"})
	if out, isErr := call(t, cs, ToolBotOptions, nil); isErr || out["crew"] != "Payments" {
		t.Fatalf("a bot lists its own crew's options: %v", out)
	}
	if out, isErr := call(t, cs, ToolBotOptions, map[string]any{"crew": "another"}); !isErr || !strings.Contains(out["error"].(string), "its own crew") {
		t.Fatalf("another crew: %v", out)
	}
	proposal := map[string]any{"name": "release-notes", "goal": "Draft release notes.", "toolGrants": readOnlyGitLab()}
	proposal["checkOnly"] = true
	out, isErr := call(t, cs, ToolBotDraft, proposal)
	if isErr || out["status"] != "checked" {
		t.Fatalf("a bot checks a proposed bot: %v", out)
	}
	// The person saves it with Import a bot, from the checked document.
	if d, err := bot.ParseDefinition([]byte(out["document"].(string))); err != nil || d.Metadata.Name != "release-notes" || !strings.Contains(out["message"].(string), "Import a bot") {
		t.Fatalf("document %v: %v", out, err)
	}
	delete(proposal, "checkOnly")
	if out, isErr := call(t, cs, ToolBotDraft, proposal); !isErr || !strings.Contains(out["error"].(string), "bots do not make bots") {
		t.Fatalf("a bot saves a bot: %v", out)
	}
	if _, ok := botNamed(t, s, crewIDOf(t, s), "release-notes"); ok {
		t.Fatal("a bot's check saved a bot")
	}
}

func botNamed(t *testing.T, s *store.Store, crewID, name string) (store.Bot, bool) {
	t.Helper()
	bots, err := s.ListBots(context.Background(), store.BotFilter{CrewID: crewID}, store.Page{Size: 200})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bots {
		if b.Name == name {
			return b, true
		}
	}
	return store.Bot{}, false
}

func crewIDOf(t *testing.T, s *store.Store) string {
	t.Helper()
	c, err := s.GetCrewBySlug(context.Background(), "payments")
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}
