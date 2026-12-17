-- +goose Up

-- Routing rules kept in each linked repository (P5.16): the last good
-- .workbench/routing.yaml Workbench read from a linked app's default
-- branch, with its commit, and why a newer file was not taken. Only an
-- addition; the central rules file stays the fallback.
CREATE TABLE repo_routing (
    -- The linked app whose repository the file is in. Not a foreign key,
    -- like the ledger's app_id.
    app_id         TEXT PRIMARY KEY,
    integration_id TEXT NOT NULL DEFAULT '',
    -- The last file that passed validation, as text, or '' when the
    -- repository has none (the central rules then apply).
    rules          TEXT NOT NULL DEFAULT '',
    rules_version  TEXT NOT NULL DEFAULT '',
    commit_sha     TEXT NOT NULL DEFAULT '',
    -- Why the newest file was not taken (invalid, or unreadable), and the
    -- commit it was at; '' when the newest file is the one in force.
    problem        TEXT NOT NULL DEFAULT '',
    problem_commit TEXT NOT NULL DEFAULT '',
    checked_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (rules <> '' OR (rules_version = '' AND commit_sha = ''))
);

-- +goose Down
DROP TABLE repo_routing;
