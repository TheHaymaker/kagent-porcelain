package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Crew provisioning states.
const (
	CrewPending = "pending"
	CrewReady   = "ready"
	CrewFailed  = "failed"
)

// Crew member kinds and roles.
const (
	CrewMemberGroup  = "group"
	CrewMemberPerson = "person"
	CrewRoleMember   = "member"
	CrewRoleMaint    = "maintainer"
)

// Crew is a shared workspace (ADR 0007).
type Crew struct {
	ID                string
	Slug              string
	Name              string
	Description       string
	Namespace         string
	GCPServiceAccount string
	LiteLLMKeyRef     string
	ProvisionState    string
	ProvisionError    string
	CreatedBy         string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	Archived          bool
}

// CrewMember is one membership row: a directory group or a person.
type CrewMember struct {
	CrewID  string
	Kind    string
	Subject string
	Role    string
	AddedBy string
	AddedAt time.Time
}

// CrewToolGrant lets a crew's bots use a server's tool ("*" for all).
type CrewToolGrant struct {
	Server string
	Tool   string
}

// CrewSession is a session its creator shared with a crew.
type CrewSession struct {
	CrewID     string
	SessionID  string
	Agent      string
	CreatorID  string
	AddedBy    string
	ShareToken string
	AddedAt    time.Time
}

const crewCols = `id, slug, name, description, namespace, gcp_service_account, litellm_key_ref, provision_state, provision_error,
	created_by, created_at, updated_at, archived`

func scanCrew(row pgx.Row) (Crew, error) {
	var c Crew
	err := row.Scan(&c.ID, &c.Slug, &c.Name, &c.Description, &c.Namespace, &c.GCPServiceAccount, &c.LiteLLMKeyRef,
		&c.ProvisionState, &c.ProvisionError, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt, &c.Archived)
	return c, mapErr(err)
}

// CreateCrew stores a crew and its first members in one transaction. A slug
// already used, even by an archived crew, is a conflict.
func (s *Store) CreateCrew(ctx context.Context, c Crew, members []CrewMember) (Crew, error) {
	if c.ID == "" {
		c.ID = NewID("crew")
	}
	if c.ProvisionState == "" {
		c.ProvisionState = CrewPending
	}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		c, err = scanCrew(tx.QueryRow(ctx, `INSERT INTO crew (id, slug, name, description, namespace, provision_state, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+crewCols,
			c.ID, c.Slug, c.Name, c.Description, c.Namespace, c.ProvisionState, c.CreatedBy))
		if err != nil {
			return err
		}
		for _, m := range members {
			if err := upsertCrewMember(ctx, tx, c.ID, m); err != nil {
				return err
			}
		}
		return nil
	})
	return c, mapErr(err)
}

// GetCrew returns a crew by ID.
func (s *Store) GetCrew(ctx context.Context, id string) (Crew, error) {
	return scanCrew(s.pool.QueryRow(ctx, `SELECT `+crewCols+` FROM crew WHERE id = $1`, id))
}

// GetCrewBySlug returns a crew by its slug, which never changes and is never
// reused, so routing rules and Teams mentions can name crews by it.
func (s *Store) GetCrewBySlug(ctx context.Context, slug string) (Crew, error) {
	return scanCrew(s.pool.QueryRow(ctx, `SELECT `+crewCols+` FROM crew WHERE slug = $1`, slug))
}

// CrewFilter narrows ListCrews.
type CrewFilter struct {
	// IDs, if non-nil, limits the listing to these crews.
	IDs             []string
	IncludeArchived bool
}

// ListCrews lists crews by name.
func (s *Store) ListCrews(ctx context.Context, f CrewFilter, p Page) ([]Crew, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+crewCols+` FROM crew
		WHERE ($1::text[] IS NULL OR id = ANY($1)) AND ($2 OR NOT archived)
		ORDER BY lower(name), id LIMIT $3 OFFSET $4`, f.IDs, f.IncludeArchived, p.limit(), p.Offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Crew
	for rows.Next() {
		c, err := scanCrew(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateCrew changes a live crew's name and description.
func (s *Store) UpdateCrew(ctx context.Context, id, name, description string) (Crew, error) {
	return scanCrew(s.pool.QueryRow(ctx, `UPDATE crew SET name = $2, description = $3, updated_at = now()
		WHERE id = $1 AND NOT archived RETURNING `+crewCols, id, name, description))
}

// ArchiveCrew marks a crew archived. Its rows stay, for the audit trail.
func (s *Store) ArchiveCrew(ctx context.Context, id string) (Crew, error) {
	return scanCrew(s.pool.QueryRow(ctx, `UPDATE crew SET archived = true, updated_at = now() WHERE id = $1 RETURNING `+crewCols, id))
}

// SetCrewProvisioning records the outcome of a provisioning run.
func (s *Store) SetCrewProvisioning(ctx context.Context, id, state, errText, serviceAccount, keyRef string) (Crew, error) {
	return scanCrew(s.pool.QueryRow(ctx, `UPDATE crew SET provision_state = $2, provision_error = $3,
		gcp_service_account = CASE WHEN $4 = '' THEN gcp_service_account ELSE $4 END,
		litellm_key_ref = CASE WHEN $5 = '' THEN litellm_key_ref ELSE $5 END, updated_at = now()
		WHERE id = $1 RETURNING `+crewCols, id, state, errText, serviceAccount, keyRef))
}

// execer is what a pool and a transaction have in common.
type execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func upsertCrewMember(ctx context.Context, q execer, crewID string, m CrewMember) error {
	_, err := q.Exec(ctx, `INSERT INTO crew_member (crew_id, kind, subject, role, added_by) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (crew_id, kind, subject) DO UPDATE SET role = EXCLUDED.role`, crewID, m.Kind, m.Subject, m.Role, m.AddedBy)
	return err
}

// AddCrewMember adds a member or changes their role.
func (s *Store) AddCrewMember(ctx context.Context, crewID string, m CrewMember) error {
	return mapErr(upsertCrewMember(ctx, s.pool, crewID, m))
}

// RemoveCrewMember removes one membership row.
func (s *Store) RemoveCrewMember(ctx context.Context, crewID, kind, subject string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM crew_member WHERE crew_id = $1 AND kind = $2 AND subject = $3`, crewID, kind, subject)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CrewMembers lists a crew's membership rows.
func (s *Store) CrewMembers(ctx context.Context, crewID string) ([]CrewMember, error) {
	rows, err := s.pool.Query(ctx, `SELECT crew_id, kind, subject, role, added_by, added_at FROM crew_member
		WHERE crew_id = $1 ORDER BY kind, subject`, crewID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CrewMember
	for rows.Next() {
		var m CrewMember
		if err := rows.Scan(&m.CrewID, &m.Kind, &m.Subject, &m.Role, &m.AddedBy, &m.AddedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MembershipsFor returns every membership row that names the person or one
// of their groups, across crews.
func (s *Store) MembershipsFor(ctx context.Context, personID string, groups []string) ([]CrewMember, error) {
	if groups == nil {
		groups = []string{}
	}
	rows, err := s.pool.Query(ctx, `SELECT crew_id, kind, subject, role, added_by, added_at FROM crew_member
		WHERE (kind = 'person' AND subject = $1) OR (kind = 'group' AND subject = ANY($2)) ORDER BY crew_id`, personID, groups)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CrewMember
	for rows.Next() {
		var m CrewMember
		if err := rows.Scan(&m.CrewID, &m.Kind, &m.Subject, &m.Role, &m.AddedBy, &m.AddedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetCrewToolGrants replaces a crew's grants.
func (s *Store) SetCrewToolGrants(ctx context.Context, crewID, by string, grants []CrewToolGrant) error {
	return mapErr(s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM crew_tool_grant WHERE crew_id = $1`, crewID); err != nil {
			return err
		}
		for _, g := range grants {
			if _, err := tx.Exec(ctx, `INSERT INTO crew_tool_grant (crew_id, server, tool, granted_by) VALUES ($1, $2, $3, $4)
				ON CONFLICT DO NOTHING`, crewID, g.Server, g.Tool, by); err != nil {
				return err
			}
		}
		return nil
	}))
}

// CrewToolGrants lists a crew's grants.
func (s *Store) CrewToolGrants(ctx context.Context, crewID string) ([]CrewToolGrant, error) {
	rows, err := s.pool.Query(ctx, `SELECT server, tool FROM crew_tool_grant WHERE crew_id = $1 ORDER BY server, tool`, crewID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CrewToolGrant
	for rows.Next() {
		var g CrewToolGrant
		if err := rows.Scan(&g.Server, &g.Tool); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// StoredCeiling is a crew's policy ceiling as JSON, with who last set it.
type StoredCeiling struct {
	Ceiling   json.RawMessage
	UpdatedBy string
	UpdatedAt time.Time
}

// SetCrewPolicyCeiling stores a crew's (already validated) ceiling.
func (s *Store) SetCrewPolicyCeiling(ctx context.Context, crewID, by string, ceiling json.RawMessage) (StoredCeiling, error) {
	out := StoredCeiling{}
	err := s.pool.QueryRow(ctx, `INSERT INTO crew_policy_ceiling (crew_id, ceiling, updated_by) VALUES ($1, $2, $3)
		ON CONFLICT (crew_id) DO UPDATE SET ceiling = EXCLUDED.ceiling, updated_by = EXCLUDED.updated_by, updated_at = now()
		RETURNING ceiling, updated_by, updated_at`, crewID, ceiling, by).Scan(&out.Ceiling, &out.UpdatedBy, &out.UpdatedAt)
	return out, mapErr(err)
}

// CrewPolicyCeiling returns a crew's ceiling. A crew without one has the
// empty ceiling, which narrows nothing.
func (s *Store) CrewPolicyCeiling(ctx context.Context, crewID string) (StoredCeiling, error) {
	out := StoredCeiling{}
	err := s.pool.QueryRow(ctx, `SELECT ceiling, updated_by, updated_at FROM crew_policy_ceiling WHERE crew_id = $1`, crewID).
		Scan(&out.Ceiling, &out.UpdatedBy, &out.UpdatedAt)
	if err := mapErr(err); err == ErrNotFound {
		return StoredCeiling{Ceiling: json.RawMessage(`{}`)}, nil
	} else if err != nil {
		return out, err
	}
	return out, nil
}

// ShareCrewSession records a session shared with a crew. Sharing again
// refreshes the share token.
func (s *Store) ShareCrewSession(ctx context.Context, cs CrewSession) (CrewSession, error) {
	err := s.pool.QueryRow(ctx, `INSERT INTO crew_session (crew_id, session_id, agent, creator_id, added_by, share_token)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (crew_id, session_id) DO UPDATE SET share_token = EXCLUDED.share_token
		RETURNING added_by, added_at`, cs.CrewID, cs.SessionID, cs.Agent, cs.CreatorID, cs.AddedBy, cs.ShareToken).Scan(&cs.AddedBy, &cs.AddedAt)
	return cs, mapErr(err)
}

// UnshareCrewSession removes a session from a crew.
func (s *Store) UnshareCrewSession(ctx context.Context, crewID, sessionID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM crew_session WHERE crew_id = $1 AND session_id = $2`, crewID, sessionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

const crewSessionCols = `crew_id, session_id, agent, creator_id, added_by, share_token, added_at`

func scanCrewSessions(rows pgx.Rows) ([]CrewSession, error) {
	defer rows.Close()
	var out []CrewSession
	for rows.Next() {
		var cs CrewSession
		if err := rows.Scan(&cs.CrewID, &cs.SessionID, &cs.Agent, &cs.CreatorID, &cs.AddedBy, &cs.ShareToken, &cs.AddedAt); err != nil {
			return nil, err
		}
		out = append(out, cs)
	}
	return out, rows.Err()
}

// CrewSessions lists the sessions shared with a crew, newest first.
func (s *Store) CrewSessions(ctx context.Context, crewID string, p Page) ([]CrewSession, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+crewSessionCols+` FROM crew_session WHERE crew_id = $1
		ORDER BY added_at DESC, session_id LIMIT $2 OFFSET $3`, crewID, p.limit(), p.Offset)
	if err != nil {
		return nil, err
	}
	return scanCrewSessions(rows)
}

// SessionCrews lists every crew a session is shared with.
func (s *Store) SessionCrews(ctx context.Context, sessionID string) ([]CrewSession, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+crewSessionCols+` FROM crew_session WHERE session_id = $1 ORDER BY crew_id`, sessionID)
	if err != nil {
		return nil, err
	}
	return scanCrewSessions(rows)
}

// CrewSpentMicros returns what a crew spent since a time.
func (s *Store) CrewSpentMicros(ctx context.Context, crewID string, since time.Time) (int64, error) {
	var total int64
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(sum(cost_micros), 0) FROM usage_record WHERE crew_id = $1 AND time >= $2`, crewID, since).Scan(&total)
	return total, err
}

// DeleteLimit removes a spend limit.
func (s *Store) DeleteLimit(ctx context.Context, subject, subjectID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM spend_limit WHERE subject = $1 AND subject_id = $2`, subject, subjectID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
