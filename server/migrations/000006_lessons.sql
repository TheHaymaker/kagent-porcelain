-- +goose Up

-- Lessons: short rules agents learn from corrections and failed tasks
-- (requirement 37). They live here rather than in kagent's memory so that
-- every harness, Claude Code included, can recall them. Crews, apps and
-- sessions belong to other parts of Workbench, so they are referred to by
-- TEXT id without foreign keys.
CREATE TABLE lesson (
    id                TEXT PRIMARY KEY,
    text              TEXT NOT NULL CHECK (length(text) BETWEEN 1 AND 1000),
    scope             TEXT NOT NULL CHECK (scope IN ('person', 'app', 'repository', 'crew', 'organisation')),
    -- The person, app, repository or crew the lesson applies to; empty for
    -- the organisation.
    scope_id          TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL CHECK (status IN ('proposed', 'active', 'retired')),
    source_session_id TEXT NOT NULL DEFAULT '',
    source_event_id   TEXT NOT NULL DEFAULT '',
    -- The person whose correction taught it.
    corrected_by      TEXT NOT NULL DEFAULT '',
    -- The bot, agent or person that wrote it down.
    author_id         TEXT NOT NULL DEFAULT '',
    activated_by      TEXT NOT NULL DEFAULT '',
    retired_reason    TEXT NOT NULL DEFAULT '',
    -- Set when consolidation folded this lesson into another.
    merged_into       TEXT REFERENCES lesson (id),
    -- Set on a crew lesson exported from someone's own lesson.
    exported_from     TEXT NOT NULL DEFAULT '',
    -- Distinct sessions the lesson was learned or confirmed in.
    recurrence_count  INT NOT NULL DEFAULT 1,
    embedding_model   TEXT NOT NULL DEFAULT '',
    embedding_dims    INT NOT NULL DEFAULT 0,
    -- The Library entry a drafted skill was submitted as.
    promotion_ref     TEXT NOT NULL DEFAULT '',
    promoted_at       TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((scope = 'organisation') = (scope_id = ''))
);
CREATE INDEX lesson_scope_idx ON lesson (scope, scope_id, status);
CREATE INDEX lesson_text_idx ON lesson USING gin (to_tsvector('english', text));

-- The embedding column's type comes from pgvector, which lives in whichever
-- schema it was installed in (kagent's default is "extensions"; a fresh
-- database gets it in public). Migrations run with search_path set to
-- Workbench's schema only, so the type is named with its schema. The lock
-- keeps concurrent migrations from racing to install it.
-- +goose StatementBegin
DO $vector$
DECLARE
    vector_schema text;
BEGIN
    PERFORM pg_advisory_xact_lock(hashtext('workbench:create-extension:vector'));
    SELECT n.nspname INTO vector_schema
        FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
        WHERE e.extname = 'vector';
    IF vector_schema IS NULL THEN
        CREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA public;
        vector_schema := 'public';
    END IF;
    -- No fixed dimension: the embedding model is configurable, and rows
    -- record which model and size produced them, so only like is compared.
    EXECUTE format('ALTER TABLE lesson ADD COLUMN embedding %I.vector', vector_schema);
END
$vector$;
-- +goose StatementEnd

-- Each session a lesson was learned or confirmed in. Recurrence across
-- sessions is what promotes a lesson into a drafted skill.
CREATE TABLE lesson_occurrence (
    lesson_id  TEXT NOT NULL REFERENCES lesson (id) ON DELETE CASCADE,
    session_id TEXT NOT NULL,
    event_id   TEXT NOT NULL DEFAULT '',
    person_id  TEXT NOT NULL DEFAULT '',
    at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (lesson_id, session_id)
);

-- Pairs of lessons consolidation judged to contradict each other, for a
-- person to settle. a_id sorts before b_id so a pair is recorded once.
CREATE TABLE lesson_conflict (
    a_id        TEXT NOT NULL REFERENCES lesson (id) ON DELETE CASCADE,
    b_id        TEXT NOT NULL REFERENCES lesson (id) ON DELETE CASCADE,
    reason      TEXT NOT NULL DEFAULT '',
    flagged_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (a_id, b_id),
    CHECK (a_id < b_id)
);
CREATE INDEX lesson_conflict_b_idx ON lesson_conflict (b_id);

-- +goose Down

DROP TABLE lesson_conflict;
DROP TABLE lesson_occurrence;
DROP TABLE lesson;
