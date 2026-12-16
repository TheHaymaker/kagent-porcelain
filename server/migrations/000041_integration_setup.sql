-- +goose Up

-- A setup run (integration setup agent, phase 1): the Concierge offers to
-- connect a GitLab project to a crew, the Setup card in chat shows the plan
-- below, and a maintainer of the crew presses Start. The plan is the
-- contract: Workbench makes exactly this token (role, scopes, expiry) for
-- exactly this project, stores it as exactly this crew secret, and refuses
-- anything else. The token itself is never kept here: it goes straight into
-- the integration's sealed credential and the crew's sealed secret.
--
-- oauth_state_hash and oauth_verifier hold the GitLab sign-in in flight
-- (the Connect button): the SHA-256 of the state the browser carries, and
-- the PKCE verifier sealed with the credential key. Both are cleared when
-- the sign-in returns or the run ends.
CREATE TABLE integration_setup (
    id                  TEXT PRIMARY KEY,
    crew_id             TEXT NOT NULL REFERENCES crew (id) ON DELETE CASCADE,
    kind                TEXT NOT NULL CHECK (kind IN ('gitlab')),
    url                 TEXT NOT NULL,
    base_url            TEXT NOT NULL CHECK (base_url <> ''),
    target              TEXT NOT NULL CHECK (target <> ''),
    way_in              TEXT NOT NULL CHECK (way_in IN ('connect', 'manual', 'browser')),
    token_name          TEXT NOT NULL CHECK (token_name <> ''),
    token_role          TEXT NOT NULL CHECK (token_role IN ('guest', 'reporter', 'developer')),
    token_scopes        TEXT[] NOT NULL CHECK (cardinality(token_scopes) > 0),
    token_days          INTEGER NOT NULL CHECK (token_days BETWEEN 1 AND 365),
    secret_name         TEXT NOT NULL CHECK (secret_name ~ '^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$'),
    status              TEXT NOT NULL CHECK (status IN ('offered', 'started', 'finished', 'failed', 'cancelled')),
    steps               JSONB NOT NULL DEFAULT '[]',
    detail              TEXT NOT NULL DEFAULT '',
    offered_by          TEXT NOT NULL,
    started_by          TEXT NOT NULL DEFAULT '',
    started_at          TIMESTAMPTZ,
    oauth_state_hash    BYTEA,
    oauth_verifier      BYTEA,
    oauth_expires_at    TIMESTAMPTZ,
    integration_id      TEXT NOT NULL DEFAULT '',
    -- What the provider made, so a token can be found and revoked: its ID
    -- there and the day it expires. Never the token.
    provider_token_id   TEXT NOT NULL DEFAULT '',
    provider_token_expires DATE,
    stored_secret_name  TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (status IN ('offered', 'cancelled') OR started_by <> ''),
    CHECK (oauth_state_hash IS NULL OR status = 'started')
);

CREATE INDEX integration_setup_crew ON integration_setup (crew_id, created_at DESC);

-- +goose Down
DROP TABLE integration_setup;
