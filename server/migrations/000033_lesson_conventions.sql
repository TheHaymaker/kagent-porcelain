-- +goose Up

-- Crew conventions (P5.15): a crew lesson a member promoted into the crew's
-- conventions skill. convention_at is when, convention_by who; both empty
-- for a lesson that is not a convention. conventions_ref is the Library
-- version the crew's conventions skill was last drafted as with this rule.
ALTER TABLE lesson ADD COLUMN convention_at TIMESTAMPTZ;
ALTER TABLE lesson ADD COLUMN convention_by TEXT NOT NULL DEFAULT '';
ALTER TABLE lesson ADD COLUMN conventions_ref TEXT NOT NULL DEFAULT '';
CREATE INDEX lesson_convention_idx ON lesson (scope_id) WHERE convention_at IS NOT NULL;

-- Each work item a bot recalled a convention for, once per lesson and item.
-- "Applied in N MRs" counts the merge requests those items are about. Work
-- items belong to ingestion, so they are referred to without a foreign key.
CREATE TABLE lesson_application (
    lesson_id    TEXT NOT NULL REFERENCES lesson (id) ON DELETE CASCADE,
    work_item_id TEXT NOT NULL,
    session_id   TEXT NOT NULL DEFAULT '',
    at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (lesson_id, work_item_id)
);

-- +goose Down

DROP TABLE lesson_application;
DROP INDEX lesson_convention_idx;
ALTER TABLE lesson DROP COLUMN conventions_ref;
ALTER TABLE lesson DROP COLUMN convention_by;
ALTER TABLE lesson DROP COLUMN convention_at;
