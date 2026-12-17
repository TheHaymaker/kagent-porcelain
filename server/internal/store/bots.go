package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/thehaymaker/kagent-porcelain/server/internal/duration"
)

// Bot lifecycle states.
const (
	BotDraft   = "draft"
	BotActive  = "active"
	BotPaused  = "paused"
	BotRetired = "retired"
)

// Bot run triggers and outcomes.
const (
	RunWorkItem  = "work_item"
	RunSchedule  = "schedule"
	RunHeartbeat = "heartbeat"
	RunManual    = "manual"
	// RunApproval is the approval reviewer started on a request (P3.10).
	RunApproval = "approval"

	RunRunning   = "running"
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
	RunTimedOut  = "timed_out"
)

// Autonomy levels: how far a code-changing bot may take a change on its own
// (ADR 0021, the autonomy dial). Merging, approving and deploying are on no
// level.
const (
	// AutonomySuggest comments only: no branches, commits or merge requests.
	AutonomySuggest = "suggest"
	// AutonomyDraft works on its own branch and opens draft merge requests.
	AutonomyDraft = "draft"
	// AutonomyReady may also mark its own merge request ready once checks
	// pass.
	AutonomyReady = "ready"
)

// AutonomyRank orders the levels: suggest 1, draft 2, ready 3; anything else
// is 0.
func AutonomyRank(level string) int {
	switch level {
	case AutonomySuggest:
		return 1
	case AutonomyDraft:
		return 2
	case AutonomyReady:
		return 3
	}
	return 0
}

// ErrLimit is returned when a bot has used up a limit on its runs.
var ErrLimit = errors.New("limit reached")

// RunStartFailed begins the summary of a run whose session never started.
const RunStartFailed = "could not start: "

// BotSchedule is one kagent scheduled run a bot owns. ScheduledRunID is
// kagent's ID once the schedule exists there.
type BotSchedule struct {
	Name           string `json:"name"`
	Cron           string `json:"cron"`
	TimeZone       string `json:"timeZone,omitempty"`
	Prompt         string `json:"prompt"`
	ScheduledRunID string `json:"scheduledRunId,omitempty"`
}

// BotHeartbeat says how often to check for change and with which watcher.
// Config holds the watcher's own settings (a project and ref, a JQL query);
// never credentials, which the server holds.
type BotHeartbeat struct {
	Interval duration.Duration `json:"interval"`
	Watcher  string            `json:"watcher"`
	Config   map[string]any    `json:"config,omitempty"`
}

// BotMilestone is a step toward the bot's goal that it reports progress on.
type BotMilestone struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Status    string     `json:"status"` // open, done
	Note      string     `json:"note,omitempty"`
	UpdatedAt *time.Time `json:"updatedAt,omitempty"`
}

// ToolGrant names the tools a bot may call on one MCP server. Tools are
// always listed one by one: a bot never gets a whole server.
type ToolGrant struct {
	Server string   `json:"server"`
	Tools  []string `json:"tools"`
}

// SkillPin pins a bot to one published version of a Library skill (plan
// P2.26, option A). Digest is the reviewed artifact's digest; the server
// checks it again before the skill's text reaches the bot's prompt.
type SkillPin struct {
	Entry   string `json:"entry"`
	Name    string `json:"name,omitempty"`
	Version string `json:"version"`
	Digest  string `json:"digest,omitempty"`
}

// Bot is a bot record.
type Bot struct {
	ID          string
	Name        string
	CrewID      string
	DisplayName string
	Goal        string
	AgentRef    string
	Model       string
	Triggers    []string
	Schedules   []BotSchedule
	Heartbeat   *BotHeartbeat
	Milestones  []BotMilestone
	MemoryScope string
	ToolGrants  []ToolGrant
	LessonRefs  []string
	// Skills are the Library skills the bot works with, pinned.
	Skills   []SkillPin
	Autonomy string
	Handoff  bool
	// MaxRunsPerMergeRequest caps the bot's work-item runs on one merge
	// request; 0 is no cap.
	MaxRunsPerMergeRequest int
	// AgentError is why the server could not apply the bot's kagent Agent
	// (P1.29), or empty when it did or does not manage it.
	AgentError      string
	Status          string
	OwnerID         string
	HeartbeatState  json.RawMessage
	Version         int
	LastHeartbeatAt *time.Time
	LastRunAt       *time.Time
	LastChangeAt    *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

const botColumns = `id, name, crew_id, display_name, goal, agent_ref, model, triggers, schedules, heartbeat, milestones,
	memory_scope, tool_grants, lesson_refs, skills, autonomy, handoff, max_runs_per_merge_request, agent_error, status, owner_id, heartbeat_state,
	version, last_heartbeat_at, last_run_at, last_change_at, created_at, updated_at`

func scanBot(row pgx.Row) (Bot, error) {
	var b Bot
	var schedules, heartbeat, milestones, grants, skills, state []byte
	err := row.Scan(&b.ID, &b.Name, &b.CrewID, &b.DisplayName, &b.Goal, &b.AgentRef, &b.Model, &b.Triggers, &schedules,
		&heartbeat, &milestones, &b.MemoryScope, &grants, &b.LessonRefs, &skills, &b.Autonomy, &b.Handoff, &b.MaxRunsPerMergeRequest,
		&b.AgentError, &b.Status, &b.OwnerID, &state, &b.Version,
		&b.LastHeartbeatAt, &b.LastRunAt, &b.LastChangeAt, &b.CreatedAt, &b.UpdatedAt)
	if err != nil {
		return b, mapErr(err)
	}
	for _, f := range []struct {
		raw []byte
		v   any
	}{{schedules, &b.Schedules}, {milestones, &b.Milestones}, {grants, &b.ToolGrants}, {skills, &b.Skills}} {
		if err := json.Unmarshal(f.raw, f.v); err != nil {
			return b, fmt.Errorf("bot %s: %w", b.ID, err)
		}
	}
	if len(heartbeat) > 0 && string(heartbeat) != "null" {
		b.Heartbeat = &BotHeartbeat{}
		if err := json.Unmarshal(heartbeat, b.Heartbeat); err != nil {
			return b, fmt.Errorf("bot %s heartbeat: %w", b.ID, err)
		}
	}
	b.HeartbeatState = state
	return b, nil
}

func collectBots(rows pgx.Rows, err error) ([]Bot, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Bot
	for rows.Next() {
		b, err := scanBot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// botDefinition returns the JSON columns of a bot's definition.
func botDefinition(b Bot) (schedules, heartbeat, milestones, grants, skills []byte, err error) {
	if b.Skills == nil {
		b.Skills = []SkillPin{}
	}
	if skills, err = json.Marshal(b.Skills); err != nil {
		return
	}
	if b.Schedules == nil {
		b.Schedules = []BotSchedule{}
	}
	if b.Milestones == nil {
		b.Milestones = []BotMilestone{}
	}
	if b.ToolGrants == nil {
		b.ToolGrants = []ToolGrant{}
	}
	if schedules, err = json.Marshal(b.Schedules); err != nil {
		return
	}
	if b.Heartbeat != nil {
		if heartbeat, err = json.Marshal(b.Heartbeat); err != nil {
			return
		}
	}
	if milestones, err = json.Marshal(b.Milestones); err != nil {
		return
	}
	grants, err = json.Marshal(b.ToolGrants)
	return
}

func orEmpty(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func autonomyOrSuggest(level string) string {
	if level == "" {
		return AutonomySuggest
	}
	return level
}

// CreateBot inserts a bot.
func (s *Store) CreateBot(ctx context.Context, b Bot) (Bot, error) {
	if b.ID == "" {
		b.ID = NewID("bot")
	}
	schedules, heartbeat, milestones, grants, skills, err := botDefinition(b)
	if err != nil {
		return b, err
	}
	return scanBot(s.pool.QueryRow(ctx, `
		INSERT INTO bot (id, name, crew_id, display_name, goal, agent_ref, model, triggers, schedules, heartbeat, milestones,
			memory_scope, tool_grants, lesson_refs, autonomy, handoff, max_runs_per_merge_request, status, owner_id, skills, last_change_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, now())
		RETURNING `+botColumns,
		b.ID, b.Name, b.CrewID, b.DisplayName, b.Goal, b.AgentRef, b.Model, orEmpty(b.Triggers), schedules, heartbeat,
		milestones, b.MemoryScope, grants, orEmpty(b.LessonRefs), autonomyOrSuggest(b.Autonomy), b.Handoff, b.MaxRunsPerMergeRequest,
		b.Status, b.OwnerID, skills))
}

// GetBot returns a bot by ID.
func (s *Store) GetBot(ctx context.Context, id string) (Bot, error) {
	return scanBot(s.pool.QueryRow(ctx, `SELECT `+botColumns+` FROM bot WHERE id = $1`, id))
}

// FindBot returns a crew's working (not retired) bot by name.
func (s *Store) FindBot(ctx context.Context, crewID, name string) (Bot, error) {
	return scanBot(s.pool.QueryRow(ctx, `SELECT `+botColumns+` FROM bot WHERE crew_id = $1 AND name = $2 AND status <> 'retired'`, crewID, name))
}

// BotForSchedule returns the bot whose schedules include a kagent scheduled
// run; ErrNotFound when the run is no bot's.
func (s *Store) BotForSchedule(ctx context.Context, scheduledRunID string) (Bot, error) {
	if scheduledRunID == "" {
		return Bot{}, ErrNotFound
	}
	return scanBot(s.pool.QueryRow(ctx, `SELECT `+botColumns+` FROM bot WHERE schedules @> jsonb_build_array(jsonb_build_object('scheduledRunId', $1::text))
		ORDER BY created_at DESC LIMIT 1`, scheduledRunID))
}

// BotFilter narrows ListBots. Empty fields match everything.
type BotFilter struct {
	CrewID   string
	Status   string
	OwnerID  string
	AgentRef string
}

// ListBots returns bots by name.
func (s *Store) ListBots(ctx context.Context, f BotFilter, p Page) ([]Bot, error) {
	return collectBots(s.pool.Query(ctx, `SELECT `+botColumns+` FROM bot
		WHERE ($1 = '' OR crew_id = $1) AND ($2 = '' OR status = $2) AND ($3 = '' OR owner_id = $3) AND ($4 = '' OR agent_ref = $4)
		ORDER BY crew_id, name, created_at LIMIT $5 OFFSET $6`, f.CrewID, f.Status, f.OwnerID, f.AgentRef, p.limit(), p.Offset))
}

// ListHeartbeatBots returns every active bot with a heartbeat; the caller
// decides which are due.
func (s *Store) ListHeartbeatBots(ctx context.Context) ([]Bot, error) {
	return collectBots(s.pool.Query(ctx, `SELECT `+botColumns+` FROM bot WHERE status = 'active' AND heartbeat IS NOT NULL ORDER BY id`))
}

// UpdateBotDefinition writes a bot's definition if it is still at the version
// the caller read, and bumps the version. ErrConflict means someone else
// changed it first.
func (s *Store) UpdateBotDefinition(ctx context.Context, b Bot) (Bot, error) {
	schedules, heartbeat, milestones, grants, skills, err := botDefinition(b)
	if err != nil {
		return b, err
	}
	out, err := scanBot(s.pool.QueryRow(ctx, `
		UPDATE bot SET display_name = $3, goal = $4, agent_ref = $5, model = $6, triggers = $7, schedules = $8, heartbeat = $9,
			milestones = $10, memory_scope = $11, tool_grants = $12, lesson_refs = $13, autonomy = $14, handoff = $15,
			max_runs_per_merge_request = $16, skills = $17, version = version + 1, last_change_at = now(), updated_at = now()
		WHERE id = $1 AND version = $2 AND status <> 'retired'
		RETURNING `+botColumns,
		b.ID, b.Version, b.DisplayName, b.Goal, b.AgentRef, b.Model, orEmpty(b.Triggers), schedules, heartbeat, milestones,
		b.MemoryScope, grants, orEmpty(b.LessonRefs), autonomyOrSuggest(b.Autonomy), b.Handoff, b.MaxRunsPerMergeRequest, skills))
	if err == ErrNotFound {
		return out, fmt.Errorf("%w: bot %s changed since it was read, or is retired", ErrConflict, b.ID)
	}
	return out, err
}

// SetBotStatus moves a bot to a new status if it is in one of from.
func (s *Store) SetBotStatus(ctx context.Context, id string, from []string, to string) (Bot, error) {
	out, err := scanBot(s.pool.QueryRow(ctx, `UPDATE bot SET status = $3, updated_at = now(), last_change_at = now()
		WHERE id = $1 AND status = ANY($2) RETURNING `+botColumns, id, from, to))
	if err == ErrNotFound {
		if _, gerr := s.GetBot(ctx, id); gerr != nil {
			return out, gerr
		}
		return out, fmt.Errorf("%w: a bot cannot move to %s from where it is", ErrConflict, to)
	}
	return out, err
}

// SetBotAgentError records why the server could not apply a bot's kagent
// Agent, or clears it. It is bookkeeping, not a definition change, so the
// version is unchanged.
func (s *Store) SetBotAgentError(ctx context.Context, id, agentError string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE bot SET agent_error = $2 WHERE id = $1`, id, agentError)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetBotSchedules records kagent's IDs for a bot's schedules. It is
// bookkeeping, not a definition change, so the version is unchanged.
func (s *Store) SetBotSchedules(ctx context.Context, id string, schedules []BotSchedule) error {
	if schedules == nil {
		schedules = []BotSchedule{}
	}
	raw, err := json.Marshal(schedules)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE bot SET schedules = $2, updated_at = now() WHERE id = $1`, id, raw)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetBotMilestones replaces a bot's milestones. Milestone progress is the
// bot's report, not a definition change, so the version is unchanged.
func (s *Store) SetBotMilestones(ctx context.Context, id string, milestones []BotMilestone) (Bot, error) {
	if milestones == nil {
		milestones = []BotMilestone{}
	}
	raw, err := json.Marshal(milestones)
	if err != nil {
		return Bot{}, err
	}
	return scanBot(s.pool.QueryRow(ctx, `UPDATE bot SET milestones = $2, updated_at = now() WHERE id = $1 RETURNING `+botColumns, id, raw))
}

// RecordHeartbeat stores what a heartbeat check saw and when.
func (s *Store) RecordHeartbeat(ctx context.Context, id string, state json.RawMessage, at time.Time) error {
	if len(state) == 0 {
		state = json.RawMessage(`{}`)
	}
	_, err := s.pool.Exec(ctx, `UPDATE bot SET heartbeat_state = $2, last_heartbeat_at = $3 WHERE id = $1`, id, []byte(state), at)
	return err
}

// BotRun is one time a bot was set to work.
type BotRun struct {
	ID         string
	BotID      string
	Trigger    string
	TriggerRef string
	Summary    string
	SessionID  string
	TaskID     string
	StartedAt  time.Time
	FinishedAt *time.Time
	Outcome    string
	CostMicros int64
}

// A running run's cost is read live from the usage records of its session.
const botRunColumns = `id, bot_id, trigger, trigger_ref, summary, session_id, task_id, started_at, finished_at, outcome,
	CASE WHEN finished_at IS NOT NULL OR session_id = '' THEN cost_micros ELSE COALESCE((SELECT sum(u.cost_micros) FROM usage_record u
		WHERE u.session_id = bot_run.session_id AND u.time >= bot_run.started_at), 0)::BIGINT END`

func scanBotRun(row pgx.Row) (BotRun, error) {
	var r BotRun
	err := row.Scan(&r.ID, &r.BotID, &r.Trigger, &r.TriggerRef, &r.Summary, &r.SessionID, &r.TaskID, &r.StartedAt,
		&r.FinishedAt, &r.Outcome, &r.CostMicros)
	return r, mapErr(err)
}

func collectBotRuns(rows pgx.Rows, err error) ([]BotRun, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BotRun
	for rows.Next() {
		r, err := scanBotRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// StartBotRun records a run that is starting, and the bot's last run time.
func (s *Store) StartBotRun(ctx context.Context, r BotRun) (BotRun, error) {
	return s.StartBotRunWithin(ctx, r, 0)
}

// StartBotRunWithin is StartBotRun for a bot that may start at most max runs
// for the same trigger and reference (0: no limit). Runs whose session never
// started do not count. Over the limit it records nothing and returns
// ErrLimit. Two starts at once are counted one after the other.
func (s *Store) StartBotRunWithin(ctx context.Context, r BotRun, max int) (BotRun, error) {
	if r.ID == "" {
		r.ID = NewID("run")
	}
	var out BotRun
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if max > 0 {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "bot_run:"+r.BotID+":"+r.Trigger+":"+r.TriggerRef); err != nil {
				return err
			}
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM bot_run WHERE bot_id = $1 AND trigger = $2 AND trigger_ref = $3
				AND NOT (outcome = 'failed' AND starts_with(summary, $4))`, r.BotID, r.Trigger, r.TriggerRef, RunStartFailed).Scan(&n); err != nil {
				return err
			}
			if n >= max {
				return fmt.Errorf("%w: %d of %d runs used", ErrLimit, n, max)
			}
		}
		var err error
		out, err = scanBotRun(tx.QueryRow(ctx, `
			INSERT INTO bot_run (id, bot_id, trigger, trigger_ref, summary, session_id, task_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+botRunColumns,
			r.ID, r.BotID, r.Trigger, r.TriggerRef, r.Summary, r.SessionID, r.TaskID))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE bot SET last_run_at = $2 WHERE id = $1`, r.BotID, out.StartedAt)
		return err
	})
	return out, err
}

// SetBotRunSession records the session and task a run started.
func (s *Store) SetBotRunSession(ctx context.Context, id, sessionID, taskID string) (BotRun, error) {
	return scanBotRun(s.pool.QueryRow(ctx, `UPDATE bot_run SET session_id = $2, task_id = $3 WHERE id = $1 RETURNING `+botRunColumns,
		id, sessionID, taskID))
}

// FinishBotRun records how a running run ended, with its session's cost so
// far. Finishing a finished run changes nothing.
func (s *Store) FinishBotRun(ctx context.Context, id, outcome, summary string, at time.Time) (BotRun, error) {
	r, err := scanBotRun(s.pool.QueryRow(ctx, `
		UPDATE bot_run SET outcome = $2, finished_at = $3, summary = CASE WHEN $4 = '' THEN summary ELSE $4 END,
			cost_micros = CASE WHEN session_id = '' THEN 0 ELSE COALESCE((SELECT sum(u.cost_micros) FROM usage_record u
				WHERE u.session_id = bot_run.session_id AND u.time >= bot_run.started_at AND u.time <= $3), 0) END
		WHERE id = $1 AND outcome = 'running' RETURNING `+botRunColumns, id, outcome, at, summary))
	if err == ErrNotFound {
		return s.GetBotRun(ctx, id)
	}
	return r, err
}

// GetBotRun returns a run by ID.
func (s *Store) GetBotRun(ctx context.Context, id string) (BotRun, error) {
	return scanBotRun(s.pool.QueryRow(ctx, `SELECT `+botRunColumns+` FROM bot_run WHERE id = $1`, id))
}

// ListBotRuns returns a bot's runs, newest first.
func (s *Store) ListBotRuns(ctx context.Context, botID string, p Page) ([]BotRun, error) {
	return collectBotRuns(s.pool.Query(ctx, `SELECT `+botRunColumns+` FROM bot_run WHERE bot_id = $1
		ORDER BY started_at DESC, id LIMIT $2 OFFSET $3`, botID, p.limit(), p.Offset))
}

// LatestBotRun returns the bot's newest run for a trigger and reference
// that has a session, so a repeated work item resumes its conversation.
func (s *Store) LatestBotRun(ctx context.Context, botID, trigger, ref string) (BotRun, error) {
	return scanBotRun(s.pool.QueryRow(ctx, `SELECT `+botRunColumns+` FROM bot_run
		WHERE bot_id = $1 AND trigger = $2 AND trigger_ref = $3 AND session_id <> '' ORDER BY started_at DESC LIMIT 1`, botID, trigger, ref))
}

// BotRunForSession returns the newest run that used a session.
func (s *Store) BotRunForSession(ctx context.Context, sessionID string) (BotRun, error) {
	return scanBotRun(s.pool.QueryRow(ctx, `SELECT `+botRunColumns+` FROM bot_run WHERE session_id = $1
		ORDER BY started_at DESC LIMIT 1`, sessionID))
}

// ListRunningBotRuns returns runs not yet finished, oldest first.
func (s *Store) ListRunningBotRuns(ctx context.Context, limit int) ([]BotRun, error) {
	return collectBotRuns(s.pool.Query(ctx, `SELECT `+botRunColumns+` FROM bot_run WHERE outcome = 'running'
		ORDER BY started_at LIMIT $1`, limit))
}

// UpsertScheduleRun records one kagent schedule execution as a bot run, or
// brings the recorded one up to date. created is true the first time.
func (s *Store) UpsertScheduleRun(ctx context.Context, r BotRun) (out BotRun, created bool, err error) {
	if r.ID == "" {
		r.ID = NewID("run")
	}
	if r.Outcome == "" {
		r.Outcome = RunRunning
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var inserted bool
		row := tx.QueryRow(ctx, `
			INSERT INTO bot_run (id, bot_id, trigger, trigger_ref, summary, session_id, task_id, started_at, finished_at, outcome, cost_micros)
			VALUES ($1, $2, 'schedule', $3, $4, $5, $6, $7, $8, $9, CASE WHEN $9 = 'running' OR $5 = '' THEN 0 ELSE
				(SELECT COALESCE(sum(u.cost_micros), 0) FROM usage_record u WHERE u.session_id = $5 AND u.time >= $7) END)
			ON CONFLICT (bot_id, trigger_ref) WHERE trigger = 'schedule' DO UPDATE SET
				session_id = EXCLUDED.session_id, task_id = EXCLUDED.task_id,
				cost_micros = CASE WHEN bot_run.outcome = 'running' AND EXCLUDED.outcome <> 'running' AND EXCLUDED.session_id <> '' THEN
					(SELECT COALESCE(sum(u.cost_micros), 0) FROM usage_record u WHERE u.session_id = EXCLUDED.session_id AND u.time >= bot_run.started_at)
					ELSE bot_run.cost_micros END,
				finished_at = CASE WHEN bot_run.outcome = 'running' THEN EXCLUDED.finished_at ELSE bot_run.finished_at END,
				outcome = CASE WHEN bot_run.outcome = 'running' THEN EXCLUDED.outcome ELSE bot_run.outcome END
			RETURNING id, (xmax = 0)`, r.ID, r.BotID, r.TriggerRef, r.Summary, r.SessionID, r.TaskID, r.StartedAt, r.FinishedAt, r.Outcome)
		var id string
		if err := row.Scan(&id, &inserted); err != nil {
			return mapErr(err)
		}
		created = inserted
		if inserted {
			if _, err := tx.Exec(ctx, `UPDATE bot SET last_run_at = GREATEST(COALESCE(last_run_at, $2), $2) WHERE id = $1`, r.BotID, r.StartedAt); err != nil {
				return err
			}
		}
		var err error
		out, err = scanBotRun(tx.QueryRow(ctx, `SELECT `+botRunColumns+` FROM bot_run WHERE id = $1`, id))
		return err
	})
	return out, created, err
}

// BotRunAverage is what a bot's finished runs have cost.
type BotRunAverage struct {
	Runs          int
	AverageMicros int64
}

// BotRunAverages gives, per bot, the number and average cost of its runs
// that had a session and finished since a time. Bots with none are absent.
func (s *Store) BotRunAverages(ctx context.Context, botIDs []string, since time.Time) (map[string]BotRunAverage, error) {
	out := map[string]BotRunAverage{}
	if len(botIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT bot_id, count(*)::INT, COALESCE(avg(cost_micros), 0)::BIGINT FROM bot_run
		WHERE bot_id = ANY($1) AND session_id <> '' AND finished_at IS NOT NULL AND finished_at >= $2 GROUP BY bot_id`, botIDs, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var a BotRunAverage
		if err := rows.Scan(&id, &a.Runs, &a.AverageMicros); err != nil {
			return nil, err
		}
		out[id] = a
	}
	return out, rows.Err()
}
