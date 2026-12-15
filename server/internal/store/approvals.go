package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
)

// Approval states.
const (
	ApprovalPending    = "pending"
	ApprovalApproved   = "approved"
	ApprovalRejected   = "rejected"
	ApprovalSuperseded = "superseded"
)

// Call is one tool call an approval covers, with its kind.
type Call struct {
	hitl.Tool
	Kind policy.Kind `json:"kind"`
}

// Approval wraps one kagent HITL pause.
type Approval struct {
	ID                 string
	Fingerprint        string
	State              string
	SessionID          string
	TaskID             string
	Agent              string
	RequesterID        string
	Kind               policy.Kind
	Hint               string
	Calls              []Call
	ApproverGroups     []string
	ApproverIDs        []string
	RequesterMayDecide bool
	AppID              string
	DecidedByID        string
	Decisions          []hitl.Decision
	Reason             string
	Delivered          bool
	CreatedAt          time.Time
	DecidedAt          *time.Time
	// Review is the approval reviewer bot's part (P3.10); zero when no bot
	// reviews the approval.
	Review Review
	// Reversal is set when a maintainer reversed an approval the bot gave.
	Reversal *Reversal
	// RequestedBy is who asked for the approval when that is not its
	// requester (a platform engineer promoting someone's app). They never
	// decide it.
	RequestedBy string
	// SteererIDs are the crew members who steered the approval's session.
	// They never decide it.
	SteererIDs []string
}

// Review statuses.
const (
	// ReviewReviewing: the reviewer bot has the request and nobody has
	// been asked yet.
	ReviewReviewing = "reviewing"
	// ReviewApproved: the bot approved a routine request.
	ReviewApproved = "approved"
	// ReviewEscalated: the request went to a crew maintainer.
	ReviewEscalated = "escalated"
)

// Review is what the approval reviewer did with a request, and why.
type Review struct {
	CrewID  string `json:"crewId,omitempty"`
	BotID   string `json:"botId,omitempty"`
	BotName string `json:"botName,omitempty"`
	Status  string `json:"status,omitempty"`
	// Rule is the review rule that made the request routine or risky.
	Rule  string        `json:"rule,omitempty"`
	Risks []policy.Risk `json:"risks,omitempty"`
	// Facts are what the request said about itself.
	Facts policy.ReviewFacts `json:"facts"`
	// BotOwnerID is the person the reviewer bot runs as. They are never
	// the requester (review A9a).
	BotOwnerID string `json:"botOwnerId,omitempty"`
	// Reasons are the bot's own words, or Workbench's when no bot looked.
	Reasons    string     `json:"reasons,omitempty"`
	ReviewedAt *time.Time `json:"reviewedAt,omitempty"`
}

// Reversal is a maintainer undoing an approval the reviewer bot gave.
type Reversal struct {
	ByID   string
	At     time.Time
	Reason string
}

// Routing returns the approval's routing for permission checks.
func (a Approval) Routing() policy.Routing {
	return policy.Routing{Kind: a.Kind, RequesterID: a.RequesterID, ApproverGroups: a.ApproverGroups,
		ApproverIDs: a.ApproverIDs, RequesterMayDecide: a.RequesterMayDecide, Excluded: a.Excluded(),
		Reviewing:     a.State == ApprovalPending && a.Review.Status == ReviewReviewing,
		NamedByReview: a.Review.Status == ReviewEscalated || a.Review.Status == ReviewApproved}
}

// Excluded are the people other than the requester who may never decide
// the approval: who asked for it and who steered its session.
func (a Approval) Excluded() []string {
	out := slices.Clone(a.SteererIDs)
	if a.RequestedBy != "" && a.RequestedBy != a.RequesterID && !slices.Contains(out, a.RequestedBy) {
		out = append(out, a.RequestedBy)
	}
	return out
}

// Request rebuilds the HITL request the approval answers.
func (a Approval) Request() hitl.Request {
	tools := make([]hitl.Tool, len(a.Calls))
	for i, c := range a.Calls {
		tools[i] = c.Tool
	}
	return hitl.Request{Kind: hitl.KindToolApproval, TaskID: a.TaskID, ContextID: a.SessionID, Hint: a.Hint, Tools: tools}
}

const approvalColumns = `id, fingerprint, state, session_id, task_id, agent, requester_id, kind, hint, calls,
	approver_groups, approver_ids, requester_may_decide, app_id, decided_by_id, decisions, reason, delivered,
	created_at, decided_at, review, reversed_by_id, reversed_at, reverse_reason, requested_by, steerer_ids`

func scanApproval(row pgx.Row) (Approval, error) {
	var a Approval
	var calls, decisions, review []byte
	var reversedBy, reverseReason string
	var reversedAt *time.Time
	err := row.Scan(&a.ID, &a.Fingerprint, &a.State, &a.SessionID, &a.TaskID, &a.Agent, &a.RequesterID, &a.Kind, &a.Hint,
		&calls, &a.ApproverGroups, &a.ApproverIDs, &a.RequesterMayDecide, &a.AppID, &a.DecidedByID, &decisions,
		&a.Reason, &a.Delivered, &a.CreatedAt, &a.DecidedAt, &review, &reversedBy, &reversedAt, &reverseReason,
		&a.RequestedBy, &a.SteererIDs)
	if err != nil {
		return a, mapErr(err)
	}
	if err := json.Unmarshal(review, &a.Review); err != nil {
		return a, fmt.Errorf("approval %s review: %w", a.ID, err)
	}
	if reversedAt != nil {
		a.Reversal = &Reversal{ByID: reversedBy, At: *reversedAt, Reason: reverseReason}
	}
	if err := json.Unmarshal(calls, &a.Calls); err != nil {
		return a, fmt.Errorf("approval %s calls: %w", a.ID, err)
	}
	if err := json.Unmarshal(decisions, &a.Decisions); err != nil {
		return a, fmt.Errorf("approval %s decisions: %w", a.ID, err)
	}
	return a, nil
}

func collectApprovals(rows pgx.Rows, err error) ([]Approval, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CreateApproval inserts an approval unless one with the same fingerprint
// exists, in which case it returns the existing one and created=false.
func (s *Store) CreateApproval(ctx context.Context, a Approval) (Approval, bool, error) {
	if a.ID == "" {
		a.ID = NewID("apr")
	}
	calls, err := json.Marshal(a.Calls)
	if err != nil {
		return a, false, err
	}
	if a.ApproverGroups == nil {
		a.ApproverGroups = []string{}
	}
	if a.ApproverIDs == nil {
		a.ApproverIDs = []string{}
	}
	steerers := slices.DeleteFunc(slices.Clone(a.SteererIDs), func(id string) bool { return id == a.RequesterID })
	if steerers == nil {
		steerers = []string{}
	}
	review := []byte("{}")
	if a.Review.Status != "" {
		if review, err = json.Marshal(a.Review); err != nil {
			return a, false, err
		}
	}
	row := s.pool.QueryRow(ctx, `
		INSERT INTO approval (id, fingerprint, state, session_id, task_id, agent, requester_id, kind, hint, calls,
			approver_groups, approver_ids, requester_may_decide, app_id, review, requested_by, steerer_ids)
		VALUES ($1, $2, 'pending', $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		ON CONFLICT (fingerprint) DO NOTHING
		RETURNING `+approvalColumns,
		a.ID, a.Fingerprint, a.SessionID, a.TaskID, a.Agent, a.RequesterID, a.Kind, a.Hint, calls,
		a.ApproverGroups, a.ApproverIDs, a.RequesterMayDecide, a.AppID, review, requestedBy(a), steerers)
	created, err := scanApproval(row)
	if err == nil {
		return created, true, nil
	}
	if err != ErrNotFound {
		return a, false, err
	}
	existing, err := s.GetApprovalByFingerprint(ctx, a.Fingerprint)
	return existing, false, err
}

// GetApproval returns an approval by ID.
func (s *Store) GetApproval(ctx context.Context, id string) (Approval, error) {
	return scanApproval(s.pool.QueryRow(ctx, `SELECT `+approvalColumns+` FROM approval WHERE id = $1`, id))
}

// GetApprovalByFingerprint returns the approval for an exact pause.
func (s *Store) GetApprovalByFingerprint(ctx context.Context, fp string) (Approval, error) {
	return scanApproval(s.pool.QueryRow(ctx, `SELECT `+approvalColumns+` FROM approval WHERE fingerprint = $1`, fp))
}

// ListSessionApprovals returns a session's approvals, oldest first.
func (s *Store) ListSessionApprovals(ctx context.Context, sessionID string) ([]Approval, error) {
	return collectApprovals(s.pool.Query(ctx, `SELECT `+approvalColumns+` FROM approval WHERE session_id = $1 ORDER BY created_at`, sessionID))
}

// ListPendingForDecider returns pending approvals a decider may see as theirs
// to decide: routed to one of their groups or to them by name, excluding
// their own requests unless the requester may decide. MayDecide remains the
// authority; this query only narrows the candidates.
func (s *Store) ListPendingForDecider(ctx context.Context, personID string, groups []string, page Page) ([]Approval, error) {
	if groups == nil {
		groups = []string{}
	}
	return collectApprovals(s.pool.Query(ctx, `SELECT `+approvalColumns+` FROM approval
		WHERE state = 'pending' AND (approver_groups && $2 OR $1 = ANY(approver_ids) OR (requester_id = $1 AND requester_may_decide))
			AND requested_by <> $1 AND NOT ($1 = ANY(steerer_ids)) AND review->>'status' IS DISTINCT FROM 'reviewing'
		ORDER BY created_at LIMIT $3 OFFSET $4`, personID, groups, page.limit(), page.Offset))
}

// ListByRequester returns approvals on a requester's conversations, newest first.
func (s *Store) ListByRequester(ctx context.Context, personID string, page Page) ([]Approval, error) {
	return collectApprovals(s.pool.Query(ctx, `SELECT `+approvalColumns+` FROM approval WHERE requester_id = $1
		ORDER BY created_at DESC LIMIT $2 OFFSET $3`, personID, page.limit(), page.Offset))
}

// ListDecidedBy returns approvals a person decided, newest first.
func (s *Store) ListDecidedBy(ctx context.Context, personID string, page Page) ([]Approval, error) {
	return collectApprovals(s.pool.Query(ctx, `SELECT `+approvalColumns+` FROM approval WHERE decided_by_id = $1
		ORDER BY decided_at DESC LIMIT $2 OFFSET $3`, personID, page.limit(), page.Offset))
}

// ListUndelivered returns decided approvals whose answer has not yet reached
// the task, newest first: a backlog of old ones that cannot be delivered must
// not keep a new decision waiting.
func (s *Store) ListUndelivered(ctx context.Context, limit int) ([]Approval, error) {
	return collectApprovals(s.pool.Query(ctx, `SELECT `+approvalColumns+` FROM approval
		WHERE state IN ('approved', 'rejected') AND NOT delivered ORDER BY decided_at DESC LIMIT $1`, limit))
}

// Decide records a decision on a pending approval. It fails with ErrConflict
// if the approval is no longer pending, so two deciders cannot both win.
func (s *Store) Decide(ctx context.Context, id, deciderID string, approved bool, decisions []hitl.Decision, reason string) (Approval, error) {
	state := ApprovalRejected
	if approved {
		state = ApprovalApproved
	}
	d, err := json.Marshal(decisions)
	if err != nil {
		return Approval{}, err
	}
	// The approval's "approval needed" notices are resolved in the same
	// statement: nobody is asked for a decision already made.
	a, err := scanApproval(s.pool.QueryRow(ctx, `
		WITH decided AS (
			UPDATE approval SET state = $2, decided_by_id = $3, decisions = $4, reason = $5, decided_at = now()
			WHERE id = $1 AND state = 'pending'
			RETURNING `+approvalColumns+`
		), resolved AS (`+resolveApprovalNotices+`n.approval_id IN (SELECT id FROM decided))
		SELECT `+approvalColumns+` FROM decided`, id, state, deciderID, d, reason))
	if err == ErrNotFound {
		if _, getErr := s.GetApproval(ctx, id); getErr != nil {
			return Approval{}, getErr
		}
		return Approval{}, fmt.Errorf("%w: approval %s is no longer pending", ErrConflict, id)
	}
	return a, err
}

// MarkDelivered records that a decision reached the paused task.
func (s *Store) MarkDelivered(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE approval SET delivered = true WHERE id = $1`, id)
	return err
}

// SupersedePending marks a task's pending approvals superseded, except the
// one with keepFingerprint, and resolves their "approval needed" notices. It
// returns the approvals it changed.
func (s *Store) SupersedePending(ctx context.Context, taskID, keepFingerprint string) ([]Approval, error) {
	return collectApprovals(s.pool.Query(ctx, `
		WITH superseded AS (
			UPDATE approval SET state = 'superseded', decided_at = now()
			WHERE task_id = $1 AND state = 'pending' AND fingerprint <> $2 RETURNING `+approvalColumns+`
		), resolved AS (`+resolveApprovalNotices+`n.approval_id IN (SELECT id FROM superseded))
		SELECT `+approvalColumns+` FROM superseded`, taskID, keepFingerprint))
}

// Reassign adds a named approver to a pending approval.
func (s *Store) Reassign(ctx context.Context, id, assigneeID string) (Approval, error) {
	a, err := scanApproval(s.pool.QueryRow(ctx, `
		UPDATE approval SET approver_ids = array_append(array_remove(approver_ids, $2), $2)
		WHERE id = $1 AND state = 'pending' RETURNING `+approvalColumns, id, assigneeID))
	if err == ErrNotFound {
		return Approval{}, fmt.Errorf("%w: approval %s is no longer pending", ErrConflict, id)
	}
	return a, err
}

// RecordSteer records that a person sent a message into a session they did
// not create, and names them on the session's pending approvals other than
// their own, in one statement. Approvals the session raises later copy them
// from SessionSteerers.
func (s *Store) RecordSteer(ctx context.Context, sessionID, personID string) error {
	if sessionID == "" || personID == "" {
		return fmt.Errorf("record a steer: need a session and a person")
	}
	_, err := s.pool.Exec(ctx, `
		WITH steered AS (
			INSERT INTO session_steerer (session_id, person_id) VALUES ($1, $2) ON CONFLICT DO NOTHING
		)
		UPDATE approval SET steerer_ids = array_append(array_remove(steerer_ids, $2), $2)
		WHERE session_id = $1 AND state = 'pending' AND requester_id <> $2`, sessionID, personID)
	return err
}

// SessionSteerers returns everyone who steered a session, in the order
// they first did.
func (s *Store) SessionSteerers(ctx context.Context, sessionID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT person_id FROM session_steerer WHERE session_id = $1 ORDER BY first_at, person_id`, sessionID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SetReview records the reviewer's part in a pending approval. With from
// set, it changes the review only while its status is from, so a bot's
// verdict and a timeout cannot both apply.
func (s *Store) SetReview(ctx context.Context, id, from string, r Review) (Approval, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return Approval{}, err
	}
	a, err := scanApproval(s.pool.QueryRow(ctx, `
		UPDATE approval SET review = $2 WHERE id = $1 AND ($3 = '' OR review->>'status' = $3)
		RETURNING `+approvalColumns, id, b, from))
	if err == ErrNotFound {
		if _, getErr := s.GetApproval(ctx, id); getErr != nil {
			return Approval{}, getErr
		}
		return Approval{}, fmt.Errorf("%w: approval %s's review is no longer %s", ErrConflict, id, from)
	}
	return a, err
}

// Escalate routes a pending approval to named people and groups, replacing
// its routing, and records the review in the same statement.
func (s *Store) Escalate(ctx context.Context, id string, ids, groups []string, r Review) (Approval, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return Approval{}, err
	}
	if ids == nil {
		ids = []string{}
	}
	if groups == nil {
		groups = []string{}
	}
	a, err := scanApproval(s.pool.QueryRow(ctx, `
		UPDATE approval SET review = $2, approver_ids = $3, approver_groups = $4
		WHERE id = $1 AND state = 'pending' AND review->>'status' = 'reviewing' RETURNING `+approvalColumns, id, b, ids, groups))
	if err == ErrNotFound {
		return Approval{}, fmt.Errorf("%w: approval %s is no longer pending", ErrConflict, id)
	}
	return a, err
}

// ReviewApprove records the reviewer bot approving a pending request it
// was handed, with its review and the people who may reverse it, in one
// statement: the approval, the review and the routing cannot disagree.
func (s *Store) ReviewApprove(ctx context.Context, id, deciderID string, decisions []hitl.Decision, reason string, ids, groups []string, r Review) (Approval, error) {
	d, err := json.Marshal(decisions)
	if err != nil {
		return Approval{}, err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return Approval{}, err
	}
	if ids == nil {
		ids = []string{}
	}
	if groups == nil {
		groups = []string{}
	}
	a, err := scanApproval(s.pool.QueryRow(ctx, `
		WITH decided AS (
			UPDATE approval SET state = 'approved', decided_by_id = $2, decisions = $3, reason = $4, decided_at = now(),
				review = $5, approver_ids = $6, approver_groups = $7
			WHERE id = $1 AND state = 'pending' AND review->>'status' = 'reviewing'
			RETURNING `+approvalColumns+`
		), resolved AS (`+resolveApprovalNotices+`n.approval_id IN (SELECT id FROM decided))
		SELECT `+approvalColumns+` FROM decided`, id, deciderID, d, reason, b, ids, groups))
	if err == ErrNotFound {
		if _, getErr := s.GetApproval(ctx, id); getErr != nil {
			return Approval{}, getErr
		}
		return Approval{}, fmt.Errorf("%w: approval %s is no longer waiting for its reviewer", ErrConflict, id)
	}
	return a, err
}

// ListReviewing returns requests still with the reviewer bot that were
// opened before the cutoff.
func (s *Store) ListReviewing(ctx context.Context, before time.Time, limit int) ([]Approval, error) {
	return collectApprovals(s.pool.Query(ctx, `SELECT `+approvalColumns+` FROM approval
		WHERE state = 'pending' AND review->>'status' = 'reviewing' AND created_at < $1 ORDER BY created_at LIMIT $2`, before, limit))
}

// Reverse records a maintainer reversing an approved approval. It fails
// with ErrConflict if it is not approved or was already reversed.
func (s *Store) Reverse(ctx context.Context, id, byID, reason string) (Approval, error) {
	a, err := scanApproval(s.pool.QueryRow(ctx, `
		UPDATE approval SET reversed_by_id = $2, reversed_at = now(), reverse_reason = $3
		WHERE id = $1 AND state = 'approved' AND reversed_at IS NULL RETURNING `+approvalColumns, id, byID, reason))
	if err == ErrNotFound {
		if _, getErr := s.GetApproval(ctx, id); getErr != nil {
			return Approval{}, getErr
		}
		return Approval{}, fmt.Errorf("%w: approval %s is not an approval that stands", ErrConflict, id)
	}
	return a, err
}

// ApprovedDataSources lists the data sources of a crew's reviewed requests
// that were approved and not reversed: what counts as "not new" for the
// approval reviewer's rules.
func (s *Store) ApprovedDataSources(ctx context.Context, crewID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT jsonb_array_elements_text(COALESCE(review->'facts'->'dataSources', '[]'::jsonb))
		FROM approval WHERE review->>'crewId' = $1 AND state = 'approved' AND reversed_at IS NULL ORDER BY 1`, crewID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// LatestApprovalForApp returns the newest approval tied to an app, if any.
func (s *Store) LatestApprovalForApp(ctx context.Context, appID string) (Approval, error) {
	return scanApproval(s.pool.QueryRow(ctx, `SELECT `+approvalColumns+` FROM approval WHERE app_id = $1 ORDER BY created_at DESC LIMIT 1`, appID))
}

// RememberedAnswer is an answer applied automatically to identical later calls.
type RememberedAnswer struct {
	ID        string
	PersonID  string
	Scope     string // "conversation" or "always"
	ToolName  string
	Agent     string
	SessionID string
	Approved  bool
	CreatedAt time.Time
}

// Remember stores (or replaces) a remembered answer.
func (s *Store) Remember(ctx context.Context, r RememberedAnswer) (RememberedAnswer, error) {
	if r.Scope == "always" {
		r.SessionID = ""
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO remembered_answer (id, person_id, scope, tool_name, agent, session_id, approved)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (person_id, scope, tool_name, agent, session_id) DO UPDATE SET approved = EXCLUDED.approved, created_at = now()
		RETURNING id, created_at`, NewID("rem"), r.PersonID, r.Scope, r.ToolName, r.Agent, r.SessionID, r.Approved).
		Scan(&r.ID, &r.CreatedAt)
	return r, mapErr(err)
}

// FindRemembered returns the answer that applies to a call, preferring the
// conversation-scoped one.
func (s *Store) FindRemembered(ctx context.Context, personID, agent, sessionID, tool string) (RememberedAnswer, error) {
	var r RememberedAnswer
	err := s.pool.QueryRow(ctx, `
		SELECT id, person_id, scope, tool_name, agent, session_id, approved, created_at FROM remembered_answer
		WHERE person_id = $1 AND agent = $2 AND tool_name = $4 AND (scope = 'always' OR session_id = $3)
		ORDER BY (scope = 'conversation') DESC LIMIT 1`, personID, agent, sessionID, tool).
		Scan(&r.ID, &r.PersonID, &r.Scope, &r.ToolName, &r.Agent, &r.SessionID, &r.Approved, &r.CreatedAt)
	return r, mapErr(err)
}

// ListRemembered returns a person's remembered answers.
func (s *Store) ListRemembered(ctx context.Context, personID string) ([]RememberedAnswer, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, person_id, scope, tool_name, agent, session_id, approved, created_at
		FROM remembered_answer WHERE person_id = $1 ORDER BY created_at DESC`, personID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RememberedAnswer
	for rows.Next() {
		var r RememberedAnswer
		if err := rows.Scan(&r.ID, &r.PersonID, &r.Scope, &r.ToolName, &r.Agent, &r.SessionID, &r.Approved, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Forget deletes one of a person's remembered answers.
func (s *Store) Forget(ctx context.Context, personID, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM remembered_answer WHERE person_id = $1 AND id = $2`, personID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// requestedBy is what the approval records as its asker: nobody when the
// requester asked themselves.
func requestedBy(a Approval) string {
	if a.RequestedBy == a.RequesterID {
		return ""
	}
	return a.RequestedBy
}
