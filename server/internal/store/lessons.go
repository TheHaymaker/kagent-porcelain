package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Lesson scopes, from narrowest to widest.
const (
	ScopePerson       = "person"
	ScopeApp          = "app"
	ScopeRepository   = "repository"
	ScopeCrew         = "crew"
	ScopeOrganisation = "organisation"
)

// Lesson states.
const (
	LessonProposed = "proposed"
	LessonActive   = "active"
	LessonRetired  = "retired"
)

// Lesson is a short rule an agent learned, with where it applies and where
// it came from.
type Lesson struct {
	ID              string
	Text            string
	Scope           string
	ScopeID         string
	Status          string
	SourceSessionID string
	SourceEventID   string
	CorrectedBy     string
	AuthorID        string
	ActivatedBy     string
	RetiredReason   string
	MergedInto      string
	ExportedFrom    string
	RecurrenceCount int
	EmbeddingModel  string
	// Embedding is set on write; reads leave it empty unless asked for.
	Embedding    []float32
	PromotionRef string
	PromotedAt   time.Time
	// ConventionAt is when a crew member promoted the lesson into the
	// crew's conventions (zero when it is not one), ConventionBy who, and
	// ConventionsRef the Library version of the conventions skill drafted
	// with it.
	ConventionAt   time.Time
	ConventionBy   string
	ConventionsRef string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	// Score is the relevance a recall ranked the lesson by: cosine
	// similarity, or a text-search rank.
	Score float64
	// Conflicts lists lessons consolidation judged to contradict this one.
	Conflicts []LessonConflict
}

// LessonConflict names a contradicting lesson and why.
type LessonConflict struct {
	LessonID string
	Reason   string
}

const lessonColumns = `id, text, scope, scope_id, status, source_session_id, source_event_id, corrected_by, author_id, activated_by,
	retired_reason, COALESCE(merged_into, ''), exported_from, recurrence_count, embedding_model, promotion_ref, promoted_at, convention_at, convention_by, conventions_ref,
	created_at, updated_at`

func scanLesson(row pgx.Row, extra ...any) (Lesson, error) {
	var l Lesson
	var promoted, convention *time.Time
	dest := []any{&l.ID, &l.Text, &l.Scope, &l.ScopeID, &l.Status, &l.SourceSessionID, &l.SourceEventID, &l.CorrectedBy, &l.AuthorID,
		&l.ActivatedBy, &l.RetiredReason, &l.MergedInto, &l.ExportedFrom, &l.RecurrenceCount, &l.EmbeddingModel, &l.PromotionRef, &promoted,
		&convention, &l.ConventionBy, &l.ConventionsRef, &l.CreatedAt, &l.UpdatedAt}
	err := row.Scan(append(dest, extra...)...)
	if promoted != nil {
		l.PromotedAt = *promoted
	}
	if convention != nil {
		l.ConventionAt = *convention
	}
	return l, mapErr(err)
}

// vectorText renders an embedding in pgvector's text form. pgx does not
// know pgvector's type, so embeddings cross the wire as text.
func vectorText(v []float32) *string {
	if len(v) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteByte('[')
	for i, f := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(f), 'g', -1, 32))
	}
	b.WriteByte(']')
	s := b.String()
	return &s
}

func parseVector(s string) ([]float32, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	if s == "" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	out := make([]float32, len(parts))
	for i, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 32)
		if err != nil {
			return nil, fmt.Errorf("embedding: %w", err)
		}
		out[i] = float32(f)
	}
	return out, nil
}

// vectorSchemas caches, per pool, the schema pgvector is installed in. Its
// distance operator is not on Workbench's search path, so queries name it.
var vectorSchemas sync.Map

func (s *Store) vectorSchema(ctx context.Context) (string, error) {
	if v, ok := vectorSchemas.Load(s.pool); ok {
		return v.(string), nil
	}
	var schema string
	if err := s.pool.QueryRow(ctx, `SELECT n.nspname FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
		WHERE e.extname = 'vector'`).Scan(&schema); err != nil {
		return "", fmt.Errorf("find pgvector: %w", mapErr(err))
	}
	vectorSchemas.Store(s.pool, schema)
	return schema, nil
}

// CreateLesson inserts a lesson and, when it names a session, its first
// occurrence.
func (s *Store) CreateLesson(ctx context.Context, l Lesson) (Lesson, error) {
	if l.ID == "" {
		l.ID = NewID("lsn")
	}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		l, err = scanLesson(tx.QueryRow(ctx, `
			INSERT INTO lesson (id, text, scope, scope_id, status, source_session_id, source_event_id, corrected_by, author_id,
				activated_by, exported_from, embedding, embedding_model, embedding_dims)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
			RETURNING `+lessonColumns,
			l.ID, l.Text, l.Scope, l.ScopeID, l.Status, l.SourceSessionID, l.SourceEventID, l.CorrectedBy, l.AuthorID,
			l.ActivatedBy, l.ExportedFrom, vectorText(l.Embedding), l.EmbeddingModel, len(l.Embedding)))
		if err != nil {
			return err
		}
		if l.SourceSessionID != "" {
			_, err = tx.Exec(ctx, `INSERT INTO lesson_occurrence (lesson_id, session_id, event_id, person_id) VALUES ($1, $2, $3, $4)`,
				l.ID, l.SourceSessionID, l.SourceEventID, l.CorrectedBy)
		}
		return err
	})
	return l, mapErr(err)
}

// GetLesson reads a lesson with its open conflicts.
func (s *Store) GetLesson(ctx context.Context, id string) (Lesson, error) {
	l, err := scanLesson(s.pool.QueryRow(ctx, `SELECT `+lessonColumns+` FROM lesson WHERE id = $1`, id))
	if err != nil {
		return l, err
	}
	conflicts, err := s.lessonConflicts(ctx, []string{id})
	l.Conflicts = conflicts[id]
	return l, err
}

func (s *Store) lessonConflicts(ctx context.Context, ids []string) (map[string][]LessonConflict, error) {
	out := map[string][]LessonConflict{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT a_id, b_id, reason FROM lesson_conflict WHERE a_id = ANY($1) OR b_id = ANY($1) ORDER BY flagged_at`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a, b, reason string
		if err := rows.Scan(&a, &b, &reason); err != nil {
			return nil, err
		}
		out[a] = append(out[a], LessonConflict{LessonID: b, Reason: reason})
		out[b] = append(out[b], LessonConflict{LessonID: a, Reason: reason})
	}
	return out, rows.Err()
}

// LessonScope is one (scope, scope id) pair.
type LessonScope struct {
	Scope string
	ID    string
}

// LessonFilter narrows ListLessons. Scopes, when set, limits results to
// lessons in any of those scopes; an empty Scopes with Unrestricted false
// matches nothing, so a caller cannot list everything by forgetting it.
type LessonFilter struct {
	Scopes       []LessonScope
	Unrestricted bool
	Scope        string
	ScopeID      string
	Statuses     []string
	// MinRecurrence lists only lessons seen in at least this many sessions.
	MinRecurrence int
	// NotPromoted lists only lessons no skill draft was submitted for.
	NotPromoted bool
	// WithEmbedding reads each lesson's embedding too.
	WithEmbedding bool
}

func scopeArrays(scopes []LessonScope) ([]string, []string) {
	kinds, ids := make([]string, len(scopes)), make([]string, len(scopes))
	for i, sc := range scopes {
		kinds[i], ids[i] = sc.Scope, sc.ID
	}
	return kinds, ids
}

// ListLessons lists lessons, most recurrent and most recent first.
func (s *Store) ListLessons(ctx context.Context, f LessonFilter, page Page) ([]Lesson, error) {
	if !f.Unrestricted && len(f.Scopes) == 0 {
		return nil, nil
	}
	kinds, ids := scopeArrays(f.Scopes)
	statuses := append([]string{}, f.Statuses...)
	cols := lessonColumns
	if f.WithEmbedding {
		cols += `, COALESCE(embedding::text, '')`
	}
	rows, err := s.pool.Query(ctx, `SELECT `+cols+` FROM lesson
		WHERE ($1 OR (scope, scope_id) IN (SELECT * FROM unnest($2::text[], $3::text[])))
		  AND ($4 = '' OR scope = $4) AND ($5 = '' OR scope_id = $5)
		  AND (cardinality($6::text[]) = 0 OR status = ANY($6))
		  AND recurrence_count >= $7 AND (NOT $8 OR promotion_ref = '')
		ORDER BY recurrence_count DESC, updated_at DESC, id LIMIT $9 OFFSET $10`,
		f.Unrestricted, kinds, ids, f.Scope, f.ScopeID, statuses, f.MinRecurrence, f.NotPromoted, page.limit(), page.Offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Lesson
	for rows.Next() {
		var emb string
		var extra []any
		if f.WithEmbedding {
			extra = append(extra, &emb)
		}
		l, err := scanLesson(rows, extra...)
		if err != nil {
			return nil, err
		}
		if l.Embedding, err = parseVector(emb); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return s.withConflicts(ctx, out)
}

func (s *Store) withConflicts(ctx context.Context, list []Lesson) ([]Lesson, error) {
	ids := make([]string, len(list))
	for i, l := range list {
		ids[i] = l.ID
	}
	conflicts, err := s.lessonConflicts(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Conflicts = conflicts[list[i].ID]
	}
	return list, nil
}

// RecallQuery asks for the active lessons in some scopes, most relevant first.
type RecallQuery struct {
	Scopes []LessonScope
	// Text is what the agent is about to do. Used for text search when
	// there is no embedding.
	Text string
	// Embedding, with its model, ranks by cosine similarity. Lessons with no
	// embedding from that model follow, ranked by text search.
	Embedding      []float32
	EmbeddingModel string
	Limit          int
}

// RecallLessons returns active lessons in the given scopes, ranked by
// similarity to the query.
func (s *Store) RecallLessons(ctx context.Context, q RecallQuery) ([]Lesson, error) {
	if len(q.Scopes) == 0 {
		return nil, nil
	}
	limit := q.Limit
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	kinds, ids := scopeArrays(q.Scopes)
	// The text query ORs the words, so a lesson matching any of them ranks.
	textRank := `ts_rank(to_tsvector('english', text), COALESCE(NULLIF(replace(plainto_tsquery('english', $3)::text, ' & ', ' | '), ''), 'x')::tsquery)`
	similarity := `NULL::float8`
	args := []any{kinds, ids, q.Text, limit}
	if len(q.Embedding) > 0 && q.EmbeddingModel != "" {
		schema, err := s.vectorSchema(ctx)
		if err != nil {
			return nil, err
		}
		vec := pgx.Identifier{schema, "vector"}.Sanitize()
		op := "OPERATOR(" + pgx.Identifier{schema}.Sanitize() + ".<=>)"
		similarity = `CASE WHEN embedding_model = $5 AND embedding_dims = $6 AND embedding IS NOT NULL
			THEN 1 - (embedding ` + op + ` ($7::text)::` + vec + `) END`
		args = append(args, q.EmbeddingModel, len(q.Embedding), *vectorText(q.Embedding))
	}
	// Similarity is compared to 4 decimal places: pgvector computes it in
	// float32, whose last bits can differ between machines, and a near-tie
	// should be decided by the text match rather than by rounding noise.
	rows, err := s.pool.Query(ctx, `SELECT `+lessonColumns+`, COALESCE(sim, rank) FROM (
			SELECT *, `+similarity+` AS sim, `+textRank+` AS rank FROM lesson
			WHERE status = 'active' AND (scope, scope_id) IN (SELECT * FROM unnest($1::text[], $2::text[]))
		) l
		ORDER BY sim IS NULL, round(sim::numeric, 4) DESC, rank DESC, recurrence_count DESC, updated_at DESC LIMIT $4`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Lesson
	for rows.Next() {
		var score float64
		l, err := scanLesson(rows, &score)
		if err != nil {
			return nil, err
		}
		l.Score = score
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return s.withConflicts(ctx, out)
}

// UpdateLessonText changes a lesson's text and embedding.
func (s *Store) UpdateLessonText(ctx context.Context, id, text string, embedding []float32, model string) (Lesson, error) {
	return scanLesson(s.pool.QueryRow(ctx, `UPDATE lesson SET text = $2, embedding = $3, embedding_model = $4, embedding_dims = $5, updated_at = now()
		WHERE id = $1 RETURNING `+lessonColumns, id, text, vectorText(embedding), model, len(embedding)))
}

// SetLessonEmbedding stores an embedding computed after the fact.
func (s *Store) SetLessonEmbedding(ctx context.Context, id string, embedding []float32, model string) error {
	_, err := s.pool.Exec(ctx, `UPDATE lesson SET embedding = $2, embedding_model = $3, embedding_dims = $4 WHERE id = $1`,
		id, vectorText(embedding), model, len(embedding))
	return err
}

// SetLessonStatus moves a lesson to status, but only from one of from, so
// two people acting at once cannot both win.
func (s *Store) SetLessonStatus(ctx context.Context, id, status, actor, reason string, from ...string) (Lesson, error) {
	l, err := scanLesson(s.pool.QueryRow(ctx, `UPDATE lesson SET status = $2,
			activated_by = CASE WHEN $2 = 'active' THEN $3 ELSE activated_by END,
			retired_reason = CASE WHEN $2 = 'retired' THEN $4 ELSE '' END,
			updated_at = now()
		WHERE id = $1 AND status = ANY($5) RETURNING `+lessonColumns, id, status, actor, reason, from))
	if errors.Is(err, ErrNotFound) {
		if _, gerr := s.GetLesson(ctx, id); gerr == nil {
			return l, fmt.Errorf("%w: lesson %s is not %s", ErrConflict, id, strings.Join(from, " or "))
		}
	}
	return l, err
}

// FindLessonByText returns a live (proposed or active) lesson in a scope
// whose text matches after normalising case and spacing.
func (s *Store) FindLessonByText(ctx context.Context, scope, scopeID, text string) (Lesson, error) {
	return scanLesson(s.pool.QueryRow(ctx, `SELECT `+lessonColumns+` FROM lesson
		WHERE scope = $1 AND scope_id = $2 AND status <> 'retired'
		  AND lower(regexp_replace(trim(text), '\s+', ' ', 'g')) = lower(regexp_replace(trim($3), '\s+', ' ', 'g'))
		ORDER BY created_at LIMIT 1`, scope, scopeID, text))
}

// AddLessonOccurrence records that a lesson came up again in a session. It
// reports whether the session was new to the lesson; a repeat in the same
// session does not count as recurrence.
func (s *Store) AddLessonOccurrence(ctx context.Context, lessonID, sessionID, eventID, personID string) (Lesson, bool, error) {
	var added bool
	var l Lesson
	err := s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO lesson_occurrence (lesson_id, session_id, event_id, person_id) VALUES ($1, $2, $3, $4)
			ON CONFLICT DO NOTHING`, lessonID, sessionID, eventID, personID)
		if err != nil {
			return err
		}
		added = tag.RowsAffected() == 1
		l, err = scanLesson(tx.QueryRow(ctx, `UPDATE lesson SET
				recurrence_count = GREATEST(1, (SELECT count(*) FROM lesson_occurrence WHERE lesson_id = $1)),
				updated_at = CASE WHEN $2 THEN now() ELSE updated_at END
			WHERE id = $1 RETURNING `+lessonColumns, lessonID, added))
		return err
	})
	return l, added, mapErr(err)
}

// MergeLessons folds from into into: into takes the merged text and from's
// sessions, and from is retired, pointing at into.
func (s *Store) MergeLessons(ctx context.Context, intoID, fromID, text string, embedding []float32, model string) (Lesson, error) {
	var l Lesson
	err := s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE lesson SET status = 'retired', merged_into = $2, retired_reason = 'merged into ' || $2, updated_at = now()
			WHERE id = $1 AND status <> 'retired'`, fromID, intoID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: lesson %s is already retired", ErrConflict, fromID)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO lesson_occurrence (lesson_id, session_id, event_id, person_id, at)
			SELECT $1, session_id, event_id, person_id, at FROM lesson_occurrence WHERE lesson_id = $2 ON CONFLICT DO NOTHING`, intoID, fromID); err != nil {
			return err
		}
		l, err = scanLesson(tx.QueryRow(ctx, `UPDATE lesson SET text = $2, embedding = $3, embedding_model = $4, embedding_dims = $5,
				recurrence_count = GREATEST(recurrence_count, (SELECT count(*) FROM lesson_occurrence WHERE lesson_id = $1)),
				updated_at = now()
			WHERE id = $1 AND status <> 'retired' RETURNING `+lessonColumns, intoID, text, vectorText(embedding), model, len(embedding)))
		return err
	})
	return l, mapErr(err)
}

// FlagLessonConflict records that two lessons contradict each other. It
// reports whether the pair was new.
func (s *Store) FlagLessonConflict(ctx context.Context, a, b, reason string) (bool, error) {
	if b < a {
		a, b = b, a
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO lesson_conflict (a_id, b_id, reason) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, a, b, reason)
	if err != nil {
		return false, mapErr(err)
	}
	return tag.RowsAffected() == 1, nil
}

// LessonScopeGroups lists the scopes that hold at least two live lessons,
// which is where consolidation has work.
func (s *Store) LessonScopeGroups(ctx context.Context) ([]LessonScope, error) {
	rows, err := s.pool.Query(ctx, `SELECT scope, scope_id FROM lesson WHERE status <> 'retired'
		GROUP BY scope, scope_id HAVING count(*) > 1 ORDER BY scope, scope_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LessonScope
	for rows.Next() {
		var sc LessonScope
		if err := rows.Scan(&sc.Scope, &sc.ID); err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// LessonsWithoutEmbedding lists live lessons that have no embedding from model.
func (s *Store) LessonsWithoutEmbedding(ctx context.Context, model string, limit int) ([]Lesson, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+lessonColumns+` FROM lesson
		WHERE status <> 'retired' AND (embedding IS NULL OR embedding_model <> $1) ORDER BY created_at LIMIT $2`, model, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Lesson
	for rows.Next() {
		l, err := scanLesson(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// MarkLessonPromoted records the Library entry a drafted skill became.
func (s *Store) MarkLessonPromoted(ctx context.Context, id, ref string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE lesson SET promotion_ref = $2, promoted_at = now(), updated_at = now() WHERE id = $1 AND promotion_ref = ''`, id, ref)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: lesson %s was already promoted", ErrConflict, id)
	}
	return nil
}

// Convention reports whether the lesson is one of its crew's conventions.
func (l Lesson) Convention() bool { return !l.ConventionAt.IsZero() }

// MarkLessonConvention makes an active crew lesson one of the crew's
// conventions. It reports false, changing nothing, when it already was one.
func (s *Store) MarkLessonConvention(ctx context.Context, id, by string) (Lesson, bool, error) {
	l, err := scanLesson(s.pool.QueryRow(ctx, `UPDATE lesson SET convention_at = now(), convention_by = $2, updated_at = now()
		WHERE id = $1 AND scope = 'crew' AND status = 'active' AND convention_at IS NULL RETURNING `+lessonColumns, id, by))
	if errors.Is(err, ErrNotFound) {
		l, err = s.GetLesson(ctx, id)
		if err == nil && !l.Convention() {
			err = fmt.Errorf("%w: lesson %s is not an active crew lesson", ErrConflict, id)
		}
		return l, false, err
	}
	return l, err == nil, err
}

// ListConventions lists a crew's conventions: its active lessons that were
// promoted, newest promotion first.
func (s *Store) ListConventions(ctx context.Context, crewID string) ([]Lesson, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+lessonColumns+` FROM lesson
		WHERE scope = 'crew' AND scope_id = $1 AND status = 'active' AND convention_at IS NOT NULL
		ORDER BY convention_at DESC, id`, crewID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Lesson
	for rows.Next() {
		l, err := scanLesson(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// SetConventionsRef records the Library version the crew's conventions
// skill was drafted as, on every convention it holds.
func (s *Store) SetConventionsRef(ctx context.Context, crewID, ref string) error {
	_, err := s.pool.Exec(ctx, `UPDATE lesson SET conventions_ref = $2
		WHERE scope = 'crew' AND scope_id = $1 AND status = 'active' AND convention_at IS NOT NULL`, crewID, ref)
	return err
}

// RecordLessonApplications records that a bot working on a work item
// recalled these lessons. Only conventions are recorded, once per item.
func (s *Store) RecordLessonApplications(ctx context.Context, lessonIDs []string, workItemID, sessionID string) error {
	if len(lessonIDs) == 0 || workItemID == "" {
		return nil
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO lesson_application (lesson_id, work_item_id, session_id)
		SELECT id, $2, $3 FROM lesson WHERE id = ANY($1) AND convention_at IS NOT NULL
		ON CONFLICT DO NOTHING`, lessonIDs, workItemID, sessionID)
	return err
}

// LessonAppliedMergeRequests counts, per lesson, the distinct merge
// requests among the work items it was recalled for: an item's own merge
// request, or the one a bot opened for its issue.
func (s *Store) LessonAppliedMergeRequests(ctx context.Context, lessonIDs []string) (map[string]int, error) {
	out := map[string]int{}
	if len(lessonIDs) == 0 {
		return out, nil
	}
	byItem := map[string][]string{}
	var itemIDs []string
	rows, err := s.pool.Query(ctx, `SELECT lesson_id, work_item_id FROM lesson_application WHERE lesson_id = ANY($1)`, lessonIDs)
	if err != nil {
		return nil, err
	}
	var lessonID, itemID string
	if _, err := pgx.ForEachRow(rows, []any{&lessonID, &itemID}, func() error {
		if _, seen := byItem[itemID]; !seen {
			itemIDs = append(itemIDs, itemID)
		}
		byItem[itemID] = append(byItem[itemID], lessonID)
		return nil
	}); err != nil {
		return nil, err
	}
	if len(itemIDs) == 0 {
		return out, nil
	}
	itemRows, err := s.pool.Query(ctx, `SELECT `+workItemColumns+` FROM work_item WHERE id = ANY($1)`, itemIDs)
	if err != nil {
		return nil, err
	}
	defer itemRows.Close()
	var items []WorkItem
	for itemRows.Next() {
		w, err := scanWorkItem(itemRows)
		if err != nil {
			return nil, err
		}
		items = append(items, w)
	}
	if err := itemRows.Err(); err != nil {
		return nil, err
	}
	mrs, err := s.MergeRequestsFor(ctx, items, nil)
	if err != nil {
		return nil, err
	}
	seen := map[[2]string]bool{}
	for itemID, facts := range mrs {
		for _, lessonID := range byItem[itemID] {
			if k := [2]string{lessonID, facts.ThreadKey}; !seen[k] {
				seen[k] = true
				out[lessonID]++
			}
		}
	}
	return out, nil
}
