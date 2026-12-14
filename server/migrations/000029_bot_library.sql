-- +goose Up

-- The bot library (P1.26): a crew publishes a bot to the Library (ADR 0012)
-- as an entry of kind bot, with versions like any other entry; this only
-- widens what an entry's kind may be.
ALTER TABLE library_entry DROP CONSTRAINT library_entry_kind_check;
ALTER TABLE library_entry ADD CONSTRAINT library_entry_kind_check
    CHECK (kind IN ('agent', 'skill', 'mcp_server', 'workflow', 'app_view', 'bot'));

-- A bot a crew made from a library bot. mode use follows new versions
-- (unless pinned_version_id pins one), keeping the crew's own autonomy, run
-- cap and tool grants; mode copy is the crew's own and never follows, and
-- the row only says where it came from. version_id is the version the bot
-- has now. One row per bot.
CREATE TABLE bot_library_use (
    bot_id            TEXT PRIMARY KEY REFERENCES bot (id) ON DELETE CASCADE,
    entry_id          TEXT NOT NULL REFERENCES library_entry (id),
    crew_id           TEXT NOT NULL,
    mode              TEXT NOT NULL CHECK (mode IN ('use', 'copy')),
    version_id        TEXT NOT NULL REFERENCES library_version (id),
    pinned_version_id TEXT NOT NULL DEFAULT '',
    created_by        TEXT NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (mode = 'use' OR pinned_version_id = '')
);
CREATE INDEX bot_library_use_entry_idx ON bot_library_use (entry_id) WHERE mode = 'use';

-- +goose Down
DROP TABLE bot_library_use;
DELETE FROM library_entry WHERE kind = 'bot';
ALTER TABLE library_entry DROP CONSTRAINT library_entry_kind_check;
ALTER TABLE library_entry ADD CONSTRAINT library_entry_kind_check
    CHECK (kind IN ('agent', 'skill', 'mcp_server', 'workflow', 'app_view'));
