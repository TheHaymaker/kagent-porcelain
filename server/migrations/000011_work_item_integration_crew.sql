-- +goose Up

-- Work that came through an integration and went to no bot (unrouted or
-- ignored) belongs to the integration's crew, as the consumer now records
-- it; give items received before that their crew, so its members see them.
UPDATE work_item w SET crew_id = i.crew_id
FROM integration i
WHERE w.integration_id = i.id AND w.crew_id = '' AND i.crew_id IS NOT NULL
    AND w.status IN ('unrouted', 'ignored');

-- +goose Down
-- Nothing to undo: the crews set above are what the consumer records today.
