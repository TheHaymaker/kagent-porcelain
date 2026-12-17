-- +goose Up

-- The Library skills a bot works with (plan P2.26, option A). Each is a pin
-- to one published skill version, by entry, version and the digest of the
-- artifact that was reviewed: {"entry", "name", "version", "digest"}. The
-- server checks the digest again each time it applies the bot's Agent, and
-- adds the skill's text to the bot's prompt.
ALTER TABLE bot ADD COLUMN skills JSONB NOT NULL DEFAULT '[]';

-- +goose Down

ALTER TABLE bot DROP COLUMN skills;
