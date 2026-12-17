-- +goose Up

-- A person's workspace choices, kept across screens and devices (P2.22):
-- the crew they are working in and the Maker or Engineer mode. Mode only
-- changes what the web app shows; roles still decide access.
CREATE TABLE workspace_preference (
    person_id  TEXT PRIMARY KEY,
    crew_id    TEXT NOT NULL DEFAULT '',
    mode       TEXT NOT NULL DEFAULT '' CHECK (mode IN ('', 'maker', 'engineer')),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE workspace_preference;
