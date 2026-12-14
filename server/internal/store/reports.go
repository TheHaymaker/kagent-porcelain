package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReportSchedule is a scheduled report (P3.2): a saved read-only query and
// the card that shows its answer, run on a kagent scheduled run for its
// owner. Cron and TimeZone copy the run's, which kagent owns.
type ReportSchedule struct {
	ID       string
	OwnerID  string
	Title    string
	Question string
	Query    string
	// Source is the dataset.table the query reads, for the card's caption.
	Source string
	// CardKind is table, bar or line; CardFormat is number, cents or percent.
	CardKind   string
	CardFormat string
	// Agent (namespace/name) runs the query each time.
	Agent          string
	ScheduledRunID string
	Cron           string
	TimeZone       string
	// SessionID is the conversation the report was scheduled from.
	SessionID string
	// HoldReason, when set, says why the report is held back.
	HoldReason string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

const reportScheduleCols = `id, owner_id, title, question, query, source, card_kind, card_format, agent, scheduled_run_id, cron, time_zone,
	session_id, hold_reason, created_at, updated_at`

func scanReportSchedule(row pgx.Row) (ReportSchedule, error) {
	var r ReportSchedule
	err := row.Scan(&r.ID, &r.OwnerID, &r.Title, &r.Question, &r.Query, &r.Source, &r.CardKind, &r.CardFormat, &r.Agent, &r.ScheduledRunID, &r.Cron,
		&r.TimeZone, &r.SessionID, &r.HoldReason, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// CreateReportSchedule stores a scheduled report.
func (s *Store) CreateReportSchedule(ctx context.Context, r ReportSchedule) (ReportSchedule, error) {
	if r.ID == "" {
		r.ID = NewID("rs")
	}
	return scanReportSchedule(s.pool.QueryRow(ctx, `INSERT INTO report_schedule (id, owner_id, title, question, query, source, card_kind, card_format,
		agent, scheduled_run_id, cron, time_zone, session_id) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING `+reportScheduleCols,
		r.ID, r.OwnerID, r.Title, r.Question, r.Query, r.Source, r.CardKind, r.CardFormat, r.Agent, r.ScheduledRunID, r.Cron, r.TimeZone, r.SessionID))
}

// ReportForSchedule returns the report a kagent scheduled run sends, or
// ErrNotFound when the run is not a report's.
func (s *Store) ReportForSchedule(ctx context.Context, scheduledRunID string) (ReportSchedule, error) {
	return scanReportSchedule(s.pool.QueryRow(ctx, `SELECT `+reportScheduleCols+` FROM report_schedule WHERE scheduled_run_id = $1`, scheduledRunID))
}

// FindReportSchedule returns the owner's report with this query on this
// schedule, or ErrNotFound: asking twice for the same report is one report.
func (s *Store) FindReportSchedule(ctx context.Context, ownerID, query, cron, timeZone string) (ReportSchedule, error) {
	return scanReportSchedule(s.pool.QueryRow(ctx, `SELECT `+reportScheduleCols+` FROM report_schedule
		WHERE owner_id = $1 AND query = $2 AND cron = $3 AND time_zone = $4 ORDER BY created_at LIMIT 1`, ownerID, query, cron, timeZone))
}

// ListReportSchedules lists a person's scheduled reports, newest first.
func (s *Store) ListReportSchedules(ctx context.Context, ownerID string) ([]ReportSchedule, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+reportScheduleCols+` FROM report_schedule WHERE owner_id = $1 ORDER BY created_at DESC, id LIMIT 500`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReportSchedule{}
	for rows.Next() {
		r, err := scanReportSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetReportScheduleTiming keeps a report's copy of its run's name, cron and
// time zone in step after the run changed.
func (s *Store) SetReportScheduleTiming(ctx context.Context, scheduledRunID, title, cron, timeZone string) error {
	_, err := s.pool.Exec(ctx, `UPDATE report_schedule SET title = $2, cron = $3, time_zone = $4, updated_at = now() WHERE scheduled_run_id = $1`,
		scheduledRunID, title, cron, timeZone)
	return err
}

// DeleteReportForSchedule forgets the report a deleted scheduled run sent.
// It is not an error when the run was no report's.
func (s *Store) DeleteReportForSchedule(ctx context.Context, scheduledRunID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM report_schedule WHERE scheduled_run_id = $1`, scheduledRunID)
	return err
}
