-- +goose Up

-- The autonomy dial (ADR 0021, decision 5). A code-changing bot comments
-- only (suggest), opens draft merge requests on its own branch (draft), or
-- may also mark its own merge request ready once checks pass (ready). The
-- bot service checks the level against the bot's tool grants and against
-- its crew's ceiling; merging, approving and deploying are on no level.
ALTER TABLE bot ADD COLUMN autonomy TEXT NOT NULL DEFAULT 'suggest'
    CHECK (autonomy IN ('suggest', 'draft', 'ready'));
-- Only a bot with handoff may pass a work item to another bot (ADR 0020
-- section 8; the Triage template sets it).
ALTER TABLE bot ADD COLUMN handoff BOOLEAN NOT NULL DEFAULT false;
-- How many times the bot may be set to work on one merge request; 0 means
-- no limit. The CI watcher's seed sets 2: two fix attempts, then a person.
ALTER TABLE bot ADD COLUMN max_runs_per_merge_request INTEGER NOT NULL DEFAULT 0
    CHECK (max_runs_per_merge_request BETWEEN 0 AND 20);

-- Bots that already branch, commit or open merge requests keep doing so:
-- they were opening their own branches and merge requests, which is draft.
UPDATE bot SET autonomy = 'draft'
WHERE tool_grants::text ~ '"(gitlab_create_branch|gitlab_commit_files|gitlab_restore_from_template|gitlab_create_merge_request|gitlab_create_draft_merge_request)"';

-- Counting a bot's runs on one merge request.
CREATE INDEX bot_run_ref_idx ON bot_run (bot_id, trigger, trigger_ref);

-- +goose Down
DROP INDEX bot_run_ref_idx;
ALTER TABLE bot DROP COLUMN max_runs_per_merge_request;
ALTER TABLE bot DROP COLUMN handoff;
ALTER TABLE bot DROP COLUMN autonomy;
