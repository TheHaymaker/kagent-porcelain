-- +goose Up

-- The work ledger (ADR 0008): a goal split into tasks, each run as its own
-- kagent session. The plan and its state live here, not in any chat, so a
-- conversation can end, fail or be replaced without losing where the work is.
--
-- Crews, apps, bots and work items are referred to by TEXT id without
-- foreign keys: some of them live in other workstreams' tables, and a goal
-- must outlive an archived app.
CREATE TABLE work_goal (
    id                  TEXT PRIMARY KEY,
    title               TEXT NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    crew_id             TEXT NOT NULL DEFAULT '',
    app_id              TEXT NOT NULL DEFAULT '',
    -- The person the work is for; task sessions run as them.
    requester_id        TEXT NOT NULL,
    -- Who created the goal: a person, agent:<ns/name> or bot:<name>.
    created_by          TEXT NOT NULL,
    status              TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'done', 'failed', 'cancelled')),
    -- The work item (ticket, alert, CI failure) this goal came from, if any.
    source_work_item_id TEXT NOT NULL DEFAULT '',
    -- Start tasks as soon as they are ready, rather than waiting for a person.
    auto_start          BOOLEAN NOT NULL DEFAULT false,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX work_goal_app_idx ON work_goal (app_id, created_at DESC) WHERE app_id <> '';
CREATE INDEX work_goal_crew_idx ON work_goal (crew_id, created_at DESC) WHERE crew_id <> '';
CREATE INDEX work_goal_requester_idx ON work_goal (requester_id, created_at DESC);

CREATE TABLE work_task (
    id                TEXT PRIMARY KEY,
    goal_id           TEXT NOT NULL REFERENCES work_goal (id) ON DELETE CASCADE,
    -- A task split from another (a phase's sub-task, say).
    parent_id         TEXT NOT NULL DEFAULT '',
    -- Board order within the goal.
    position          INT NOT NULL DEFAULT 0,
    -- The builder phase this task is, when the goal follows the phase template.
    phase             TEXT NOT NULL DEFAULT '' CHECK (phase IN ('', 'planner', 'builder', 'tester', 'reviewer', 'verifier')),
    title             TEXT NOT NULL,
    instructions      TEXT NOT NULL DEFAULT '',
    assignee_kind     TEXT NOT NULL CHECK (assignee_kind IN ('bot', 'agent')),
    -- A bot name, or an agent as namespace/name.
    assignee          TEXT NOT NULL,
    -- The kagent session (A2A context) and A2A task of the current attempt.
    session_id        TEXT NOT NULL DEFAULT '',
    a2a_task_id       TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL DEFAULT 'pending' CHECK (status IN
                        ('pending', 'ready', 'running', 'awaiting_verification', 'done', 'failed', 'cancelled')),
    -- What the assignee said it did. Never enough on its own to finish a task.
    report            JSONB NOT NULL DEFAULT '{}',
    -- The independent check that finishes the task.
    verification_kind TEXT NOT NULL DEFAULT 'none' CHECK (verification_kind IN ('checks', 'reviewer', 'verifier', 'none')),
    verification      JSONB NOT NULL DEFAULT '{}',
    -- Set on a check task: the task whose work this one checks. Its verdict
    -- is recorded on that task.
    verifies_task_id  TEXT NOT NULL DEFAULT '',
    attempts          INT NOT NULL DEFAULT 0,
    max_attempts      INT NOT NULL DEFAULT 3 CHECK (max_attempts >= 1),
    last_error        TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at        TIMESTAMPTZ,
    finished_at       TIMESTAMPTZ
);
CREATE INDEX work_task_goal_idx ON work_task (goal_id, position);
CREATE INDEX work_task_session_idx ON work_task (session_id) WHERE session_id <> '';
CREATE INDEX work_task_status_idx ON work_task (status) WHERE status IN ('ready', 'running', 'awaiting_verification');

-- Task dependencies. A task is ready when everything it depends on is done;
-- a check task's dependency on the task it checks is met once that task has
-- reported, since the check is what finishes it.
CREATE TABLE work_task_dependency (
    task_id       TEXT NOT NULL REFERENCES work_task (id) ON DELETE CASCADE,
    depends_on_id TEXT NOT NULL REFERENCES work_task (id) ON DELETE CASCADE,
    PRIMARY KEY (task_id, depends_on_id),
    CHECK (task_id <> depends_on_id)
);
CREATE INDEX work_task_dependency_on_idx ON work_task_dependency (depends_on_id);

-- +goose Down
DROP TABLE work_task_dependency;
DROP TABLE work_task;
DROP TABLE work_goal;
