-- +goose Up

-- An existing project can be an app (ADR 0020 section 5, P5.1). Only
-- additions: every app that exists stays 'built' with no crew.

-- A linked app has no scaffold or builder session, and Workbench does not
-- deploy it (ADR 0021 decision 10). It belongs to a crew, and owner_id is
-- its one named contact (decision 9).
ALTER TABLE app ADD COLUMN origin TEXT NOT NULL DEFAULT 'built' CHECK (origin IN ('built', 'linked'));
ALTER TABLE app ADD COLUMN crew_id TEXT NOT NULL DEFAULT '';
ALTER TABLE app ADD CONSTRAINT app_linked_has_crew CHECK (origin = 'built' OR crew_id <> '');
CREATE INDEX app_crew_idx ON app (crew_id) WHERE crew_id <> '';
-- One linked app per repository.
CREATE UNIQUE INDEX app_linked_repository_idx ON app (lower(repository_url)) WHERE origin = 'linked' AND status <> 'archived';

-- The app an integration feeds, if any. One app can have several
-- integrations. Not a foreign key, like the ledger's app_id.
ALTER TABLE integration ADD COLUMN app_id TEXT NOT NULL DEFAULT '';
CREATE INDEX integration_app_idx ON integration (app_id) WHERE app_id <> '';

-- The app a work item is about, stamped from its integration when it is
-- received, so an app's inbox is one indexed query and stays right if the
-- integration is deleted.
ALTER TABLE work_item ADD COLUMN app_id TEXT NOT NULL DEFAULT '';
CREATE INDEX work_item_app_idx ON work_item (app_id, received_at DESC) WHERE app_id <> '';

-- Items received before their integration was linked get its app. No
-- integration has an app yet, so today this changes nothing; linking a
-- project runs the same statement for that integration.
UPDATE work_item w SET app_id = i.app_id
FROM integration i
WHERE w.integration_id = i.id AND w.app_id = '' AND i.app_id <> '';

-- +goose Down
DROP INDEX work_item_app_idx;
ALTER TABLE work_item DROP COLUMN app_id;
DROP INDEX integration_app_idx;
ALTER TABLE integration DROP COLUMN app_id;
DROP INDEX app_linked_repository_idx;
DROP INDEX app_crew_idx;
ALTER TABLE app DROP CONSTRAINT app_linked_has_crew;
ALTER TABLE app DROP COLUMN crew_id;
ALTER TABLE app DROP COLUMN origin;
