-- +goose Up

-- The Library (ADR 0012): one definitions registry for agents, skills, MCP
-- servers, workflows and app views. An entry is the named thing; a version
-- is one immutable, digest-pinned OCI artifact of it; an install is a merge
-- request that puts a published version into a crew's GitOps path.
-- Crews, people and lessons belong to other parts of Workbench and are
-- referred to by text ID without foreign keys.
CREATE TABLE library_entry (
    id                      TEXT PRIMARY KEY,
    kind                    TEXT NOT NULL CHECK (kind IN ('agent', 'skill', 'mcp_server', 'workflow', 'app_view')),
    name                    TEXT NOT NULL CHECK (name ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$'),
    description             TEXT NOT NULL DEFAULT '',
    scope                   TEXT NOT NULL CHECK (scope IN ('personal', 'crew', 'organisation')),
    -- The person (personal) or crew (crew) the entry belongs to; empty for
    -- organisation scope.
    scope_id                TEXT NOT NULL DEFAULT '',
    owner_id                TEXT NOT NULL,
    -- Provenance: who wrote it, and the lesson it was promoted from, if any.
    author_id               TEXT NOT NULL,
    promoted_from_lesson_id TEXT NOT NULL DEFAULT '',
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((scope = 'organisation') = (scope_id = ''))
);
CREATE UNIQUE INDEX library_entry_name_idx ON library_entry (kind, scope, scope_id, name);
CREATE INDEX library_entry_updated_idx ON library_entry (updated_at DESC);

CREATE TABLE library_version (
    id              TEXT PRIMARY KEY,
    entry_id        TEXT NOT NULL REFERENCES library_entry (id) ON DELETE CASCADE,
    semver          TEXT NOT NULL,
    -- repository@sha256:…, set when the version is submitted for review and
    -- never changed after: what is reviewed is exactly what is published.
    oci_ref         TEXT NOT NULL DEFAULT '',
    digest          TEXT NOT NULL DEFAULT '',
    manifest        JSONB NOT NULL,
    -- The bundle's files (path → content), e.g. a skill's SKILL.md.
    files           JSONB NOT NULL DEFAULT '{}',
    status          TEXT NOT NULL CHECK (status IN ('draft', 'in_review', 'published', 'deprecated', 'retired')),
    -- The library_publish approval for the current or last review.
    approval_id     TEXT NOT NULL DEFAULT '',
    author_id       TEXT NOT NULL,
    submitted_by_id TEXT NOT NULL DEFAULT '',
    published_by_id TEXT NOT NULL DEFAULT '',
    review_note     TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    submitted_at    TIMESTAMPTZ,
    published_at    TIMESTAMPTZ,
    deprecated_at   TIMESTAMPTZ,
    retired_at      TIMESTAMPTZ,
    UNIQUE (entry_id, semver),
    -- Anything past draft is pinned to a digest.
    CHECK (status = 'draft' OR status = 'retired' OR (digest LIKE 'sha256:%' AND oci_ref LIKE '%@' || digest)),
    -- Nothing is published without an approval, decided by someone other
    -- than the person who submitted it.
    CHECK (published_at IS NULL OR (approval_id <> '' AND published_by_id <> '' AND published_by_id <> submitted_by_id))
);
CREATE INDEX library_version_entry_idx ON library_version (entry_id, created_at DESC);
CREATE INDEX library_version_review_idx ON library_version (status) WHERE status = 'in_review';
CREATE UNIQUE INDEX library_version_approval_idx ON library_version (approval_id) WHERE approval_id <> '';

CREATE TABLE library_install (
    id                TEXT PRIMARY KEY,
    version_id        TEXT NOT NULL REFERENCES library_version (id),
    entry_id          TEXT NOT NULL REFERENCES library_entry (id),
    crew_id           TEXT NOT NULL,
    namespace         TEXT NOT NULL DEFAULT '',
    -- What the install attaches to, e.g. the AgentTemplate a skill joins.
    target            TEXT NOT NULL DEFAULT '',
    requested_by_id   TEXT NOT NULL,
    branch            TEXT NOT NULL DEFAULT '',
    merge_request_url TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL CHECK (status IN ('opened', 'merged', 'closed', 'failed')),
    error             TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (status = 'failed' OR merge_request_url <> '')
);
CREATE INDEX library_install_crew_idx ON library_install (crew_id, created_at DESC);
CREATE INDEX library_install_entry_idx ON library_install (entry_id, created_at DESC);

-- +goose Down
DROP TABLE library_install;
DROP TABLE library_version;
DROP TABLE library_entry;
