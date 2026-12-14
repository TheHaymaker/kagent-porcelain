-- +goose Up

-- A task can be one of the goal's deliverables (P2.3, ADR 0021 principle 3):
-- an app, a report, a connector (an MCP server) or a change (a merge request
-- on an existing repo). The board draws one lane per deliverable. Empty for
-- every other task, which is every task that exists today. Only an addition.
ALTER TABLE work_task ADD COLUMN deliverable TEXT NOT NULL DEFAULT ''
    CHECK (deliverable IN ('', 'app', 'report', 'connector', 'change'));

-- +goose Down
ALTER TABLE work_task DROP COLUMN deliverable;
