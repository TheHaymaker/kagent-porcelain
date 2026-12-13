package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// FleetRouteCount counts work items received since a time by where they
// came in, the first routing decision made about them (the rule, crew and
// bot routing chose before any handoff), and their status now.
type FleetRouteCount struct {
	IntegrationID string
	// Source is the item's source, for items without an integration.
	Source string
	// Rule is the rule that matched, "default" for the rules' catch-all, or
	// empty when no rule did (the integration's default bot, or nothing).
	Rule    string
	CrewID  string
	Bot     string
	Routed  int
	Waiting int
	Failed  int
}

// FleetBotPair counts something between two bots of one crew: handoffs,
// or goal tasks that wait on one another.
type FleetBotPair struct {
	CrewID  string
	FromBot string
	ToBot   string
	Count   int
}

// FleetCounts is what the fleet graph counts (P5.10).
type FleetCounts struct {
	Routes    []FleetRouteCount
	Handoffs  []FleetBotPair
	DependsOn []FleetBotPair
}

// FleetCounts reads the fleet graph's live counts since a time. crewIDs,
// when not nil, limits them to these crews' work, as the Inbox does.
// Ignored items are not counted.
func (s *Store) FleetCounts(ctx context.Context, since time.Time, crewIDs []string) (FleetCounts, error) {
	var out FleetCounts
	rows, err := s.pool.Query(ctx, `SELECT w.integration_id, CASE WHEN w.integration_id = '' THEN w.source ELSE '' END,
			COALESCE(d.rule, ''), COALESCE(NULLIF(d.crew_id, ''), w.crew_id), COALESCE(NULLIF(d.bot, ''), w.bot),
			count(*) FILTER (WHERE w.status IN ('routed', 'started') AND w.start_queued_at IS NULL),
			count(*) FILTER (WHERE w.status IN ('received', 'unrouted') OR (w.status IN ('routed', 'started') AND w.start_queued_at IS NOT NULL)),
			count(*) FILTER (WHERE w.status = 'failed')
		FROM work_item w
		LEFT JOIN LATERAL (SELECT rule, crew_id, bot FROM routing_decision
			WHERE work_item_id = w.id ORDER BY decided_at, id LIMIT 1) d ON true
		WHERE w.received_at >= $1 AND w.status <> 'ignored' AND ($2::text[] IS NULL OR w.crew_id = ANY($2))
		GROUP BY 1, 2, 3, 4, 5
		ORDER BY 1, 2, 3, 4, 5`, since, crewIDs)
	if err != nil {
		return out, err
	}
	out.Routes, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (FleetRouteCount, error) {
		var c FleetRouteCount
		err := r.Scan(&c.IntegrationID, &c.Source, &c.Rule, &c.CrewID, &c.Bot, &c.Routed, &c.Waiting, &c.Failed)
		return c, err
	})
	if err != nil {
		return out, err
	}

	// A handoff is a decision with rule "handoff:<from bot>" naming the bot
	// it went to (ingest.RuleHandoff).
	rows, err = s.pool.Query(ctx, `SELECT crew_id, substr(rule, length('handoff:') + 1), bot, count(DISTINCT work_item_id)
		FROM routing_decision
		WHERE rule LIKE 'handoff:%' AND bot <> '' AND decided_at >= $1 AND ($2::text[] IS NULL OR crew_id = ANY($2))
		GROUP BY 1, 2, 3
		ORDER BY 1, 2, 3`, since, crewIDs)
	if err != nil {
		return out, err
	}
	if out.Handoffs, err = collectBotPairs(rows); err != nil {
		return out, err
	}

	// The task that is waited on feeds the one that waits: from its bot to
	// the waiting task's bot.
	rows, err = s.pool.Query(ctx, `SELECT g.crew_id, dep.assignee, t.assignee, count(*)
		FROM work_task_dependency x
		JOIN work_task t ON t.id = x.task_id
		JOIN work_task dep ON dep.id = x.depends_on_id
		JOIN work_goal g ON g.id = t.goal_id
		WHERE t.assignee_kind = 'bot' AND dep.assignee_kind = 'bot' AND t.created_at >= $1 AND g.crew_id <> ''
		  AND ($2::text[] IS NULL OR g.crew_id = ANY($2))
		GROUP BY 1, 2, 3
		ORDER BY 1, 2, 3`, since, crewIDs)
	if err != nil {
		return out, err
	}
	out.DependsOn, err = collectBotPairs(rows)
	return out, err
}

func collectBotPairs(rows pgx.Rows) ([]FleetBotPair, error) {
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (FleetBotPair, error) {
		var p FleetBotPair
		err := r.Scan(&p.CrewID, &p.FromBot, &p.ToBot, &p.Count)
		return p, err
	})
}
