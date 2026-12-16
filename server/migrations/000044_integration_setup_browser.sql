-- +goose Up

-- The setup browser (integration setup agent, phase 2, ADR 0022): a third
-- way in. Workbench starts a Chromium pod for the run in the setup
-- namespace, streams it into the Setup card, fills GitLab's token form and
-- webhook form, and the person signs in and presses Create themselves.
--
-- browser_pod names the run's pod. browser_key is the key the server calls
-- the pod with, sealed with the credential key; the pod has the same key
-- in its own Secret. browser_lease_until is how long the server driving
-- the run has before another may decide it stopped: the driver renews it,
-- and a run whose lease runs out fails and its pod is removed. All three
-- are cleared when the run ends.
ALTER TABLE integration_setup DROP CONSTRAINT integration_setup_way_in_check;
ALTER TABLE integration_setup ADD CONSTRAINT integration_setup_way_in_check CHECK (way_in IN ('connect', 'manual', 'browser'));
ALTER TABLE integration_setup
    ADD COLUMN browser_pod TEXT NOT NULL DEFAULT '',
    ADD COLUMN browser_key BYTEA,
    ADD COLUMN browser_lease_until TIMESTAMPTZ,
    ADD CONSTRAINT integration_setup_browser_check CHECK (browser_pod = '' OR (way_in = 'browser' AND status = 'started'));

CREATE INDEX integration_setup_browser_lease ON integration_setup (browser_lease_until) WHERE browser_pod <> '';

-- +goose Down
DROP INDEX integration_setup_browser_lease;
ALTER TABLE integration_setup DROP CONSTRAINT integration_setup_browser_check;
ALTER TABLE integration_setup DROP COLUMN browser_lease_until, DROP COLUMN browser_key, DROP COLUMN browser_pod;
UPDATE integration_setup SET way_in = 'manual' WHERE way_in = 'browser';
ALTER TABLE integration_setup DROP CONSTRAINT integration_setup_way_in_check;
ALTER TABLE integration_setup ADD CONSTRAINT integration_setup_way_in_check CHECK (way_in IN ('connect', 'manual'));
