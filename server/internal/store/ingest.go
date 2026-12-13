package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	// StartQueuedAt is set while a start waits for a free slot (ADR 0021
	// decision 11); nil otherwise.
	StartQueuedAt *time.Time
	// AppID is the linked app the item is about (P5.1), stamped from its
	// integration when it is received; empty when there is none.
	AppID string
}

const workItemColumns = `id, source, kind, state, external_id, dedupe_key, thread_key, title, body, links, reporter, directed_by, labels,
	component, project, pipeline, alert_name, reply_to, raw_payload_ref, crew_id, bot, session_id, status, attempts, last_error,
	received_at, updated_at, integration_id, start_queued_at, app_id`

func scanWorkItem(row pgx.Row) (WorkItem, error) {
	var w WorkItem
	var reply []byte
	err := row.Scan(&w.ID, &w.Source, &w.Kind, &w.State, &w.ExternalID, &w.DedupeKey, &w.ThreadKey, &w.Title, &w.Body, &w.Links, &w.Reporter,
		&w.DirectedBy, &w.Labels, &w.Component, &w.Project, &w.Pipeline, &w.AlertName, &reply, &w.RawPayloadRef, &w.CrewID, &w.Bot,
		&w.SessionID, &w.Status, &w.Attempts, &w.LastError, &w.ReceivedAt, &w.UpdatedAt, &w.IntegrationID, &w.StartQueuedAt, &w.AppID)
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
				component, project, pipeline, alert_name, reply_to, raw_payload_ref, crew_id, bot, status, received_at, integration_id, app_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24,
				COALESCE((SELECT app_id FROM integration WHERE id = $24), ''))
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
	// IntegrationID limits results to the work one integration brought in.
	IntegrationID string
	// CrewIDs, when not nil, limits results to these crews.
	CrewIDs []string
	// AppID limits results to one app's items.
	AppID string
}

// ListWorkItems lists items, newest first.
func (s *Store) ListWorkItems(ctx context.Context, f WorkItemFilter, page Page) ([]WorkItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+workItemColumns+` FROM work_item
		WHERE ($1 = '' OR source = $1) AND ($2 = '' OR status = $2) AND ($3 = '' OR crew_id = $3) AND ($4 = '' OR bot = $4)
		  AND ($5::text[] IS NULL OR crew_id = ANY($5)) AND ($8 = '' OR integration_id = $8)
		  AND ($9 = '' OR app_id = $9)
		ORDER BY received_at DESC, id LIMIT $6 OFFSET $7`,
		f.Source, f.Status, f.CrewID, f.Bot, f.CrewIDs, page.limit(), page.Offset, f.IntegrationID, f.AppID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (WorkItem, error) { return scanWorkItem(r) })
}

// ThreadSession returns the most recent session that the same bot of the
// same crew had on another item in the thread, so a new event can resume
// it. Empty if none. Another bot's session is never offered: after a
// handoff, the bot that holds the thread must not continue the triage
// bot's conversation, nor the other way round (ADR 0020 section 8).
func (s *Store) ThreadSession(ctx context.Context, threadKey, exceptID, crewID, bot string) (string, error) {
	if threadKey == "" || bot == "" {
		return "", nil
	}
	var id string
	err := s.pool.QueryRow(ctx, `SELECT session_id FROM work_item
		WHERE thread_key = $1 AND id <> $2 AND session_id <> '' AND crew_id = $3 AND bot = $4
		ORDER BY received_at DESC LIMIT 1`, threadKey, exceptID, crewID, bot).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// ThreadCrew is the crew of the newest work item in a thread that has one:
// the crew holding that issue or conversation. ErrNotFound if none does.
func (s *Store) ThreadCrew(ctx context.Context, threadKey string) (string, error) {
	if threadKey == "" {
		return "", ErrNotFound
	}
	var crew string
	err := s.pool.QueryRow(ctx, `SELECT crew_id FROM work_item WHERE thread_key = $1 AND crew_id <> ''
		ORDER BY received_at DESC, id DESC LIMIT 1`, threadKey).Scan(&crew)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return crew, err
}

// ThreadHandedOff returns the latest other item in the thread when it was
// handed off by a bot (a routing decision whose rule starts "handoff:") or
// followed such a handoff ("thread:"), so a later event in the thread goes
// to the bot that holds it. ErrNotFound when the thread's latest item was
// never handed off. A review round ("review-round:…", a reviewer's hand-back
// included) does not hold the thread: the merge request's next update goes
// back to its reviewer.
func (s *Store) ThreadHandedOff(ctx context.Context, threadKey, exceptID string) (WorkItem, error) {
	if threadKey == "" {
		return WorkItem{}, ErrNotFound
	}
	latest, err := scanWorkItem(s.pool.QueryRow(ctx, `SELECT `+workItemColumns+` FROM work_item
		WHERE thread_key = $1 AND id <> $2 AND status <> 'received' ORDER BY received_at DESC, id DESC LIMIT 1`, threadKey, exceptID))
	if err != nil {
		return latest, err
	}
	// The latest item holds the thread when it was handed off, or was
	// itself routed to the thread's holder (rule thread:<item>).
	var held bool
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM routing_decision WHERE work_item_id = $1
		AND (rule LIKE 'handoff:%' OR rule LIKE 'thread:%'))`, latest.ID).Scan(&held)
	if err != nil {
		return latest, err
	}
	if !held {
		return WorkItem{}, ErrNotFound
	}
	return latest, nil
}

// WorkItemHandedOff reports whether an item was ever handed off by a bot,
// or handed back by a reviewer: one hop per item (ADR 0021 decision 12).
func (s *Store) WorkItemHandedOff(ctx context.Context, id string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM routing_decision WHERE work_item_id = $1
		AND (rule LIKE 'handoff:%' OR rule LIKE $2))`, id, RuleReviewRound+"%:"+ReviewHandBack+"%").Scan(&ok)
	return ok, err
}

// RuleReviewRound prefixes the rule of a decision that woke the bot whose
// branch a merge request is on, for a review/fix round:
// "review-round:<n>:<how>", where how is ReviewComment or
// ReviewHandBack+"<reviewer>".
const RuleReviewRound = "review-round:"

// How a review round was started.
const (
	// ReviewComment: a person commented on the merge request.
	ReviewComment = "comment"
	// ReviewHandBack: the reviewer requested changes and handed the merge
	// request back ("handback:<reviewer>").
	ReviewHandBack = "handback:"
)

// AddReviewRound records d, a decision waking a merge request's branch bot
// for a review/fix round, as round n of the thread, at most limit rounds.
// A new round begins with the first wake, and with each wake after the
// merge request changed (a merge request event arrived since the last
// wake); a wake before it changed again (a second comment while the bot is
// still on it) is part of the same round. how is ReviewComment or
// ReviewHandBack+reviewer. Past the limit nothing is recorded and the error
// is ErrLimit. Like the CI watcher's runs (StartBotRunWithin) the rounds are
// counted under a lock, so two wakes at once cannot both slip under it.
func (s *Store) AddReviewRound(ctx context.Context, threadKey string, limit int, how string, d RoutingDecision) (RoutingDecision, int, error) {
	if threadKey == "" {
		return d, 0, errors.New("a review round needs a thread")
	}
	if d.ID == "" {
		d.ID = NewID("rd")
	}
	var out RoutingDecision
	var n int
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "review_round:"+threadKey); err != nil {
			return err
		}
		var last int
		var at time.Time
		err := tx.QueryRow(ctx, `SELECT split_part(d.rule, ':', 2)::int, d.decided_at FROM routing_decision d
			JOIN work_item w ON w.id = d.work_item_id
			WHERE w.thread_key = $1 AND d.rule ~ '^review-round:[0-9]+:'
			ORDER BY d.decided_at DESC, d.id DESC LIMIT 1`, threadKey).Scan(&last, &at)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			n = 1
		case err != nil:
			return err
		default:
			var changed bool
			// An update skipped for having no new commits (CodeNoNewCommits)
			// changed nothing, so it starts no round.
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM work_item w WHERE w.thread_key = $1 AND w.kind = 'merge_request'
				AND w.received_at > $2 AND NOT EXISTS (SELECT 1 FROM routing_decision rd WHERE rd.work_item_id = w.id AND rd.code = $3))`,
				threadKey, at, CodeNoNewCommits).Scan(&changed); err != nil {
				return err
			}
			n = last
			if changed {
				n = last + 1
			}
		}
		if limit > 0 && n > limit {
			return fmt.Errorf("%w: %d of %d review rounds used", ErrLimit, n-1, limit)
		}
		d.Rule = fmt.Sprintf("%s%d:%s", RuleReviewRound, n, how)
		// clock_timestamp, not now(): the transaction may have waited for
		// the lock, and the next round is told apart by this time.
		out, err = scanRouting(tx.QueryRow(ctx, `INSERT INTO routing_decision
				(id, work_item_id, rules_version, rule, outcome, bot, crew_id, reason, replay, code, decided_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, clock_timestamp()) RETURNING `+routingColumns,
			d.ID, d.WorkItemID, d.RulesVersion, d.Rule, d.Outcome, d.Bot, d.CrewID, d.Reason, d.Replay, d.Code))
		return err
	})
	return out, n, err
}

// CodeNoNewCommits is the routing decision code of a merge request event
// that was not reviewed because the bot routed to it last reviewed the same
// head commit (P1.30). Ingestion records it; review rounds do not count
// such an event as a change.
const CodeNoNewCommits = "review.no_new_commits"

// ReplyHeadSHA is the work item ReplyTo key holding a merge request
// event's head commit (GitLab's object_attributes.last_commit.id). It is
// not a write-back target.
const ReplyHeadSHA = "headSha"

// LastReviewedCommit returns the head commit recorded on the newest other
// merge request event in a thread that was routed to bot of crewID and
// started a session, and that session: what the bot last reviewed. ""
// when it reviewed none, or the event recorded no commit.
func (s *Store) LastReviewedCommit(ctx context.Context, threadKey, exceptID, crewID, bot string) (sha, sessionID string, err error) {
	if threadKey == "" || bot == "" {
		return "", "", nil
	}
	err = s.pool.QueryRow(ctx, `SELECT COALESCE(w.reply_to->>$5, ''), w.session_id FROM work_item w
		WHERE w.thread_key = $1 AND w.id <> $2 AND w.kind = 'merge_request' AND w.session_id <> ''
		  AND EXISTS (SELECT 1 FROM routing_decision d WHERE d.work_item_id = w.id AND d.outcome = 'routed' AND d.bot = $4 AND d.crew_id = $3)
		ORDER BY w.received_at DESC, w.id DESC LIMIT 1`, threadKey, exceptID, crewID, bot, ReplyHeadSHA).Scan(&sha, &sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	return sha, sessionID, err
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

// UpdateWorkItem records what happened to an item. An item waiting for a
// start slot stops waiting: what happened supersedes the wait.
func (s *Store) UpdateWorkItem(ctx context.Context, id string, u WorkItemUpdate) (WorkItem, error) {
	inc := 0
	if u.Attempt {
		inc = 1
	}
	return scanWorkItem(s.pool.QueryRow(ctx, `UPDATE work_item
		SET status = $2, crew_id = $3, bot = $4, session_id = CASE WHEN $5 = '' THEN session_id ELSE $5 END,
		    last_error = $6, attempts = attempts + $7, updated_at = now(), start_queued_at = NULL
		WHERE id = $1 RETURNING `+workItemColumns, id, u.Status, u.CrewID, u.Bot, u.SessionID, u.LastError, inc))
}

// WorkItemDirection is what a person (or a bulk action) decided for an
// item: its status, crew and bot, who directed it, and whether its start
// waits for a free slot.
type WorkItemDirection struct {
	Status     string
	CrewID     string
	Bot        string
	DirectedBy string
	// Queue makes the start wait for a free slot (ADR 0021 decision 11).
	Queue bool
	// LastError replaces the item's last error; a person's direction
	// clears it, since the item is being dealt with again.
	LastError string
}

// DirectWorkItem records a person's direction for an item.
func (s *Store) DirectWorkItem(ctx context.Context, id string, d WorkItemDirection) (WorkItem, error) {
	return scanWorkItem(s.pool.QueryRow(ctx, `UPDATE work_item
		SET status = $2, crew_id = $3, bot = $4, directed_by = CASE WHEN $5 = '' THEN directed_by ELSE $5 END, last_error = $7,
		    start_queued_at = CASE WHEN $6 THEN COALESCE(start_queued_at, now()) ELSE NULL END, updated_at = now()
		WHERE id = $1 RETURNING `+workItemColumns, id, d.Status, d.CrewID, d.Bot, d.DirectedBy, d.Queue, d.LastError))
}

// WaitingWorkItems lists, oldest first, the items an integration brought in
// that wait for a person: unrouted, or assigned to a bot that has not
// started (and not already waiting for a slot).
func (s *Store) WaitingWorkItems(ctx context.Context, integrationID string, limit int) ([]WorkItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+workItemColumns+` FROM work_item
		WHERE integration_id = $1 AND start_queued_at IS NULL
		  AND (status = 'unrouted' OR (status = 'routed' AND session_id = ''))
		ORDER BY received_at, id LIMIT $2`, integrationID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (WorkItem, error) { return scanWorkItem(r) })
}

// QueuedStartIntegrations returns the integrations with starts waiting for
// a slot ("" stands for items that came through none).
func (s *Store) QueuedStartIntegrations(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT integration_id FROM work_item WHERE start_queued_at IS NOT NULL ORDER BY integration_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ActiveIntegrationSessions counts the bot sessions working on an
// integration's items now: sessions of started items whose bot run has not
// finished. Items that share a session (one thread) count once.
func (s *Store) ActiveIntegrationSessions(ctx context.Context, integrationID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(DISTINCT w.session_id) FROM work_item w
		WHERE w.integration_id = $1 AND w.status = 'started' AND w.session_id <> ''
		  AND EXISTS (SELECT 1 FROM bot_run r WHERE r.session_id = w.session_id AND r.outcome = 'running')`, integrationID).Scan(&n)
	return n, err
}

// ClaimQueuedStarts takes up to n of an integration's queued starts, oldest
// first, off the queue and returns them.
func (s *Store) ClaimQueuedStarts(ctx context.Context, integrationID string, n int) ([]WorkItem, error) {
	if n <= 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `UPDATE work_item SET start_queued_at = NULL, updated_at = now()
		WHERE id IN (SELECT id FROM work_item WHERE integration_id = $1 AND start_queued_at IS NOT NULL
			ORDER BY start_queued_at, received_at, id LIMIT $2 FOR UPDATE SKIP LOCKED)
		RETURNING `+workItemColumns, integrationID, n)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (WorkItem, error) { return scanWorkItem(r) })
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b WorkItem) int { return a.ReceivedAt.Compare(b.ReceivedAt) })
	return out, nil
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
	// Code says why, for pages to act on: integration.no_default_bot,
	// manual.start and so on. Empty for decisions from the rules alone.
	Code string
	// MissingCrew and MissingBot name what the decision wanted but
	// Workbench does not have (codes crew.missing, bot.missing and
	// bot.no_template, P1.24): the crew's slug when the crew is missing,
	// and the bot's name.
	MissingCrew string
	MissingBot  string
}

const routingColumns = `id, work_item_id, decided_at, rules_version, rule, outcome, bot, crew_id, reason, replay, code, missing_crew, missing_bot`

func scanRouting(row pgx.Row) (RoutingDecision, error) {
	var d RoutingDecision
	err := row.Scan(&d.ID, &d.WorkItemID, &d.DecidedAt, &d.RulesVersion, &d.Rule, &d.Outcome, &d.Bot, &d.CrewID, &d.Reason, &d.Replay, &d.Code, &d.MissingCrew, &d.MissingBot)
	return d, mapErr(err)
}

// AddRoutingDecision appends a decision.
func (s *Store) AddRoutingDecision(ctx context.Context, d RoutingDecision) (RoutingDecision, error) {
	if d.ID == "" {
		d.ID = NewID("rd")
	}
	return scanRouting(s.pool.QueryRow(ctx, `INSERT INTO routing_decision (id, work_item_id, rules_version, rule, outcome, bot, crew_id, reason, replay, code,
			missing_crew, missing_bot)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING `+routingColumns,
		d.ID, d.WorkItemID, d.RulesVersion, d.Rule, d.Outcome, d.Bot, d.CrewID, d.Reason, d.Replay, d.Code, d.MissingCrew, d.MissingBot))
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
