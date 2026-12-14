package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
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

// Start, Assign and Ignore on one item, and bulk, through the API: crew
// members for one item, maintainers for bulk, platform engineers for both
// (ADR 0021 decision 7).
func TestWorkItemActions(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateBot(ctx, store.Bot{Name: "triage", CrewID: crew.ID, Goal: "triage", AgentRef: "crew-apps/triage", Status: store.BotActive,
		OwnerID: "bob"}); err != nil {
		t.Fatal(err)
	}
	ig, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", BaseURL: "https://gitlab.com", Target: "g/s",
		CrewID: crew.ID, Enabled: true, CreatedBy: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	starter := &ingest.FakeStarter{}
	consumer := &ingest.Consumer{Store: s, Starter: starter}
	srv.Ingest = consumer
	srv.WorkCrews = crewsOf{"alice": {crew.ID}, "bob": {crew.ID}}
	for i := 1; i <= 4; i++ {
		w := ingest.WorkItem{Source: ingest.SourceGitLab, Kind: ingest.KindIssue, State: "open", Project: "g/s", ExternalID: fmt.Sprintf("g/s#%d", i),
			DedupeKey: fmt.Sprintf("gi%d", i), Title: fmt.Sprintf("Issue %d", i), ReceivedAt: time.Now(), IntegrationID: ig.ID, IntegrationGeneration: 1}
		if err := consumer.Handle(ctx, w); err != nil {
			t.Fatal(err)
		}
	}

	*as = identity.Caller{ID: "alice", Name: "Alice", Groups: []string{"requesters"}}
	list, err := srv.ListWorkItems(ctx, &wb.ListWorkItemsRequest{IntegrationId: ig.ID})
	if err != nil || len(list.Items) != 4 || list.Items[0].IntegrationId != ig.ID {
		t.Fatalf("by integration: %v %v", list, err)
	}
	if other, _ := srv.ListWorkItems(ctx, &wb.ListWorkItemsRequest{IntegrationId: "int_other"}); len(other.Items) != 0 {
		t.Fatalf("other integration: %v", other.Items)
	}
	id := list.Items[3].Id
	got, _ := srv.GetWorkItem(ctx, &wb.GetWorkItemRequest{Id: id})
	if d := got.Decisions[0]; d.Code != ingest.CodeNoDefaultBot || !strings.Contains(d.Reason, "integration sample has no default bot") {
		t.Fatalf("why it waits: %+v", d)
	}

	// A member starts one item, and must name a bot: there is no default.
	if _, err := srv.StartWorkItem(ctx, &wb.StartWorkItemRequest{Id: id}); code(err) != codes.InvalidArgument {
		t.Fatalf("no bot: %v", err)
	}
	st, err := srv.StartWorkItem(ctx, &wb.StartWorkItemRequest{Id: id, Bot: "triage"})
	if err != nil || st.Item.Status != "started" || st.Item.DirectedBy.GetId() != "alice" {
		t.Fatalf("member start %v %v", st, err)
	}
	if _, err := srv.StartWorkItem(ctx, &wb.StartWorkItemRequest{Id: id, Bot: "triage"}); code(err) != codes.FailedPrecondition {
		t.Fatalf("second start: %v", err)
	}
	ign, err := srv.IgnoreWorkItem(ctx, &wb.IgnoreWorkItemRequest{Id: list.Items[2].Id, Reason: "not a bug"})
	if err != nil || ign.Item.Status != "ignored" {
		t.Fatalf("ignore %v %v", ign, err)
	}
	if un, err := srv.UndoIgnoreWorkItem(ctx, &wb.UndoIgnoreWorkItemRequest{Id: list.Items[2].Id}); err != nil || un.Item.Status != "unrouted" {
		t.Fatalf("undo %v %v", un, err)
	}
	if as, err := srv.AssignWorkItem(ctx, &wb.AssignWorkItemRequest{Id: list.Items[1].Id, Bot: "triage"}); err != nil || as.Item.Status != "routed" {
		t.Fatalf("assign %v %v", as, err)
	}
	// Bulk is for maintainers.
	if _, err := srv.StartWaitingWorkItems(ctx, &wb.StartWaitingWorkItemsRequest{IntegrationId: ig.ID, Bot: "triage"}); code(err) != codes.PermissionDenied {
		t.Fatalf("member bulk: %v", err)
	}

	// Outside the crew: nothing to act on.
	*as = identity.Caller{ID: "carol", Groups: []string{"requesters"}}
	if _, err := srv.StartWorkItem(ctx, &wb.StartWorkItemRequest{Id: list.Items[0].Id, Bot: "triage"}); code(err) != codes.NotFound {
		t.Fatalf("outsider start: %v", err)
	}
	if _, err := srv.BulkWorkItems(ctx, &wb.BulkWorkItemsRequest{Ids: []string{list.Items[0].Id}, Action: wb.WorkItemAction_WORK_ITEM_ACTION_IGNORE,
		Reason: "x"}); code(err) != codes.NotFound {
		t.Fatalf("outsider bulk: %v", err)
	}

	// The maintainer sees the count first, then confirms it.
	*as = identity.Caller{ID: "bob", Name: "Bob", Groups: []string{"requesters"}}
	pre, err := srv.StartWaitingWorkItems(ctx, &wb.StartWaitingWorkItemsRequest{IntegrationId: ig.ID, Bot: "triage"})
	if err != nil || pre.Count != 3 || pre.Applied {
		t.Fatalf("preview %v %v", pre, err)
	}
	if _, err := srv.StartWaitingWorkItems(ctx, &wb.StartWaitingWorkItemsRequest{IntegrationId: ig.ID, Bot: "triage", ConfirmCount: 9}); code(err) != codes.FailedPrecondition {
		t.Fatalf("stale count: %v", err)
	}
	done, err := srv.StartWaitingWorkItems(ctx, &wb.StartWaitingWorkItemsRequest{IntegrationId: ig.ID, Bot: "triage", ConfirmCount: 3})
	if err != nil || !done.Applied || done.Queued != 3 {
		t.Fatalf("start waiting %v %v", done, err)
	}
	if q, _ := srv.GetWorkItem(ctx, &wb.GetWorkItemRequest{Id: list.Items[0].Id}); !q.Item.StartQueued {
		t.Fatalf("not queued %v", q.Item)
	}
	if _, err := consumer.Dispatch(ctx); err != nil {
		t.Fatal(err)
	}
	if q, _ := srv.GetWorkItem(ctx, &wb.GetWorkItemRequest{Id: list.Items[0].Id}); q.Item.StartQueued || q.Item.Status != "started" {
		t.Fatalf("not started %v", q.Item)
	}

	// A platform engineer in no crew may act in bulk too.
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	b, err := srv.BulkWorkItems(ctx, &wb.BulkWorkItemsRequest{Ids: []string{list.Items[0].Id, list.Items[1].Id}, Action: wb.WorkItemAction_WORK_ITEM_ACTION_IGNORE,
		Reason: "x", ConfirmCount: 2})
	if err != nil || !b.Applied || b.Count != 2 || len(b.Problems) != 2 {
		t.Fatalf("platform bulk (both started, so neither can be ignored) %v %v", b, err)
	}
	if _, err := srv.BulkWorkItems(ctx, &wb.BulkWorkItemsRequest{Ids: []string{list.Items[0].Id}}); code(err) != codes.InvalidArgument {
		t.Fatalf("no action: %v", err)
	}
	for _, m := range []string{"StartWorkItem", "AssignWorkItem", "IgnoreWorkItem", "UndoIgnoreWorkItem", "BulkWorkItems", "StartWaitingWorkItems"} {
		if p := MethodPolicies()["/workbench.v1.WorkItemService/"+m]; p == "" {
			t.Fatalf("%s has no policy", m)
		}
	}
}
