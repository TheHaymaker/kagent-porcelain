-- +goose Up

-- A scheduled report (P3.2): a saved read-only query and the card that
-- shows its answer, run on a kagent scheduled run for the person who asked
-- ("Send every Monday"). The run itself (when, paused, executions) is
-- kagent's; cron and time_zone here are copies kept in step by
-- ScheduleService, so reports can be listed without kagent. hold_reason, when
-- set, says why the report is held back (a check it waits for); nothing sets
-- it yet.
CREATE TABLE report_schedule (
    id               TEXT PRIMARY KEY,
    owner_id         TEXT NOT NULL,
    title            TEXT NOT NULL,
    question         TEXT NOT NULL DEFAULT '',
    query            TEXT NOT NULL,
    source           TEXT NOT NULL DEFAULT '',
    card_kind        TEXT NOT NULL CHECK (card_kind IN ('table', 'bar', 'line')),
    card_format      TEXT NOT NULL DEFAULT 'number' CHECK (card_format IN ('number', 'cents', 'percent')),
    agent            TEXT NOT NULL,
    scheduled_run_id TEXT NOT NULL UNIQUE,
    cron             TEXT NOT NULL,
    time_zone        TEXT NOT NULL DEFAULT '',
    session_id       TEXT NOT NULL DEFAULT '',
    hold_reason      TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX report_schedule_owner_idx ON report_schedule (owner_id, created_at DESC);

-- +goose Down
DROP TABLE report_schedule;
