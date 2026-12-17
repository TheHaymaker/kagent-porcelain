package bot

import (
	"errors"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func botAt(level string, tools ...string) store.Bot {
	return store.Bot{Name: "implementer", Goal: "Fix issues", AgentRef: "crew-pilot/implementer", MemoryScope: MemoryCrew,
		Autonomy: level, ToolGrants: []store.ToolGrant{{Server: "gitlab-mcp", Tools: tools}}}
}

// The dial is enforced through grants: suggest holds no branch, commit or
// merge request tools, draft opens only drafts, and only ready may mark its
// merge request ready.
func TestAutonomyMatchesGrants(t *testing.T) {
	reading := []string{"gitlab_get_file", "gitlab_list_merge_requests", "gitlab_get_merge_request", "gitlab_comment_merge_request"}
	cases := []struct {
		level string
		tool  string
		ok    bool
	}{
		{store.AutonomySuggest, "", true},
		{store.AutonomySuggest, "gitlab_create_branch", false},
		{store.AutonomySuggest, "gitlab_commit_files", false},
		{store.AutonomySuggest, "gitlab_restore_from_template", false},
		{store.AutonomySuggest, "gitlab_create_draft_merge_request", false},
		{store.AutonomySuggest, "gitlab_mark_merge_request_ready", false},
		{"", "gitlab_commit_files", false}, // no level is suggest
		{store.AutonomyDraft, "gitlab_create_branch", true},
		{store.AutonomyDraft, "gitlab_commit_files", true},
		{store.AutonomyDraft, "gitlab_create_draft_merge_request", true},
		{store.AutonomyDraft, "gitlab_mark_merge_request_ready", false},
		{store.AutonomyReady, "gitlab_create_draft_merge_request", true},
		{store.AutonomyReady, "gitlab_mark_merge_request_ready", true},
	}
	for _, c := range cases {
		tools := append([]string{}, reading...)
		if c.tool != "" {
			tools = append(tools, c.tool)
		}
		err := validate(botAt(c.level, tools...))
		if (err == nil) != c.ok {
			t.Errorf("%q with %s: %v", c.level, c.tool, err)
		}
		if err != nil && !strings.Contains(err.Error(), "spec.autonomy") {
			t.Errorf("%q with %s: the problem should name spec.autonomy: %v", c.level, c.tool, err)
		}
	}
	if err := validate(botAt("autopilot")); err == nil || !strings.Contains(err.Error(), "spec.autonomy") {
		t.Errorf("an unknown level: %v", err)
	}
}

// Merging, approving and deploying are on no level, and neither is a merge
// request that could open as anything but a draft.
func TestNoLevelMergesApprovesOrDeploys(t *testing.T) {
	refused := []string{"gitlab_merge_merge_request", "gitlab_accept_merge_request", "gitlab_approve_merge_request",
		"cloudrun_deploy_preview", "cloudrun_promote", "gitlab_create_merge_request"}
	for _, level := range []string{store.AutonomySuggest, store.AutonomyDraft, store.AutonomyReady} {
		for _, tool := range refused {
			if err := validate(botAt(level, tool)); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s may hold %s: %v", level, tool, err)
			}
		}
	}
	err := validate(botAt(store.AutonomyReady, "gitlab_create_merge_request"))
	if err == nil || !strings.Contains(err.Error(), "gitlab_create_draft_merge_request instead") {
		t.Errorf("the refusal names the draft tool: %v", err)
	}
	for _, tool := range []string{"gitlab_mark_merge_request_ready", "gitlab_create_draft_merge_request", "gitlab_comment_merge_request"} {
		if Forbidden(tool) {
			t.Errorf("%s is not a merge, approval or deploy", tool)
		}
	}
}

// A crew's ceiling caps the dial, and Ready is off until a crew turns it on.
func TestAutonomyWithinTheCrewCeiling(t *testing.T) {
	cases := []struct {
		level, ceiling string
		ok             bool
	}{
		{store.AutonomyReady, store.AutonomyDraft, false},
		{store.AutonomyReady, "", false}, // the default ceiling is draft
		{store.AutonomyReady, store.AutonomyReady, true},
		{store.AutonomyDraft, "", true},
		{store.AutonomyDraft, store.AutonomySuggest, false},
		{store.AutonomySuggest, store.AutonomySuggest, true},
		{"", store.AutonomySuggest, true},
	}
	for _, c := range cases {
		err := WithinCeiling(c.level, c.ceiling)
		if (err == nil) != c.ok {
			t.Errorf("%q under %q: %v", c.level, c.ceiling, err)
		}
		if err != nil && !errors.Is(err, ErrInvalid) {
			t.Errorf("%q under %q: want ErrInvalid, got %v", c.level, c.ceiling, err)
		}
	}
	if err := WithinCeiling(store.AutonomyDraft, "anything"); err == nil {
		t.Error("an unknown ceiling")
	}
}

func TestMaxRunsPerMergeRequestIsBounded(t *testing.T) {
	for n, ok := range map[int]bool{0: true, 2: true, MaxRunsPerMergeRequestLimit: true, -1: false, MaxRunsPerMergeRequestLimit + 1: false} {
		b := botAt(store.AutonomySuggest, "gitlab_get_file")
		b.MaxRunsPerMergeRequest = n
		if err := validate(b); (err == nil) != ok {
			t.Errorf("%d: %v", n, err)
		}
	}
}

// A definition document carries the dial, handoff and the run cap, and a
// document without autonomy suggests.
func TestDefinitionCarriesTheDial(t *testing.T) {
	d, err := ParseDefinition([]byte(`apiVersion: workbench.dev/v1
kind: Bot
metadata: {name: triage}
spec:
  goal: Hand each issue to the right bot.
  agent: crew-pilot/triage
  handoff: true
  maxRunsPerMergeRequest: 3
`))
	if err != nil {
		t.Fatal(err)
	}
	var b store.Bot
	d.apply(&b)
	if b.Autonomy != store.AutonomySuggest || !b.Handoff || b.MaxRunsPerMergeRequest != 3 {
		t.Fatalf("%+v", b)
	}
	b.Autonomy = store.AutonomyDraft
	if out := DefinitionOf(b); out.Spec.Autonomy != store.AutonomyDraft || !out.Spec.Handoff || out.Spec.MaxRunsPerMergeRequest != 3 {
		t.Fatalf("%+v", out.Spec)
	}
}
