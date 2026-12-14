-- +goose Up

-- Crew workflows (P6.2). A workflow is a graph (the Library workflow
-- manifest's graph form, P6.1) a crew drew for itself. Saving keeps a draft.
-- Publishing asks for a workflow_publish approval; once approved, the
-- workflow is compiled to what already runs (a routing rule, bot tool
-- grants, and a goal template whose tasks follow the edges), and "applied"
-- records exactly what publishing added, so unpublishing removes that and
-- nothing else.
CREATE TABLE workflow (
    id            TEXT PRIMARY KEY,
    crew_id       TEXT NOT NULL REFERENCES crew (id),
    name          TEXT NOT NULL,
    description   TEXT NOT NULL DEFAULT '',
    -- The draft: what the canvas last saved.
    manifest      JSONB NOT NULL,
    -- draft, in_review or published.
    status        TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'in_review', 'published')),
    -- The manifest that was sent for review and, once approved, runs. The
    -- draft may move on while it does.
    published     JSONB,
    approval_id   TEXT NOT NULL DEFAULT '',
    -- What publishing added: see workflow.Applied.
    applied       JSONB NOT NULL DEFAULT '{}',
    review_note   TEXT NOT NULL DEFAULT '',
    version       INT NOT NULL DEFAULT 1,
    created_by    TEXT NOT NULL,
    updated_by    TEXT NOT NULL,
    submitted_by  TEXT NOT NULL DEFAULT '',
    published_by  TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at  TIMESTAMPTZ,
    -- For a schedule trigger: when the schedule was last fired.
    last_fired_at TIMESTAMPTZ,
    UNIQUE (crew_id, name)
);
CREATE INDEX workflow_approval_idx ON workflow (approval_id) WHERE approval_id <> '';
CREATE INDEX workflow_published_idx ON workflow (crew_id) WHERE status = 'published';

-- One run of a published workflow: the goal made from its template, and
-- which task each node became, so a canvas can draw the run on the graph.
CREATE TABLE workflow_run (
    goal_id      TEXT PRIMARY KEY REFERENCES work_goal (id) ON DELETE CASCADE,
    workflow_id  TEXT NOT NULL REFERENCES workflow (id) ON DELETE CASCADE,
    -- work_item, schedule or manual.
    trigger      TEXT NOT NULL,
    trigger_ref  TEXT NOT NULL DEFAULT '',
    -- Node ID → task ID, and node ID → the node whose task carries it.
    node_tasks   JSONB NOT NULL DEFAULT '{}',
    -- The manifest the run was made from.
    manifest     JSONB NOT NULL,
    started_by   TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX workflow_run_workflow_idx ON workflow_run (workflow_id, created_at DESC);
CREATE UNIQUE INDEX workflow_run_trigger_idx ON workflow_run (workflow_id, trigger, trigger_ref) WHERE trigger_ref <> '';

-- +goose Down
DROP TABLE workflow_run;
DROP TABLE workflow;
