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

// A dry run says where one item would go now, rule by rule, with the bot's
// target, and records nothing; someone who cannot see the item gets none
// (P5.5).
func TestDryRunRouting(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "platform", Name: "Platform", Namespace: "crew-platform", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateBot(ctx, store.Bot{Name: "ci-watcher", DisplayName: "CI watcher", CrewID: crew.ID, Goal: "g", AgentRef: "crew-platform/ci-watcher",
		Status: store.BotActive, OwnerID: "bob", Autonomy: "draft", MaxRunsPerMergeRequest: 2}); err != nil {
		t.Fatal(err)
	}
	rules, err := ingest.ParseRules([]byte(routingTestRules))
	if err != nil {
		t.Fatal(err)
	}
	crews := &crewIDs{s}
	consumer := &ingest.Consumer{Store: s, Starter: &ingest.FakeStarter{}, Crews: crews}
	consumer.SetRules(rules)
	item, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "pipeline", State: "failed", ExternalID: "99", DedupeKey: "p99",
		ThreadKey: "gitlab:ref:7:main", Project: "apps/sample", CrewID: crew.ID, ReplyTo: map[string]string{"project": "7"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	if _, err := srv.DryRunRouting(ctx, &wb.DryRunRoutingRequest{WorkItemId: item.ID}); code(err) != codes.FailedPrecondition {
		t.Fatalf("without intake: %v", err)
	}
	srv.Ingest = consumer
	got, err := srv.DryRunRouting(ctx, &wb.DryRunRoutingRequest{WorkItemId: item.ID})
	if err != nil {
		t.Fatal(err)
	}
	d := got.Decision
	if d.Outcome != store.RouteRouted || d.Bot != "ci-watcher" || d.CrewId != crew.ID || d.Rule != "failed-pipelines" || d.Id != "" || d.DecidedAt != nil {
		t.Fatalf("decision %v", d)
	}
	if got.Target == nil || !got.Target.Found || got.Target.MaxRunsPerMergeRequest != 2 || got.RulesVersion != rules.Version ||
		got.RulesFile != ingest.CentralRulesFile || got.FileRule != "failed-pipelines" || got.BuiltIn != "" {
		t.Fatalf("target %v, file %q %q, built-in %q", got.Target, got.RulesFile, got.FileRule, got.BuiltIn)
	}
	if len(got.RuleChecks) != 3 || got.RuleChecks[0].Matches || !got.RuleChecks[1].Chosen || got.RuleChecks[2].Matches {
		t.Fatalf("checks %v", got.RuleChecks)
	}
	if got.Last != nil || got.SameAsLast {
		t.Fatalf("never routed, yet last %v", got.Last)
	}
	if ds, _ := s.ListRoutingDecisions(ctx, store.RoutingFilter{WorkItemID: item.ID}, store.Page{Size: 10}); len(ds) != 0 {
		t.Fatalf("a dry run recorded %v", ds)
	}
	*as = identity.Caller{ID: "carol", Groups: []string{"requesters"}}
	if _, err := srv.DryRunRouting(ctx, &wb.DryRunRoutingRequest{WorkItemId: item.ID}); code(err) != codes.NotFound && code(err) != codes.PermissionDenied {
		t.Fatalf("outsider: %v", err)
	}
}

// crewIDs resolves a crew slug or ID as crew.Service does.
type crewIDs struct{ s *store.Store }

func (c *crewIDs) CrewID(ctx context.Context, ref string) (string, error) {
	if cr, err := c.s.GetCrew(ctx, ref); err == nil {
		return cr.ID, nil
	}
	cr, err := c.s.GetCrewBySlug(ctx, ref)
	return cr.ID, err
}
