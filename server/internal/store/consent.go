package store

import "context"

// ConsentBotStart is a requester's agreement, in one conversation, that
// its agent may start bots for them (ADR 0021 decision 8).
const ConsentBotStart = "bot_start"

// GrantChatConsent records that a person agreed to kind in a conversation.
// It reports whether this call was the first to record it.
func (s *Store) GrantChatConsent(ctx context.Context, sessionID, kind, personID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `INSERT INTO chat_consent (session_id, kind, person_id) VALUES ($1, $2, $3)
		ON CONFLICT (session_id, kind) DO NOTHING`, sessionID, kind, personID)
	return tag.RowsAffected() == 1, mapErr(err)
}

// HasChatConsent reports whether that person agreed to kind in the
// conversation.
func (s *Store) HasChatConsent(ctx context.Context, sessionID, kind, personID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM chat_consent WHERE session_id = $1 AND kind = $2 AND person_id = $3)`,
		sessionID, kind, personID).Scan(&ok)
	return ok, mapErr(err)
}
