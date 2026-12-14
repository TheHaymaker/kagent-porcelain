-- +goose Up

-- Who may never decide an approval, besides its requester (review R1-1).
-- requested_by is the person who asked for a promotion when they are not
-- the app's owner, the approval's requester (M5). steerer_ids are the crew
-- members who steered the approval's session (M18). The checks are the
-- database's half of the rule that policy.Routing.MayDecide applies.
ALTER TABLE approval ADD COLUMN requested_by TEXT NOT NULL DEFAULT '';
ALTER TABLE approval ADD COLUMN steerer_ids TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE approval ADD CONSTRAINT approval_asker_does_not_decide
    CHECK (requested_by = '' OR decided_by_id <> requested_by);
ALTER TABLE approval ADD CONSTRAINT approval_steerer_does_not_decide
    CHECK (decided_by_id = '' OR NOT (decided_by_id = ANY (steerer_ids)));

-- Everyone who sent a message into a session they did not create (crew
-- steering). Approvals the session raises later copy them.
CREATE TABLE session_steerer (
    session_id TEXT NOT NULL,
    person_id  TEXT NOT NULL,
    first_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, person_id)
);

-- +goose Down

DROP TABLE session_steerer;
ALTER TABLE approval DROP CONSTRAINT approval_steerer_does_not_decide;
ALTER TABLE approval DROP CONSTRAINT approval_asker_does_not_decide;
ALTER TABLE approval DROP COLUMN steerer_ids;
ALTER TABLE approval DROP COLUMN requested_by;
