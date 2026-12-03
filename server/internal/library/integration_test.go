package library

import (
	"context"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/lesson"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// TestCrewsAndLessonsWired runs the Library against the crews service (a
// crew's namespace, GitOps path and members come from its record) and takes
// skills the lessons loop drafted, keeping each lesson's reach.
func TestCrewsAndLessonsWired(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_ = e.store.UpsertPerson(ctx, store.Person{ID: "alice", Groups: []string{"payments-eng"}})
	crews := &crew.Service{Store: e.store, Audit: &audit.Memory{}, Org: policy.Default("approvers")}
	cr, err := e.store.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: crew.Namespace("payments"), CreatedBy: "pat"},
		[]store.CrewMember{{Kind: store.CrewMemberGroup, Subject: "payments-eng", Role: store.CrewRoleMaint}})
	if err != nil {
		t.Fatal(err)
	}
	e.lib.Crews = DirectoryCrews{Records: crews, PathTemplate: "clusters/prod/crews/{crew}"}

	got, err := e.lib.Crews.Crew(ctx, cr.ID)
	if err != nil || got.ID != cr.ID || got.Namespace != "crew-payments" || got.GitOpsPath != "clusters/prod/crews/payments" {
		t.Fatalf("%v %+v", err, got)
	}
	if bySlug, err := e.lib.Crews.Crew(ctx, "payments"); err != nil || bySlug.ID != cr.ID {
		t.Fatalf("by slug: %v %+v", err, bySlug)
	}
	if _, err := e.lib.Crews.Crew(ctx, "nope"); err == nil {
		t.Fatal("unknown crew")
	}
	if !e.lib.Crews.IsMember(ctx, cr.ID, "alice") || e.lib.Crews.IsMember(ctx, cr.ID, "zed") {
		t.Fatal("membership comes from the crew")
	}

	var sub lesson.LibrarySubmitter = LessonSkills{Library: e.lib}
	submit := func(scope, scopeID, author string) (string, error) {
		l, err := e.store.CreateLesson(ctx, store.Lesson{Text: "Re-run flaky payment tests once before failing", Scope: scope, ScopeID: scopeID,
			Status: store.LessonActive, AuthorID: author})
		if err != nil {
			t.Fatal(err)
		}
		name := lesson.SkillName(l.Text)
		return sub.SubmitSkill(ctx, lesson.SkillDraft{Name: name, Description: "Flaky tests.", Body: lesson.TemplateSkill(l, name, "Flaky tests.", ""),
			Scope: l.Scope, ScopeID: l.ScopeID, LessonID: l.ID, Sessions: 3, SubmittedBy: lesson.SystemActor})
	}
	ref, err := submit(store.ScopeCrew, cr.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.store.GetLibraryVersion(ctx, ref)
	if err != nil || v.Status != store.LibraryDraft || v.AuthorID != lesson.SystemActor {
		t.Fatalf("a crew lesson becomes a crew draft, never a publish: %v %+v", err, v)
	}
	ent, _ := e.store.GetLibraryEntry(ctx, v.EntryID)
	if ent.Scope != string(ScopeCrew) || ent.ScopeID != cr.ID || ent.OwnerID != "alice" || ent.PromotedFromLessonID == "" {
		t.Fatalf("%+v", ent)
	}
	// The same skill name from another lesson is a new pre-release.
	ref2, err := submit(store.ScopeCrew, cr.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if v2, _ := e.store.GetLibraryVersion(ctx, ref2); v2.EntryID != v.EntryID || v2.Semver == v.Semver {
		t.Fatalf("%+v", v2)
	}
	ref3, err := submit(store.ScopePerson, "bob", "bob")
	if err != nil {
		t.Fatal(err)
	}
	v3, _ := e.store.GetLibraryVersion(ctx, ref3)
	if ent3, _ := e.store.GetLibraryEntry(ctx, v3.EntryID); ent3.Scope != string(ScopePersonal) || ent3.OwnerID != "bob" {
		t.Fatalf("a personal lesson stays personal: %+v", ent3)
	}
	if _, err := submit(store.ScopeCrew, cr.ID, "zed"); err == nil {
		t.Fatal("a crew draft needs an owner in the crew")
	}
}
