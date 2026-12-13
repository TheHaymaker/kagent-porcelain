package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestFleetGraph(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	apps, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	hr, err := s.CreateCrew(ctx, store.Crew{Slug: "hr", Name: "HR", Namespace: "crew-hr", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.WorkCrews = crewsOf{"alice": {apps.ID}}
	rules := &ingest.Rules{Rules: []ingest.Rule{
		{Name: "pipelines", Match: ingest.Match{Source: ingest.Values{"gitlab"}, Kind: ingest.Values{"pipeline"}}, Bot: "implementer", Crew: "apps"},
		{Name: "jira-only", Match: ingest.Match{Source: ingest.Values{"jira"}}, Bot: "implementer", Crew: "apps"},
		{Name: "hr-alerts", Match: ingest.Match{Source: ingest.Values{"grafana"}}, Bot: "helper", Crew: hr.ID},
	}}
	srv.Bots = &bot.Service{Store: s, Audit: srv.Audit, Approvals: srv.Approvals, Rules: func() *ingest.Rules { return rules }}
	srv.DefaultBotModel = "gpt-default"

	for _, b := range []store.Bot{
		{Name: "triage", DisplayName: "Triage", CrewID: apps.ID, AgentRef: "crew-apps/triage", Status: store.BotActive, OwnerID: "bob", Handoff: true},
		{Name: "implementer", DisplayName: "Implementer", CrewID: apps.ID, AgentRef: "crew-apps/implementer", Status: store.BotActive, OwnerID: "bob",
			Autonomy: "draft", Model: "claude", ToolGrants: []store.ToolGrant{{Server: "gitlab-mcp", Tools: []string{"gitlab_create_mr"}}}},
		{Name: "old", CrewID: apps.ID, AgentRef: "crew-apps/old", Status: store.BotRetired, OwnerID: "bob"},
		{Name: "helper", CrewID: hr.ID, AgentRef: "crew-hr/helper", Status: store.BotActive, OwnerID: "carol"},
	} {
		if _, err := s.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetCrewToolGrants(ctx, apps.ID, "pat", []store.CrewToolGrant{{Server: "gitlab-mcp", Tool: "*"}}); err != nil {
		t.Fatal(err)
	}
	ig, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", BaseURL: "https://gitlab.com", Target: "g/s",
		CrewID: apps.ID, DefaultBot: "triage", Enabled: true, CreatedBy: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	hrIg, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGrafana, Name: "hr-grafana", CrewID: hr.ID, Enabled: true, CreatedBy: "carol"})
	if err != nil {
		t.Fatal(err)
	}

	n := 0
	item := func(igID, crewID, bot, status, rule string, at time.Time) store.WorkItem {
		t.Helper()
		n++
		w, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "issue", ExternalID: fmt.Sprint(n), DedupeKey: fmt.Sprint("k", n),
			Title: "x", CrewID: crewID, Bot: bot, Status: status, IntegrationID: igID, ReceivedAt: at}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if bot != "" || rule != "" {
			if _, err := s.AddRoutingDecision(ctx, store.RoutingDecision{WorkItemID: w.ID, Rule: rule, Outcome: store.RouteRouted, Bot: bot, CrewID: crewID}); err != nil {
				t.Fatal(err)
			}
		}
		return w
	}
	now := time.Now()
	handed := item(ig.ID, apps.ID, "triage", store.WorkStarted, "", now)
	item(ig.ID, apps.ID, "triage", store.WorkFailed, "", now)
	item(ig.ID, apps.ID, "", store.WorkUnrouted, "", now)
	item(ig.ID, apps.ID, "", store.WorkIgnored, "", now)
	item(ig.ID, apps.ID, "implementer", store.WorkRouted, "pipelines", now)
	item(ig.ID, apps.ID, "triage", store.WorkStarted, "", now.Add(-30*24*time.Hour))
	item(hrIg.ID, hr.ID, "helper", store.WorkStarted, "hr-alerts", now)
	// Triage hands the first item on to the Implementer.
	if _, err := s.AddRoutingDecision(ctx, store.RoutingDecision{WorkItemID: handed.ID, Rule: ingest.RuleHandoff + "triage", Outcome: store.RouteRouted,
		Bot: "implementer", CrewID: apps.ID}); err != nil {
		t.Fatal(err)
	}

	find := func(r *wb.GetFleetGraphResponse) (map[string]*wb.FleetNode, map[string]*wb.FleetEdge) {
		nodes, edges := map[string]*wb.FleetNode{}, map[string]*wb.FleetEdge{}
		for _, x := range r.GetNodes() {
			nodes[x.Id] = x
		}
		for _, e := range r.GetEdges() {
			if nodes[e.From] == nil || nodes[e.To] == nil {
				t.Fatalf("edge %s has an end not in the graph", e.Id)
			}
			edges[e.Id] = e
		}
		return nodes, edges
	}
	counts := func(c *wb.FleetCounts) [3]int32 { return [3]int32{c.GetRouted(), c.GetWaiting(), c.GetFailed()} }

	*as = identity.Caller{ID: "alice"}
	r, err := srv.GetFleetGraph(ctx, &wb.GetFleetGraphRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if r.WindowDays != 7 {
		t.Fatalf("a week by default: %d", r.WindowDays)
	}
	nodes, edges := find(r)
	for _, id := range []string{"crew:" + hr.ID, "source:" + hrIg.ID, "bot:" + hr.ID + "/helper", "rule:hr-alerts", "bot:" + apps.ID + "/old"} {
		if nodes[id] != nil {
			t.Fatalf("not hers to see, or retired: %s", id)
		}
	}
	src := nodes["source:"+ig.ID]
	if src == nil || src.CrewId != apps.ID || counts(src.Counts) != [3]int32{2, 1, 1} {
		t.Fatalf("the integration counts its week's items by status, ignored and older ones left out: %v", src)
	}
	impl := nodes["bot:"+apps.ID+"/implementer"]
	if impl == nil || impl.Autonomy != "draft" || impl.Model != "claude" || impl.Label != "Implementer" {
		t.Fatalf("bot node: %v", impl)
	}
	if tri := nodes["bot:"+apps.ID+"/triage"]; tri == nil || tri.Autonomy != "suggest" || tri.Model != "gpt-default" {
		t.Fatalf("defaults shown: %v", tri)
	}
	def := edges["route:source:"+ig.ID+"->bot:"+apps.ID+"/triage"]
	if def == nil || def.Label != "default bot" || counts(def.Counts) != [3]int32{1, 0, 1} {
		t.Fatalf("default bot route with counts: %v", def)
	}
	if e := edges["route:source:"+ig.ID+"->rule:pipelines"]; e == nil || counts(e.Counts) != [3]int32{1, 0, 0} {
		t.Fatalf("source to rule: %v", e)
	}
	if e := edges["route:rule:pipelines->bot:"+apps.ID+"/implementer"]; e == nil || counts(e.Counts) != [3]int32{1, 0, 0} {
		t.Fatalf("rule to bot: %v", e)
	}
	if edges["route:source:"+ig.ID+"->rule:jira-only"] != nil || nodes["rule:jira-only"] == nil {
		t.Fatalf("a Jira rule is drawn but takes nothing from GitLab")
	}
	if e := edges["handoff:bot:"+apps.ID+"/triage->bot:"+apps.ID+"/implementer"]; e == nil || e.Counts.Routed != 1 {
		t.Fatalf("handoff: %v", e)
	}
	if e := edges["tool_grant:bot:"+apps.ID+"/implementer->tool:gitlab-mcp"]; e == nil || e.Label != "gitlab_create_mr" {
		t.Fatalf("bot grant: %v", e)
	}
	if e := edges["tool_grant:crew:"+apps.ID+"->tool:gitlab-mcp"]; e == nil || e.Label != "all tools" {
		t.Fatalf("crew grant: %v", e)
	}
	if edges["write_back:bot:"+apps.ID+"/implementer->output:"+apps.ID+"/merge_requests"] == nil ||
		edges["write_back:bot:"+apps.ID+"/triage->output:"+apps.ID+"/merge_requests"] != nil {
		t.Fatalf("only draft and ready bots open merge requests")
	}

	// The counts match the Inbox for the same items.
	inbox, err := srv.ListWorkItems(ctx, &wb.ListWorkItemsRequest{IntegrationId: ig.ID, Status: store.WorkFailed})
	if err != nil {
		t.Fatal(err)
	}
	var recentFailed int32
	for _, it := range inbox.Items {
		if it.ReceivedAt.AsTime().After(now.Add(-7 * 24 * time.Hour)) {
			recentFailed++
		}
	}
	if recentFailed != src.Counts.Failed {
		t.Fatalf("failed: inbox %d, graph %d", recentFailed, src.Counts.Failed)
	}

	if _, err := srv.GetFleetGraph(ctx, &wb.GetFleetGraphRequest{CrewId: hr.ID}); code(err) != codes.PermissionDenied {
		t.Fatalf("another crew is refused: %v", err)
	}
	r, _ = srv.GetFleetGraph(ctx, &wb.GetFleetGraphRequest{WindowDays: 60})
	if _, edges = find(r); counts(edges["route:source:"+ig.ID+"->bot:"+apps.ID+"/triage"].Counts) != [3]int32{2, 0, 1} || r.WindowDays != 60 {
		t.Fatalf("a longer window counts older items")
	}

	*as = identity.Caller{ID: "bob"}
	if r, err := srv.GetFleetGraph(ctx, &wb.GetFleetGraphRequest{}); err != nil || len(r.Nodes) != 0 || len(r.Edges) != 0 {
		t.Fatalf("no crews, no graph: %v %v", r, err)
	}

	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	r, err = srv.GetFleetGraph(ctx, &wb.GetFleetGraphRequest{})
	if err != nil {
		t.Fatal(err)
	}
	nodes, edges = find(r)
	if nodes["crew:"+hr.ID] == nil || nodes["crew:"+apps.ID] == nil {
		t.Fatalf("a platform engineer sees every crew")
	}
	if e := edges["route:source:"+hrIg.ID+"->rule:hr-alerts"]; e == nil || counts(e.Counts) != [3]int32{1, 0, 0} {
		t.Fatalf("a rule naming its crew by ID: %v", e)
	}
	r, _ = srv.GetFleetGraph(ctx, &wb.GetFleetGraphRequest{CrewId: hr.ID})
	if nodes, _ = find(r); nodes["crew:"+apps.ID] != nil || nodes["crew:"+hr.ID] == nil {
		t.Fatalf("one crew asked for")
	}
}
