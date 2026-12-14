-- +goose Up

-- A source connected from inside Workbench (ADR 0017): a Jira project, a
-- GitLab project, a Cloud Monitoring channel or a Grafana contact point.
-- Its webhook address and secret are derived from its ID and generation
-- with the integration key, never stored; rotating bumps the generation.
CREATE TABLE integration (
    id               TEXT PRIMARY KEY,
    kind             TEXT NOT NULL CHECK (kind IN ('gitlab', 'jira', 'cloudmonitoring', 'grafana')),
    name             TEXT NOT NULL CHECK (name <> ''),
    -- The URL as pasted, and what Workbench read from it.
    url              TEXT NOT NULL DEFAULT '',
    base_url         TEXT NOT NULL DEFAULT '',
    target           TEXT NOT NULL DEFAULT '',
    -- The crew whose bots take work no routing rule claims; NULL leaves
    -- routing to the rules (platform engineers only).
    crew_id          TEXT REFERENCES crew (id),
    default_bot      TEXT NOT NULL DEFAULT '',
    -- AES-256-GCM ciphertext of the credential, with the row's ID as
    -- associated data; only the server holds the key. Never returned.
    credential       BYTEA,
    credential_hint  TEXT NOT NULL DEFAULT '',
    webhook_mode     TEXT NOT NULL DEFAULT 'manual' CHECK (webhook_mode IN ('automatic', 'manual')),
    -- The webhook's ID at the source, when Workbench added it.
    external_hook_id TEXT NOT NULL DEFAULT '',
    generation       INT NOT NULL DEFAULT 1 CHECK (generation >= 1),
    enabled          BOOLEAN NOT NULL DEFAULT true,
    status           TEXT NOT NULL DEFAULT 'waiting' CHECK (status IN ('waiting', 'connected', 'needs_attention')),
    status_detail    TEXT NOT NULL DEFAULT '',
    last_delivery_at TIMESTAMPTZ,
    created_by       TEXT NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (default_bot = '' OR crew_id IS NOT NULL),
    CHECK (kind IN ('cloudmonitoring', 'grafana') OR (base_url <> '' AND target <> '')),
    CHECK (credential IS NOT NULL OR credential_hint = ''),
    CHECK (webhook_mode = 'manual' OR external_hook_id <> '')
);
CREATE INDEX integration_crew_idx ON integration (crew_id, created_at DESC) WHERE crew_id IS NOT NULL;
CREATE INDEX integration_poll_idx ON integration (kind) WHERE enabled AND credential IS NOT NULL;

-- The integration a work item came through, if any, so a replay can still
-- fall back to its default bot. Not a foreign key: the item outlives it.
ALTER TABLE work_item ADD COLUMN integration_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE work_item DROP COLUMN integration_id;
DROP TABLE integration;
