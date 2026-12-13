package store_test

import (
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

// An issue shows the merge request its bot opened on bot/<bot>/<issue>-…,
// a merge request's pipeline shows its merge request, the draft state is
// the newest merge request event's, and the CI watcher's runs on the merge
// request are counted against its limit (P1.21).
func TestMergeRequestsFor(t *testing.T) {
	s := testdb.New(t)
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateCrew(ctx, store.Crew{Slug: "other", Name: "Other", Namespace: "crew-other", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	watcher, err := s.CreateBot(ctx, store.Bot{Name: "ci-watcher", DisplayName: "CI watcher", CrewID: crew.ID, Goal: "g",
		AgentRef: "crew-apps/ci-watcher", Status: store.BotActive, OwnerID: "bob", MaxRunsPerMergeRequest: 2})
	if err != nil {
		t.Fatal(err)
	}
	impl, err := s.CreateBot(ctx, store.Bot{Name: "implementer", CrewID: crew.ID, Goal: "g", AgentRef: "crew-apps/implementer",
		Status: store.BotActive, OwnerID: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	receive := func(w store.WorkItem) store.WorkItem {
		t.Helper()
		at = at.Add(time.Minute)
		w.ReceivedAt, w.Source = at, "gitlab"
		if w.CrewID == "" {
			w.CrewID = crew.ID
		}
		got, _, err := s.ReceiveWorkItem(ctx, w, nil)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	mr := "gitlab:mr:7:3"
	issue := receive(store.WorkItem{Kind: "issue", ExternalID: "g/s#21", DedupeKey: "gitlab:issue:7:21:open", ThreadKey: "gitlab:issue:7:21",
		Title: "#21: Fix the date", ReplyTo: map[string]string{"project": "7", "issue": "21"}})
	lonely := receive(store.WorkItem{Kind: "issue", ExternalID: "g/s#22", DedupeKey: "gitlab:issue:7:22:open", ThreadKey: "gitlab:issue:7:22",
		ReplyTo: map[string]string{"project": "7", "issue": "22"}})
	opened := receive(store.WorkItem{Kind: "merge_request", State: "open", ExternalID: "g/s!3", DedupeKey: mr + ":open", ThreadKey: mr,
		Title: "Draft: Fix the date", Project: "g/s", Links: []string{"https://gitlab.example/g/s/-/merge_requests/3"},
		ReplyTo: map[string]string{"project": "7", "mergeRequest": "3", "originIssue": "21", "branchBot": "implementer",
			"mergeRequestState": "opened", "draft": "true"}})
	pipeline := receive(store.WorkItem{Kind: "pipeline", State: "failed", ExternalID: "99", DedupeKey: "gitlab:pipeline:7:99:failed", ThreadKey: mr,
		Project: "g/s", Links: []string{"https://gitlab.example/g/s/-/pipelines/99", "https://gitlab.example/g/s/-/merge_requests/3"},
		ReplyTo: map[string]string{"project": "7", "mergeRequest": "3", "originIssue": "21", "branchBot": "implementer"}})
	// Another crew's merge request for the same issue number is not ours.
	receive(store.WorkItem{Kind: "merge_request", ExternalID: "g/s!4", DedupeKey: "gitlab:mr:7:4:open", ThreadKey: "gitlab:mr:7:4",
		CrewID: other.ID, Title: "Other", ReplyTo: map[string]string{"project": "7", "mergeRequest": "4", "originIssue": "21"}})

	run := func(b store.Bot, ref string) store.BotRun {
		t.Helper()
		r, err := s.StartBotRun(ctx, store.BotRun{BotID: b.ID, Trigger: store.RunWorkItem, TriggerRef: ref, SessionID: "s"})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := run(watcher, mr)
	if _, err := s.FinishBotRun(ctx, first.ID, store.RunSucceeded, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	run(watcher, mr)
	// A run that never started does not count, nor a bot without a limit.
	failed := run(watcher, mr)
	if _, err := s.FinishBotRun(ctx, failed.ID, store.RunFailed, store.RunStartFailed+"no agent", time.Now()); err != nil {
		t.Fatal(err)
	}
	run(impl, mr)

	items := []store.WorkItem{issue, lonely, opened, pipeline}
	got, err := s.MergeRequestsFor(ctx, items, []string{crew.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[lonely.ID]; ok {
		t.Fatalf("an issue without a merge request: %+v", got[lonely.ID])
	}
	for _, it := range []store.WorkItem{issue, opened, pipeline} {
		f, ok := got[it.ID]
		if !ok {
			t.Fatalf("%s %s: no merge request", it.Kind, it.ID)
		}
		if f.ThreadKey != mr || f.IID != 3 || f.Reference != "g/s!3" || f.URL != "https://gitlab.example/g/s/-/merge_requests/3" ||
			!f.Draft || f.State != "opened" || f.Title != "Draft: Fix the date" || f.BranchBot != "implementer" {
			t.Fatalf("%s: %+v", it.Kind, f)
		}
		if len(f.Runs) != 1 || f.Runs[0] != (store.MergeRequestRuns{Bot: "ci-watcher", BotDisplayName: "CI watcher", Used: 2, Limit: 2, Running: true}) {
			t.Fatalf("%s runs: %+v", it.Kind, f.Runs)
		}
	}

	// Marked ready: the newest merge request event says so.
	receive(store.WorkItem{Kind: "merge_request", State: "update", ExternalID: "g/s!3", DedupeKey: mr + ":update", ThreadKey: mr,
		Title: "Fix the date", Project: "g/s", Links: []string{"https://gitlab.example/g/s/-/merge_requests/3"},
		ReplyTo: map[string]string{"project": "7", "mergeRequest": "3", "originIssue": "21", "mergeRequestState": "opened", "draft": "false"}})
	// Events from before the draft flag was recorded: the title tells.
	old := "gitlab:mr:7:5"
	oldItem := receive(store.WorkItem{Kind: "merge_request", ExternalID: "g/s!5", DedupeKey: old + ":open", ThreadKey: old, Title: "WIP: old one",
		ReplyTo: map[string]string{"project": "7", "mergeRequest": "5"}})
	got, err = s.MergeRequestsFor(ctx, append(items, oldItem), nil)
	if err != nil {
		t.Fatal(err)
	}
	if f := got[issue.ID]; f.Draft || f.Title != "Fix the date" {
		t.Fatalf("ready: %+v", f)
	}
	if f := got[oldItem.ID]; !f.Draft {
		t.Fatalf("a WIP title: %+v", f)
	}

	// A reader of the other crew only sees nothing of ours (they would not
	// see the items either).
	if got, err := s.MergeRequestsFor(ctx, items, []string{other.ID}); err != nil || len(got) != 0 {
		t.Fatalf("other crew's reader: %+v %v", got, err)
	}
}
