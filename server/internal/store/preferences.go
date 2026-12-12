package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// WorkspacePreference is a person's chosen crew and mode (P2.22). Mode is
// "", "maker" or "engineer".
type WorkspacePreference struct {
	CrewID string
	Mode   string
}

// WorkspacePreference returns the person's choices, or the zero value when
// they have made none.
func (s *Store) WorkspacePreference(ctx context.Context, personID string) (WorkspacePreference, error) {
	var p WorkspacePreference
	err := s.pool.QueryRow(ctx, `SELECT crew_id, mode FROM workspace_preference WHERE person_id = $1`, personID).Scan(&p.CrewID, &p.Mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return WorkspacePreference{}, nil
	}
	return p, err
}

// SetWorkspacePreference replaces the person's choices.
func (s *Store) SetWorkspacePreference(ctx context.Context, personID string, p WorkspacePreference) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO workspace_preference (person_id, crew_id, mode) VALUES ($1, $2, $3)
		ON CONFLICT (person_id) DO UPDATE SET crew_id = EXCLUDED.crew_id, mode = EXCLUDED.mode, updated_at = now()`,
		personID, p.CrewID, p.Mode)
	return err
}
