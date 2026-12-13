package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ReplayableWorkItems returns an integration's newest items, newest first,
// that no bot has: unrouted, failed, routed and never started (and not
// waiting for a slot), or ignored by a rule. An item a person set aside
// (its latest decision is manual) stays as they left it (P5.5).
func (s *Store) ReplayableWorkItems(ctx context.Context, integrationID string, limit int) ([]WorkItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+workItemColumns+` FROM work_item w
		WHERE w.integration_id = $1 AND w.start_queued_at IS NULL
		  AND (w.status IN ('unrouted', 'failed') OR (w.status = 'routed' AND w.session_id = '')
		    OR (w.status = 'ignored' AND COALESCE((SELECT d.rule FROM routing_decision d WHERE d.work_item_id = w.id
		        ORDER BY d.decided_at DESC, d.id DESC LIMIT 1), '') <> 'manual'))
		ORDER BY w.received_at DESC, w.id DESC LIMIT $2`, integrationID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (WorkItem, error) { return scanWorkItem(r) })
}
