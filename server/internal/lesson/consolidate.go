package lesson

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// SystemActor is the principal consolidation acts as in the audit trail.
const SystemActor = "workbench-lessons"

// Relation is how two lessons relate, as the summarizer judges it.
type Relation string

const (
	Duplicate Relation = "duplicate"
	Conflict  Relation = "conflict"
	Unrelated Relation = "unrelated"
)

// Verdict is the summarizer's judgement on a pair of lessons.
type Verdict struct {
	Relation Relation
	// Merged is one rule saying what both duplicates say.
	Merged string
	Reason string
}

// Summarizer is the cheap model consolidation asks. The real one calls the
// model gateway; tests use a fake.
type Summarizer interface {
	Compare(ctx context.Context, a, b string) (Verdict, error)
	// DraftSkill writes a SKILL.md bundle teaching a recurring lesson.
	DraftSkill(ctx context.Context, l store.Lesson) (string, error)
}

// SkillDraft is a skill proposed to the Library for review.
type SkillDraft struct {
	Name        string
	Description string
	// Body is the full SKILL.md, front matter included.
	Body string
	// Scope and ScopeID are the lesson's: a skill drafted from a personal
	// lesson must stay that person's unless they share it.
	Scope       string
	ScopeID     string
	LessonID    string
	Sessions    int
	SubmittedBy string
}

// LibrarySubmitter submits a drafted skill for review. The Library
// workstream implements it. It must never publish directly: a draft goes
// through the Library's review like any other submission.
type LibrarySubmitter interface {
	SubmitSkill(ctx context.Context, d SkillDraft) (ref string, err error)
}

// Consolidator merges near-duplicate lessons, flags contradictions and
// submits recurring lessons to the Library as drafted skills, on a schedule.
type Consolidator struct {
	Service *Service
	// Summarizer is optional; without one nothing is merged or flagged, and
	// skills are drafted from a template.
	Summarizer Summarizer
	// Library is optional; without one candidates are only listed.
	Library  LibrarySubmitter
	Interval time.Duration
	// Similarity is the cosine similarity above which two lessons are
	// compared. Zero means 0.85.
	Similarity float64
	// MaxComparisons bounds model calls per run. Zero means 50.
	MaxComparisons int
}

// Report says what one run did.
type Report struct {
	Embedded, Compared, Merged, Conflicts, Submitted int
}

// Start implements controller-runtime's Runnable.
func (c *Consolidator) Start(ctx context.Context) error {
	interval := c.Interval
	if interval <= 0 {
		interval = time.Hour
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		r, err := c.RunOnce(ctx)
		if err != nil {
			c.Service.log().ErrorContext(ctx, "consolidate lessons", "error", err)
			continue
		}
		c.Service.log().InfoContext(ctx, "consolidated lessons", "embedded", r.Embedded, "compared", r.Compared, "merged", r.Merged,
			"conflicts", r.Conflicts, "submitted", r.Submitted)
	}
}

// NeedLeaderElection keeps one consolidator across replicas.
func (c *Consolidator) NeedLeaderElection() bool { return true }

var system = Actor{ID: SystemActor, PersonID: SystemActor, Surface: "system"}

// RunOnce does one consolidation pass.
func (c *Consolidator) RunOnce(ctx context.Context) (Report, error) {
	var r Report
	if err := c.backfill(ctx, &r); err != nil {
		return r, err
	}
	if c.Summarizer != nil {
		if err := c.consolidate(ctx, &r); err != nil {
			return r, err
		}
	}
	if c.Library != nil {
		if err := c.promote(ctx, &r); err != nil {
			return r, err
		}
	}
	return r, nil
}

// backfill embeds lessons written while the embedder was down or before it
// was configured, or by a different model.
func (c *Consolidator) backfill(ctx context.Context, r *Report) error {
	e := c.Service.Embedder
	if e == nil {
		return nil
	}
	list, err := c.Service.Store.LessonsWithoutEmbedding(ctx, e.Model(), 100)
	if err != nil || len(list) == 0 {
		return err
	}
	texts := make([]string, len(list))
	for i, l := range list {
		texts[i] = l.Text
	}
	vecs, err := e.Embed(ctx, texts)
	if err != nil {
		c.Service.log().WarnContext(ctx, "embed lessons", "error", err)
		return nil
	}
	for i, l := range list {
		if i < len(vecs) && len(vecs[i]) > 0 {
			if err := c.Service.Store.SetLessonEmbedding(ctx, l.ID, vecs[i], e.Model()); err != nil {
				return err
			}
			r.Embedded++
		}
	}
	return nil
}

type pair struct {
	a, b store.Lesson
	sim  float64
}

// consolidate compares similar lessons within each scope. Lessons are never
// compared across scopes: merging a personal lesson with a crew's would
// move it into the crew.
func (c *Consolidator) consolidate(ctx context.Context, r *Report) error {
	groups, err := c.Service.Store.LessonScopeGroups(ctx)
	if err != nil {
		return err
	}
	budget := c.MaxComparisons
	if budget <= 0 {
		budget = 50
	}
	threshold := c.Similarity
	if threshold <= 0 {
		threshold = 0.85
	}
	for _, g := range groups {
		list, err := c.Service.Store.ListLessons(ctx, store.LessonFilter{Unrestricted: true, Scope: g.Scope, ScopeID: g.ID,
			Statuses: []string{store.LessonProposed, store.LessonActive}, WithEmbedding: true}, store.Page{Size: 200})
		if err != nil {
			return err
		}
		var pairs []pair
		for i := range list {
			for j := i + 1; j < len(list); j++ {
				a, b := list[i], list[j]
				if flagged(a, b.ID) {
					continue
				}
				sim, limit := similarity(a, b), threshold
				if len(a.Embedding) == 0 || len(b.Embedding) == 0 || a.EmbeddingModel != b.EmbeddingModel {
					limit = 0.6
				}
				if sim >= limit {
					pairs = append(pairs, pair{a, b, sim})
				}
			}
		}
		sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].sim > pairs[j].sim })
		gone := map[string]bool{}
		for _, p := range pairs {
			if budget == 0 {
				return nil
			}
			if gone[p.a.ID] || gone[p.b.ID] {
				continue
			}
			budget--
			r.Compared++
			v, err := c.Summarizer.Compare(ctx, p.a.Text, p.b.Text)
			if err != nil {
				c.Service.log().WarnContext(ctx, "compare lessons", "a", p.a.ID, "b", p.b.ID, "error", err)
				continue
			}
			switch v.Relation {
			case Duplicate:
				keep, drop := survivor(p.a, p.b)
				if err := c.merge(ctx, keep, drop, v); err != nil {
					return err
				}
				gone[drop.ID] = true
				r.Merged++
			case Conflict:
				added, err := c.Service.Store.FlagLessonConflict(ctx, p.a.ID, p.b.ID, v.Reason)
				if err != nil {
					return err
				}
				if added {
					c.Service.record(ctx, system, EventConflictFlagged, p.a, "Lessons contradict each other: "+v.Reason,
						map[string]any{"other_lesson_id": p.b.ID, "reason": v.Reason})
					r.Conflicts++
				}
			}
		}
	}
	return nil
}

func flagged(l store.Lesson, other string) bool {
	return slices.ContainsFunc(l.Conflicts, func(c store.LessonConflict) bool { return c.LessonID == other })
}

// survivor picks which of two duplicates to keep: an active one over a
// proposal, then the one seen in more sessions, then the older.
func survivor(a, b store.Lesson) (keep, drop store.Lesson) {
	switch {
	case a.Status != b.Status:
		if a.Status == store.LessonActive {
			return a, b
		}
		return b, a
	case a.RecurrenceCount != b.RecurrenceCount:
		if a.RecurrenceCount > b.RecurrenceCount {
			return a, b
		}
		return b, a
	case b.CreatedAt.Before(a.CreatedAt):
		return b, a
	}
	return a, b
}

func (c *Consolidator) merge(ctx context.Context, keep, drop store.Lesson, v Verdict) error {
	text, err := validText(v.Merged)
	if err != nil {
		text = keep.Text
	}
	emb, model := c.Service.embed(ctx, text)
	merged, err := c.Service.Store.MergeLessons(ctx, keep.ID, drop.ID, text, emb, model)
	if err != nil {
		return err
	}
	c.Service.record(ctx, system, EventMerged, merged, "Duplicate lessons merged: "+merged.Text,
		map[string]any{"merged_lesson_id": drop.ID, "before": keep.Text, "merged_text": drop.Text, "after": merged.Text})
	return nil
}

// promote drafts a skill for each lesson that recurred often enough and
// submits it to the Library for review.
func (c *Consolidator) promote(ctx context.Context, r *Report) error {
	list, err := c.Service.Store.ListLessons(ctx, store.LessonFilter{Unrestricted: true, Statuses: []string{store.LessonActive},
		MinRecurrence: c.Service.PromoteThreshold(), NotPromoted: true}, store.Page{Size: 20})
	if err != nil {
		return err
	}
	for _, l := range list {
		body := ""
		if c.Summarizer != nil {
			if body, err = c.Summarizer.DraftSkill(ctx, l); err != nil {
				c.Service.log().WarnContext(ctx, "draft skill", "lesson", l.ID, "error", err)
				body = ""
			}
		}
		name := SkillName(l.Text)
		desc := skillDescription(l.Text)
		if !strings.HasPrefix(strings.TrimSpace(body), "---") {
			body = TemplateSkill(l, name, desc, body)
		}
		ref, err := c.Library.SubmitSkill(ctx, SkillDraft{Name: name, Description: desc, Body: body, Scope: l.Scope, ScopeID: l.ScopeID,
			LessonID: l.ID, Sessions: l.RecurrenceCount, SubmittedBy: SystemActor})
		if err != nil {
			c.Service.log().WarnContext(ctx, "submit drafted skill", "lesson", l.ID, "error", err)
			continue
		}
		if err := c.Service.Store.MarkLessonPromoted(ctx, l.ID, ref); err != nil {
			return err
		}
		c.Service.record(ctx, system, EventPromotionSubmitted, l, fmt.Sprintf("Skill %s drafted from a lesson seen in %d sessions, sent to the Library for review", name, l.RecurrenceCount),
			map[string]any{"library_ref": ref, "skill_name": name})
		r.Submitted++
	}
	return nil
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// SkillName derives a skill name from a lesson: lowercase words joined by
// dashes, at most six of them.
func SkillName(text string) string {
	words := strings.Fields(nonSlug.ReplaceAllString(strings.ToLower(text), " "))
	if len(words) > 6 {
		words = words[:6]
	}
	if len(words) == 0 {
		return "lesson"
	}
	return "lesson-" + strings.Join(words, "-")
}

func skillDescription(text string) string {
	d := strings.TrimSuffix(strings.TrimSpace(text), ".")
	if len(d) > 200 {
		d = d[:200]
	}
	return d + ". Learned from repeated corrections; use whenever this situation comes up."
}

// TemplateSkill writes a SKILL.md for a lesson without a model, optionally
// around a body a model wrote.
func TemplateSkill(l store.Lesson, name, desc, body string) string {
	if strings.TrimSpace(body) == "" {
		body = "## Rule\n\n" + l.Text + "\n"
	}
	return fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n# %s\n\n%s\n\nLearned from lesson %s (%s scope), which came up in %d sessions.\n",
		name, desc, strings.TrimPrefix(name, "lesson-"), strings.TrimSpace(body), l.ID, l.Scope, l.RecurrenceCount)
}

// similarity is cosine similarity when both lessons have embeddings from the
// same model, and word overlap otherwise.
func similarity(a, b store.Lesson) float64 {
	if len(a.Embedding) > 0 && len(a.Embedding) == len(b.Embedding) && a.EmbeddingModel == b.EmbeddingModel {
		return Cosine(a.Embedding, b.Embedding)
	}
	return jaccard(words(a.Text), words(b.Text))
}

// Cosine is the cosine similarity of two vectors of equal length.
func Cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(nonSlug.ReplaceAllString(strings.ToLower(s), " ")) {
		out[w] = true
	}
	return out
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	inter := 0
	for w := range a {
		if b[w] {
			inter++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}
