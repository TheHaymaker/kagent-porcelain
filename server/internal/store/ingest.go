package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Work item statuses. A received item is routed, then started (a bot session
// took it), or ends unrouted (no rule matched), ignored (a rule said to drop
// it) or failed (the bot could not be started after every attempt).
const (
	WorkReceived = "received"
	WorkRouted   = "routed"
	WorkStarted  = "started"
	WorkUnrouted = "unrouted"
	WorkIgnored  = "ignored"
	WorkFailed   = "failed"
)

// Routing outcomes.
const (
	RouteRouted   = "routed"
	RouteIgnored  = "ignored"
	RouteUnrouted = "unrouted"
)

// WorkItem is one piece of incoming work, normalised from its source.
type WorkItem struct {
	ID     string
	Source string
	Kind   string
	// State is the source's own state: a pipeline's status, a merge
	// request's action, an alert's firing or resolved.
	State      string
	ExternalID string
	DedupeKey  string
	// ThreadKey groups items about the same thing (one merge request, one
	// issue, one incident), so a later event can resume the earlier session.
	ThreadKey  string
	Title      string
	Body       string
	Links      []string
	Reporter   string
	DirectedBy string
	Labels     []string
	Component  string
	Project    string
	Pipeline   string
	AlertName  string
	// ReplyTo says where write-back goes, in the source's own terms.
	ReplyTo       map[string]string
	RawPayloadRef string
	CrewID        string
	Bot           string
	SessionID     string
	Status        string
	Attempts      int
	LastError     string
	ReceivedAt    time.Time
	UpdatedAt     time.Time
	// IntegrationID is the integration it came through (ADR 0017), if any.
	IntegrationID string
}

const workItemColumns = `id, source, kind, state, external_id, dedupe_key, thread_key, title, body, links, reporter, directed_by, labels,
	component, project, pipeline, alert_name, reply_to, raw_payload_ref, crew_id, bot, session_id, status, attempts, last_error,
	received_at, updated_at, integration_id`

func scanWorkItem(row pgx.Row) (WorkItem, error) {
	var w WorkItem
	var reply []byte
	err := row.Scan(&w.ID, &w.Source, &w.Kind, &w.State, &w.ExternalID, &w.DedupeKey, &w.ThreadKey, &w.Title, &w.Body, &w.Links, &w.Reporter,
		&w.DirectedBy, &w.Labels, &w.Component, &w.Project, &w.Pipeline, &w.AlertName, &reply, &w.RawPayloadRef, &w.CrewID, &w.Bot,
		&w.SessionID, &w.Status, &w.Attempts, &w.LastError, &w.ReceivedAt, &w.UpdatedAt, &w.IntegrationID)
	if err == nil && len(reply) > 0 {
		err = json.Unmarshal(reply, &w.ReplyTo)
	}
	return w, mapErr(err)
}

// ReceiveWorkItem records an item unless one with the same dedupe key
// exists, in which case it returns that one and created is false. The raw
// payload is kept only for a new item.
func (s *Store) ReceiveWorkItem(ctx context.Context, w WorkItem, payload []byte) (out WorkItem, created bool, err error) {
	if w.ID == "" {
		w.ID = NewID("wi")
	}
	if w.Status == "" {
		w.Status = WorkReceived
	}
	if w.Links == nil {
		w.Links = []string{}
	}
	if w.Labels == nil {
		w.Labels = []string{}
	}
	if w.ReceivedAt.IsZero() {
		w.ReceivedAt = s.now()
	}
	if w.ReplyTo == nil {
		w.ReplyTo = map[string]string{}
	}
	reply, err := json.Marshal(w.ReplyTo)
	if err != nil {
		return w, false, err
	}
	if len(payload) > 0 && json.Valid(payload) {
		w.RawPayloadRef = NewID("wip")
	} else {
		payload = nil
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		out, err = scanWorkItem(tx.QueryRow(ctx, `
			INSERT INTO work_item (id, source, kind, state, external_id, dedupe_key, thread_key, title, body, links, reporter, directed_by, labels,
				component, project, pipeline, alert_name, reply_to, raw_payload_ref, crew_id, bot, status, received_at, integration_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24)
			ON CONFLICT (dedupe_key) DO NOTHING RETURNING `+workItemColumns,
			w.ID, w.Source, w.Kind, w.State, w.ExternalID, w.DedupeKey, w.ThreadKey, w.Title, w.Body, w.Links, w.Reporter, w.DirectedBy, w.Labels,
			w.Component, w.Project, w.Pipeline, w.AlertName, reply, w.RawPayloadRef, w.CrewID, w.Bot, w.Status, w.ReceivedAt, w.IntegrationID))
		if errors.Is(err, ErrNotFound) {
			out, err = scanWorkItem(tx.QueryRow(ctx, `SELECT `+workItemColumns+` FROM work_item WHERE dedupe_key = $1`, w.DedupeKey))
			return err
		}
		if err != nil {
			return err
		}
		created = true
		if payload != nil {
			_, err = tx.Exec(ctx, `INSERT INTO work_item_payload (id, received_at, payload) VALUES ($1, $2, $3)`, w.RawPayloadRef, w.ReceivedAt, payload)
		}
		return mapErr(err)
	})
	return out, created, err
}

// GetWorkItem returns one item.
func (s *Store) GetWorkItem(ctx context.Context, id string) (WorkItem, error) {
	return scanWorkItem(s.pool.QueryRow(ctx, `SELECT `+workItemColumns+` FROM work_item WHERE id = $1`, id))
}

// WorkItemPayload returns the raw payload an item was normalised from.
func (s *Store) WorkItemPayload(ctx context.Context, ref string) (json.RawMessage, error) {
	var b []byte
	err := s.pool.QueryRow(ctx, `SELECT payload FROM work_item_payload WHERE id = $1`, ref).Scan(&b)
	return b, mapErr(err)
}

// WorkItemFilter narrows ListWorkItems. Empty fields match everything.
type WorkItemFilter struct {
	Source string
	Status string
	CrewID string
	Bot    string
	// CrewIDs, when not nil, limits results to these crews.
	CrewIDs []string
}

// ListWorkItems lists items, newest first.
func (s *Store) ListWorkItems(ctx context.Context, f WorkItemFilter, page Page) ([]WorkItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+workItemColumns+` FROM work_item
		WHERE ($1 = '' OR source = $1) AND ($2 = '' OR status = $2) AND ($3 = '' OR crew_id = $3) AND ($4 = '' OR bot = $4)
		  AND ($5::text[] IS NULL OR crew_id = ANY($5))
		ORDER BY received_at DESC, id LIMIT $6 OFFSET $7`,
		f.Source, f.Status, f.CrewID, f.Bot, f.CrewIDs, page.limit(), page.Offset)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (WorkItem, error) { return scanWorkItem(r) })
}

// ThreadSession returns the most recent bot session that worked on another
// item in the same thread, so a new event can resume it. Empty if none.
func (s *Store) ThreadSession(ctx context.Context, threadKey, exceptID string) (string, error) {
	if threadKey == "" {
		return "", nil
	}
	var id string
	err := s.pool.QueryRow(ctx, `SELECT session_id FROM work_item
		WHERE thread_key = $1 AND id <> $2 AND session_id <> '' ORDER BY received_at DESC LIMIT 1`, threadKey, exceptID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// ThreadsWithWork returns which of the thread keys already have a work
// item, whatever its status: an import skips issues Workbench already has.
func (s *Store) ThreadsWithWork(ctx context.Context, keys []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT thread_key FROM work_item WHERE thread_key = ANY($1)`, keys)
	if err != nil {
		return nil, err
	}
	have, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, k := range have {
		out[k] = true
	}
	return out, nil
}

// WorkItemForSession returns the latest item a bot session was started or
// resumed for: the one its replies go to.
func (s *Store) WorkItemForSession(ctx context.Context, sessionID string) (WorkItem, error) {
	if sessionID == "" {
		return WorkItem{}, ErrNotFound
	}
	return scanWorkItem(s.pool.QueryRow(ctx, `SELECT `+workItemColumns+` FROM work_item
		WHERE session_id = $1 ORDER BY received_at DESC, id DESC LIMIT 1`, sessionID))
}

// WorkItemUpdate is the outcome of routing and starting an item.
type WorkItemUpdate struct {
	Status    string
	CrewID    string
	Bot       string
	SessionID string
	LastError string
	// Attempt counts this as one more try at starting the item.
	Attempt bool
}

// UpdateWorkItem records what happened to an item.
func (s *Store) UpdateWorkItem(ctx context.Context, id string, u WorkItemUpdate) (WorkItem, error) {
	inc := 0
	if u.Attempt {
		inc = 1
	}
	return scanWorkItem(s.pool.QueryRow(ctx, `UPDATE work_item
		SET status = $2, crew_id = $3, bot = $4, session_id = CASE WHEN $5 = '' THEN session_id ELSE $5 END,
		    last_error = $6, attempts = attempts + $7, updated_at = now()
		WHERE id = $1 RETURNING `+workItemColumns, id, u.Status, u.CrewID, u.Bot, u.SessionID, u.LastError, inc))
}

// RoutingDecision records which rule matched an item, if any, and what it said.
type RoutingDecision struct {
	ID           string
	WorkItemID   string
	DecidedAt    time.Time
	RulesVersion string
	Rule         string
	Outcome      string
	Bot          string
	CrewID       string
	Reason       string
	Replay       bool
}

const routingColumns = `id, work_item_id, decided_at, rules_version, rule, outcome, bot, crew_id, reason, replay`

func scanRouting(row pgx.Row) (RoutingDecision, error) {
	var d RoutingDecision
	err := row.Scan(&d.ID, &d.WorkItemID, &d.DecidedAt, &d.RulesVersion, &d.Rule, &d.Outcome, &d.Bot, &d.CrewID, &d.Reason, &d.Replay)
	return d, mapErr(err)
}

// AddRoutingDecision appends a decision.
func (s *Store) AddRoutingDecision(ctx context.Context, d RoutingDecision) (RoutingDecision, error) {
	if d.ID == "" {
		d.ID = NewID("rd")
	}
	return scanRouting(s.pool.QueryRow(ctx, `INSERT INTO routing_decision (id, work_item_id, rules_version, rule, outcome, bot, crew_id, reason, replay)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+routingColumns,
		d.ID, d.WorkItemID, d.RulesVersion, d.Rule, d.Outcome, d.Bot, d.CrewID, d.Reason, d.Replay))
}

// RoutingFilter narrows ListRoutingDecisions.
type RoutingFilter struct {
	WorkItemID string
	CrewID     string
	Outcome    string
	CrewIDs    []string
}

// ListRoutingDecisions lists decisions, newest first.
func (s *Store) ListRoutingDecisions(ctx context.Context, f RoutingFilter, page Page) ([]RoutingDecision, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+routingColumns+` FROM routing_decision
		WHERE ($1 = '' OR work_item_id = $1) AND ($2 = '' OR crew_id = $2) AND ($3 = '' OR outcome = $3)
		  AND ($4::text[] IS NULL OR crew_id = ANY($4))
		ORDER BY decided_at DESC, id LIMIT $5 OFFSET $6`,
		f.WorkItemID, f.CrewID, f.Outcome, f.CrewIDs, page.limit(), page.Offset)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (RoutingDecision, error) { return scanRouting(r) })
}
