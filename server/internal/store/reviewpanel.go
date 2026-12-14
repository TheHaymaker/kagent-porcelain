package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The Review panel's states (P1.19).
const (
	PanelRunning = "running"
	PanelPosted  = "posted"
	PanelFailed  = "failed"
)

// How a Review panel was asked for.
const (
	PanelViaWorkbench = "workbench"
	PanelViaComment   = "comment"
)

// ReviewPanel is one request for the Review panel on a merge request. Its
// reviews are the tasks of GoalID.
type ReviewPanel struct {
	ID             string
	GoalID         string
	CrewID         string
	WorkItemID     string
	ThreadKey      string
	RequestItemID  string
	RequestedBy    string
	Via            string
	Reviewers      []string
	Checker        string
	EstimateMicros int64
	Status         string
	Detail         string
	Comment        string
	CommentRef     string
	CreatedAt      time.Time
	FinishedAt     *time.Time
}

const panelColumns = `id, goal_id, crew_id, work_item_id, thread_key, request_item_id, requested_by, via, reviewers, checker,
	estimate_micros, status, detail, comment, comment_ref, created_at, finished_at`

func scanPanel(row pgx.Row) (ReviewPanel, error) {
	var p ReviewPanel
	err := row.Scan(&p.ID, &p.GoalID, &p.CrewID, &p.WorkItemID, &p.ThreadKey, &p.RequestItemID, &p.RequestedBy, &p.Via, &p.Reviewers,
		&p.Checker, &p.EstimateMicros, &p.Status, &p.Detail, &p.Comment, &p.CommentRef, &p.CreatedAt, &p.FinishedAt)
	return p, mapErr(err)
}

// CreateReviewPanel records a request for the panel. ErrConflict: a panel
// is already running on the merge request, or the comment that asked has
// a panel already.
func (s *Store) CreateReviewPanel(ctx context.Context, p ReviewPanel) (ReviewPanel, error) {
	if p.ID == "" {
		p.ID = NewID("panel")
	}
	if p.GoalID == "" {
		p.GoalID = NewID("goal")
	}
	if p.Reviewers == nil {
		p.Reviewers = []string{}
	}
	return scanPanel(s.pool.QueryRow(ctx, `
		INSERT INTO review_panel (id, goal_id, crew_id, work_item_id, thread_key, request_item_id, requested_by, via, reviewers, checker, estimate_micros)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING `+panelColumns,
		p.ID, p.GoalID, p.CrewID, p.WorkItemID, p.ThreadKey, p.RequestItemID, p.RequestedBy, p.Via, p.Reviewers, p.Checker, p.EstimateMicros))
}

// ReviewPanelForGoal is the panel whose reviews are a goal's tasks;
// ErrNotFound for any other goal.
func (s *Store) ReviewPanelForGoal(ctx context.Context, goalID string) (ReviewPanel, error) {
	return scanPanel(s.pool.QueryRow(ctx, `SELECT `+panelColumns+` FROM review_panel WHERE goal_id = $1`, goalID))
}

// ReviewPanelForRequest is the panel a /review-panel comment asked for.
func (s *Store) ReviewPanelForRequest(ctx context.Context, requestItemID string) (ReviewPanel, error) {
	return scanPanel(s.pool.QueryRow(ctx, `SELECT `+panelColumns+` FROM review_panel WHERE request_item_id = $1 AND request_item_id <> ''`, requestItemID))
}

// ReviewPanels lists a merge request's panels, newest first.
func (s *Store) ReviewPanels(ctx context.Context, threadKey string, limit int) ([]ReviewPanel, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := s.pool.Query(ctx, `SELECT `+panelColumns+` FROM review_panel WHERE thread_key = $1 ORDER BY created_at DESC, id DESC LIMIT $2`,
		threadKey, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReviewPanel
	for rows.Next() {
		p, err := scanPanel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// FinishReviewPanel ends a running panel: posted with its comment, or
// failed with why. ErrConflict when it is not running.
func (s *Store) FinishReviewPanel(ctx context.Context, id, status, detail, comment, commentRef string) (ReviewPanel, error) {
	p, err := scanPanel(s.pool.QueryRow(ctx, `
		UPDATE review_panel SET status = $2, detail = $3, comment = $4, comment_ref = $5, finished_at = now()
		WHERE id = $1 AND status = 'running' RETURNING `+panelColumns, id, status, detail, comment, commentRef))
	if errors.Is(err, ErrNotFound) {
		if _, gerr := scanPanel(s.pool.QueryRow(ctx, `SELECT `+panelColumns+` FROM review_panel WHERE id = $1`, id)); gerr == nil {
			return p, ErrConflict
		}
	}
	return p, err
}

// SetReviewPanelPost records how posting a finished panel's comment went.
func (s *Store) SetReviewPanelPost(ctx context.Context, id, status, detail, commentRef string) error {
	_, err := s.pool.Exec(ctx, `UPDATE review_panel SET status = $2, detail = $3, comment_ref = $4 WHERE id = $1`, id, status, detail, commentRef)
	return err
}

// PanelPassCost is what one review by a panel bot has cost in a crew, on
// average over its last ten finished reviews: the usage of their sessions.
// 0 when it has none yet.
func (s *Store) PanelPassCost(ctx context.Context, crewID, bot string) (int64, error) {
	var avg int64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(avg(cost), 0)::BIGINT FROM (
			SELECT (SELECT COALESCE(sum(u.cost_micros), 0) FROM usage_record u WHERE u.session_id = t.session_id) AS cost
			FROM work_task t JOIN review_panel p ON p.goal_id = t.goal_id
			WHERE p.crew_id = $1 AND t.assignee_kind = 'bot' AND t.assignee = $2 AND t.status = 'done' AND t.session_id <> ''
			ORDER BY t.finished_at DESC NULLS LAST LIMIT 10) recent`, crewID, bot).Scan(&avg)
	return avg, err
}

// PersonForGitLab is the Workbench person behind a GitLab user, until
// people link their GitLab accounts (P1.20): the one whose email is the
// user's public email, or else the only one whose email's local part is the
// username. ErrNotFound when none is, or more than one could be.
func (s *Store) PersonForGitLab(ctx context.Context, username, email string) (Person, error) {
	if email != "" && strings.Contains(email, "@") {
		if p, err := s.FindPerson(ctx, email); err == nil || !errors.Is(err, ErrNotFound) {
			return p, err
		}
	}
	if username == "" {
		return Person{}, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `SELECT id, email, display_name, groups, last_seen_at FROM person
		WHERE lower(split_part(email, '@', 1)) = lower($1) LIMIT 2`, username)
	if err != nil {
		return Person{}, err
	}
	defer rows.Close()
	var found []Person
	for rows.Next() {
		var p Person
		if err := rows.Scan(&p.ID, &p.Email, &p.DisplayName, &p.Groups, &p.LastSeenAt); err != nil {
			return Person{}, err
		}
		found = append(found, p)
	}
	if err := rows.Err(); err != nil {
		return Person{}, err
	}
	if len(found) != 1 {
		return Person{}, ErrNotFound
	}
	return found[0], nil
}

// LatestThreadItem is a thread's newest work item of a kind: a merge
// request's own event for a comment on it.
func (s *Store) LatestThreadItem(ctx context.Context, threadKey, kind string) (WorkItem, error) {
	var id string
	err := s.pool.QueryRow(ctx, `SELECT id FROM work_item WHERE thread_key = $1 AND kind = $2 ORDER BY received_at DESC, id DESC LIMIT 1`,
		threadKey, kind).Scan(&id)
	if err != nil {
		return WorkItem{}, mapErr(err)
	}
	return s.GetWorkItem(ctx, id)
}
