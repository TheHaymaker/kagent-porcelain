package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// CrewSecret is a credential a crew's connectors use (P4.4). Sealed is
// ciphertext; the store never sees the value.
type CrewSecret struct {
	ID        string
	CrewID    string
	Name      string
	Purpose   string
	Sealed    []byte
	Hint      string
	CreatedBy string
	CreatedAt time.Time
	SetBy     string
	SetAt     time.Time
}

const crewSecretCols = `id, crew_id, name, purpose, sealed, hint, created_by, created_at, set_by, set_at`

func scanCrewSecret(row pgx.Row) (CrewSecret, error) {
	var s CrewSecret
	err := row.Scan(&s.ID, &s.CrewID, &s.Name, &s.Purpose, &s.Sealed, &s.Hint, &s.CreatedBy, &s.CreatedAt, &s.SetBy, &s.SetAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}

// CrewSecrets lists a crew's secrets by name.
func (s *Store) CrewSecrets(ctx context.Context, crewID string) ([]CrewSecret, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+crewSecretCols+` FROM crew_secret WHERE crew_id = $1 ORDER BY name`, crewID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CrewSecret
	for rows.Next() {
		cs, err := scanCrewSecret(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cs)
	}
	return out, rows.Err()
}

// CrewSecret returns one of a crew's secrets by name, or ErrNotFound.
func (s *Store) CrewSecret(ctx context.Context, crewID, name string) (CrewSecret, error) {
	return scanCrewSecret(s.pool.QueryRow(ctx, `SELECT `+crewSecretCols+` FROM crew_secret WHERE crew_id = $1 AND name = $2`, crewID, name))
}

// CreateCrewSecret stores a new secret. ErrConflict when the crew already
// has one of that name.
func (s *Store) CreateCrewSecret(ctx context.Context, cs CrewSecret) (CrewSecret, error) {
	out, err := scanCrewSecret(s.pool.QueryRow(ctx, `INSERT INTO crew_secret (id, crew_id, name, purpose, sealed, hint, created_by, set_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $7) ON CONFLICT (crew_id, name) DO NOTHING RETURNING `+crewSecretCols,
		cs.ID, cs.CrewID, cs.Name, cs.Purpose, cs.Sealed, cs.Hint, cs.CreatedBy))
	if errors.Is(err, ErrNotFound) {
		return out, ErrConflict
	}
	return out, err
}

// ReplaceCrewSecret puts a new value (and purpose) on the secret with this ID.
func (s *Store) ReplaceCrewSecret(ctx context.Context, id string, sealed []byte, hint, purpose, by string) (CrewSecret, error) {
	return scanCrewSecret(s.pool.QueryRow(ctx, `UPDATE crew_secret SET sealed = $2, hint = $3, purpose = $4, set_by = $5, set_at = now()
		WHERE id = $1 RETURNING `+crewSecretCols, id, sealed, hint, purpose, by))
}

// DeleteCrewSecret forgets a secret. ErrNotFound when it is not there.
func (s *Store) DeleteCrewSecret(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM crew_secret WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}
