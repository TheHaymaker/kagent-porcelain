package lesson

import (
	"context"
	"errors"
	"fmt"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Crew conventions (P5.15). A crew member promotes a crew lesson (a review
// comment or Verifier note a bot wrote down) into the crew's conventions:
// the lesson becomes active, is marked as a convention, and the crew's
// conventions skill is drafted again in the Library with every rule in it.
// Bots follow conventions the way they follow any active crew lesson,
// through memory_recall; the skill is the same rules as one reviewed
// document.

// Audit event types for conventions.
const (
	EventConventionPromoted = "lesson.convention_promoted"
	EventConventionsDrafted = "lesson.conventions_drafted"
)

// ConventionsSkill names a crew's conventions skill in the Library.
type ConventionsSkill struct {
	// Name is the skill's name, <crew slug>-conventions.
	Name string
	// EntryID and VersionID are empty until the skill was first drafted.
	EntryID   string
	VersionID string
}

// ConventionsPublisher keeps a crew's conventions skill in the Library. The
// Library implements it. It only ever drafts a version: publishing goes
// through the Library's review like any other skill.
type ConventionsPublisher interface {
	// PublishConventions drafts the skill from the crew's rules, on behalf
	// of ownerID, a crew member. Drafting the same rules again changes
	// nothing and returns the version already there.
	PublishConventions(ctx context.Context, crewID, ownerID string, rules []store.Lesson) (ConventionsSkill, error)
	// ConventionsSkill finds the skill without changing it.
	ConventionsSkill(ctx context.Context, crewID string) (ConventionsSkill, error)
}

// Convention is a crew lesson with what the Lessons screen shows about it.
type Convention struct {
	Lesson store.Lesson
	// AppliedMergeRequests counts the merge requests whose bots recalled it.
	AppliedMergeRequests int
	// Source is the work item the lesson was learned on, if it was learned
	// in a bot's session on one; SourceMergeRequest is that item's merge
	// request, if it has one.
	Source             *store.WorkItem
	SourceMergeRequest *store.MergeRequestFacts
}

// CrewConventions is a crew's conventions and what could join them.
type CrewConventions struct {
	Skill ConventionsSkill
	// Active are the crew's conventions, newest promotion first.
	Active []Convention
	// Suggested are the crew's proposed and active lessons that are not
	// conventions yet.
	Suggested []Convention
}

// personOnly refuses agents: promoting and reviewing shared rules is a person's.
func personOnly(a Actor) error {
	if a.agent() {
		return fmt.Errorf("%w: a person reviews shared lessons", ErrPermission)
	}
	return nil
}

// PromoteToConventions makes a crew lesson one of the crew's conventions,
// putting it into use first if it was only proposed, and drafts the crew's
// conventions skill again. It reports false, having changed nothing, when
// the lesson already was a convention.
func (s *Service) PromoteToConventions(ctx context.Context, a Actor, id string) (store.Lesson, bool, error) {
	if err := personOnly(a); err != nil {
		return store.Lesson{}, false, err
	}
	l, err := s.Get(ctx, a, id)
	if err != nil {
		return l, false, err
	}
	if l.Scope != store.ScopeCrew {
		return l, false, fmt.Errorf("%w: only a crew's lessons become its conventions; share this one with a crew first", ErrInvalid)
	}
	if err := s.canEdit(ctx, a, l); err != nil {
		return l, false, err
	}
	if l.Convention() && l.Status == store.LessonActive {
		return l, false, nil
	}
	switch l.Status {
	case store.LessonRetired:
		return l, false, fmt.Errorf("%w: lesson %s is retired; put it back into use first", store.ErrConflict, id)
	case store.LessonProposed:
		if l, err = s.Activate(ctx, a, id); err != nil {
			return l, false, err
		}
	}
	l, changed, err := s.Store.MarkLessonConvention(ctx, id, a.PersonID)
	if err != nil || !changed {
		return l, false, err
	}
	s.record(ctx, a, EventConventionPromoted, l, "Promoted to crew conventions: "+l.Text, nil)
	if ref := s.draftConventions(ctx, a, l.ScopeID, l); ref != "" {
		l.ConventionsRef = ref
	}
	return l, true, nil
}

// draftConventions drafts the crew's conventions skill from its current
// rules and returns the version's ID. A failure is logged, not returned:
// the rules already apply through recall, and the next change drafts again.
func (s *Service) draftConventions(ctx context.Context, a Actor, crewID string, about store.Lesson) string {
	if s.Conventions == nil {
		return ""
	}
	rules, err := s.Store.ListConventions(ctx, crewID)
	if err == nil {
		var skill ConventionsSkill
		if skill, err = s.Conventions.PublishConventions(ctx, crewID, a.PersonID, rules); err == nil {
			if skill.VersionID == about.ConventionsRef && about.ConventionsRef != "" {
				return skill.VersionID
			}
			if err = s.Store.SetConventionsRef(ctx, crewID, skill.VersionID); err == nil {
				s.record(ctx, a, EventConventionsDrafted, about, fmt.Sprintf("Drafted skill %s with %d rules, for review in the Library", skill.Name, len(rules)),
					map[string]any{"skill_name": skill.Name, "library_entry_id": skill.EntryID, "library_version_id": skill.VersionID, "rules": len(rules)})
				return skill.VersionID
			}
		}
	}
	s.log().WarnContext(ctx, "draft crew conventions", "crew", crewID, "error", err)
	return ""
}

// CrewConventions lists a crew's conventions and suggestions for a member.
func (s *Service) CrewConventions(ctx context.Context, a Actor, crewID string) (CrewConventions, error) {
	var out CrewConventions
	if crewID == "" {
		return out, fmt.Errorf("%w: name the crew", ErrInvalid)
	}
	if !a.Platform && !a.Auditor {
		if err := s.member(ctx, a, crewID); err != nil {
			return out, err
		}
	}
	if s.Conventions != nil {
		skill, err := s.Conventions.ConventionsSkill(ctx, crewID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return out, err
		}
		out.Skill = skill
	}
	active, err := s.Store.ListConventions(ctx, crewID)
	if err != nil {
		return out, err
	}
	live, err := s.Store.ListLessons(ctx, store.LessonFilter{Unrestricted: true, Scope: store.ScopeCrew, ScopeID: crewID,
		Statuses: []string{store.LessonProposed, store.LessonActive}}, store.Page{Size: 200})
	if err != nil {
		return out, err
	}
	var suggested []store.Lesson
	for _, l := range live {
		if !l.Convention() && l.MergedInto == "" {
			suggested = append(suggested, l)
		}
	}
	ids := make([]string, len(active))
	for i, l := range active {
		ids[i] = l.ID
	}
	applied, err := s.Store.LessonAppliedMergeRequests(ctx, ids)
	if err != nil {
		return out, err
	}
	sources, mrs, err := s.sources(ctx, append(append([]store.Lesson{}, active...), suggested...), crewID)
	if err != nil {
		return out, err
	}
	conv := func(l store.Lesson) Convention {
		c := Convention{Lesson: l, AppliedMergeRequests: applied[l.ID]}
		if w, ok := sources[l.SourceSessionID]; ok {
			c.Source = &w
			if mr, ok := mrs[w.ID]; ok {
				c.SourceMergeRequest = &mr
			}
		}
		return c
	}
	for _, l := range active {
		out.Active = append(out.Active, conv(l))
	}
	for _, l := range suggested {
		out.Suggested = append(out.Suggested, conv(l))
	}
	return out, nil
}

// sources finds the work item each lesson was learned on, by the session it
// was learned in, and those items' merge requests. Only the crew's own
// items are returned.
func (s *Service) sources(ctx context.Context, lessons []store.Lesson, crewID string) (map[string]store.WorkItem, map[string]store.MergeRequestFacts, error) {
	bySession := map[string]store.WorkItem{}
	var items []store.WorkItem
	for _, l := range lessons {
		if l.SourceSessionID == "" {
			continue
		}
		if _, seen := bySession[l.SourceSessionID]; seen {
			continue
		}
		w, err := s.Store.WorkItemForSession(ctx, l.SourceSessionID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && w.CrewID != crewID) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		bySession[l.SourceSessionID] = w
		items = append(items, w)
	}
	mrs, err := s.Store.MergeRequestsFor(ctx, items, []string{crewID})
	return bySession, mrs, err
}

// RecordApplied notes that the session's bot recalled these lessons while
// working on a work item, so conventions can say how many merge requests
// they were applied in. Sessions that are not on a work item record nothing.
func (s *Service) RecordApplied(ctx context.Context, sessionID string, recalled []store.Lesson) {
	var ids []string
	for _, l := range recalled {
		if l.Convention() {
			ids = append(ids, l.ID)
		}
	}
	if len(ids) == 0 || sessionID == "" {
		return
	}
	w, err := s.Store.WorkItemForSession(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		return
	}
	if err == nil {
		err = s.Store.RecordLessonApplications(ctx, ids, w.ID, sessionID)
	}
	if err != nil {
		s.log().WarnContext(ctx, "record applied conventions", "session", sessionID, "error", err)
	}
}
