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
		for _, w := range []string{"gitlab-mcp/gitlab_create_branch", "gitlab-mcp/gitlab_commit_files", "gitlab-mcp/gitlab_create_draft_merge_request"} {
			if !slices.Contains(dropped, w) {
				t.Errorf("%s: %s not reported as dropped: %v", c.crew, w, dropped)
			}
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
	// Applying it twice changes nothing, and the template itself is kept.
	d, _ := s.definition("dependency-maintainer", "", "")
	again, _ := ReportOnly(d)
	if again.Spec.Goal != d.Spec.Goal || len(again.Spec.ToolGrants) != len(d.Spec.ToolGrants) {
		t.Error("not idempotent")
	}
	tmpl, _ := bot.Template("dependency-maintainer")
	if tmpl.Spec.Autonomy != store.AutonomyDraft || strings.Contains(tmpl.Spec.Goal, ReportOnlyNote) ||
		strings.Contains(tmpl.Spec.Schedules[0].Prompt, ReportOnlyNote) {
		t.Error("the seed changed")
	}
	// Other bots keep their templates' tools.
	impl, _ := s.definition("implementer", store.AutonomyDraft, "")
	if !slices.ContainsFunc(impl.Spec.ToolGrants, func(g store.ToolGrant) bool { return slices.Contains(g.Tools, "gitlab_create_branch") }) ||
		strings.Contains(impl.Spec.Goal, ReportOnlyNote) {
		t.Error("the Implementer was made report-only")
	}
}
