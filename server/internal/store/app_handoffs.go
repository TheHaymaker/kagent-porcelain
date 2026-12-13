package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Work items a hand-off makes: Ask an engineer puts one in the crew's Inbox.
const (
	WorkSourceWorkbench = "workbench"
	WorkKindHandoff     = "handoff"
)

// AppHandoff is one time a maker asked an engineering crew for help with
// an app (P5.4). The work item is what the crew sees in its Inbox.
type AppHandoff struct {
	ID         string
	AppID      string
	CrewID     string
	AskedBy    string
	Note       string
	WorkItemID string
	CreatedAt  time.Time
	// WorkItemStatus is the item's status now; filled on read.
	WorkItemStatus string
}

// Waiting reports whether nobody in the crew has taken the item up yet.
func (h AppHandoff) Waiting() bool {
	return h.WorkItemStatus == WorkReceived || h.WorkItemStatus == WorkRouted || h.WorkItemStatus == WorkUnrouted
}

const handoffColumns = `h.id, h.app_id, h.crew_id, h.asked_by, h.note, h.work_item_id, h.created_at, COALESCE(w.status, '')`

func scanHandoff(row pgx.Row) (AppHandoff, error) {
	var h AppHandoff
	err := row.Scan(&h.ID, &h.AppID, &h.CrewID, &h.AskedBy, &h.Note, &h.WorkItemID, &h.CreatedAt, &h.WorkItemStatus)
	return h, mapErr(err)
}

// CreateAppHandoff puts item in the crew's Inbox, waiting for a person and
// marked as the app's, and records the hand-off. It returns ErrConflict
// while an earlier hand-off of the app to the same crew is still waiting.
func (s *Store) CreateAppHandoff(ctx context.Context, h AppHandoff, item WorkItem) (AppHandoff, WorkItem, error) {
	if h.ID == "" {
		h.ID = NewID("ho")
	}
	if prev, err := s.LatestAppHandoff(ctx, h.AppID, h.CrewID); err == nil && prev.Waiting() {
		return prev, WorkItem{}, ErrConflict
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return h, WorkItem{}, err
	}
	item.Source, item.Kind, item.CrewID, item.Status = WorkSourceWorkbench, WorkKindHandoff, h.CrewID, WorkUnrouted
	item.DedupeKey, item.ThreadKey, item.IntegrationID = "workbench:handoff:"+h.ID, "workbench:app:"+h.AppID, ""
	item, _, err := s.ReceiveWorkItem(ctx, item, nil)
	if err != nil {
		return h, item, err
	}
	h.WorkItemID, h.WorkItemStatus = item.ID, item.Status
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE work_item SET app_id = $2 WHERE id = $1`, item.ID, h.AppID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO app_handoff (id, app_id, crew_id, asked_by, note, work_item_id)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING created_at`, h.ID, h.AppID, h.CrewID, h.AskedBy, h.Note, h.WorkItemID).Scan(&h.CreatedAt)
	})
	item.AppID = h.AppID
	return h, item, mapErr(err)
}

// LatestAppHandoff returns the newest hand-off of an app to a crew.
func (s *Store) LatestAppHandoff(ctx context.Context, appID, crewID string) (AppHandoff, error) {
	return scanHandoff(s.pool.QueryRow(ctx, `SELECT `+handoffColumns+` FROM app_handoff h LEFT JOIN work_item w ON w.id = h.work_item_id
		WHERE h.app_id = $1 AND h.crew_id = $2 ORDER BY h.created_at DESC, h.id DESC LIMIT 1`, appID, crewID))
}

// LatestAppHandoffs returns each app's newest hand-off, for the apps that
// have one.
func (s *Store) LatestAppHandoffs(ctx context.Context, appIDs []string) (map[string]AppHandoff, error) {
	out := map[string]AppHandoff{}
	if len(appIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (h.app_id) `+handoffColumns+`
		FROM app_handoff h LEFT JOIN work_item w ON w.id = h.work_item_id
		WHERE h.app_id = ANY($1) ORDER BY h.app_id, h.created_at DESC, h.id DESC`, appIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		h, err := scanHandoff(rows)
		if err != nil {
			return nil, err
		}
		out[h.AppID] = h
	}
	return out, rows.Err()
}
