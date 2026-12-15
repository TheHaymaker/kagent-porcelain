-- +goose Up

-- Images the platform Designer made in a conversation (plan P0.14). They are
-- kept here, behind sign-in, never at a public URL. Only the person the
-- conversation is for (requester_id) may read one, through ImageService.
-- Each image is at most 8 MiB; a model gives about 1-2 MiB.
CREATE TABLE generated_image (
    id           TEXT PRIMARY KEY,
    session_id   TEXT NOT NULL,
    requester_id TEXT NOT NULL,
    agent        TEXT NOT NULL DEFAULT '',
    model        TEXT NOT NULL,
    prompt       TEXT NOT NULL,
    content_type TEXT NOT NULL CHECK (content_type IN ('image/png', 'image/jpeg', 'image/webp')),
    data         BYTEA NOT NULL CHECK (octet_length(data) BETWEEN 1 AND 8388608),
    cost_micros  BIGINT NOT NULL DEFAULT 0,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX generated_image_session ON generated_image (session_id, created_at);

-- +goose Down

DROP TABLE generated_image;
