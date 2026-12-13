-- +goose Up

-- The approval reviewer bot (P3.10). Only additions: no existing row changes.

-- The reviewer's part in an approval, as JSON: the crew, the bot, its
-- status (reviewing, approved, escalated), the rule that made the request
-- routine or risky, the risks found and the bot's reasons. '{}' for an
-- approval no bot reviews.
ALTER TABLE approval ADD COLUMN review JSONB NOT NULL DEFAULT '{}';

-- A maintainer reversing an approval the bot gave, with the reason.
ALTER TABLE approval ADD COLUMN reversed_by_id TEXT NOT NULL DEFAULT '';
ALTER TABLE approval ADD COLUMN reversed_at TIMESTAMPTZ;
ALTER TABLE approval ADD COLUMN reverse_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE approval ADD CONSTRAINT approval_reversal_check
    CHECK ((reversed_at IS NULL) = (reversed_by_id = '') AND (reversed_at IS NULL OR state = 'approved'));
-- Nobody reverses a decision they asked for.
ALTER TABLE approval ADD CONSTRAINT approval_reverser_check
    CHECK (reversed_by_id = '' OR reversed_by_id <> requester_id);

-- A bot decides only the three kinds the reviewer may: production
-- deploys, IAM, deletes, merges and bot changes stay with people. This is
-- the same rule as policy.Kind.Reviewable, held by the database too.
ALTER TABLE approval ADD CONSTRAINT approval_bot_decider_check
    CHECK (decided_by_id NOT LIKE 'bot:%' OR kind IN ('data_sharing', 'connector_deploy', 'workflow_publish'));

CREATE INDEX approval_review_crew_idx ON approval ((review->>'crewId')) WHERE review <> '{}';

-- A bot run started to review an approval.
ALTER TABLE bot_run DROP CONSTRAINT bot_run_trigger_check;
ALTER TABLE bot_run ADD CONSTRAINT bot_run_trigger_check CHECK (trigger IN ('work_item', 'schedule', 'heartbeat', 'manual', 'approval'));

-- +goose Down
DELETE FROM bot_run WHERE trigger = 'approval';
ALTER TABLE bot_run DROP CONSTRAINT bot_run_trigger_check;
ALTER TABLE bot_run ADD CONSTRAINT bot_run_trigger_check CHECK (trigger IN ('work_item', 'schedule', 'heartbeat', 'manual'));
DROP INDEX approval_review_crew_idx;
ALTER TABLE approval DROP CONSTRAINT approval_bot_decider_check;
ALTER TABLE approval DROP CONSTRAINT approval_reverser_check;
ALTER TABLE approval DROP CONSTRAINT approval_reversal_check;
ALTER TABLE approval DROP COLUMN reverse_reason;
ALTER TABLE approval DROP COLUMN reversed_at;
ALTER TABLE approval DROP COLUMN reversed_by_id;
ALTER TABLE approval DROP COLUMN review;
