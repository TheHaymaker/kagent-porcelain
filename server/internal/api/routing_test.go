package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const routingTestRules = `
rules:
  - name: quiet-pipelines
    match: {source: gitlab, kind: pipeline, state: [success, canceled]}
    action: ignore
  - name: failed-pipelines
    match: {source: gitlab, kind: pipeline, state: failed, project: "apps/*"}
    bot: ci-watcher
    crew: platform
  - name: new-tickets
    match: {source: jira, project: OPS}
    bot: triage
    crew: nowhere
`

// The Routing page reads the rules as the file has them, with what each
// bot may do and which rules can match an integration; replaying an
// integration's items is for platform engineers (P5.5).
func TestRoutingRules(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	got, err := srv.GetRoutingRules(ctx, &wb.GetRoutingRulesRequest{})
	if err != nil || got.Configured || len(got.Rules) != 0 || len(got.BuiltIn) == 0 || got.File != ingest.CentralRulesFile {
		t.Fatalf("without ingestion: %v %v", got, err)
	}

	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "platform", Name: "Platform", Namespace: "crew-platform", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateBot(ctx, store.Bot{Name: "ci-watcher", DisplayName: "CI watcher", CrewID: crew.ID, Goal: "g", AgentRef: "crew-platform/ci-watcher",
		Status: store.BotActive, OwnerID: "bob", Autonomy: "draft", MaxRunsPerMergeRequest: 2}); err != nil {
		t.Fatal(err)
	}
	ig, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", BaseURL: "https://gitlab.com",
		Target: "apps/sample", CrewID: crew.ID, Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	rules, err := ingest.ParseRules([]byte(routingTestRules))
	if err != nil {
		t.Fatal(err)
	}
	consumer := &ingest.Consumer{Store: s, Starter: &ingest.FakeStarter{}}
	consumer.SetRules(rules)
	srv.Ingest = consumer
	srv.Integrations = &integration.Service{Store: s, Audit: srv.Audit}

	got, err = srv.GetRoutingRules(ctx, &wb.GetRoutingRulesRequest{})
	if err != nil || !got.Configured || got.Version != rules.Version || len(got.Rules) != 3 || got.Default.GetAction() != "unrouted" {
		t.Fatalf("rules: %v %v", got, err)
	}
	quiet, failed, tickets := got.Rules[0], got.Rules[1], got.Rules[2]
	if quiet.Action != "ignore" || quiet.Target != nil || len(quiet.Match) != 3 || quiet.Match[2].Field != "state" || len(quiet.Match[2].Values) != 2 {
		t.Fatalf("ignore rule: %v", quiet)
	}
	if tg := failed.Target; failed.Action != "route" || !tg.GetFound() || tg.CrewId != crew.ID || tg.BotDisplayName != "CI watcher" ||
		tg.MaxRunsPerMergeRequest != 2 || tg.Autonomy != "draft" || tg.Status != store.BotActive {
		t.Fatalf("route rule: %v", failed)
	}
	if tickets.Target == nil || tickets.Target.Found {
		t.Fatalf("a crew that does not exist: %v", tickets)
	}
	if failed.MayApply || tickets.MayApply {
		t.Fatalf("may apply without an integration: %v", got.Rules)
	}

	// For the GitLab integration: its pipelines rules apply, Jira's does not.
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	got, err = srv.GetRoutingRules(ctx, &wb.GetRoutingRulesRequest{IntegrationId: ig.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Rules[0].MayApply || !got.Rules[1].MayApply || got.Rules[2].MayApply || !got.Default.MayApply {
		t.Fatalf("for the integration: %v", got.Rules)
	}

	// Replay: count first, platform engineers only.
	r, err := srv.ReplayIntegrationItems(ctx, &wb.ReplayIntegrationItemsRequest{IntegrationId: ig.ID})
	if err != nil || r.Count != 0 || r.Applied {
		t.Fatalf("replay preview: %v %v", r, err)
	}
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := srv.ReplayIntegrationItems(ctx, &wb.ReplayIntegrationItemsRequest{IntegrationId: ig.ID}); code(err) != codes.PermissionDenied {
		t.Fatalf("member replay: %v", err)
	}
	if _, err := srv.GetRoutingRules(ctx, &wb.GetRoutingRulesRequest{IntegrationId: ig.ID}); code(err) != codes.NotFound && code(err) != codes.PermissionDenied {
		t.Fatalf("an integration alice may not see: %v", err)
	}
}
