package api

import (
	"context"
	"testing"
	"time"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The Inbox's list and an item's page carry the merge request: an issue's
// is the one its bot opened, with the draft state and the CI watcher's
// "Fix 1 of 2"; a member of another crew gets none of it (P1.21).
func TestWorkItemMergeRequest(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	watcher, err := s.CreateBot(ctx, store.Bot{Name: "ci-watcher", DisplayName: "CI watcher", CrewID: crew.ID, Goal: "g",
		AgentRef: "crew-apps/ci-watcher", Status: store.BotActive, OwnerID: "bob", MaxRunsPerMergeRequest: 2})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	issue, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "issue", ExternalID: "g/s#21", DedupeKey: "i21",
		ThreadKey: "gitlab:issue:7:21", CrewID: crew.ID, ReceivedAt: now.Add(-time.Hour), ReplyTo: map[string]string{"project": "7", "issue": "21"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mr := "gitlab:mr:7:3"
	if _, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "merge_request", ExternalID: "g/s!3", DedupeKey: "m3",
		ThreadKey: mr, CrewID: crew.ID, Title: "Draft: Fix it", Project: "g/s", Links: []string{"https://gitlab.example/g/s/-/merge_requests/3"},
		ReceivedAt: now, ReplyTo: map[string]string{"project": "7", "mergeRequest": "3", "originIssue": "21", "draft": "true",
			"mergeRequestState": "opened", "branchBot": "implementer"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartBotRun(ctx, store.BotRun{BotID: watcher.ID, Trigger: store.RunWorkItem, TriggerRef: mr, SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}

	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	srv.WorkCrews = crewsOf{"alice": {crew.ID}}
	want := func(where string, m *wb.WorkItemMergeRequest) {
		t.Helper()
		if m == nil || m.Url != "https://gitlab.example/g/s/-/merge_requests/3" || m.Reference != "g/s!3" || m.Iid != 3 || !m.Draft ||
			m.State != "opened" || m.BranchBot != "implementer" {
			t.Fatalf("%s: %v", where, m)
		}
		if len(m.Runs) != 1 || m.Runs[0].Bot != "ci-watcher" || m.Runs[0].BotDisplayName != "CI watcher" || m.Runs[0].Used != 1 ||
			m.Runs[0].Limit != 2 || !m.Runs[0].Running {
			t.Fatalf("%s runs: %v", where, m.Runs)
		}
	}
	list, err := srv.ListWorkItems(ctx, &wb.ListWorkItemsRequest{})
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("list: %v %v", list, err)
	}
	for _, it := range list.Items {
		want("list "+it.Kind, it.MergeRequest)
	}
	got, err := srv.GetWorkItem(ctx, &wb.GetWorkItemRequest{Id: issue.ID})
	if err != nil {
		t.Fatal(err)
	}
	want("get", got.Item.MergeRequest)

	// Platform engineers see it too; a member of no crew sees no items.
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	got, err = srv.GetWorkItem(ctx, &wb.GetWorkItemRequest{Id: issue.ID})
	if err != nil {
		t.Fatal(err)
	}
	want("platform", got.Item.MergeRequest)
	*as = identity.Caller{ID: "carol", Groups: []string{"requesters"}}
	if list, err := srv.ListWorkItems(ctx, &wb.ListWorkItemsRequest{}); err != nil || len(list.Items) != 0 {
		t.Fatalf("outsider: %v %v", list, err)
	}
}
