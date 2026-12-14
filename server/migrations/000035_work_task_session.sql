-- +goose Up

-- Every session a task has run in, one per attempt (P6.4). work_task keeps
-- only the current attempt's session, so what a task has spent over all its
-- attempts could not be added up after a retry. Only additions.
CREATE TABLE work_task_session (
    task_id    TEXT NOT NULL REFERENCES work_task (id) ON DELETE CASCADE,
    session_id TEXT NOT NULL,
    attempt    INT NOT NULL DEFAULT 0,
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, session_id)
);

-- +goose Down

DROP TABLE work_task_session;
