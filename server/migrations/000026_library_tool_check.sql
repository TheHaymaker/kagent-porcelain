-- +goose Up

-- What a test call to each tool of a connector (an MCP server version in the
-- Library) returned (P4.7). One row per version and tool: the latest call
-- replaces the one before. The summary is one line for the listing; it never
-- holds the connector's secret.
CREATE TABLE library_tool_check (
    version_id TEXT NOT NULL REFERENCES library_version (id) ON DELETE CASCADE,
    tool       TEXT NOT NULL,
    outcome    TEXT NOT NULL CHECK (outcome IN ('passed', 'failed', 'secret_rejected')),
    summary    TEXT NOT NULL DEFAULT '',
    latency_ms INTEGER NOT NULL DEFAULT 0 CHECK (latency_ms >= 0),
    checked_by TEXT NOT NULL,
    checked_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (version_id, tool)
);

-- +goose Down
DROP TABLE library_tool_check;
