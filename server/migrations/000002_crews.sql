-- +goose Up

-- A crew is the unit of sharing (ADR 0007): members, a Kubernetes namespace,
-- a GCP service account, a model gateway key, a budget, tool grants, a
-- policy ceiling and the sessions shared with it.
CREATE TABLE crew (
    id                  TEXT PRIMARY KEY,
    slug                TEXT NOT NULL CHECK (slug ~ '^[a-z][a-z0-9-]{0,38}[a-z0-9]$'),
    name                TEXT NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    namespace           TEXT NOT NULL,
    gcp_service_account TEXT NOT NULL DEFAULT '',
    -- namespace/secret holding the crew's LiteLLM virtual key; never the key.
    litellm_key_ref     TEXT NOT NULL DEFAULT '',
    provision_state     TEXT NOT NULL DEFAULT 'pending' CHECK (provision_state IN ('pending', 'ready', 'failed')),
    provision_error     TEXT NOT NULL DEFAULT '',
    created_by          TEXT NOT NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    archived            BOOLEAN NOT NULL DEFAULT false,
    CHECK (namespace = 'crew-' || slug)
);
-- A slug names a namespace, so it is never reused, even after archiving.
CREATE UNIQUE INDEX crew_slug_idx ON crew (slug);

-- Membership by directory group or by person. Roles within a crew are
-- member and maintainer; neither is an approval role.
CREATE TABLE crew_member (
    crew_id     TEXT NOT NULL REFERENCES crew (id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('group', 'person')),
    subject     TEXT NOT NULL CHECK (subject <> ''),
    role        TEXT NOT NULL CHECK (role IN ('member', 'maintainer')),
    added_by    TEXT NOT NULL,
    added_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (crew_id, kind, subject)
);
CREATE INDEX crew_member_subject_idx ON crew_member (kind, subject);

-- Which MCP servers, or tools on them, the crew's bots may use.
CREATE TABLE crew_tool_grant (
    crew_id    TEXT NOT NULL REFERENCES crew (id) ON DELETE CASCADE,
    server     TEXT NOT NULL CHECK (server <> ''),
    tool       TEXT NOT NULL DEFAULT '*' CHECK (tool <> ''),
    granted_by TEXT NOT NULL,
    granted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (crew_id, server, tool)
);

-- The crew's narrowing of the organisation's approval policy, validated in
-- server/internal/crew before it is stored.
CREATE TABLE crew_policy_ceiling (
    crew_id    TEXT PRIMARY KEY REFERENCES crew (id) ON DELETE CASCADE,
    ceiling    JSONB NOT NULL DEFAULT '{}',
    updated_by TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Sessions a creator shared with a crew. Members may see and steer them.
CREATE TABLE crew_session (
    crew_id     TEXT NOT NULL REFERENCES crew (id) ON DELETE CASCADE,
    session_id  TEXT NOT NULL,
    agent       TEXT NOT NULL,
    creator_id  TEXT NOT NULL,
    added_by    TEXT NOT NULL,
    share_token TEXT NOT NULL DEFAULT '',
    added_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (crew_id, session_id)
);
CREATE INDEX crew_session_session_idx ON crew_session (session_id);

-- A crew is a budget holder: usage made with its gateway key carries its ID.
ALTER TABLE usage_record ADD COLUMN crew_id TEXT NOT NULL DEFAULT '';
CREATE INDEX usage_record_crew_idx ON usage_record (crew_id, time) WHERE crew_id <> '';
ALTER TABLE spend_limit DROP CONSTRAINT spend_limit_subject_check;
ALTER TABLE spend_limit ADD CONSTRAINT spend_limit_subject_check CHECK (subject IN ('person', 'team', 'crew'));

-- +goose Down
DELETE FROM spend_limit WHERE subject = 'crew';
ALTER TABLE spend_limit DROP CONSTRAINT spend_limit_subject_check;
ALTER TABLE spend_limit ADD CONSTRAINT spend_limit_subject_check CHECK (subject IN ('person', 'team'));
DROP INDEX usage_record_crew_idx;
ALTER TABLE usage_record DROP COLUMN crew_id;
DROP TABLE crew_session;
DROP TABLE crew_policy_ceiling;
DROP TABLE crew_tool_grant;
DROP TABLE crew_member;
DROP TABLE crew;
