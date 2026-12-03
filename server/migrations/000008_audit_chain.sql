-- +goose Up

-- Tamper evidence for audit_event (ADR 0013). Each row carries the hash of the
-- row before it and its own hash over a fixed, length-prefixed encoding of its
-- fields. Changing, removing or reordering any row breaks every hash after it.
--
-- The hash is computed here, in the database, so every writer is chained
-- whatever code inserted the row. audit.VerifyChain recomputes it in Go from
-- the raw columns, so the check does not trust these functions.
ALTER TABLE audit_event ADD COLUMN prev_hash BYTEA, ADD COLUMN hash BYTEA;

-- The newest link. Inserts lock this one row, so links are made one at a time
-- in commit order and two concurrent inserts can never fork the chain.
CREATE TABLE audit_chain_head (
    id   BOOLEAN PRIMARY KEY DEFAULT true CHECK (id),
    seq  BIGINT NOT NULL,
    hash BYTEA NOT NULL
);

-- One field of the canonical encoding: its UTF-8 length as four big-endian
-- bytes, then the bytes, so no two different rows can encode the same way.
-- +goose StatementBegin
CREATE FUNCTION audit_chain_field(v TEXT) RETURNS BYTEA AS $$
    SELECT int4send(octet_length(convert_to(v, 'UTF8'))) || convert_to(v, 'UTF8')
$$ LANGUAGE sql IMMUTABLE STRICT;
-- +goose StatementEnd

-- The link hash, version 1. Mirrored by audit.LinkHash; change both together
-- and bump the version string if the encoding ever changes.
-- +goose StatementBegin
CREATE FUNCTION audit_chain_hash(prev BYTEA, seq BIGINT, id TEXT, t TIMESTAMPTZ, type TEXT, actor_id TEXT,
    on_behalf_of_id TEXT, session_id TEXT, task_id TEXT, app_id TEXT, approval_id TEXT, summary TEXT,
    detail JSONB, surface TEXT) RETURNS BYTEA AS $$
    SELECT sha256(convert_to('workbench.audit.v1', 'UTF8') || prev
        || audit_chain_field(seq::text)
        || audit_chain_field(id)
        || audit_chain_field(((extract(epoch FROM t) * 1000000)::bigint)::text)
        || audit_chain_field(type)
        || audit_chain_field(actor_id)
        || audit_chain_field(on_behalf_of_id)
        || audit_chain_field(session_id)
        || audit_chain_field(task_id)
        || audit_chain_field(app_id)
        || audit_chain_field(approval_id)
        || audit_chain_field(summary)
        || audit_chain_field(detail::text)
        || audit_chain_field(surface))
$$ LANGUAGE sql IMMUTABLE STRICT;
-- +goose StatementEnd

-- Link every existing row, oldest first, with the append-only trigger lifted
-- for this transaction only. EXCLUSIVE blocks writers until the chain is whole.
LOCK TABLE audit_event IN EXCLUSIVE MODE;
ALTER TABLE audit_event DISABLE TRIGGER audit_event_no_update;
-- +goose StatementBegin
DO $$
DECLARE
    r    RECORD;
    prev BYTEA := decode(repeat('00', 32), 'hex');
    last BIGINT := 0;
BEGIN
    FOR r IN SELECT * FROM audit_event ORDER BY seq LOOP
        UPDATE audit_event SET prev_hash = prev,
            hash = audit_chain_hash(prev, r.seq, r.id, r.time, r.type, r.actor_id, r.on_behalf_of_id, r.session_id,
                r.task_id, r.app_id, r.approval_id, r.summary, r.detail, r.surface)
        WHERE seq = r.seq RETURNING hash INTO prev;
        last := r.seq;
    END LOOP;
    INSERT INTO audit_chain_head (seq, hash) VALUES (last, prev);
END
$$;
-- +goose StatementEnd
ALTER TABLE audit_event ENABLE TRIGGER audit_event_no_update;
ALTER TABLE audit_event ALTER COLUMN prev_hash SET NOT NULL, ALTER COLUMN hash SET NOT NULL;

-- Every insert takes the next link. The sequence number is drawn under the
-- head's lock, so seq order is chain order (and commit order, which also
-- keeps the BigQuery exporter's cursor from skipping a late commit). Any
-- prev_hash or hash the writer supplied is overwritten.
-- +goose StatementBegin
CREATE FUNCTION audit_event_chain() RETURNS trigger AS $$
DECLARE
    head BYTEA;
BEGIN
    SELECT hash INTO STRICT head FROM audit_chain_head WHERE id FOR UPDATE;
    NEW.seq := nextval(pg_get_serial_sequence('audit_event', 'seq'));
    NEW.prev_hash := head;
    NEW.hash := audit_chain_hash(head, NEW.seq, NEW.id, NEW.time, NEW.type, NEW.actor_id, NEW.on_behalf_of_id,
        NEW.session_id, NEW.task_id, NEW.app_id, NEW.approval_id, NEW.summary, NEW.detail, NEW.surface);
    UPDATE audit_chain_head SET seq = NEW.seq, hash = NEW.hash WHERE id;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
CREATE TRIGGER audit_event_chain BEFORE INSERT ON audit_event
    FOR EACH ROW EXECUTE FUNCTION audit_event_chain();
-- The trigger draws seq itself; a column default would waste a number per row.
ALTER TABLE audit_event ALTER COLUMN seq DROP DEFAULT;

-- TRUNCATE skips row triggers; refuse it too.
CREATE TRIGGER audit_event_no_truncate BEFORE TRUNCATE ON audit_event
    FOR EACH STATEMENT EXECUTE FUNCTION audit_event_immutable();

-- Model-gateway usage attributed to a crew or bot rather than (or as well as)
-- a person, for per-crew budgets. IF NOT EXISTS: the crews work may add the
-- same columns.
ALTER TABLE usage_record ADD COLUMN IF NOT EXISTS crew_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS bot_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS usage_record_crew_time_idx ON usage_record (crew_id, time) WHERE crew_id <> '';

-- +goose Down
DROP INDEX IF EXISTS usage_record_crew_time_idx;
ALTER TABLE usage_record DROP COLUMN IF EXISTS bot_id, DROP COLUMN IF EXISTS crew_id;
DROP TRIGGER audit_event_no_truncate ON audit_event;
ALTER TABLE audit_event ALTER COLUMN seq SET DEFAULT nextval(pg_get_serial_sequence('audit_event', 'seq')::regclass);
DROP TRIGGER audit_event_chain ON audit_event;
DROP FUNCTION audit_event_chain();
DROP FUNCTION audit_chain_hash(BYTEA, BIGINT, TEXT, TIMESTAMPTZ, TEXT, TEXT, TEXT, TEXT, TEXT, TEXT, TEXT, TEXT, JSONB, TEXT);
DROP FUNCTION audit_chain_field(TEXT);
DROP TABLE audit_chain_head;
ALTER TABLE audit_event DROP COLUMN hash, DROP COLUMN prev_hash;
