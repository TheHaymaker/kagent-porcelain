-- +goose Up

-- A crew's secrets (P4.4): the credentials its connectors use to reach other
-- systems, entered through a form and never through chat. Workbench stores
-- only ciphertext; the API never returns a value.
CREATE TABLE crew_secret (
    id         TEXT PRIMARY KEY,
    crew_id    TEXT NOT NULL REFERENCES crew (id),
    -- The name a connector's connector.yaml gives it (credential.secret).
    -- A DNS label, so it can become a Secret in the crew's namespace.
    name       TEXT NOT NULL CHECK (name ~ '^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$'),
    purpose    TEXT NOT NULL DEFAULT '',
    -- AES-256-GCM ciphertext under the server's credential key, with the
    -- row's ID as associated data. Never returned.
    sealed     BYTEA NOT NULL,
    -- The last four characters of a long value, or nothing.
    hint       TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- Who entered the current value, and when.
    set_by     TEXT NOT NULL,
    set_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (crew_id, name)
);

-- +goose Down
DROP TABLE crew_secret;
