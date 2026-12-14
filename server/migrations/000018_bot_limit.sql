-- +goose Up

-- A bot may have its own monthly cap (P0.13), beside person, team and crew
-- limits. Its spend is usage_record.bot_id's; at its cap it starts nothing
-- more. This only widens what a limit may be set for.
ALTER TABLE spend_limit DROP CONSTRAINT spend_limit_subject_check;
ALTER TABLE spend_limit ADD CONSTRAINT spend_limit_subject_check CHECK (subject IN ('person', 'team', 'crew', 'bot'));
CREATE INDEX usage_record_bot_idx ON usage_record (bot_id, time) WHERE bot_id <> '';

-- +goose Down
DROP INDEX usage_record_bot_idx;
DELETE FROM spend_limit WHERE subject = 'bot';
ALTER TABLE spend_limit DROP CONSTRAINT spend_limit_subject_check;
ALTER TABLE spend_limit ADD CONSTRAINT spend_limit_subject_check CHECK (subject IN ('person', 'team', 'crew'));
