package store

import (
	"context"
	"fmt"
	"time"
)

// UsageRecord is one model call as the gateway reported it.
type UsageRecord struct {
	Time         time.Time
	PersonID     string
	SessionID    string
	AppID        string
	Model        string
	InputTokens  int64
	OutputTokens int64
	CostMicros   int64
	// RequestID makes a repeated report of the same call a no-op.
	RequestID string
	// CrewID and BotID attribute the call to a crew and its bot, from the
	// gateway's virtual key; the crew is then a budget holder for it (ADR
	// 0007). Empty for a person's own use.
	CrewID string
	BotID  string
	// Surface is where the call came from (web, chat, mcp, wb, bot,
	// webhook), as the gateway reported it; "" when it did not say.
	Surface string
}

// RecordUsage stores a usage record. A repeated request ID is ignored.
func (s *Store) RecordUsage(ctx context.Context, u UsageRecord) error {
	if u.Time.IsZero() {
		u.Time = s.now()
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO usage_record (time, person_id, session_id, app_id, model, input_tokens, output_tokens, cost_micros, request_id, crew_id, bot_id, surface)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) ON CONFLICT (request_id) WHERE request_id <> '' DO NOTHING`,
		u.Time, u.PersonID, u.SessionID, u.AppID, u.Model, u.InputTokens, u.OutputTokens, u.CostMicros, u.RequestID, u.CrewID, u.BotID, u.Surface)
	return mapErr(err)
}

// UsageLine is one row of a usage summary.
type UsageLine struct {
	Key          string
	InputTokens  int64
	OutputTokens int64
	CostMicros   int64
}

// UsageGroup is a grouping for SummariseUsage.
type UsageGroup string

const (
	ByPerson UsageGroup = "person_id"
	ByApp    UsageGroup = "app_id"
	ByModel  UsageGroup = "model"
	ByDay    UsageGroup = "day"
)

// SummariseUsage totals usage in [since, until), optionally for one person.
func (s *Store) SummariseUsage(ctx context.Context, since, until time.Time, group UsageGroup, personID string) ([]UsageLine, error) {
	key := ""
	switch group {
	case ByPerson, ByApp, ByModel:
		key = string(group)
	case ByDay, "":
		key = "to_char(date_trunc('day', time), 'YYYY-MM-DD')"
	default:
		return nil, fmt.Errorf("unknown usage grouping %q", group)
	}
	rows, err := s.pool.Query(ctx, `SELECT `+key+` AS k, sum(input_tokens), sum(output_tokens), sum(cost_micros)
		FROM usage_record WHERE time >= $1 AND time < $2 AND ($3 = '' OR person_id = $3) GROUP BY k ORDER BY k`, since, until, personID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UsageLine
	for rows.Next() {
		var l UsageLine
		if err := rows.Scan(&l.Key, &l.InputTokens, &l.OutputTokens, &l.CostMicros); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// SpentMicros returns what a set of people spent since a time.
func (s *Store) SpentMicros(ctx context.Context, personIDs []string, since time.Time) (int64, error) {
	var total int64
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(sum(cost_micros), 0) FROM usage_record WHERE person_id = ANY($1) AND time >= $2`, personIDs, since).Scan(&total)
	return total, err
}

// AppSpentMicros returns what an app's builds cost since a time.
func (s *Store) AppSpentMicros(ctx context.Context, appIDs []string, since time.Time) (map[string]int64, error) {
	out := map[string]int64{}
	if len(appIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT app_id, sum(cost_micros) FROM usage_record WHERE app_id = ANY($1) AND time >= $2 GROUP BY app_id`, appIDs, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var v int64
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

// BotSpentMicros returns what each of a set of bots spent since a time, by
// the usage attributed to it (usage_record.bot_id). Bots that spent nothing
// are absent.
func (s *Store) BotSpentMicros(ctx context.Context, botIDs []string, since time.Time) (map[string]int64, error) {
	out := map[string]int64{}
	if len(botIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT bot_id, sum(cost_micros) FROM usage_record WHERE bot_id = ANY($1) AND time >= $2 GROUP BY bot_id`, botIDs, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var v int64
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

// Limit is a monthly spend limit.
type Limit struct {
	Subject      string // "person", "team", "crew", "bot" or "maker" (a crew's per-maker amount, by crew ID)
	SubjectID    string
	MonthlyCents int64
}

// SetLimit stores a limit.
func (s *Store) SetLimit(ctx context.Context, l Limit) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO spend_limit (subject, subject_id, monthly_cents) VALUES ($1, $2, $3)
		ON CONFLICT (subject, subject_id) DO UPDATE SET monthly_cents = EXCLUDED.monthly_cents`, l.Subject, l.SubjectID, l.MonthlyCents)
	return mapErr(err)
}

// Limits lists all limits.
func (s *Store) Limits(ctx context.Context) ([]Limit, error) {
	rows, err := s.pool.Query(ctx, `SELECT subject, subject_id, monthly_cents FROM spend_limit ORDER BY subject, subject_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Limit
	for rows.Next() {
		var l Limit
		if err := rows.Scan(&l.Subject, &l.SubjectID, &l.MonthlyCents); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// SessionUsage is one gateway session's spend: who ran it, from where, and
// what it cost.
type SessionUsage struct {
	SessionID  string
	PersonID   string
	BotID      string
	AppID      string
	Surface    string
	CostMicros int64
	LastAt     time.Time
}

// UsageSessions lists the sessions that spent since a time, most recent
// first: a crew's (its bots' and members' calls through its key) when
// crewID is set, else one person's.
func (s *Store) UsageSessions(ctx context.Context, crewID, personID string, since time.Time, limit int) ([]SessionUsage, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `SELECT session_id, max(person_id), max(bot_id), max(app_id), max(surface), sum(cost_micros), max(time)
		FROM usage_record WHERE session_id <> '' AND time >= $1 AND ($2 = '' OR crew_id = $2) AND ($3 = '' OR person_id = $3)
		GROUP BY session_id ORDER BY max(time) DESC LIMIT $4`, since, crewID, personID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionUsage
	for rows.Next() {
		var u SessionUsage
		if err := rows.Scan(&u.SessionID, &u.PersonID, &u.BotID, &u.AppID, &u.Surface, &u.CostMicros, &u.LastAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// PersonalSpentMicros is what a person spent since a time on their own,
// outside any crew's key: what a crew's maker budget counts.
func (s *Store) PersonalSpentMicros(ctx context.Context, personID string, since time.Time) (int64, error) {
	var total int64
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(sum(cost_micros), 0) FROM usage_record WHERE person_id = $1 AND crew_id = '' AND time >= $2`,
		personID, since).Scan(&total)
	return total, err
}

// Waiting is work a spent budget holds: a work item a bot was refused, or
// a goal task that did not start.
type Waiting struct {
	Kind   string // "work_item" or "task"
	ID     string
	Title  string
	Reason string
	// GoalID and GoalTitle are a task's goal.
	GoalID    string
	GoalTitle string
}

// BudgetWaiting lists a crew's work that waits on a spent budget or a bot's
// cap: work items refused with that reason, and ready tasks not started.
func (s *Store) BudgetWaiting(ctx context.Context, crewID string) ([]Waiting, error) {
	var out []Waiting
	rows, err := s.pool.Query(ctx, `SELECT id, title, last_error FROM work_item WHERE crew_id = $1 AND status = 'failed'
		AND (last_error LIKE '%budget spent%' OR last_error LIKE '%bot cap reached%') ORDER BY updated_at DESC LIMIT 100`, crewID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		w := Waiting{Kind: "work_item"}
		if err := rows.Scan(&w.ID, &w.Title, &w.Reason); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.pool.Query(ctx, `SELECT t.id, t.title, t.last_error, g.id, g.title FROM work_task t JOIN work_goal g ON g.id = t.goal_id
		WHERE g.crew_id = $1 AND g.status = 'open' AND t.status = 'ready' AND t.last_error LIKE 'Not started: %' ORDER BY t.updated_at DESC LIMIT 100`, crewID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		w := Waiting{Kind: "task"}
		if err := rows.Scan(&w.ID, &w.Title, &w.Reason, &w.GoalID, &w.GoalTitle); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// BudgetRaise is a crew maintainer's raise of the crew's budget.
type BudgetRaise struct {
	ID        int64
	CrewID    string
	RaisedBy  string
	FromCents int64
	ToCents   int64
	Reason    string
	RaisedAt  time.Time
	UndoneAt  *time.Time
}

// RecordBudgetRaise stores a raise.
func (s *Store) RecordBudgetRaise(ctx context.Context, r BudgetRaise) (BudgetRaise, error) {
	err := s.pool.QueryRow(ctx, `INSERT INTO budget_raise (crew_id, raised_by, from_cents, to_cents, reason) VALUES ($1, $2, $3, $4, $5)
		RETURNING id, raised_at`, r.CrewID, r.RaisedBy, r.FromCents, r.ToCents, r.Reason).Scan(&r.ID, &r.RaisedAt)
	return r, mapErr(err)
}

// LatestBudgetRaise is the crew's most recent raise, or ErrNotFound.
func (s *Store) LatestBudgetRaise(ctx context.Context, crewID string) (BudgetRaise, error) {
	r := BudgetRaise{CrewID: crewID}
	err := s.pool.QueryRow(ctx, `SELECT id, raised_by, from_cents, to_cents, reason, raised_at, undone_at FROM budget_raise
		WHERE crew_id = $1 ORDER BY raised_at DESC, id DESC LIMIT 1`, crewID).Scan(&r.ID, &r.RaisedBy, &r.FromCents, &r.ToCents, &r.Reason, &r.RaisedAt, &r.UndoneAt)
	return r, mapErr(err)
}

// MarkBudgetRaiseUndone records that a raise was undone; ErrConflict if it
// already was.
func (s *Store) MarkBudgetRaiseUndone(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `UPDATE budget_raise SET undone_at = now() WHERE id = $1 AND undone_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: the raise was already undone", ErrConflict)
	}
	return nil
}
