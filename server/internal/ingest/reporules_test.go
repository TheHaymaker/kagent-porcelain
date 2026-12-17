package ingest

import (
	"context"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const repoRules = `
rules:
  - name: bugs
    match: {kind: issue, label: [bug, urgent]}
    bot: implementer
  - name: docs
    match: {kind: issue, label: docs}
    bot: docs-writer
    crew: e2e
  - name: quiet
    match: {kind: pipeline, state: success}
    action: ignore
default:
  action: route
  bot: triage
`

func TestParseRepoRules(t *testing.T) {
	r, err := ParseRepoRules([]byte(repoRules), "e2e")
	if err != nil {
		t.Fatal(err)
	}
	// A rule may leave crew out: it is always the repository's own crew.
	if r.Rules[0].Crew != "e2e" || r.Rules[1].Crew != "e2e" || r.Rules[2].Crew != "" || r.Default.Crew != "e2e" || r.Version == "" {
		t.Fatalf("%+v default %+v", r.Rules, r.Default)
	}
	if got := r.Rules[0].Match.Describe(); got != "kind issue; label bug or urgent" {
		t.Fatalf("describe: %q", got)
	}

	// A repository cannot send work to another crew's bots.
	for name, text := range map[string]string{
		"rule":    "rules:\n  - name: x\n    match: {kind: issue}\n    bot: implementer\n    crew: payments\n",
		"default": "default: {action: route, bot: triage, crew: payments}\n",
	} {
		if _, err := ParseRepoRules([]byte(text), "e2e"); err == nil || !strings.Contains(err.Error(), "not this repository's crew") {
			t.Errorf("%s naming another crew: %v", name, err)
		}
	}
	// The usual validation still applies, and unknown fields are refused.
	for name, text := range map[string]string{
		"no bot":        "rules:\n  - name: x\n    match: {kind: issue}\n",
		"no match":      "rules:\n  - name: x\n    bot: triage\n",
		"unknown field": "rules:\n  - name: x\n    match: {kind: issue}\n    bot: triage\n    priority: 1\n",
		"not yaml":      "rules: [",
	} {
		if _, err := ParseRepoRules([]byte(text), "e2e"); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
	if _, err := ParseRepoRules([]byte("# "+strings.Repeat("x", MaxRepoRulesBytes)), "e2e"); err == nil {
		t.Error("an oversized file must be refused")
	}
}

type repoSource struct {
	rules map[string]*Rules
	err   error
}

func (r repoSource) RepoRules(_ context.Context, appID string) (*Rules, error) {
	return r.rules[appID], r.err
}

// A linked repository's own file routes its items in place of the central
// rules; everything else still goes by the central rules.
func TestRepoRulesOverrideTheFallback(t *testing.T) {
	c, s, st, _, _ := newConsumer(t)
	ctx := context.Background()
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "e2e", Name: "E2E", Namespace: "crew-e2e", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	gl, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", URL: "https://gitlab.com/acme/sample",
		BaseURL: "https://gitlab.com", Target: "acme/sample", CrewID: crew.ID, Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	app, err := s.LinkApp(ctx, store.App{Name: "sample", OwnerID: "cara", RepositoryURL: "https://gitlab.com/acme/sample", CrewID: crew.ID}, gl.ID)
	if err != nil {
		t.Fatal(err)
	}
	own, err := ParseRepoRules([]byte(repoRules), "e2e")
	if err != nil {
		t.Fatal(err)
	}
	own.Origin = RepoRulesFile + "@abc12345"
	c.RepoRules = repoSource{rules: map[string]*Rules{app.ID: own}}

	decide := func(w WorkItem) store.RoutingDecision {
		t.Helper()
		if err := c.Handle(ctx, w); err != nil {
			t.Fatal(err)
		}
		items, _ := s.ListWorkItems(ctx, store.WorkItemFilter{}, store.Page{})
		for _, it := range items {
			if it.DedupeKey != w.DedupeKey {
				continue
			}
			if ds, _ := s.ListRoutingDecisions(ctx, store.RoutingFilter{WorkItemID: it.ID}, store.Page{}); len(ds) > 0 {
				return ds[0]
			}
		}
		t.Fatalf("no decision for %s", w.DedupeKey)
		return store.RoutingDecision{}
	}
	// The central rules send every pipeline to ci-watcher of platform. The
	// linked repository's file knows no failed pipelines, so its default
	// takes this one: the repository's rules won, not the central ones.
	linked := pipeline("51", "failed")
	linked.IntegrationID, linked.IntegrationGeneration, linked.Project = gl.ID, gl.Generation, "acme/sample"
	if d := decide(linked); d.Bot != "triage" || d.CrewID != "e2e" || d.Rule != "default" || d.RulesVersion != own.Version ||
		!strings.Contains(d.Reason, ".workbench/routing.yaml@abc12345") {
		t.Fatalf("a linked repository's item goes by its own file: %+v", d)
	}
	// The same event from a source with no repository goes by the fallback.
	if d := decide(pipeline("52", "failed")); d.Bot != "ci-watcher" || d.CrewID != "platform" || d.RulesVersion == own.Version ||
		strings.Contains(d.Reason, ".workbench") {
		t.Fatalf("the fallback still routes other sources: %+v", d)
	}
	// A repository with no file of its own (nil) goes by the fallback too.
	c.RepoRules = repoSource{}
	again := pipeline("53", "failed")
	again.IntegrationID, again.IntegrationGeneration, again.Project = gl.ID, gl.Generation, "acme/sample"
	// The central rules then choose platform's ci-watcher, but the item came
	// through e2e's integration, so it stays with e2e for a person (H4).
	if d := decide(again); d.Bot != "" || d.CrewID != crew.ID || d.Outcome != store.RouteUnrouted || d.Code != CodeOtherCrew {
		t.Fatalf("no repository file: %+v", d)
	}
	if len(st.Calls) != 2 {
		t.Fatalf("starts: %d", len(st.Calls))
	}
}
