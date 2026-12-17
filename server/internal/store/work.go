package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Goal statuses.
const (
	GoalOpen      = "open"
	GoalDone      = "done"
	GoalFailed    = "failed"
	GoalCancelled = "cancelled"
)

// Task statuses, in board order.
const (
	TaskPending              = "pending"
	TaskReady                = "ready"
	TaskRunning              = "running"
	TaskAwaitingVerification = "awaiting_verification"
	TaskDone                 = "done"
	TaskFailed               = "failed"
	TaskCancelled            = "cancelled"
)

// TaskStatuses lists every task status in board column order.
var TaskStatuses = []string{TaskPending, TaskReady, TaskRunning, TaskAwaitingVerification, TaskDone, TaskFailed, TaskCancelled}

// Assignee kinds.
const (
	AssigneeBot   = "bot"
	AssigneeAgent = "agent"
)

// Verification kinds: the independent check that finishes a task.
const (
	VerifyChecks   = "checks"
	VerifyReviewer = "reviewer"
	VerifyVerifier = "verifier"
	VerifyNone     = "none"
)

// Deliverable kinds: what a goal hands the requester (ADR 0021 principle 3).
const (
	DeliverableApp       = "app"
	DeliverableReport    = "report"
	DeliverableConnector = "connector"
	DeliverableChange    = "change"
)

// Deliverables lists every deliverable kind.
var Deliverables = []string{DeliverableApp, DeliverableReport, DeliverableConnector, DeliverableChange}

// WorkGoal is something a crew or a requester wants done, split into tasks.
type WorkGoal struct {
	ID               string
	Title            string
	Description      string
	CrewID           string
	AppID            string
	RequesterID      string
	CreatedBy        string
	Status           string
	SourceWorkItemID string
	AutoStart        bool
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// WorkTask is one step of a goal, run as its own kagent session.
type WorkTask struct {
	ID               string
	GoalID           string
	ParentID         string
	Position         int
	Phase            string
	Title            string
	Instructions     string
	AssigneeKind     string
	Assignee         string
	SessionID        string
	A2ATaskID        string
	Status           string
	Report           map[string]any
	VerificationKind string
	Verification     Verification
	VerifiesTaskID   string
	// Deliverable is what this task hands the requester, if it is one of the
	// goal's deliverables: app, report, connector or change. Empty otherwise.
	Deliverable string
	Attempts    int
	MaxAttempts int
	LastError   string
	DependsOn   []string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	StartedAt   *time.Time
	FinishedAt  *time.Time
}

// Verification is what independent checks found for a task's current attempt.
type Verification struct {
	Attempt int     `json:"attempt,omitempty"`
	Checks  []Check `json:"checks,omitempty"`
	// Passed is set once the required check has passed, or any check failed.
	Passed *bool `json:"passed,omitempty"`
}

// Check is one independent result: a build_run_checks run, a reviewer's
// verdict, a Verifier run, or a person's sign-off.
type Check struct {
	Kind     string         `json:"kind"`
	Passed   bool           `json:"passed"`
	Summary  string         `json:"summary,omitempty"`
	Evidence map[string]any `json:"evidence,omitempty"`
	// RecordedBy is the principal who recorded it; SourceTaskID the check
	// task whose session produced it, if any.
	RecordedBy   string    `json:"recordedBy"`
	SourceTaskID string    `json:"sourceTaskId,omitempty"`
	At           time.Time `json:"at"`
}

const goalColumns = `id, title, description, crew_id, app_id, requester_id, created_by, status, source_work_item_id, auto_start, created_at, updated_at`

func scanGoal(row pgx.Row) (WorkGoal, error) {
	var g WorkGoal
	err := row.Scan(&g.ID, &g.Title, &g.Description, &g.CrewID, &g.AppID, &g.RequesterID, &g.CreatedBy, &g.Status, &g.SourceWorkItemID,
		&g.AutoStart, &g.CreatedAt, &g.UpdatedAt)
	return g, mapErr(err)
}

const taskColumns = `id, goal_id, parent_id, position, phase, title, instructions, assignee_kind, assignee, session_id, a2a_task_id,
	status, report, verification_kind, verification, verifies_task_id, attempts, max_attempts, last_error, created_at, updated_at,
	started_at, finished_at, deliverable`

func scanTask(row pgx.Row) (WorkTask, error) {
	var t WorkTask
	var report, verification []byte
	err := row.Scan(&t.ID, &t.GoalID, &t.ParentID, &t.Position, &t.Phase, &t.Title, &t.Instructions, &t.AssigneeKind, &t.Assignee,
		&t.SessionID, &t.A2ATaskID, &t.Status, &report, &t.VerificationKind, &verification, &t.VerifiesTaskID, &t.Attempts,
		&t.MaxAttempts, &t.LastError, &t.CreatedAt, &t.UpdatedAt, &t.StartedAt, &t.FinishedAt, &t.Deliverable)
	if err != nil {
		return t, mapErr(err)
	}
	if err := json.Unmarshal(report, &t.Report); err != nil {
		return t, err
	}
	return t, json.Unmarshal(verification, &t.Verification)
}

// CreateGoal inserts a goal and its first tasks in one transaction. Tasks
// name their dependencies by task ID, so callers assign IDs first.
func (s *Store) CreateGoal(ctx context.Context, g WorkGoal, tasks []WorkTask) (WorkGoal, error) {
	if g.ID == "" {
		g.ID = NewID("goal")
	}
	if g.Status == "" {
		g.Status = GoalOpen
	}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		g, err = scanGoal(tx.QueryRow(ctx, `
			INSERT INTO work_goal (id, title, description, crew_id, app_id, requester_id, created_by, status, source_work_item_id, auto_start)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING `+goalColumns,
			g.ID, g.Title, g.Description, g.CrewID, g.AppID, g.RequesterID, g.CreatedBy, g.Status, g.SourceWorkItemID, g.AutoStart))
		if err != nil {
			return err
		}
		return insertTasks(ctx, tx, g.ID, tasks)
	})
	return g, err
}

// AddTasks adds tasks to an existing goal, after the ones it has.
func (s *Store) AddTasks(ctx context.Context, goalID string, tasks []WorkTask) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM work_goal WHERE id = $1 FOR UPDATE`, goalID).Scan(&status); err != nil {
			return mapErr(err)
		}
		if status != GoalOpen {
			return fmt.Errorf("%w: the goal is %s", ErrConflict, status)
		}
		return insertTasks(ctx, tx, goalID, tasks)
	})
}

func insertTasks(ctx context.Context, tx pgx.Tx, goalID string, tasks []WorkTask) error {
	var next int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(position) + 1, 0) FROM work_task WHERE goal_id = $1`, goalID).Scan(&next); err != nil {
		return err
	}
	for i, t := range tasks {
		if t.ID == "" {
			return fmt.Errorf("task %d has no ID", i)
		}
		if t.Status == "" {
			t.Status = TaskPending
		}
		if t.VerificationKind == "" {
			t.VerificationKind = VerifyNone
		}
		if t.MaxAttempts <= 0 {
			t.MaxAttempts = 3
		}
		report, _ := json.Marshal(nonNil(t.Report))
		if _, err := tx.Exec(ctx, `
			INSERT INTO work_task (id, goal_id, parent_id, position, phase, title, instructions, assignee_kind, assignee, status,
			  report, verification_kind, verifies_task_id, max_attempts, deliverable)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
			t.ID, goalID, t.ParentID, next+i, t.Phase, t.Title, t.Instructions, t.AssigneeKind, t.Assignee, t.Status,
			report, t.VerificationKind, t.VerifiesTaskID, t.MaxAttempts, t.Deliverable); err != nil {
			return mapErr(err)
		}
	}
	for _, t := range tasks {
		for _, dep := range t.DependsOn {
			// The dependency must be in the same goal; a task in another
			// goal would make readiness depend on work nobody is tracking here.
			var inGoal bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM work_task WHERE id = $1 AND goal_id = $2)`, dep, goalID).Scan(&inGoal); err != nil {
				return err
			}
			if !inGoal {
				return fmt.Errorf("%w: task %s depends on %s, which is not in this goal", ErrConflict, t.ID, dep)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO work_task_dependency (task_id, depends_on_id) VALUES ($1, $2)
				ON CONFLICT DO NOTHING`, t.ID, dep); err != nil {
				return mapErr(err)
			}
		}
	}
	return nil
}

func nonNil(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// GetGoal returns a goal.
func (s *Store) GetGoal(ctx context.Context, id string) (WorkGoal, error) {
	return scanGoal(s.pool.QueryRow(ctx, `SELECT `+goalColumns+` FROM work_goal WHERE id = $1`, id))
}

// GoalFilter narrows ListGoals. VisibleTo, when set, keeps goals that person
// asked for or created, or that are for an app they own.
type GoalFilter struct {
	AppID     string
	CrewID    string
	Status    string
	VisibleTo string
	// SourceWorkItemID limits results to goals planned from one work item.
	SourceWorkItemID string
	// VisibleCrews widens VisibleTo to the goals of these crews.
	VisibleCrews []string
}

// ListGoals lists goals, most recently updated first.
func (s *Store) ListGoals(ctx context.Context, f GoalFilter, page Page) ([]WorkGoal, error) {
	crews := f.VisibleCrews
	if crews == nil {
		crews = []string{}
	}
	rows, err := s.pool.Query(ctx, `SELECT `+goalColumns+` FROM work_goal
		WHERE ($1 = '' OR app_id = $1) AND ($2 = '' OR crew_id = $2) AND ($3 = '' OR status = $3)
		  AND ($4 = '' OR requester_id = $4 OR created_by = $4 OR app_id IN (SELECT id FROM app WHERE owner_id = $4)
		       OR (crew_id <> '' AND crew_id = ANY($8)))
		  AND ($7 = '' OR source_work_item_id = $7)
		ORDER BY updated_at DESC, id LIMIT $5 OFFSET $6`, f.AppID, f.CrewID, f.Status, f.VisibleTo, page.limit(), page.Offset,
		f.SourceWorkItemID, crews)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkGoal
	for rows.Next() {
		g, err := scanGoal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// SetGoalStatus moves a goal to status.
func (s *Store) SetGoalStatus(ctx context.Context, id, status string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE work_goal SET status = $2, updated_at = now() WHERE id = $1`, id, status)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchGoal marks a goal changed, so board watchers see task changes.
func (s *Store) TouchGoal(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE work_goal SET updated_at = now() WHERE id = $1`, id)
	return err
}

// GetTask returns a task with its dependencies.
func (s *Store) GetTask(ctx context.Context, id string) (WorkTask, error) {
	t, err := scanTask(s.pool.QueryRow(ctx, `SELECT `+taskColumns+` FROM work_task WHERE id = $1`, id))
	if err != nil {
		return t, err
	}
	deps, err := s.dependencies(ctx, []string{t.ID})
	t.DependsOn = deps[t.ID]
	return t, err
}

// TaskBySession returns the task whose current attempt runs in a session.
func (s *Store) TaskBySession(ctx context.Context, sessionID string) (WorkTask, error) {
	if sessionID == "" {
		return WorkTask{}, ErrNotFound
	}
	t, err := scanTask(s.pool.QueryRow(ctx, `SELECT `+taskColumns+` FROM work_task WHERE session_id = $1
		ORDER BY updated_at DESC LIMIT 1`, sessionID))
	if err != nil {
		return t, err
	}
	deps, err := s.dependencies(ctx, []string{t.ID})
	t.DependsOn = deps[t.ID]
	return t, err
}

// ListTasks returns the tasks of the given goals in board order.
func (s *Store) ListTasks(ctx context.Context, goalIDs ...string) ([]WorkTask, error) {
	if len(goalIDs) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT `+taskColumns+` FROM work_task WHERE goal_id = ANY($1) ORDER BY goal_id, position, id`, goalIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkTask
	var ids []string
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
		ids = append(ids, t.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	deps, err := s.dependencies(ctx, ids)
	for i := range out {
		out[i].DependsOn = deps[out[i].ID]
	}
	return out, err
}

func (s *Store) dependencies(ctx context.Context, taskIDs []string) (map[string][]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT task_id, depends_on_id FROM work_task_dependency WHERE task_id = ANY($1)
		ORDER BY task_id, depends_on_id`, taskIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var t, d string
		if err := rows.Scan(&t, &d); err != nil {
			return nil, err
		}
		out[t] = append(out[t], d)
	}
	return out, rows.Err()
}

// UpdateTask applies change to a task if its status is one of from, in one
// transaction. It is how every transition is made: two observers racing on
// the same task (a push notification and a report, say) cannot both move it.
// change may edit status, session, report, verification, attempts, error
// and timestamps; other fields are ignored. It returns the task as written,
// or ErrConflict (with the task as it is) when the status did not match.
func (s *Store) UpdateTask(ctx context.Context, id string, from []string, change func(*WorkTask) error) (WorkTask, error) {
	var out WorkTask
	err := s.tx(ctx, func(tx pgx.Tx) error {
		t, err := scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM work_task WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		out = t
		if len(from) > 0 && !slices.Contains(from, t.Status) {
			return fmt.Errorf("%w: task %s is %s", ErrConflict, id, t.Status)
		}
		if err := change(&t); err != nil {
			return err
		}
		report, _ := json.Marshal(nonNil(t.Report))
		verification, _ := json.Marshal(t.Verification)
		out, err = scanTask(tx.QueryRow(ctx, `UPDATE work_task SET status = $2, session_id = $3, a2a_task_id = $4, report = $5,
			verification = $6, attempts = $7, last_error = $8, started_at = $9, finished_at = $10, updated_at = now()
			WHERE id = $1 RETURNING `+taskColumns,
			id, t.Status, t.SessionID, t.A2ATaskID, report, verification, t.Attempts, t.LastError, t.StartedAt, t.FinishedAt))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE work_goal SET updated_at = now() WHERE id = $1`, t.GoalID)
		return err
	})
	if err != nil {
		return out, err
	}
	deps, err := s.dependencies(ctx, []string{out.ID})
	out.DependsOn = deps[out.ID]
	return out, err
}

// ListTasksByStatus lists tasks in one status across goals, oldest change
// first, for background workers.
func (s *Store) ListTasksByStatus(ctx context.Context, status string, limit int) ([]WorkTask, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+taskColumns+` FROM work_task WHERE status = $1 ORDER BY updated_at LIMIT $2`, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkTask
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// BoardVersion is the latest change among the goals a board shows, so a
// watcher can tell cheaply whether to send the board again.
func (s *Store) BoardVersion(ctx context.Context, f GoalFilter, goalID string) (time.Time, error) {
	var v *time.Time
	err := s.pool.QueryRow(ctx, `SELECT MAX(updated_at) FROM work_goal
		WHERE ($1 = '' OR app_id = $1) AND ($2 = '' OR crew_id = $2) AND ($3 = '' OR id = $3)`, f.AppID, f.CrewID, goalID).Scan(&v)
	if err != nil || v == nil {
		return time.Time{}, err
	}
	return *v, nil
}

// RecordTaskSession notes that a task's attempt ran in a session, so the
// task's spend can be added up over every attempt.
func (s *Store) RecordTaskSession(ctx context.Context, taskID, sessionID string, attempt int) error {
	if taskID == "" || sessionID == "" {
		return nil
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO work_task_session (task_id, session_id, attempt) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, taskID, sessionID, attempt)
	return mapErr(err)
}

// TaskSpend is what each task of a goal has spent so far, in millionths of
// a dollar, over the sessions of all its attempts. Tasks that have spent
// nothing are left out.
func (s *Store) TaskSpend(ctx context.Context, goalID string) (map[string]int64, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT s.task_id, COALESCE(sum(u.cost_micros), 0)::BIGINT FROM (
			SELECT ts.task_id, ts.session_id FROM work_task_session ts JOIN work_task t ON t.id = ts.task_id WHERE t.goal_id = $1
			UNION
			SELECT id, session_id FROM work_task WHERE goal_id = $1 AND session_id <> ''
		) s JOIN usage_record u ON u.session_id = s.session_id GROUP BY s.task_id`, goalID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var micros int64
		if err := rows.Scan(&id, &micros); err != nil {
			return nil, err
		}
		out[id] = micros
	}
	return out, rows.Err()
}
