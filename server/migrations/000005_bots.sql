-- +goose Up

-- A bot: a kagent Agent plus the responsibility it owns over time (ADR 0010).
-- The definition columns are what ExportBot carries; heartbeat_state and the
-- run history are the bot's own working state and never leave Workbench.
-- crew_id refers to the crews stream's crew record by ID, without a foreign
-- key, so the two can be migrated independently.
CREATE TABLE bot (
    id                TEXT PRIMARY KEY,
    name              TEXT NOT NULL CHECK (name ~ '^[a-z][a-z0-9-]{1,38}[a-z0-9]$'),
    crew_id           TEXT NOT NULL DEFAULT '',
    display_name      TEXT NOT NULL DEFAULT '',
    goal              TEXT NOT NULL,
    -- The kagent Agent, as namespace/name.
    agent_ref         TEXT NOT NULL CHECK (agent_ref LIKE '%/%'),
    model             TEXT NOT NULL DEFAULT '',
    -- Routing targets (by name) whose work items this bot takes.
    triggers          TEXT[] NOT NULL DEFAULT '{}',
    schedules         JSONB NOT NULL DEFAULT '[]',
    heartbeat         JSONB,
    milestones        JSONB NOT NULL DEFAULT '[]',
    memory_scope      TEXT NOT NULL DEFAULT '',
    tool_grants       JSONB NOT NULL DEFAULT '[]',
    -- Lessons (by ID, from the lessons store) the bot works under.
    lesson_refs       TEXT[] NOT NULL DEFAULT '{}',
    status            TEXT NOT NULL CHECK (status IN ('draft', 'active', 'paused', 'retired')),
    -- The person accountable for the bot. Its sessions run as them.
    owner_id          TEXT NOT NULL,
    -- What the heartbeat watcher last saw; compared on the next check.
    heartbeat_state   JSONB NOT NULL DEFAULT '{}',
    -- Bumped on every definition change, so a change request can say which
    -- version it was made against.
    version           INTEGER NOT NULL DEFAULT 1,
    last_heartbeat_at TIMESTAMPTZ,
    last_run_at       TIMESTAMPTZ,
    last_change_at    TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- One working bot per name in a crew; retired names may be reused.
CREATE UNIQUE INDEX bot_crew_name_idx ON bot (crew_id, name) WHERE status <> 'retired';
CREATE INDEX bot_status_idx ON bot (status);

-- Every time a bot was set to work, whatever started it. Scheduled runs are
-- copied in from kagent's executions, which gives schedules a run history.
CREATE TABLE bot_run (
    id          TEXT PRIMARY KEY,
    bot_id      TEXT NOT NULL REFERENCES bot (id) ON DELETE CASCADE,
    trigger     TEXT NOT NULL CHECK (trigger IN ('work_item', 'schedule', 'heartbeat', 'manual')),
    -- The work item's dedupe key, the schedule execution's ID, or the
    -- heartbeat's summary key.
    trigger_ref TEXT NOT NULL DEFAULT '',
    summary     TEXT NOT NULL DEFAULT '',
    session_id  TEXT NOT NULL DEFAULT '',
    task_id     TEXT NOT NULL DEFAULT '',
    started_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ,
    outcome     TEXT NOT NULL DEFAULT 'running' CHECK (outcome IN ('running', 'succeeded', 'failed', 'timed_out')),
    -- Model cost of the run's session, filled in when it finishes.
    cost_micros BIGINT NOT NULL DEFAULT 0,
    CHECK ((outcome = 'running') = (finished_at IS NULL))
);
CREATE INDEX bot_run_bot_idx ON bot_run (bot_id, started_at DESC);
CREATE INDEX bot_run_session_idx ON bot_run (session_id) WHERE session_id <> '';
CREATE INDEX bot_run_running_idx ON bot_run (started_at) WHERE outcome = 'running';
-- A kagent schedule execution is recorded once.
CREATE UNIQUE INDEX bot_run_schedule_idx ON bot_run (bot_id, trigger_ref) WHERE trigger = 'schedule';

-- +goose Down
DROP TABLE bot_run;
DROP TABLE bot;
