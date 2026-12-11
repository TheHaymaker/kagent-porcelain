-- +goose Up

-- Raw webhook and poll payloads, kept apart from work_item so listings stay
-- small and the payload (which may hold more than we show) is only read by
-- platform engineers through GetWorkItem.
CREATE TABLE work_item_payload (
    id          TEXT PRIMARY KEY,
    received_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    payload     JSONB NOT NULL DEFAULT '{}'
);

-- One piece of incoming work (a failed pipeline, a merge request, a Jira
-- issue, an alert, a Teams mention), normalised from its source. The dedupe
-- key makes redelivery (webhook retries, Pub/Sub at-least-once, the Jira
-- poll overlapping its webhook) land on the same row. Crews and bots are
-- other components' records, referred to by ID without a foreign key.
CREATE TABLE work_item (
    id              TEXT PRIMARY KEY,
    source          TEXT NOT NULL CHECK (source IN ('gitlab', 'jira', 'cloudmonitoring', 'grafana', 'teams')),
    kind            TEXT NOT NULL DEFAULT '',
    -- The source's own state: a pipeline's status, a merge request's action,
    -- an alert's firing or resolved, a Jira webhook event.
    state           TEXT NOT NULL DEFAULT '',
    external_id     TEXT NOT NULL,
    dedupe_key      TEXT NOT NULL UNIQUE,
    thread_key      TEXT NOT NULL DEFAULT '',
    title           TEXT NOT NULL DEFAULT '',
    body            TEXT NOT NULL DEFAULT '',
    links           TEXT[] NOT NULL DEFAULT '{}',
    reporter        TEXT NOT NULL DEFAULT '',
    directed_by     TEXT NOT NULL DEFAULT '',
    labels          TEXT[] NOT NULL DEFAULT '{}',
    component       TEXT NOT NULL DEFAULT '',
    project         TEXT NOT NULL DEFAULT '',
    pipeline        TEXT NOT NULL DEFAULT '',
    alert_name      TEXT NOT NULL DEFAULT '',
    reply_to        JSONB NOT NULL DEFAULT '{}',
    raw_payload_ref TEXT NOT NULL DEFAULT '',
    crew_id         TEXT NOT NULL DEFAULT '',
    bot             TEXT NOT NULL DEFAULT '',
    session_id      TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL CHECK (status IN ('received', 'routed', 'started', 'unrouted', 'ignored', 'failed')),
    attempts        INT NOT NULL DEFAULT 0,
    last_error      TEXT NOT NULL DEFAULT '',
    received_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX work_item_received_idx ON work_item (received_at DESC);
CREATE INDEX work_item_crew_idx ON work_item (crew_id, received_at DESC) WHERE crew_id <> '';
CREATE INDEX work_item_thread_idx ON work_item (thread_key, received_at DESC) WHERE thread_key <> '';

-- Every routing decision, including the ones that matched nothing, so "why
-- did this bot pick that up" (or "why did nothing") has an answer. Replays
-- add rows; nothing is updated.
CREATE TABLE routing_decision (
    id            TEXT PRIMARY KEY,
    work_item_id  TEXT NOT NULL REFERENCES work_item (id) ON DELETE CASCADE,
    decided_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    rules_version TEXT NOT NULL DEFAULT '',
    rule          TEXT NOT NULL DEFAULT '',
    outcome       TEXT NOT NULL CHECK (outcome IN ('routed', 'ignored', 'unrouted')),
    bot           TEXT NOT NULL DEFAULT '',
    crew_id       TEXT NOT NULL DEFAULT '',
    reason        TEXT NOT NULL DEFAULT '',
    replay        BOOLEAN NOT NULL DEFAULT false
);
CREATE INDEX routing_decision_item_idx ON routing_decision (work_item_id, decided_at);
CREATE INDEX routing_decision_time_idx ON routing_decision (decided_at DESC);

-- +goose Down
DROP TABLE routing_decision;
DROP TABLE work_item;
DROP TABLE work_item_payload;
