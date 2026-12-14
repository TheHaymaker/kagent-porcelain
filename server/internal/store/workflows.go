package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// Workflow statuses.
const (
	WorkflowDraft     = "draft"
	WorkflowInReview  = "in_review"
	WorkflowPublished = "published"
)

// Workflow run triggers.
const (
	WorkflowRunWorkItem = "work_item"
	WorkflowRunSchedule = "schedule"
	WorkflowRunManual   = "manual"
)

// Workflow is a crew's workflow graph (P6.2).
type Workflow struct {
	ID          string
	CrewID      string
	Name        string
	Description string
	// Manifest is the draft, a Library workflow manifest in graph form.
	Manifest json.RawMessage
	Status   string
	// Published is the manifest that was submitted and, once approved,
	// runs; nil for a workflow never submitted.
	Published  json.RawMessage
	ApprovalID string
	// Applied is what publishing added, as the workflow component wrote it.
	Applied     json.RawMessage
	ReviewNote  string
	Version     int
	CreatedBy   string
	UpdatedBy   string
	SubmittedBy string
	PublishedBy string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	PublishedAt *time.Time
	LastFiredAt *time.Time
}

const workflowColumns = `id, crew_id, name, description, manifest, status, published, approval_id, applied, review_note, version,
	created_by, updated_by, submitted_by, published_by, created_at, updated_at, published_at, last_fired_at`

func scanWorkflow(row pgx.Row) (Workflow, error) {
	var w Workflow
	var published []byte
	err := row.Scan(&w.ID, &w.CrewID, &w.Name, &w.Description, &w.Manifest, &w.Status, &published, &w.ApprovalID, &w.Applied, &w.ReviewNote,
		&w.Version, &w.CreatedBy, &w.UpdatedBy, &w.SubmittedBy, &w.PublishedBy, &w.CreatedAt, &w.UpdatedAt, &w.PublishedAt, &w.LastFiredAt)
	if len(published) > 0 {
		w.Published = published
	}
	return w, mapErr(err)
}

func scanWorkflows(rows pgx.Rows) ([]Workflow, error) {
	defer rows.Close()
	var out []Workflow
	for rows.Next() {
		w, err := scanWorkflow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// CreateWorkflow stores a new draft. A second workflow of the same name in
// the crew is ErrConflict.
func (s *Store) CreateWorkflow(ctx context.Context, w Workflow) (Workflow, error) {
	if w.ID == "" {
		w.ID = NewID("wf")
	}
	return scanWorkflow(s.pool.QueryRow(ctx, `INSERT INTO workflow (id, crew_id, name, description, manifest, created_by, updated_by)
		VALUES ($1, $2, $3, $4, $5, $6, $6) RETURNING `+workflowColumns, w.ID, w.CrewID, w.Name, w.Description, w.Manifest, w.CreatedBy))
}

// GetWorkflow returns a workflow by ID.
func (s *Store) GetWorkflow(ctx context.Context, id string) (Workflow, error) {
	return scanWorkflow(s.pool.QueryRow(ctx, `SELECT `+workflowColumns+` FROM workflow WHERE id = $1`, id))
}

// FindWorkflow returns a crew's workflow by name.
func (s *Store) FindWorkflow(ctx context.Context, crewID, name string) (Workflow, error) {
	return scanWorkflow(s.pool.QueryRow(ctx, `SELECT `+workflowColumns+` FROM workflow WHERE crew_id = $1 AND name = $2`, crewID, name))
}

// GetWorkflowByApproval returns the workflow an approval is about.
func (s *Store) GetWorkflowByApproval(ctx context.Context, approvalID string) (Workflow, error) {
	if approvalID == "" {
		return Workflow{}, ErrNotFound
	}
	return scanWorkflow(s.pool.QueryRow(ctx, `SELECT `+workflowColumns+` FROM workflow WHERE approval_id = $1`, approvalID))
}

// ListWorkflows lists a crew's workflows by name; status narrows when set,
// and an empty crew lists every crew's.
func (s *Store) ListWorkflows(ctx context.Context, crewID, status string) ([]Workflow, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+workflowColumns+` FROM workflow
		WHERE ($1 = '' OR crew_id = $1) AND ($2 = '' OR status = $2) ORDER BY crew_id, name`, crewID, status)
	if err != nil {
		return nil, err
	}
	return scanWorkflows(rows)
}

// SaveWorkflowDraft replaces a workflow's draft. version must be the
// version read (0 skips the check); a stale one is ErrConflict.
func (s *Store) SaveWorkflowDraft(ctx context.Context, id string, version int, description string, manifest json.RawMessage, by string) (Workflow, error) {
	w, err := scanWorkflow(s.pool.QueryRow(ctx, `UPDATE workflow SET description = $3, manifest = $4, updated_by = $5, updated_at = now(),
		version = version + 1 WHERE id = $1 AND ($2 = 0 OR version = $2) RETURNING `+workflowColumns, id, version, description, manifest, by))
	if err == ErrNotFound {
		if _, gerr := s.GetWorkflow(ctx, id); gerr == nil {
			return w, ErrConflict
		}
	}
	return w, err
}

// WorkflowTransition moves a workflow between statuses.
type WorkflowTransition struct {
	ID   string
	From []string
	To   string
	// Published, when set, replaces the published manifest; ClearPublished
	// removes it.
	Published      json.RawMessage
	ClearPublished bool
	// ApprovalID, Applied, ReviewNote, SubmittedBy and PublishedBy replace
	// their columns when non-nil.
	ApprovalID  *string
	Applied     json.RawMessage
	ReviewNote  *string
	SubmittedBy *string
	PublishedBy *string
}

// TransitionWorkflow applies a transition if the workflow is in one of
// From; otherwise ErrConflict.
func (s *Store) TransitionWorkflow(ctx context.Context, t WorkflowTransition) (Workflow, error) {
	var published, applied []byte
	if len(t.Published) > 0 {
		published = t.Published
	}
	if len(t.Applied) > 0 {
		applied = t.Applied
	}
	w, err := scanWorkflow(s.pool.QueryRow(ctx, `UPDATE workflow SET status = $3,
			published = CASE WHEN $5 THEN NULL WHEN $4::JSONB IS NOT NULL THEN $4::JSONB ELSE published END,
			approval_id = COALESCE($6, approval_id), applied = COALESCE($7::JSONB, applied), review_note = COALESCE($8, review_note),
			submitted_by = COALESCE($9, submitted_by), published_by = COALESCE($10, published_by),
			published_at = CASE WHEN $3 = 'published' AND status <> 'published' THEN now() WHEN $3 = 'published' THEN published_at ELSE NULL END,
			updated_at = now()
		WHERE id = $1 AND status = ANY($2) RETURNING `+workflowColumns,
		t.ID, t.From, t.To, published, t.ClearPublished, t.ApprovalID, applied, t.ReviewNote, t.SubmittedBy, t.PublishedBy))
	if err == ErrNotFound {
		if _, gerr := s.GetWorkflow(ctx, t.ID); gerr == nil {
			return w, ErrConflict
		}
	}
	return w, err
}

// SetWorkflowApplied records what publishing has added so far.
func (s *Store) SetWorkflowApplied(ctx context.Context, id string, applied json.RawMessage) error {
	_, err := s.pool.Exec(ctx, `UPDATE workflow SET applied = $2, updated_at = now() WHERE id = $1`, id, applied)
	return mapErr(err)
}

// DeleteWorkflow removes a workflow and the record of its runs (the goals
// themselves stay). Only a draft can go; otherwise ErrConflict.
func (s *Store) DeleteWorkflow(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM workflow WHERE id = $1 AND status = 'draft'`, id)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		if _, gerr := s.GetWorkflow(ctx, id); gerr == nil {
			return ErrConflict
		}
		return ErrNotFound
	}
	return nil
}

// ClaimWorkflowFire records that a published schedule workflow fired at
// "at", if it has not fired at or after "at" already. It reports whether
// this caller made the claim, so one tick fires once across replicas.
func (s *Store) ClaimWorkflowFire(ctx context.Context, id string, at time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE workflow SET last_fired_at = $2 WHERE id = $1 AND status = 'published'
		AND (last_fired_at IS NULL OR last_fired_at < $2)`, id, at)
	return tag.RowsAffected() == 1, mapErr(err)
}

// WorkflowRun is one run of a published workflow.
type WorkflowRun struct {
	GoalID     string
	WorkflowID string
	Trigger    string
	TriggerRef string
	// NodeTasks is the JSON the workflow component wrote: which task each
	// node became.
	NodeTasks json.RawMessage
	Manifest  json.RawMessage
	StartedBy string
	CreatedAt time.Time
}

const workflowRunColumns = `goal_id, workflow_id, trigger, trigger_ref, node_tasks, manifest, started_by, created_at`

func scanWorkflowRun(row pgx.Row) (WorkflowRun, error) {
	var r WorkflowRun
	err := row.Scan(&r.GoalID, &r.WorkflowID, &r.Trigger, &r.TriggerRef, &r.NodeTasks, &r.Manifest, &r.StartedBy, &r.CreatedAt)
	return r, mapErr(err)
}

// CreateWorkflowRun records a run. A second run for the same trigger
// reference (the same work item, the same schedule tick) is ErrConflict.
func (s *Store) CreateWorkflowRun(ctx context.Context, r WorkflowRun) (WorkflowRun, error) {
	return scanWorkflowRun(s.pool.QueryRow(ctx, `INSERT INTO workflow_run (goal_id, workflow_id, trigger, trigger_ref, node_tasks, manifest, started_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+workflowRunColumns, r.GoalID, r.WorkflowID, r.Trigger, r.TriggerRef, r.NodeTasks, r.Manifest, r.StartedBy))
}

// GetWorkflowRun returns the run a goal is, or ErrNotFound when the goal
// is not a workflow's run.
func (s *Store) GetWorkflowRun(ctx context.Context, goalID string) (WorkflowRun, error) {
	return scanWorkflowRun(s.pool.QueryRow(ctx, `SELECT `+workflowRunColumns+` FROM workflow_run WHERE goal_id = $1`, goalID))
}

// FindWorkflowRun returns the run a trigger reference already made.
func (s *Store) FindWorkflowRun(ctx context.Context, workflowID, trigger, ref string) (WorkflowRun, error) {
	return scanWorkflowRun(s.pool.QueryRow(ctx, `SELECT `+workflowRunColumns+` FROM workflow_run
		WHERE workflow_id = $1 AND trigger = $2 AND trigger_ref = $3`, workflowID, trigger, ref))
}

// ListWorkflowRuns lists a workflow's runs, newest first.
func (s *Store) ListWorkflowRuns(ctx context.Context, workflowID string, p Page) ([]WorkflowRun, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+workflowRunColumns+` FROM workflow_run WHERE workflow_id = $1
		ORDER BY created_at DESC, goal_id LIMIT $2 OFFSET $3`, workflowID, p.limit(), p.Offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkflowRun
	for rows.Next() {
		r, err := scanWorkflowRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
