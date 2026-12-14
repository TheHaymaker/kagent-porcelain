package lesson

import (
	"context"
	"errors"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// fakeConventions records each draft of a crew's conventions skill.
type fakeConventions struct{ drafts [][]string }

func (f *fakeConventions) PublishConventions(_ context.Context, crewID, _ string, rules []store.Lesson) (ConventionsSkill, error) {
	var texts []string
	for _, r := range rules {
		texts = append(texts, r.Text)
	}
	f.drafts = append(f.drafts, texts)
	return ConventionsSkill{Name: crewID + "-conventions", EntryID: "lib_1", VersionID: "ver_" + string(rune('0'+len(f.drafts)))}, nil
}

func (f *fakeConventions) ConventionsSkill(_ context.Context, crewID string) (ConventionsSkill, error) {
	return ConventionsSkill{Name: crewID + "-conventions"}, nil
}

func TestPromoteToConventions(t *testing.T) {
	svc, rec := newService(t)
	conv := &fakeConventions{}
	svc.Conventions = conv
	ctx := context.Background()
	note, _, err := svc.Propose(ctx, agent("alice", "s1"), Proposal{Text: "Run the checks before marking a draft ready", Scope: "crew", ScopeID: "crew_x"})
	if err != nil {
		t.Fatal(err)
	}
	own, _, _ := svc.Propose(ctx, person("alice"), Proposal{Text: "Use UK dates", Scope: "person"})

	// Only a person in the crew promotes, and only a crew's lesson.
	if _, _, err := svc.PromoteToConventions(ctx, agent("alice", "s1"), note.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("agent promoting: %v", err)
	}
	if _, _, err := svc.PromoteToConventions(ctx, person("zed"), note.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("outsider promoting: %v", err)
	}
	if _, _, err := svc.PromoteToConventions(ctx, person("alice"), own.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("personal lesson: %v", err)
	}

	// Promoting a proposed note puts it into use and drafts the skill.
	l, promoted, err := svc.PromoteToConventions(ctx, person("bob"), note.ID)
	if err != nil || !promoted || l.Status != store.LessonActive || !l.Convention() || l.ConventionBy != "bob" || l.ConventionsRef != "ver_1" {
		t.Fatalf("promote: %v %v %+v", err, promoted, l)
	}
	if len(conv.drafts) != 1 || len(conv.drafts[0]) != 1 {
		t.Fatalf("drafts: %+v", conv.drafts)
	}

	// Promoting twice changes nothing: no new draft, no new audit event.
	events := len(rec.Events)
	again, promoted, err := svc.PromoteToConventions(ctx, person("alice"), note.ID)
	if err != nil || promoted || !again.ConventionAt.Equal(l.ConventionAt) || again.ConventionBy != "bob" {
		t.Fatalf("second promote: %v %v %+v", err, promoted, again)
	}
	if len(conv.drafts) != 1 || len(rec.Events) != events {
		t.Fatalf("second promote changed something: %d drafts, %d new events", len(conv.drafts), len(rec.Events)-events)
	}
	var kinds []string
	for _, e := range rec.Events {
		kinds = append(kinds, e.Type)
	}
	for _, want := range []string{EventActivated, EventConventionPromoted, EventConventionsDrafted} {
		n := 0
		for _, k := range kinds {
			if k == want {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("%s recorded %d times in %v", want, n, kinds)
		}
	}

	// The screen: one convention, and the crew's other lessons as suggestions.
	other, _, _ := svc.Propose(ctx, agent("bob", "s2"), Proposal{Text: "Keep each branch to one issue", Scope: "crew", ScopeID: "crew_x"})
	cc, err := svc.CrewConventions(ctx, person("alice"), "crew_x")
	if err != nil || cc.Skill.Name != "crew_x-conventions" || len(cc.Active) != 1 || cc.Active[0].Lesson.ID != note.ID ||
		len(cc.Suggested) != 1 || cc.Suggested[0].Lesson.ID != other.ID {
		t.Fatalf("conventions: %v %+v", err, cc)
	}
	if _, err := svc.CrewConventions(ctx, person("zed"), "crew_x"); !errors.Is(err, ErrPermission) {
		t.Fatalf("outsider listing: %v", err)
	}

	// Deleting the rule retires the lesson and drafts the skill without it;
	// putting it back into use brings it back.
	if _, err := svc.Retire(ctx, person("alice"), note.ID, "no longer true"); err != nil {
		t.Fatal(err)
	}
	if len(conv.drafts) != 2 || len(conv.drafts[1]) != 0 {
		t.Fatalf("drafts after delete: %+v", conv.drafts)
	}
	if cc, _ := svc.CrewConventions(ctx, person("alice"), "crew_x"); len(cc.Active) != 0 {
		t.Fatalf("still a convention: %+v", cc.Active)
	}
	if _, _, err := svc.PromoteToConventions(ctx, person("alice"), note.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("promoting a retired lesson: %v", err)
	}
	if _, err := svc.Activate(ctx, person("alice"), note.ID); err != nil {
		t.Fatal(err)
	}
	if len(conv.drafts) != 3 || len(conv.drafts[2]) != 1 {
		t.Fatalf("drafts after reactivating: %+v", conv.drafts)
	}
}

func TestConventionsAppliedInMergeRequests(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()
	receive := func(w store.WorkItem, session string) store.WorkItem {
		t.Helper()
		w.Source, w.CrewID = "gitlab", "crew_x"
		got, _, err := svc.Store.ReceiveWorkItem(ctx, w, nil)
		if err != nil {
			t.Fatal(err)
		}
		if session != "" {
			if got, err = svc.Store.UpdateWorkItem(ctx, got.ID, store.WorkItemUpdate{Status: "started", CrewID: "crew_x", SessionID: session}); err != nil {
				t.Fatal(err)
			}
		}
		return got
	}
	mr := "gitlab:mr:7:20"
	issue := receive(store.WorkItem{Kind: "issue", ExternalID: "g/s#19", DedupeKey: "gitlab:issue:7:19:open", ThreadKey: "gitlab:issue:7:19",
		Title: "#19: Sort order", ReplyTo: map[string]string{"project": "7", "issue": "19"}}, "s-impl")
	review := receive(store.WorkItem{Kind: "merge_request", State: "open", ExternalID: "g/s!20", DedupeKey: mr + ":open", ThreadKey: mr,
		Title: "Fix sort order", Project: "g/s", Links: []string{"https://gitlab.example/g/s/-/merge_requests/20"},
		ReplyTo: map[string]string{"project": "7", "mergeRequest": "20", "originIssue": "19", "branchBot": "implementer"}}, "s-review")
	receive(store.WorkItem{Kind: "issue", ExternalID: "g/s#30", DedupeKey: "gitlab:issue:7:30:open", ThreadKey: "gitlab:issue:7:30",
		ReplyTo: map[string]string{"project": "7", "issue": "30"}}, "s-no-mr")

	// The MR reviewer writes a note down in its session on the merge request.
	note, _, err := svc.Propose(ctx, agent("alice", "s-review"), Proposal{Text: "Keep sort order case-insensitive", Scope: "crew", ScopeID: "crew_x",
		SessionID: "s-review"})
	if err != nil {
		t.Fatal(err)
	}
	plain, _, _ := svc.Propose(ctx, agent("alice", "s-review"), Proposal{Text: "Prefer small commits", Scope: "crew", ScopeID: "crew_x"})
	if _, err := svc.Activate(ctx, person("alice"), plain.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.PromoteToConventions(ctx, person("alice"), note.ID); err != nil {
		t.Fatal(err)
	}

	// Bots recall it on the issue, on its merge request (the same merge
	// request, counted once), on an issue with no merge request, and in a
	// chat that is on no work item.
	for _, session := range []string{"s-impl", "s-review", "s-review", "s-no-mr", "s-chat"} {
		list, err := svc.Recall(ctx, agent("alice", session), RecallRequest{Query: "sorting", CrewIDs: []string{"crew_x"}})
		if err != nil || len(list) != 2 {
			t.Fatalf("recall in %s: %v %+v", session, err, list)
		}
		svc.RecordApplied(ctx, session, list)
	}
	cc, err := svc.CrewConventions(ctx, person("bob"), "crew_x")
	if err != nil || len(cc.Active) != 1 {
		t.Fatalf("conventions: %v %+v", err, cc)
	}
	c := cc.Active[0]
	if c.AppliedMergeRequests != 1 {
		t.Fatalf("applied in %d merge requests, want 1", c.AppliedMergeRequests)
	}
	if c.Source == nil || c.Source.ID != review.ID || c.SourceMergeRequest == nil || c.SourceMergeRequest.Reference != "g/s!20" {
		t.Fatalf("source: %+v %+v", c.Source, c.SourceMergeRequest)
	}
	// A lesson that is not a convention records nothing.
	if n, _ := svc.Store.LessonAppliedMergeRequests(ctx, []string{plain.ID}); n[plain.ID] != 0 {
		t.Fatalf("plain lesson applied: %v", n)
	}
	_ = issue
}
