package store

import (
	"context"
	"time"
)

// Access token kinds and scopes (P5.14).
const (
	TokenPersonal = "personal"
	TokenCI       = "ci"
	// ScopeRead looks only; ScopeRun may also start bots and create goals.
	ScopeRead = "read"
	ScopeRun  = "run"
)

// AccessToken is a personal token or a CI key. The secret itself is never
// stored: Hash is its SHA-256.
type AccessToken struct {
	ID       string
	Kind     string
	Name     string
	PersonID string
	// CrewID is the one crew a CI key works in.
	CrewID     string
	Scope      string
	Hash       []byte
	Hint       string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
	RevokedBy  string
}

const tokenColumns = `id, kind, name, person_id, crew_id, scope, hint, created_at, expires_at, last_used_at, revoked_at, revoked_by`

func scanToken(row interface{ Scan(...any) error }) (AccessToken, error) {
	var t AccessToken
	err := row.Scan(&t.ID, &t.Kind, &t.Name, &t.PersonID, &t.CrewID, &t.Scope, &t.Hint, &t.CreatedAt, &t.ExpiresAt, &t.LastUsedAt, &t.RevokedAt, &t.RevokedBy)
	return t, mapErr(err)
}

// CreateAccessToken stores a new token.
func (s *Store) CreateAccessToken(ctx context.Context, t AccessToken) (AccessToken, error) {
	if t.ID == "" {
		t.ID = NewID("tok")
	}
	return scanToken(s.pool.QueryRow(ctx, `INSERT INTO access_token (id, kind, name, person_id, crew_id, scope, token_hash, hint, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+tokenColumns,
		t.ID, t.Kind, t.Name, t.PersonID, t.CrewID, t.Scope, t.Hash, t.Hint, t.ExpiresAt))
}

// GetAccessToken returns a token by ID.
func (s *Store) GetAccessToken(ctx context.Context, id string) (AccessToken, error) {
	return scanToken(s.pool.QueryRow(ctx, `SELECT `+tokenColumns+` FROM access_token WHERE id = $1`, id))
}

// AccessTokenByHash finds the token a presented secret hashes to, revoked
// and expired ones included: the caller decides what that means.
func (s *Store) AccessTokenByHash(ctx context.Context, hash []byte) (AccessToken, error) {
	return scanToken(s.pool.QueryRow(ctx, `SELECT `+tokenColumns+` FROM access_token WHERE token_hash = $1`, hash))
}

// ListAccessTokens lists a person's personal tokens and the CI keys of the
// given crews, newest first, revoked and expired ones included.
func (s *Store) ListAccessTokens(ctx context.Context, personID string, crewIDs []string) ([]AccessToken, error) {
	if crewIDs == nil {
		crewIDs = []string{}
	}
	rows, err := s.pool.Query(ctx, `SELECT `+tokenColumns+` FROM access_token
		WHERE (kind = 'personal' AND person_id = $1) OR (kind = 'ci' AND crew_id = ANY($2))
		ORDER BY created_at DESC, id LIMIT 500`, personID, crewIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AccessToken
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CountLiveAccessTokens counts a person's personal tokens, or a crew's CI
// keys, that are neither revoked nor expired.
func (s *Store) CountLiveAccessTokens(ctx context.Context, kind, personID, crewID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM access_token WHERE kind = $1 AND revoked_at IS NULL AND expires_at > now()
		AND (($1 = 'personal' AND person_id = $2) OR ($1 = 'ci' AND crew_id = $3))`, kind, personID, crewID).Scan(&n)
	return n, err
}

// RevokeAccessToken revokes a token for good. It reports ErrConflict when
// it was already revoked.
func (s *Store) RevokeAccessToken(ctx context.Context, id, by string) (AccessToken, error) {
	t, err := scanToken(s.pool.QueryRow(ctx, `UPDATE access_token SET revoked_at = now(), revoked_by = $2
		WHERE id = $1 AND revoked_at IS NULL RETURNING `+tokenColumns, id, by))
	if err == ErrNotFound {
		if _, getErr := s.GetAccessToken(ctx, id); getErr == nil {
			return t, ErrConflict
		}
	}
	return t, err
}

// TouchAccessToken notes that a token was used, at most once a minute.
func (s *Store) TouchAccessToken(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE access_token SET last_used_at = now()
		WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute')`, id)
	return err
}
