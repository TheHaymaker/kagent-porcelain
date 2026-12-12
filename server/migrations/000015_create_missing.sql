-- +goose Up

-- A routing decision that names a crew or bot Workbench does not have
-- (P1.24): the crew's slug (when the crew is missing) and the bot's name,
-- so the work item page can offer to create them. Empty otherwise.
ALTER TABLE routing_decision ADD COLUMN missing_crew TEXT NOT NULL DEFAULT '';
ALTER TABLE routing_decision ADD COLUMN missing_bot TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE routing_decision DROP COLUMN missing_bot;
ALTER TABLE routing_decision DROP COLUMN missing_crew;
