package store

import (
	"context"
	"encoding/json"
)

// AuditLink is an audit event as the chain verifier needs it: the event, and
// its detail exactly as the database renders it, which is what was hashed.
type AuditLink struct {
	AuditEvent
	DetailJSON string
}

// ListAuditChain returns up to limit events after afterSeq, oldest first, for
// walking the hash chain.
func (s *Store) ListAuditChain(ctx context.Context, afterSeq int64, limit int) ([]AuditLink, error) {
	rows, err := s.pool.Query(ctx, `SELECT seq, id, time, type, actor_id, on_behalf_of_id, session_id, task_id, app_id, approval_id,
			summary, detail::text, surface, prev_hash, hash
		FROM audit_event WHERE seq > $1 ORDER BY seq LIMIT $2`, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditLink
	for rows.Next() {
		var l AuditLink
		e := &l.AuditEvent
		if err := rows.Scan(&e.Seq, &e.ID, &e.Time, &e.Type, &e.ActorID, &e.OnBehalfOfID, &e.SessionID, &e.TaskID, &e.AppID, &e.ApprovalID,
			&e.Summary, &l.DetailJSON, &e.Surface, &e.PrevHash, &e.Hash); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(l.DetailJSON), &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// AuditChainHead returns the newest link as the insert trigger recorded it.
func (s *Store) AuditChainHead(ctx context.Context) (seq int64, hash []byte, err error) {
	err = s.pool.QueryRow(ctx, `SELECT seq, hash FROM audit_chain_head WHERE id`).Scan(&seq, &hash)
	return seq, hash, mapErr(err)
}
