-- +goose Up

-- Personal tokens and CI keys for /mcp and wb (P5.14). The secret is shown
-- once when the token is made; only its SHA-256 is kept. A token acts as
-- the person who made it, within its scope: a personal token in all of that
-- person's crews, a CI key in one crew, made by one of its maintainers.
-- Only additions.
CREATE TABLE access_token (
    id           TEXT PRIMARY KEY,
    -- personal or ci.
    kind         TEXT NOT NULL CHECK (kind IN ('personal', 'ci')),
    name         TEXT NOT NULL,
    -- The person it acts as: its owner, or the maintainer who made the key.
    person_id    TEXT NOT NULL,
    -- The one crew a CI key works in; empty for a personal token.
    crew_id      TEXT NOT NULL DEFAULT '',
    -- read (look only) or run (may also start bots and create goals).
    scope        TEXT NOT NULL CHECK (scope IN ('read', 'run')),
    token_hash   BYTEA NOT NULL UNIQUE,
    -- The first characters of the secret, to tell tokens apart in a list.
    hint         TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at   TIMESTAMPTZ NOT NULL,
    last_used_at TIMESTAMPTZ,
    revoked_at   TIMESTAMPTZ,
    revoked_by   TEXT NOT NULL DEFAULT '',
    CHECK ((kind = 'ci') = (crew_id <> ''))
);
CREATE INDEX access_token_person ON access_token (person_id, created_at DESC);
CREATE INDEX access_token_crew ON access_token (crew_id, created_at DESC) WHERE crew_id <> '';

-- +goose Down
DROP TABLE access_token;
