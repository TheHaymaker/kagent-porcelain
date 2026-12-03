package api

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
)

type crewsOf map[string][]string

func (c crewsOf) CrewsOf(_ context.Context, id string) ([]string, error) { return c[id], nil }

func TestWorkItemService(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	starter := &ingest.FakeStarter{}
	consumer := &ingest.Consumer{Store: s, Starter: starter}
	rules, err := ingest.ParseRules([]byte("rules: [{name: ci, match: {source: gitlab}, bot: ci-watcher, crew: platform}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	consumer.SetRules(rules)
	srv.Ingest = consumer
	for _, w := range []ingest.WorkItem{
		{Source: ingest.SourceGitLab, Kind: ingest.KindPipeline, State: "failed", ExternalID: "31", DedupeKey: "g31", Title: "Pipeline 31",
			Raw: []byte(`{"secret":"payload"}`), ReceivedAt: time.Now()},
		{Source: ingest.SourceJira, Kind: ingest.KindIssue, ExternalID: "OPS-1", DedupeKey: "j1", Title: "Ticket", DirectedBy: "alice", ReceivedAt: time.Now()},
	} {
		if err := consumer.Handle(ctx, w); err != nil {
			t.Fatal(err)
		}
	}

	// A requester outside the crew sees nothing; a member sees the crew's work.
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	list, err := srv.ListWorkItems(ctx, &wb.ListWorkItemsRequest{})
	if err != nil || len(list.Items) != 0 {
		t.Fatalf("outsider: %v %v", list, err)
	}
	srv.WorkCrews = crewsOf{"alice": {"platform"}}
	list, _ = srv.ListWorkItems(ctx, &wb.ListWorkItemsRequest{})
	if len(list.Items) != 1 || list.Items[0].Bot != "ci-watcher" || list.Items[0].Status != "started" {
		t.Fatalf("member: %v", list.Items)
	}
	id := list.Items[0].Id
	got, err := srv.GetWorkItem(ctx, &wb.GetWorkItemRequest{Id: id})
	if err != nil || len(got.Decisions) != 1 || got.Decisions[0].Rule != "ci" || got.RawPayload != "" {
		t.Fatalf("member get: %v %v", got, err)
	}
	if _, err := srv.ReplayWorkItem(ctx, &wb.ReplayWorkItemRequest{Id: id}); code(err) != codes.PermissionDenied {
		t.Fatalf("member replay: %v", err)
	}

	// Platform engineers see everything, the raw payload, and may replay.
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	list, _ = srv.ListWorkItems(ctx, &wb.ListWorkItemsRequest{})
	if len(list.Items) != 2 {
		t.Fatalf("platform: %d", len(list.Items))
	}
	unrouted, _ := srv.ListWorkItems(ctx, &wb.ListWorkItemsRequest{Status: "unrouted"})
	if len(unrouted.Items) != 1 || unrouted.Items[0].DirectedBy.GetId() != "alice" {
		t.Fatalf("unrouted %v", unrouted.Items)
	}
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := srv.GetWorkItem(ctx, &wb.GetWorkItemRequest{Id: unrouted.Items[0].Id}); code(err) != codes.NotFound {
		t.Fatalf("crewless item for a member: %v", err)
	}
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	got, _ = srv.GetWorkItem(ctx, &wb.GetWorkItemRequest{Id: id})
	if got.RawPayload != `{"secret": "payload"}` {
		t.Fatalf("raw %q", got.RawPayload)
	}
	rep, err := srv.ReplayWorkItem(ctx, &wb.ReplayWorkItemRequest{Id: id})
	if err != nil || rep.Item.SessionId == "" || len(starter.Calls) != 2 {
		t.Fatalf("replay %v %v", rep, err)
	}
	ds, _ := srv.ListRoutingDecisions(ctx, &wb.ListRoutingDecisionsRequest{WorkItemId: id})
	if len(ds.Decisions) != 2 || !ds.Decisions[0].Replay {
		t.Fatalf("decisions %v", ds.Decisions)
	}
	if _, err := srv.ReplayWorkItem(ctx, &wb.ReplayWorkItemRequest{Id: "wi_missing"}); code(err) != codes.NotFound {
		t.Fatalf("missing: %v", err)
	}
	if p := MethodPolicies()["/workbench.v1.WorkItemService/ReplayWorkItem"]; p == "" {
		t.Fatal("replay has no policy")
	}
}
