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
