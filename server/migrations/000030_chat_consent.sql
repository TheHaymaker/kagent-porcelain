-- +goose Up

-- What a requester agreed to in one conversation (P2.11, ADR 0021 decision
-- 8): starting a bot from chat asks once per conversation, and this row is
-- the answer. Only additions.
CREATE TABLE chat_consent (
    session_id TEXT NOT NULL,
    -- What was agreed, such as bot_start.
    kind       TEXT NOT NULL,
    person_id  TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, kind)
);

-- +goose Down
DROP TABLE chat_consent;
