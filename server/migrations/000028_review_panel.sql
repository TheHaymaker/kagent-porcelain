-- +goose Up

-- The Review panel (P1.19): one row per request for it on a merge request.
-- The panel's reviews are tasks of a work goal (goal_id); this row says the
-- goal is a panel, which merge request it reviews, who asked and how, and
-- whether its comment was posted. Only additions.
CREATE TABLE review_panel (
    id              TEXT PRIMARY KEY,
    goal_id         TEXT NOT NULL UNIQUE,
    crew_id         TEXT NOT NULL,
    -- The merge request's work item the panel reviews, and its thread.
    work_item_id    TEXT NOT NULL,
    thread_key      TEXT NOT NULL,
    -- The /review-panel comment that asked, when one did: a replay of that
    -- comment finds this row instead of asking again.
    request_item_id TEXT NOT NULL DEFAULT '',
    requested_by    TEXT NOT NULL,
    via             TEXT NOT NULL,
    -- The reviewers, as bot names, and the checker's, if the panel has one.
    reviewers       TEXT[] NOT NULL DEFAULT '{}',
    checker         TEXT NOT NULL DEFAULT '',
    estimate_micros BIGINT NOT NULL DEFAULT 0,
    -- running, posted or failed; detail says why it failed.
    status          TEXT NOT NULL DEFAULT 'running',
    detail          TEXT NOT NULL DEFAULT '',
    comment         TEXT NOT NULL DEFAULT '',
    comment_ref     TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at     TIMESTAMPTZ
);
CREATE INDEX review_panel_thread_idx ON review_panel (thread_key, created_at DESC);
-- One panel at a time on a merge request.
CREATE UNIQUE INDEX review_panel_running_idx ON review_panel (thread_key) WHERE status = 'running';
CREATE UNIQUE INDEX review_panel_request_item_idx ON review_panel (request_item_id) WHERE request_item_id <> '';

-- +goose Down
DROP TABLE review_panel;
