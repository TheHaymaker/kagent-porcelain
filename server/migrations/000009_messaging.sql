-- +goose Up

-- A conversation on a messaging channel (a Teams personal chat, or a thread
-- in a Teams channel) and the kagent session its turns go to. kagent
-- sessions have one owner, so two people talking to the bot in the same
-- Teams thread each drive their own session: the key includes the person.
CREATE TABLE messaging_conversation (
    id               TEXT PRIMARY KEY,
    channel          TEXT NOT NULL,
    -- The channel's own conversation and thread, as the transport names them.
    conversation_key TEXT NOT NULL,
    person_id        TEXT NOT NULL REFERENCES person (id) ON DELETE CASCADE,
    session_id       TEXT NOT NULL,
    agent            TEXT NOT NULL,
    -- What the transport needs to post into the conversation (for Teams:
    -- service URL, conversation id, tenant). Opaque to everything else.
    reply_ref        JSONB NOT NULL DEFAULT '{}',
    -- A question the agent asked (kagent's ask_user) that the person's next
    -- message answers.
    pending_task_id  TEXT NOT NULL DEFAULT '',
    pending_ask_id   TEXT NOT NULL DEFAULT '',
    pending_questions INTEGER NOT NULL DEFAULT 0,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_turn_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (channel, conversation_key, person_id)
);
CREATE INDEX messaging_conversation_session_idx ON messaging_conversation (session_id);

-- Where to reach a person on a channel when Workbench speaks first (a
-- notification): the personal chat they last used with the bot.
CREATE TABLE messaging_contact (
    channel    TEXT NOT NULL,
    person_id  TEXT NOT NULL REFERENCES person (id) ON DELETE CASCADE,
    reply_ref  JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (channel, person_id)
);

-- Approval cards posted on a channel, so a decision taken in one place can
-- redraw every copy. viewer_id is whose view the card shows (who may decide).
CREATE TABLE messaging_card (
    approval_id TEXT NOT NULL,
    channel     TEXT NOT NULL,
    activity_id TEXT NOT NULL,
    viewer_id   TEXT NOT NULL,
    reply_ref   JSONB NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (approval_id, channel, activity_id)
);

-- +goose Down
DROP TABLE messaging_card;
DROP TABLE messaging_contact;
DROP TABLE messaging_conversation;
