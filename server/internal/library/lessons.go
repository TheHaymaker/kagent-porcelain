package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/lesson"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// LessonSkills is the lessons loop's way into the Library
// (lesson.LibrarySubmitter): a skill drafted from a recurring lesson becomes
// a draft version, which its owner reviews and submits like any other. It
// never publishes.
type LessonSkills struct{ Library *Service }

var _ lesson.LibrarySubmitter = LessonSkills{}

// SubmitSkill implements lesson.LibrarySubmitter. The draft keeps the
// lesson's reach: a person's lesson becomes their personal draft, a crew's a
// crew draft, an organisation lesson an organisation draft (reviewed by the
// platform group). App and repository lessons have no Library scope, so
// they become a personal draft of the lesson's author, who may share it.
// The owner is the person the draft waits for.
func (l LessonSkills) SubmitSkill(ctx context.Context, d lesson.SkillDraft) (string, error) {
	src, err := l.Library.Store.GetLesson(ctx, d.LessonID)
	if err != nil {
		return "", fmt.Errorf("lesson %s: %w", d.LessonID, err)
	}
	draft := Draft{Kind: KindSkill, Name: d.Name, Description: d.Description, Scope: ScopePersonal, OwnerID: src.AuthorID,
		AuthorID: d.SubmittedBy, LessonID: d.LessonID, Files: map[string]string{"SKILL.md": d.Body}}
	switch d.Scope {
	case store.ScopePerson:
		draft.OwnerID = d.ScopeID
	case store.ScopeCrew:
		draft.Scope, draft.ScopeID = ScopeCrew, d.ScopeID
	case store.ScopeOrganisation:
		draft.Scope = ScopeOrganisation
	}
	if draft.OwnerID == "" {
		return "", fmt.Errorf("%w: lesson %s has no author to own its skill", ErrInvalid, d.LessonID)
	}
	if d.Description != "" {
		draft.Manifest, _ = json.Marshal(SkillManifest{Description: d.Description})
	}
	v, err := l.Library.Submit(ctx, draft)
	if errors.Is(err, store.ErrConflict) {
		// Another lesson drafted a skill of the same name first: versions
		// never change, so this one is a pre-release named after its lesson.
		draft.Semver = "0.1.0-" + strings.NewReplacer("_", "-", ".", "-").Replace(d.LessonID)
		v, err = l.Library.Submit(ctx, draft)
	}
	if err != nil {
		return "", err
	}
	return v.ID, nil
}

var _ lesson.ConventionsPublisher = LessonSkills{}

// conventionsName is the crew's conventions skill: <crew slug>-conventions.
func (l LessonSkills) conventionsName(ctx context.Context, crewID string) (string, store.Crew, error) {
	crew, err := l.Library.Store.GetCrew(ctx, crewID)
	if err != nil {
		return "", crew, fmt.Errorf("crew %s: %w", crewID, err)
	}
	name := crew.Slug + "-conventions"
	if len(name) > 63 {
		name = strings.TrimRight(crew.Slug[:63-len("-conventions")], "-") + "-conventions"
	}
	return name, crew, nil
}

// ConventionsSkill implements lesson.ConventionsPublisher.
func (l LessonSkills) ConventionsSkill(ctx context.Context, crewID string) (lesson.ConventionsSkill, error) {
	name, _, err := l.conventionsName(ctx, crewID)
	if err != nil {
		return lesson.ConventionsSkill{}, err
	}
	out := lesson.ConventionsSkill{Name: name}
	e, err := l.Library.Store.FindLibraryEntry(ctx, string(KindSkill), string(ScopeCrew), crewID, name)
	if errors.Is(err, store.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.EntryID = e.ID
	versions, err := l.Library.Store.ListLibraryVersions(ctx, e.ID)
	if v, ok := newestVersion(versions); ok {
		out.VersionID = v.ID
	}
	return out, err
}

func newestVersion(versions []store.LibraryVersion) (store.LibraryVersion, bool) {
	var newest store.LibraryVersion
	for _, v := range versions {
		if newest.ID == "" || v.CreatedAt.After(newest.CreatedAt) {
			newest = v
		}
	}
	return newest, newest.ID != ""
}

// ConventionsBody writes the conventions skill: one rule per line, oldest
// first, so a new rule is a one-line change between versions.
func ConventionsBody(name, crewName string, rules []store.Lesson) string {
	desc := fmt.Sprintf("Rules the %s crew promoted from review comments and Verifier notes. Follow them on every task for this crew.", crewName)
	var b strings.Builder
	// %q is a valid YAML double-quoted string for a one-line description.
	fmt.Fprintf(&b, "---\nname: %s\ndescription: %q\n---\n\n# %s conventions\n\n", name, strings.Join(strings.Fields(desc), " "), crewName)
	if len(rules) == 0 {
		b.WriteString("This crew has no conventions yet.\n")
		return b.String()
	}
	b.WriteString("Follow each rule unless the person you work for says otherwise.\n\n")
	for i := len(rules) - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "- %s\n", rules[i].Text)
	}
	return b.String()
}

// PublishConventions implements lesson.ConventionsPublisher: it drafts the
// crew's conventions skill as a new version, which the crew reviews and
// submits like any other; it never publishes. Rules that match the newest
// version draft nothing.
func (l LessonSkills) PublishConventions(ctx context.Context, crewID, ownerID string, rules []store.Lesson) (lesson.ConventionsSkill, error) {
	name, crew, err := l.conventionsName(ctx, crewID)
	if err != nil {
		return lesson.ConventionsSkill{}, err
	}
	out := lesson.ConventionsSkill{Name: name}
	body := ConventionsBody(name, crew.Name, rules)
	n := 1
	e, err := l.Library.Store.FindLibraryEntry(ctx, string(KindSkill), string(ScopeCrew), crewID, name)
	switch {
	case err == nil:
		out.EntryID = e.ID
		versions, err := l.Library.Store.ListLibraryVersions(ctx, e.ID)
		if err != nil {
			return out, err
		}
		if v, ok := newestVersion(versions); ok && v.Files["SKILL.md"] == body {
			out.VersionID = v.ID
			return out, nil
		}
		n = len(versions) + 1
	case !errors.Is(err, store.ErrNotFound):
		return out, err
	}
	desc := fmt.Sprintf("The %s crew's conventions, promoted from review comments and Verifier notes.", crew.Name)
	manifest, _ := json.Marshal(SkillManifest{Description: desc})
	draft := Draft{Kind: KindSkill, Name: name, Description: desc, Scope: ScopeCrew, ScopeID: crewID, OwnerID: ownerID, AuthorID: ownerID,
		Manifest: manifest, Files: map[string]string{"SKILL.md": body}}
	if len(rules) > 0 {
		// The entry records the first rule it was promoted from.
		draft.LessonID = rules[len(rules)-1].ID
	}
	var v store.LibraryVersion
	for range 20 {
		draft.Semver = fmt.Sprintf("0.%d.0", n)
		if v, err = l.Library.Submit(ctx, draft); !errors.Is(err, store.ErrConflict) {
			break
		}
		n++
	}
	if err != nil {
		return out, err
	}
	out.EntryID, out.VersionID = v.EntryID, v.ID
	return out, nil
}
