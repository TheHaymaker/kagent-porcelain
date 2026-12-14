package store

import (
	"context"
	"time"
)

// PastRun is what one finished deliverable cost: the spend of its own
// session and of the sessions that checked it or were split from it.
type PastRun struct {
	TaskID     string
	CostMicros int64
	Models     []string
}

// PastDeliverableRuns lists what the most recent finished deliverables of a
// kind cost, newest first, for estimating the next one (P2.14). Only runs
// the model gateway metered are returned: a deliverable with no usage
// recorded is left out rather than counted as free. assignee narrows it to
// one agent's or bot's deliverables; empty for anyone's. exceptGoal leaves a
// goal's own tasks out.
func (s *Store) PastDeliverableRuns(ctx context.Context, deliverable, assignee, exceptGoal string, since time.Time, limit int) ([]PastRun, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `
		WITH runs AS (
			SELECT d.id, d.finished_at FROM work_task d
			WHERE d.deliverable = $1 AND d.status = 'done' AND d.finished_at >= $4
				AND ($2 = '' OR d.assignee = $2) AND d.goal_id <> $3
				AND EXISTS (SELECT 1 FROM work_task t JOIN usage_record u ON u.session_id = t.session_id
					WHERE t.session_id <> '' AND (t.id = d.id OR t.verifies_task_id = d.id OR t.parent_id = d.id))
			ORDER BY d.finished_at DESC, d.id LIMIT $5
		)
		SELECT r.id, sum(u.cost_micros), array_agg(DISTINCT u.model ORDER BY u.model)
		FROM runs r
		JOIN work_task t ON t.session_id <> '' AND (t.id = r.id OR t.verifies_task_id = r.id OR t.parent_id = r.id)
		JOIN usage_record u ON u.session_id = t.session_id
		GROUP BY r.id, r.finished_at ORDER BY r.finished_at DESC, r.id`,
		deliverable, assignee, exceptGoal, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PastRun
	for rows.Next() {
		var r PastRun
		if err := rows.Scan(&r.TaskID, &r.CostMicros, &r.Models); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
