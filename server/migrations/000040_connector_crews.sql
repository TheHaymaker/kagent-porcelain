-- +goose Up

-- A connector belongs to the person who builds it, not to one crew, and any
-- number of crews can add it (Dec 16). Building and testing it needs no
-- crew; a crew is named only when the connector needs a credential, since
-- credentials are crew secrets: the test copy uses that crew's. Each crew
-- that adds it asks its own approval, gets its own copy in its own
-- namespace with its own secret, and its own merge request.
--
-- owner_id is the person who builds it. crew_id is now only the crew a
-- connector built before this change belonged to (its members keep seeing
-- it); a new connector leaves it empty. test_crew_id is the crew whose
-- secret the test copy holds. shared lets anyone in Workbench find the
-- connector and ask to add it to one of their crews; each crew's approval
-- still decides.
ALTER TABLE connector ADD COLUMN owner_id TEXT NOT NULL DEFAULT '';
UPDATE connector SET owner_id = requester_id;
ALTER TABLE connector ALTER COLUMN crew_id DROP NOT NULL;
ALTER TABLE connector ADD COLUMN test_crew_id TEXT REFERENCES crew (id) ON DELETE SET NULL;
UPDATE connector SET test_crew_id = crew_id;
ALTER TABLE connector ADD COLUMN shared BOOLEAN NOT NULL DEFAULT false;

-- A person's connectors are told apart by name; a crew's older ones still
-- are within the crew.
ALTER TABLE connector DROP CONSTRAINT connector_crew_id_name_key;
CREATE UNIQUE INDEX connector_crew_name ON connector (crew_id, name) WHERE crew_id IS NOT NULL;
CREATE UNIQUE INDEX connector_owner_name ON connector (owner_id, name) WHERE crew_id IS NULL;
CREATE INDEX connector_shared ON connector (name) WHERE shared;

-- One crew's copy of a connector. image_ref and spec are what was asked
-- for and approved, so the connector's maker can go on testing new builds
-- without changing what a crew runs. Two connectors can't have the same
-- name in one crew: the name is its objects' and its GitOps folder's.
CREATE TABLE connector_deploy (
    id                TEXT PRIMARY KEY,
    connector_id      TEXT NOT NULL REFERENCES connector (id) ON DELETE CASCADE,
    crew_id           TEXT NOT NULL REFERENCES crew (id) ON DELETE CASCADE,
    name              TEXT NOT NULL,
    image_ref         TEXT NOT NULL CHECK (image_ref ~ '@sha256:[0-9a-f]{64}$'),
    spec              JSONB NOT NULL,
    requester_id      TEXT NOT NULL,
    status            TEXT NOT NULL CHECK (status IN ('in_review', 'approved', 'refused', 'reversed')),
    approval_id       TEXT NOT NULL DEFAULT '',
    merge_request_url TEXT NOT NULL DEFAULT '',
    note              TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (connector_id, crew_id)
);

CREATE INDEX connector_deploy_crew ON connector_deploy (crew_id);
CREATE INDEX connector_deploy_approval ON connector_deploy (approval_id) WHERE approval_id <> '';
CREATE UNIQUE INDEX connector_deploy_crew_name ON connector_deploy (crew_id, name) WHERE status IN ('in_review', 'approved');

-- A deploy asked for before this change moves to its own row, and the
-- connector goes back to being tested.
INSERT INTO connector_deploy (id, connector_id, crew_id, name, image_ref, spec, requester_id, status, approval_id, merge_request_url, note,
    created_at, updated_at)
SELECT 'cdp_' || substr(id, 5), id, crew_id, name, image_ref, spec, requester_id, status, approval_id, merge_request_url, note, updated_at, updated_at
FROM connector
WHERE status <> 'testing' AND crew_id IS NOT NULL AND image_ref ~ '@sha256:[0-9a-f]{64}$';

UPDATE connector SET status = 'testing', approval_id = '', merge_request_url = '', note = '' WHERE status <> 'testing';
DROP INDEX connector_approval;

-- +goose Down
CREATE INDEX connector_approval ON connector (approval_id) WHERE approval_id <> '';
UPDATE connector c SET status = d.status, approval_id = d.approval_id, merge_request_url = d.merge_request_url, note = d.note
FROM connector_deploy d WHERE d.connector_id = c.id AND d.crew_id = c.crew_id;
DROP TABLE connector_deploy;
DROP INDEX connector_shared;
DROP INDEX connector_owner_name;
DROP INDEX connector_crew_name;
-- Fails while a connector with no crew exists: those were made after this
-- change and have nowhere to go back to.
ALTER TABLE connector ALTER COLUMN crew_id SET NOT NULL;
ALTER TABLE connector ADD CONSTRAINT connector_crew_id_name_key UNIQUE (crew_id, name);
ALTER TABLE connector DROP COLUMN shared;
ALTER TABLE connector DROP COLUMN test_crew_id;
ALTER TABLE connector DROP COLUMN owner_id;
