package bot

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const pack = "../../../agents/bots"

type manifest struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		HarnessRef struct {
			Name string `json:"name"`
		} `json:"harnessRef"`
		SystemPromptFrom struct {
			Key string `json:"key"`
		} `json:"systemPromptFrom"`
		ModelConfig struct {
			Name string `json:"name"`
		} `json:"modelConfig"`
		Tools []struct {
			MCP *struct {
				Server struct {
					Name string `json:"name"`
				} `json:"server"`
				Tools           []string `json:"tools"`
				RequireApproval bool     `json:"requireApproval"`
			} `json:"mcp"`
			SubAgent any `json:"subAgent"`
		} `json:"tools"`
	} `json:"spec"`
}

func manifests(t *testing.T, file string) map[string]manifest {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(pack, file))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]manifest{}
	for _, doc := range strings.Split(string(b), "\n---") {
		var m manifest
		if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if m.Kind != "" {
			out[m.Metadata.Name] = m
		}
	}
	return out
}

// The bots in the pack and their autonomy (ADR 0021, decision 5): the
// Implementer and CI watcher open drafts, the Docs writer suggests, the
// Dependency maintainer reports only (P1.22: a factory crew's own
// maintainer is the one that drafts), and the rest change no code, a maker's Concierge and
// Analyst (P1.25) included. No seed starts at ready: a crew turns that on
// for one bot. The Review panel's reviewers (P1.19) only read.
var seedAutonomy = map[string]string{
	"ci-watcher":            store.AutonomyDraft,
	"mr-reviewer":           store.AutonomySuggest,
	"dependency-maintainer": store.AutonomySuggest,
	"oncall-investigator":   store.AutonomySuggest,
	"triage":                store.AutonomySuggest,
	"implementer":           store.AutonomyDraft,
	"docs-writer":           store.AutonomySuggest,
	"approval-reviewer":     store.AutonomySuggest,
	"concierge":             store.AutonomySuggest,
	"analyst":               store.AutonomySuggest,
	"review-panel":          store.AutonomySuggest,
	"review-panel-oss":      store.AutonomySuggest,
	"designer":              store.AutonomySuggest,
	"connector-builder":     store.AutonomyDraft,
	"agent-builder":         store.AutonomySuggest,
}

// The seeds are valid bot records, and each bot's kagent template binds
// exactly the tools its record grants, one by one, on a harness that
// enforces the selection. None of them may merge, approve or deploy, and
// each one's tools fit its autonomy.
func TestSeedsMatchTheirAgents(t *testing.T) {
	templates := manifests(t, "agenttemplates.yaml")
	agents := manifests(t, "agents.yaml")
	seeds, _ := filepath.Glob(filepath.Join(pack, "seeds", "*.bot.yaml"))
	if len(seeds) != len(seedAutonomy) {
		t.Fatalf("want the bots %v, got %v", slices.Sorted(maps.Keys(seedAutonomy)), seeds)
	}
	if len(templates) != len(seeds) || len(agents) != len(seeds) {
		t.Fatalf("%d seeds, %d AgentTemplates, %d Agents", len(seeds), len(templates), len(agents))
	}
	kustomization, err := os.ReadFile(filepath.Join(pack, "kustomization.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	models := map[string]bool{}
	for _, path := range seeds {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		d, err := ParseDefinition(raw)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var b store.Bot
		d.apply(&b)
		if err := validate(b); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		name := d.Metadata.Name
		if d.Spec.Agent != "crew-pilot/"+name {
			t.Errorf("%s: agent %s", name, d.Spec.Agent)
		}
		if want, ok := seedAutonomy[name]; !ok || b.Autonomy != want {
			t.Errorf("%s: autonomy %q, want %q", name, b.Autonomy, want)
		}
		if err := WithinCeiling(b.Autonomy, ""); err != nil {
			t.Errorf("%s: a new crew could not use it: %v", name, err)
		}
		// Triage hands work on; the MR reviewer hands a merge request back
		// to the bot whose branch it is on (P1.28).
		if b.Handoff != (name == "triage" || name == "mr-reviewer") {
			t.Errorf("%s: handoff %v", name, b.Handoff)
		}
		tpl, ok := templates[name]
		if !ok {
			t.Fatalf("%s: no AgentTemplate", name)
		}
		if a := agents[name]; a.Spec.HarnessRef.Name != "kagent-default" {
			t.Errorf("%s: harness %q does not enforce tool selection", name, a.Spec.HarnessRef.Name)
		}
		bound := map[string][]string{}
		for _, tool := range tpl.Spec.Tools {
			if tool.SubAgent != nil || tool.MCP == nil {
				t.Errorf("%s: only MCP bindings", name)
				continue
			}
			if len(tool.MCP.Tools) == 0 {
				t.Errorf("%s: %s bound as a whole server", name, tool.MCP.Server.Name)
			}
			for _, x := range tool.MCP.Tools {
				if Forbidden(x) {
					t.Errorf("%s: forbidden tool %s", name, x)
				}
			}
			bound[tool.MCP.Server.Name] = append(bound[tool.MCP.Server.Name], tool.MCP.Tools...)
		}
		granted := map[string][]string{}
		for _, g := range d.Spec.ToolGrants {
			granted[g.Server] = g.Tools
		}
		if len(bound) != len(granted) {
			t.Errorf("%s: template binds %v, record grants %v", name, bound, granted)
		}
		for server, tools := range granted {
			a, b := slices.Sorted(slices.Values(tools)), slices.Sorted(slices.Values(bound[server]))
			if !slices.Equal(a, b) {
				t.Errorf("%s/%s: record grants %v, template binds %v", name, server, a, b)
			}
		}
		models[tpl.Spec.ModelConfig.Name] = true
		if key := tpl.Spec.SystemPromptFrom.Key; !strings.Contains(string(kustomization), key+"=prompts/"+key) {
			t.Errorf("%s: kustomization.yaml does not put prompts/%s in the prompts ConfigMap", name, key)
		}
		prompt, err := os.ReadFile(filepath.Join(pack, "prompts", tpl.Spec.SystemPromptFrom.Key))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		p := strings.ToLower(string(prompt))
		if !strings.Contains(p, "never") || !strings.Contains(p, "deploy") || !strings.Contains(p, "bot_request_change") {
			t.Errorf("%s: the prompt must say it never deploys and how to ask for changes", name)
		}
		// A bot's prompt names each tool it may change things with, and how
		// it hands work on.
		for _, g := range d.Spec.ToolGrants {
			for _, tool := range g.Tools {
				changes := slices.Contains(draftTools, tool) || slices.Contains(readyTools, tool) || tool == "work_item_handoff" || tool == "work_item_ignore"
				if changes && !strings.Contains(string(prompt), tool) {
					t.Errorf("%s: the prompt never mentions %s", name, tool)
				}
			}
		}
	}
	// One ModelConfig for the whole pack, so phase 0 moves every bot to the
	// crew's gateway in one change.
	if len(models) != 1 || models[""] {
		t.Errorf("the templates use ModelConfigs %v; want one, the same for all", slices.Sorted(maps.Keys(models)))
	}
}

// The CI watcher gets two fix attempts on a merge request and no more.
func TestCIWatcherSeedHasTwoAttemptsPerMergeRequest(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(pack, "seeds", "ci-watcher.bot.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := ParseDefinition(raw)
	if err != nil {
		t.Fatal(err)
	}
	if d.Spec.MaxRunsPerMergeRequest != 2 {
		t.Fatalf("maxRunsPerMergeRequest %d", d.Spec.MaxRunsPerMergeRequest)
	}
}

// The MR reviewer hands a bot's merge request back when its review asks
// for changes (P1.28): spec.handoff, the tool, and the prompt says when.
func TestMRReviewerSeedHandsBack(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(pack, "seeds", "mr-reviewer.bot.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := ParseDefinition(raw)
	if err != nil {
		t.Fatal(err)
	}
	granted := false
	for _, g := range d.Spec.ToolGrants {
		granted = granted || (g.Server == "workbench-api" && slices.Contains(g.Tools, "work_item_handoff"))
	}
	if !d.Spec.Handoff || !granted {
		t.Fatalf("handoff %v, work_item_handoff granted %v", d.Spec.Handoff, granted)
	}
	prompt, err := os.ReadFile(filepath.Join(pack, "prompts", "mr-reviewer.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"work_item_handoff", "bot/<bot>/<issue>-<short-name>", "two review/fix rounds"} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("the MR reviewer's prompt does not say %q", want)
		}
	}
	impl, err := os.ReadFile(filepath.Join(pack, "prompts", "implementer.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"woken again", "same branch", "Never say checks passed"} {
		if !strings.Contains(string(impl), want) {
			t.Errorf("the Implementer's prompt does not say %q", want)
		}
	}
}

// The Review panel's two reviewers (P1.19) run on different model
// families, read only (no tool that comments, approves or merges), report
// through work_report, and no routing rule or heartbeat starts them.
func TestReviewPanelSeedsAreTwoFamiliesThatOnlyRead(t *testing.T) {
	models := map[string]string{}
	for _, name := range []string{"review-panel", "review-panel-oss"} {
		raw, err := os.ReadFile(filepath.Join(pack, "seeds", name+".bot.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		d, err := ParseDefinition(raw)
		if err != nil {
			t.Fatal(err)
		}
		models[name] = d.Spec.Model
		if len(d.Spec.Triggers) != 0 || d.Spec.Heartbeat != nil {
			t.Errorf("%s: started by triggers %v or a heartbeat: the panel runs only on request", name, d.Spec.Triggers)
		}
		reports := false
		for _, g := range d.Spec.ToolGrants {
			for _, tool := range g.Tools {
				reports = reports || tool == "work_report"
				if slices.Contains(draftTools, tool) || slices.Contains(readyTools, tool) || strings.Contains(tool, "comment") ||
					strings.Contains(tool, "approve") || strings.Contains(tool, "merge_request_ready") {
					t.Errorf("%s: may change things with %s", name, tool)
				}
			}
		}
		if !reports {
			t.Errorf("%s: cannot report its review with work_report", name)
		}
	}
	if models["review-panel"] != "gemini-4-neon" || models["review-panel-oss"] != "gpt-oss-120b" {
		t.Errorf("panel models %v, want gemini-4-neon and gpt-oss-120b", models)
	}
	prompt, err := os.ReadFile(filepath.Join(pack, "prompts", "review-panel.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"work_report", "findings", "Never comment on, approve, merge"} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("the Review panel's prompt does not say %q", want)
		}
	}
}

// P1.22: the Dependency maintainer that covers makers' apps is report-only,
// and the server holds it there: its template grants no tool that opens a
// branch, commits or opens a merge request, and a record that adds one at
// its dial is refused, so the bot's Agent (which binds exactly the record's
// tools) never has it.
func TestMaintainerOnMakersAppsCannotWrite(t *testing.T) {
	d, ok := Template("dependency-maintainer")
	if !ok {
		t.Fatal("no template")
	}
	if d.Spec.Autonomy != store.AutonomySuggest {
		t.Fatalf("autonomy %s", d.Spec.Autonomy)
	}
	for _, g := range d.Spec.ToolGrants {
		for _, tool := range g.Tools {
			if slices.Contains(draftTools, tool) || slices.Contains(readyTools, tool) {
				t.Errorf("the template grants %s/%s", g.Server, tool)
			}
		}
	}
	base := d.Record()
	base.AgentRef = "crew-pilot/dependency-maintainer"
	if err := validate(base); err != nil {
		t.Fatalf("the template is not a valid bot: %v", err)
	}
	for _, tool := range []string{"gitlab_create_branch", "gitlab_commit_files", "gitlab_create_draft_merge_request"} {
		b := d.Record()
		b.AgentRef = base.AgentRef
		b.ToolGrants = append(slices.Clone(b.ToolGrants), store.ToolGrant{Server: "gitlab-mcp", Tools: []string{tool}})
		err := validate(b)
		if err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tool+" changes code") {
			t.Errorf("%s at suggest: %v", tool, err)
		}
	}
}

// The Designer (P2.17) comments and never commits: it holds no tool that
// writes to GitLab but a comment, reads the Verifier's verdict on the board,
// and hands nothing on.
func TestDesignerSeedOnlyComments(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(pack, "seeds", "designer.bot.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := ParseDefinition(raw)
	if err != nil {
		t.Fatal(err)
	}
	if d.Spec.Autonomy != store.AutonomySuggest || d.Spec.Handoff {
		t.Fatalf("autonomy %q, handoff %v", d.Spec.Autonomy, d.Spec.Handoff)
	}
	var tools []string
	for _, g := range d.Spec.ToolGrants {
		for _, tool := range g.Tools {
			tools = append(tools, g.Server+"/"+tool)
		}
	}
	for _, want := range []string{"workbench-api/work_board", "workbench-api/workbench_reply_to_work_item", "gitlab-mcp/gitlab_comment_merge_request"} {
		if !slices.Contains(tools, want) {
			t.Errorf("no %s in %v", want, tools)
		}
	}
	for _, tool := range tools {
		server, name, _ := strings.Cut(tool, "/")
		if server == "gitlab-mcp" && !strings.HasPrefix(name, "gitlab_get_") && !strings.HasPrefix(name, "gitlab_list_") && name != "gitlab_comment_merge_request" {
			t.Errorf("the Designer can write with %s", tool)
		}
		if server != "gitlab-mcp" && server != "workbench-api" {
			t.Errorf("the Designer binds %s", tool)
		}
	}
}

// The Connector builder (P4.9) creates a connector's project from the
// python-mcp-server template and works on its own branch at draft: it holds
// no tool that registers, deploys or grants a connector, and creating a
// project needs draft, so a suggest-level bot cannot be given it.
func TestConnectorBuilderSeedDraftsAndNeverDeploys(t *testing.T) {
	d, ok := Template("connector-builder")
	if !ok {
		t.Fatal("no template")
	}
	if d.Spec.Autonomy != store.AutonomyDraft || d.Spec.Handoff {
		t.Fatalf("autonomy %q, handoff %v", d.Spec.Autonomy, d.Spec.Handoff)
	}
	var tools []string
	for _, g := range d.Spec.ToolGrants {
		for _, tool := range g.Tools {
			tools = append(tools, g.Server+"/"+tool)
			if strings.Contains(tool, "register") || strings.Contains(tool, "cloudrun") || strings.Contains(tool, "secret") ||
				strings.Contains(tool, "library") || tool == "build_start_image" {
				t.Errorf("the Connector builder holds %s/%s", g.Server, tool)
			}
		}
	}
	for _, want := range []string{"gitlab-mcp/gitlab_create_project", "gitlab-mcp/gitlab_create_draft_merge_request", "build-mcp/build_run_checks"} {
		if !slices.Contains(tools, want) {
			t.Errorf("no %s in %v", want, tools)
		}
	}
	prompt, err := os.ReadFile(filepath.Join(pack, "prompts", "connector-builder.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"python-mcp-server", "bot/connector-builder/<issue number>-<short-name>", "credential: {}", "https://api.census.gov"} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("the Connector builder's prompt does not say %q", want)
		}
	}
	b := d.Record()
	b.AgentRef = "crew-pilot/connector-builder"
	b.Autonomy = store.AutonomySuggest
	if err := validate(b); err == nil || !strings.Contains(err.Error(), "gitlab_create_project changes code") {
		t.Errorf("gitlab_create_project at suggest: %v", err)
	}
}
