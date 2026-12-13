package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Tool check outcomes.
const (
	ToolCheckPassed         = "passed"
	ToolCheckFailed         = "failed"
	ToolCheckSecretRejected = "secret_rejected"
)

// LibraryToolCheck is the latest test call to one tool of an MCP server
// version.
type LibraryToolCheck struct {
	VersionID string
	Tool      string
	Outcome   string
	Summary   string
	LatencyMS int
	CheckedBy string
	CheckedAt time.Time
}

// PutLibraryToolChecks stores checks for one version, replacing the earlier
// result for each tool named, all or nothing.
func (s *Store) PutLibraryToolChecks(ctx context.Context, versionID string, checks []LibraryToolCheck) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, c := range checks {
			if _, err := tx.Exec(ctx, `
				INSERT INTO library_tool_check (version_id, tool, outcome, summary, latency_ms, checked_by)
				VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (version_id, tool) DO UPDATE SET outcome = EXCLUDED.outcome, summary = EXCLUDED.summary,
					latency_ms = EXCLUDED.latency_ms, checked_by = EXCLUDED.checked_by, checked_at = now()`,
				versionID, c.Tool, c.Outcome, c.Summary, c.LatencyMS, c.CheckedBy); err != nil {
				return mapErr(err)
			}
		}
		return nil
	})
}

// LibraryToolChecks returns the stored checks for some versions, by version
// and then tool name.
func (s *Store) LibraryToolChecks(ctx context.Context, versionIDs []string) (map[string][]LibraryToolCheck, error) {
	out := map[string][]LibraryToolCheck{}
	if len(versionIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT version_id, tool, outcome, summary, latency_ms, checked_by, checked_at
		FROM library_tool_check WHERE version_id = ANY($1) ORDER BY version_id, tool`, versionIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c LibraryToolCheck
		if err := rows.Scan(&c.VersionID, &c.Tool, &c.Outcome, &c.Summary, &c.LatencyMS, &c.CheckedBy, &c.CheckedAt); err != nil {
			return nil, err
		}
		out[c.VersionID] = append(out[c.VersionID], c)
	}
	return out, rows.Err()
}

// SetLibraryEntryScope moves an entry to another scope. A name is unique per
// kind and scope, so this can conflict.
func (s *Store) SetLibraryEntryScope(ctx context.Context, id, scope, scopeID string) (LibraryEntry, error) {
	return scanLibraryEntry(s.pool.QueryRow(ctx, `UPDATE library_entry SET scope = $2, scope_id = $3, updated_at = now()
		WHERE id = $1 RETURNING `+libraryEntryColumns, id, scope, scopeID))
}
