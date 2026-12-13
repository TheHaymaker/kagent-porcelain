-- +goose Up

-- The Usage screen (P0.12). Only additions: no existing row changes.
-- A usage row's surface: where the call came from (web, chat, mcp, wb,
-- bot, webhook), as the gateway reports it; '' when it did not say.
ALTER TABLE usage_record ADD COLUMN surface TEXT NOT NULL DEFAULT '';
CREATE INDEX usage_record_session_idx ON usage_record (session_id, time) WHERE session_id <> '';

-- A crew's maker budget: the per-person monthly amount for its makers,
-- keyed by the crew's ID (Brett, 12 Dec 2026). Set by the crew, not from
-- the screens.
ALTER TABLE spend_limit DROP CONSTRAINT spend_limit_subject_check;
ALTER TABLE spend_limit ADD CONSTRAINT spend_limit_subject_check CHECK (subject IN ('person', 'team', 'crew', 'bot', 'maker'));

-- Each time a crew maintainer raised the crew's budget from the Usage
-- screen, with the reason, so the raise can be undone for a short while
-- and Activity shows who raised it.
CREATE TABLE budget_raise (
    id          BIGSERIAL PRIMARY KEY,
    crew_id     TEXT NOT NULL,
    raised_by   TEXT NOT NULL,
    from_cents  BIGINT NOT NULL,
    to_cents    BIGINT NOT NULL,
    reason      TEXT NOT NULL DEFAULT '',
    raised_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    undone_at   TIMESTAMPTZ
);
CREATE INDEX budget_raise_crew_idx ON budget_raise (crew_id, raised_at DESC);

-- +goose Down
DROP TABLE budget_raise;
DELETE FROM spend_limit WHERE subject = 'maker';
ALTER TABLE spend_limit DROP CONSTRAINT spend_limit_subject_check;
ALTER TABLE spend_limit ADD CONSTRAINT spend_limit_subject_check CHECK (subject IN ('person', 'team', 'crew', 'bot'));
DROP INDEX usage_record_session_idx;
ALTER TABLE usage_record DROP COLUMN surface;
