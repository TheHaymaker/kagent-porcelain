package autocreate

import (
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Create makes the Dependency maintainer report-only (P1.25): the lowest
// autonomy, GitLab read tools only (no branch, commit, merge request or
// comment), a way to report on the work item, and a goal and schedule
// prompts that say so. It is still a valid bot.
func TestDependencyMaintainerIsReportOnly(t *testing.T) {
	s := &Service{}
	for _, c := range []struct{ crew, ceiling string }{{PlatformCrew, ""}, {"apps", ""}, {"apps", store.AutonomyReady}} {
		d, dropped := s.definition("dependency-maintainer", c.ceiling, s.platformLevel(c.crew, "dependency-maintainer"))
		if d.Spec.Autonomy != store.AutonomySuggest {
			t.Errorf("%s: autonomy %s", c.crew, d.Spec.Autonomy)
		}
		for _, g := range d.Spec.ToolGrants {
			for _, tool := range g.Tools {
				if g.Server == "gitlab-mcp" && !GitLabReadTool(tool) {
					t.Errorf("%s: GitLab write tool %s", c.crew, tool)
				}
				if strings.Contains(tool, "comment") || strings.Contains(tool, "merge_request") && !GitLabReadTool(tool) {
					t.Errorf("%s: %s/%s", c.crew, g.Server, tool)
				}
			}
			if g.Server == "workbench-api" && (!slices.Contains(g.Tools, "bot_milestone") || !slices.Contains(g.Tools, "workbench_reply_to_work_item")) {
				t.Errorf("%s: cannot report: %v", c.crew, g.Tools)
			}
		}
		if len(dropped) != 0 {
			t.Errorf("%s: the template is report-only already, yet %v dropped", c.crew, dropped)
		}
		if !strings.Contains(d.Spec.Goal, ReportOnlyNote) {
			t.Errorf("%s: goal %q", c.crew, d.Spec.Goal)
		}
		for _, sch := range d.Spec.Schedules {
			if !strings.Contains(sch.Prompt, ReportOnlyNote) {
				t.Errorf("%s: schedule %s prompt %q", c.crew, sch.Name, sch.Prompt)
			}
		}
		b := d.Record()
		b.AgentRef = "crew-x/dependency-maintainer"
		if err := bot.WithinCeiling(b.Autonomy, ""); err != nil {
			t.Error(err)
		}
	}
	// Applying it twice changes nothing.
	d, _ := s.definition("dependency-maintainer", "", "")
	again, _ := ReportOnly(d)
	if again.Spec.Goal != d.Spec.Goal || len(again.Spec.ToolGrants) != len(d.Spec.ToolGrants) {
		t.Error("not idempotent")
	}
	// The template is report-only itself (P1.22): a maintainer made from it
	// by hand cannot open a branch or a merge request either.
	tmpl, _ := bot.Template("dependency-maintainer")
	if tmpl.Spec.Autonomy != store.AutonomySuggest {
		t.Errorf("template autonomy %s", tmpl.Spec.Autonomy)
	}
	for _, g := range tmpl.Spec.ToolGrants {
		for _, tool := range g.Tools {
			if g.Server == "gitlab-mcp" && !GitLabReadTool(tool) {
				t.Errorf("template: GitLab write tool %s", tool)
			}
		}
	}
	// Other bots keep their templates' tools.
	impl, _ := s.definition("implementer", store.AutonomyDraft, "")
	if !slices.ContainsFunc(impl.Spec.ToolGrants, func(g store.ToolGrant) bool { return slices.Contains(g.Tools, "gitlab_create_branch") }) ||
		strings.Contains(impl.Spec.Goal, ReportOnlyNote) {
		t.Error("the Implementer was made report-only")
	}
}

// P1.22: two maintainers, one dial each. The maintainer a crew gets
// everywhere is report-only; the one the factory preset marks linkedRepos is
// the crew's own, at draft with the tools to branch, commit and open a draft
// merge request, scoped to the crew's linked repositories. A crew whose
// ceiling is below draft gets the report-only one even from the preset.
func TestLinkedReposMaintainer(t *testing.T) {
	s := &Service{}
	writes := func(d bot.Definition) []string {
		var out []string
		for _, g := range d.Spec.ToolGrants {
			for _, tool := range g.Tools {
				if g.Server == "gitlab-mcp" && !GitLabReadTool(tool) {
					out = append(out, tool)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	own := DefaultBot{Name: "dependency-maintainer", Autonomy: store.AutonomyDraft, LinkedRepos: true}

	d, dropped := s.presetDefinition(own, "")
	if d.Spec.Autonomy != store.AutonomyDraft || len(dropped) != 0 ||
		!slices.Equal(writes(d), []string{"gitlab_commit_files", "gitlab_create_branch", "gitlab_create_draft_merge_request"}) {
		t.Fatalf("the crew's own maintainer: %s %v %v", d.Spec.Autonomy, writes(d), dropped)
	}
	if !strings.Contains(d.Spec.Goal, LinkedReposNote) || strings.Contains(d.Spec.Goal, ReportOnlyNote) {
		t.Errorf("goal %q", d.Spec.Goal)
	}
	for _, sch := range d.Spec.Schedules {
		if !strings.Contains(sch.Prompt, LinkedReposNote) || strings.Contains(sch.Prompt, "every live app") {
			t.Errorf("schedule %s prompt %q", sch.Name, sch.Prompt)
		}
	}
	// It is a valid bot at draft, and never has a tool above draft.
	need := bot.ToolAutonomy()
	for _, g := range d.Spec.ToolGrants {
		for _, tool := range g.Tools {
			if lv, ok := need[tool]; ok && store.AutonomyRank(lv) > store.AutonomyRank(store.AutonomyDraft) {
				t.Errorf("%s needs %s", tool, lv)
			}
		}
	}
	if d, _ := s.presetDefinition(own, store.AutonomyReady); d.Spec.Autonomy != store.AutonomyDraft {
		t.Errorf("a ready ceiling raised it to %s", d.Spec.Autonomy)
	}

	// Below draft, by the crew's ceiling or the preset's level: report-only.
	for name, c := range map[string]struct {
		b       DefaultBot
		ceiling string
	}{
		"ceiling suggest": {own, store.AutonomySuggest},
		"preset suggest":  {DefaultBot{Name: "dependency-maintainer", Autonomy: store.AutonomySuggest, LinkedRepos: true}, ""},
		"not linkedRepos": {DefaultBot{Name: "dependency-maintainer", Autonomy: store.AutonomyDraft}, ""},
	} {
		d, _ := s.presetDefinition(c.b, c.ceiling)
		if d.Spec.Autonomy != store.AutonomySuggest || len(writes(d)) != 0 || !strings.Contains(d.Spec.Goal, ReportOnlyNote) {
			t.Errorf("%s: %s %v %q", name, d.Spec.Autonomy, writes(d), d.Spec.Goal)
		}
	}

	// The preset that ships: only the factory's maintainer is the crew's own.
	defaults, err := LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	for _, tmpl := range defaults.Templates {
		for _, b := range tmpl.Bots {
			if b.LinkedRepos != (tmpl.Name == "factory" && b.Name == "dependency-maintainer") {
				t.Errorf("template %s: %s linkedRepos %v", tmpl.Name, b.Name, b.LinkedRepos)
			}
		}
	}
	for _, b := range defaults.Platform.Bots {
		if d, _ := s.presetDefinition(b, ""); b.Name == "dependency-maintainer" && (d.Spec.Autonomy != store.AutonomySuggest || len(writes(d)) != 0) {
			t.Errorf("the Platform crew's maintainer: %s %v", d.Spec.Autonomy, writes(d))
		}
	}
	// linkedRepos is the maintainer's, in a crew template.
	if _, err := ParseDefaults([]byte("version: 1\nplatform: {slug: platform, name: Platform, bots: [{name: triage}]}\ntemplates:\n  - {name: t, title: T, bots: [{name: implementer, linkedRepos: true}]}\n")); err == nil || !strings.Contains(err.Error(), "linkedRepos") {
		t.Errorf("an implementer with linkedRepos: %v", err)
	}
}
