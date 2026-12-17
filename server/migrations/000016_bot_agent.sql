-- +goose Up

-- Why the server could not apply a bot's kagent Agent in its crew's
-- namespace (P1.29), or empty once it did: a missing prerequisite, an Agent
-- made by hand under the bot's name, or a Kubernetes error. The bot record
-- is kept either way, and the reconciler tries again on its next pass.
ALTER TABLE bot ADD COLUMN agent_error TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE bot DROP COLUMN agent_error;
