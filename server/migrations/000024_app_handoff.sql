-- +goose Up

-- Ask an engineer (P5.4, requirement 35): each time a maker hands an app
-- to an engineering crew. The hand-off itself is a work item in the
-- crew's Inbox; this row ties that item to the app, the crew and who
-- asked. Only an addition.
CREATE TABLE app_handoff (
    id           TEXT PRIMARY KEY,
    -- Not foreign keys, like the ledger's app_id and work_item.crew_id.
    app_id       TEXT NOT NULL,
    crew_id      TEXT NOT NULL,
    asked_by     TEXT NOT NULL,
    note         TEXT NOT NULL DEFAULT '',
    work_item_id TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX app_handoff_app_idx ON app_handoff (app_id, created_at DESC);

-- The hand-off's work item comes from Workbench itself, not from a
-- connected system, so 'workbench' joins the sources a work item may have.
-- Existing rows are untouched.
ALTER TABLE work_item DROP CONSTRAINT work_item_source_check;
ALTER TABLE work_item ADD CONSTRAINT work_item_source_check
    CHECK (source IN ('gitlab', 'jira', 'cloudmonitoring', 'grafana', 'teams', 'workbench'));

-- +goose Down
DELETE FROM work_item WHERE source = 'workbench';
ALTER TABLE work_item DROP CONSTRAINT work_item_source_check;
ALTER TABLE work_item ADD CONSTRAINT work_item_source_check
    CHECK (source IN ('gitlab', 'jira', 'cloudmonitoring', 'grafana', 'teams'));
DROP TABLE app_handoff;
