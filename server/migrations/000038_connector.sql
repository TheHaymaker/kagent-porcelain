-- +goose Up

-- A crew's connector (an MCP server the Connector builder made from the
-- python-mcp-server scaffold) on its way to being used for real (P4.5,
-- P4.6). Workbench runs a test copy of it apart from the crew's real tools,
-- calls each tool there, and only then asks for an approval to deploy it.
--
-- spec is the connector.yaml the person and the approver read (its tools,
-- whether each only reads, the hosts it calls, the credential's name):
-- never the credential itself. image_source is the image asked for: pinned
-- by digest, or tagged with the commit CI built it from. image_ref is the
-- digest the test copy really runs, read from its pod once it starts, and
-- every check and deploy names that digest.
CREATE TABLE connector (
    id                TEXT PRIMARY KEY,
    crew_id           TEXT NOT NULL REFERENCES crew (id) ON DELETE CASCADE,
    name              TEXT NOT NULL CHECK (name ~ '^[a-z][a-z0-9-]{1,38}[a-z0-9]$'),
    project           TEXT NOT NULL DEFAULT '',
    image_source      TEXT NOT NULL CHECK (image_source ~ '(@sha256:[0-9a-f]{64}|:[0-9a-f]{40})$'),
    image_ref         TEXT NOT NULL DEFAULT '' CHECK (image_ref = '' OR image_ref ~ '@sha256:[0-9a-f]{64}$'),
    spec              JSONB NOT NULL,
    requester_id      TEXT NOT NULL,
    status            TEXT NOT NULL CHECK (status IN ('testing', 'in_review', 'approved', 'refused', 'reversed')),
    test_url          TEXT NOT NULL DEFAULT '',
    -- The deploy request (P4.6): its approval, and the GitOps merge request
    -- that deploys the connector once it is approved.
    approval_id       TEXT NOT NULL DEFAULT '',
    merge_request_url TEXT NOT NULL DEFAULT '',
    note              TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (crew_id, name)
);

CREATE INDEX connector_approval ON connector (approval_id) WHERE approval_id <> '';

-- What a call to each tool of a connector's test copy returned. One row per
-- connector and tool: the latest call replaces the one before. image_ref is
-- the image the call ran against, so a new image needs new calls before it
-- can be deployed. The summary is one line and never holds a secret.
CREATE TABLE connector_check (
    connector_id TEXT NOT NULL REFERENCES connector (id) ON DELETE CASCADE,
    tool         TEXT NOT NULL,
    image_ref    TEXT NOT NULL,
    outcome      TEXT NOT NULL CHECK (outcome IN ('passed', 'failed', 'secret_rejected')),
    summary      TEXT NOT NULL DEFAULT '',
    latency_ms   INTEGER NOT NULL DEFAULT 0 CHECK (latency_ms >= 0),
    checked_by   TEXT NOT NULL,
    checked_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (connector_id, tool)
);

-- +goose Down
DROP TABLE connector_check;
DROP TABLE connector;
