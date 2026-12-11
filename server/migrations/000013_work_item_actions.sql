-- +goose Up

-- A person may start, assign or ignore a work item by hand (ADR 0020
-- section 2). Every such action is a routing decision with rule 'manual';
-- code says why a decision came out as it did in a form pages can act on
-- (integration.no_default_bot, integration.default_bot_inactive,
-- manual.start, manual.ignore, ...). Empty for decisions made before it.
ALTER TABLE routing_decision ADD COLUMN code TEXT NOT NULL DEFAULT '';

-- A start waiting for a free slot: bulk starts and imported issues run at
-- most a few sessions at a time per integration (ADR 0021 decision 11).
-- Set while the item waits; cleared when the dispatcher takes it.
ALTER TABLE work_item ADD COLUMN start_queued_at TIMESTAMPTZ;
CREATE INDEX work_item_start_queue_idx ON work_item (integration_id, start_queued_at) WHERE start_queued_at IS NOT NULL;
CREATE INDEX work_item_integration_idx ON work_item (integration_id, received_at DESC) WHERE integration_id <> '';

-- +goose Down
DROP INDEX work_item_integration_idx;
DROP INDEX work_item_start_queue_idx;
ALTER TABLE work_item DROP COLUMN start_queued_at;
ALTER TABLE routing_decision DROP COLUMN code;
