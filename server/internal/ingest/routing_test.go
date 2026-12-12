package ingest

import (
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestShippedRulesLoad(t *testing.T) {
	r, err := LoadRules("../../../deploy/routing/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Rules) == 0 || r.Version == "" {
		t.Fatalf("rules %+v", r)
	}
	cases := []struct {
		item      WorkItem
		outcome   string
		bot, crew string
	}{
		{WorkItem{Source: SourceGitLab, Kind: KindPipeline, State: "failed", Project: "thehaymaker-workbench/apps/cat-todo"}, store.RouteRouted, "ci-watcher", "platform"},
		{WorkItem{Source: SourceGitLab, Kind: KindPipeline, State: "success", Project: "thehaymaker-workbench/apps/cat-todo"}, store.RouteIgnored, "", ""},
		{WorkItem{Source: SourceGitLab, Kind: KindPipeline, State: "failed", Project: "elsewhere/x"}, store.RouteUnrouted, "", ""},
		{WorkItem{Source: SourceGrafana, Kind: KindAlert, State: "firing", Labels: []string{"alertname=x", "team=payments"}}, store.RouteRouted, "oncall-investigator", "payments"},
		{WorkItem{Source: SourceCloudMonitoring, Kind: KindAlert, State: "open"}, store.RouteRouted, "oncall-investigator", "platform"},
		{WorkItem{Source: SourceTeams, Kind: KindMessage, Labels: []string{"@platform"}}, store.RouteRouted, "concierge", "platform"},
		{WorkItem{Source: SourceGitLab, Kind: KindMergeRequest, State: "update", Project: "thehaymaker-workbench/apps/workbench-sample"}, store.RouteRouted, "mr-reviewer", "platform"},
		// Comments never reach the MR reviewer through the rules (P1.28).
		{WorkItem{Source: SourceGitLab, Kind: KindComment, State: StateComment, Project: "thehaymaker-workbench/apps/workbench-sample"}, store.RouteUnrouted, "", ""},
		{WorkItem{Source: SourceGitLab, Kind: KindComment, State: StateWorkbenchComment, Project: "thehaymaker-workbench/apps/workbench-sample"}, store.RouteUnrouted, "", ""},
	}
	for i, c := range cases {
		d := r.Route(c.item)
		if d.Outcome != c.outcome || d.Bot != c.bot || d.Crew != c.crew || d.Version != r.Version {
			t.Errorf("case %d: got %+v", i, d)
		}
	}
}

func TestFirstMatchWinsAndDefaults(t *testing.T) {
	r, err := ParseRules([]byte(`
rules:
  - name: specific
    match: {source: jira, component: Payments, label: [urgent, p1]}
    bot: a
    crew: c1
  - name: broad
    match: {source: jira}
    bot: b
    crew: c2
default: {action: route, bot: catchall, crew: c0}
`))
	if err != nil {
		t.Fatal(err)
	}
	if d := r.Route(WorkItem{Source: SourceJira, Component: "Payments", Labels: []string{"p1"}}); d.Rule != "specific" || d.Bot != "a" {
		t.Fatalf("specific: %+v", d)
	}
	// Label missing: falls through to the broad rule.
	if d := r.Route(WorkItem{Source: SourceJira, Component: "Payments"}); d.Rule != "broad" || d.Bot != "b" {
		t.Fatalf("broad: %+v", d)
	}
	if d := r.Route(WorkItem{Source: SourceGitLab}); d.Rule != "default" || d.Bot != "catchall" || d.Outcome != store.RouteRouted {
		t.Fatalf("default: %+v", d)
	}

	ig, _ := ParseRules([]byte("rules: []\ndefault: {action: ignore}\n"))
	if d := ig.Route(WorkItem{Source: SourceGitLab}); d.Outcome != store.RouteIgnored {
		t.Fatalf("default ignore: %+v", d)
	}
	none, _ := ParseRules([]byte("rules: []\n"))
	if d := none.Route(WorkItem{Source: SourceGitLab}); d.Outcome != store.RouteUnrouted {
		t.Fatalf("no default: %+v", d)
	}
	var nilRules *Rules
	if d := nilRules.Route(WorkItem{}); d.Outcome != store.RouteUnrouted {
		t.Fatalf("nil rules: %+v", d)
	}
}

func TestRulesValidation(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"no name":         {"rules: [{match: {source: jira}, bot: a, crew: c}]", "name is required"},
		"duplicate":       {"rules: [{name: x, match: {source: jira}, bot: a, crew: c}, {name: x, match: {source: jira}, bot: a, crew: c}]", "unique"},
		"no bot":          {"rules: [{name: x, match: {source: jira}}]", "bot and crew are required"},
		"ignore with bot": {"rules: [{name: x, match: {source: jira}, action: ignore, bot: a}]", "names no bot"},
		"bad action":      {"rules: [{name: x, match: {source: jira}, action: maybe}]", "route or ignore"},
		"empty match":     {"rules: [{name: x, match: {}, bot: a, crew: c}]", "at least one field"},
		"bad glob":        {"rules: [{name: x, match: {project: '[x'}, bot: a, crew: c}]", "not a valid pattern"},
		"bad source":      {"rules: [{name: x, match: {source: github}, bot: a, crew: c}]", "unknown source"},
		"bad kind":        {"rules: [{name: x, match: {kind: ticket}, bot: a, crew: c}]", "unknown kind"},
		"unknown field":   {"rules: [{name: x, match: {colour: red}, bot: a, crew: c}]", "colour"},
		"default route":   {"rules: []\ndefault: {action: route}", "required with action: route"},
		"default bot":     {"rules: []\ndefault: {bot: a}", "only used with action: route"},
	} {
		_, err := ParseRules([]byte(tc.yaml))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}
