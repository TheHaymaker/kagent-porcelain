package api

import (
	"context"
	"slices"
	"testing"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// GetBot computes where a bot takes work from: the integrations it is the
// default bot of and the routing rules that name it (decision 16).
func TestBotTakesWorkFrom(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	c, err := s.CreateCrew(ctx, store.Crew{Slug: "e2e", Name: "E2E", Namespace: "crew-e2e", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := ingest.ParseRules([]byte(`rules:
  - {name: new-tickets, match: {kind: issue}, bot: triage, crew: e2e}
  - {name: pipelines, match: {kind: pipeline}, bot: ci-watcher, crew: e2e}
  - {name: other-crew, match: {kind: alert}, bot: triage, crew: payments}
default: {action: route, bot: triage, crew: ` + c.ID + `}
`))
	if err != nil {
		t.Fatal(err)
	}
	srv.Bots = &bot.Service{Store: s, Audit: srv.Audit, Approvals: srv.Approvals, Rules: func() *ingest.Rules { return rules }}
	b, err := srv.CreateBot(ctx, &wb.CreateBotRequest{CrewId: c.ID, Name: "triage", Spec: &wb.BotSpec{Goal: "g", Agent: "crew-e2e/triage"}})
	if err != nil {
		t.Fatal(err)
	}
	ig, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "workbench-sample", URL: "https://gitlab.com/a/b", BaseURL: "https://gitlab.com", Target: "a/b",
		CrewID: c.ID, DefaultBot: "triage", Enabled: true, Status: store.IntegrationWaiting, WebhookMode: store.WebhookManual, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationJira, Name: "ops", URL: "https://x.atlassian.net/browse/OPS", BaseURL: "https://x.atlassian.net", Target: "OPS",
		CrewID: c.ID, DefaultBot: "implementer", Enabled: true, Status: store.IntegrationWaiting, WebhookMode: store.WebhookManual, CreatedBy: "pat"}); err != nil {
		t.Fatal(err)
	}
	got, err := srv.GetBot(ctx, &wb.GetBotRequest{Id: b.GetBot().GetId()})
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, w := range got.GetTakesWorkFrom() {
		seen = append(seen, w.GetKind()+":"+w.GetId())
	}
	want := []string{"integration:" + ig.ID, "rule:new-tickets", "default_rule:default"}
	if !slices.Equal(seen, want) {
		t.Fatalf("takes work from %v, want %v", seen, want)
	}
}

// The templates are the seeds, with the tools each autonomy level needs.
func TestListBotTemplates(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	srv.Bots = &bot.Service{Store: s, Audit: srv.Audit, Approvals: srv.Approvals}
	res, err := srv.ListBotTemplates(ctx, &wb.ListBotTemplatesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var impl *wb.BotTemplate
	for _, tpl := range res.GetTemplates() {
		if tpl.GetName() == "implementer" {
			impl = tpl
		}
	}
	if impl == nil || impl.GetSpec().GetAutonomy() != "draft" || impl.GetSpec().GetAgent() != "crew-pilot/implementer" || len(impl.GetSpec().GetToolGrants()) == 0 ||
		len(impl.GetSpec().GetTriggers()) != 0 ||
		res.GetToolAutonomy()["gitlab_commit_files"] != "draft" {
		t.Fatalf("%v", res)
	}
}
