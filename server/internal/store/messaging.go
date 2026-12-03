package store

import (
	"context"
	"encoding/json"
	"time"
)

// MessagingConversation ties a conversation on a messaging channel (a Teams
// chat or channel thread) and one person to the kagent session their turns
// go to.
type MessagingConversation struct {
	ID              string
	Channel         string
	ConversationKey string
	PersonID        string
	SessionID       string
	Agent           string
	ReplyRef        json.RawMessage
	PendingTaskID   string
	PendingAskID    string
	// PendingQuestions is how many questions the pending ask_user has.
	PendingQuestions int
	CreatedAt        time.Time
	LastTurnAt       time.Time
}

const messagingConversationColumns = `id, channel, conversation_key, person_id, session_id, agent, reply_ref,
	pending_task_id, pending_ask_id, pending_questions, created_at, last_turn_at`

func scanMessagingConversation(row interface{ Scan(...any) error }) (MessagingConversation, error) {
	var c MessagingConversation
	err := row.Scan(&c.ID, &c.Channel, &c.ConversationKey, &c.PersonID, &c.SessionID, &c.Agent, &c.ReplyRef,
		&c.PendingTaskID, &c.PendingAskID, &c.PendingQuestions, &c.CreatedAt, &c.LastTurnAt)
	return c, mapErr(err)
}

func refOrEmpty(r json.RawMessage) json.RawMessage {
	if len(r) == 0 {
		return json.RawMessage(`{}`)
	}
	return r
}

// GetMessagingConversation finds the conversation a person has in one place
// on a channel.
func (s *Store) GetMessagingConversation(ctx context.Context, channel, key, personID string) (MessagingConversation, error) {
	return scanMessagingConversation(s.pool.QueryRow(ctx, `SELECT `+messagingConversationColumns+`
		FROM messaging_conversation WHERE channel = $1 AND conversation_key = $2 AND person_id = $3`, channel, key, personID))
}

// CreateMessagingConversation records a new mapping. If one appeared since
// the caller looked (two messages at once), the existing one is returned and
// created is false; the caller then drops the session it made.
func (s *Store) CreateMessagingConversation(ctx context.Context, c MessagingConversation) (MessagingConversation, bool, error) {
	if c.ID == "" {
		c.ID = NewID("msc")
	}
	out, err := scanMessagingConversation(s.pool.QueryRow(ctx, `
		INSERT INTO messaging_conversation (id, channel, conversation_key, person_id, session_id, agent, reply_ref)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (channel, conversation_key, person_id) DO NOTHING
		RETURNING `+messagingConversationColumns,
		c.ID, c.Channel, c.ConversationKey, c.PersonID, c.SessionID, c.Agent, refOrEmpty(c.ReplyRef)))
	if err == ErrNotFound {
		existing, gerr := s.GetMessagingConversation(ctx, c.Channel, c.ConversationKey, c.PersonID)
		return existing, false, gerr
	}
	return out, err == nil, err
}

// TouchMessagingConversation records a turn: the latest reply reference
// (Teams may move a conversation to another service URL) and any question
// the person's next message answers.
func (s *Store) TouchMessagingConversation(ctx context.Context, c MessagingConversation) error {
	_, err := s.pool.Exec(ctx, `UPDATE messaging_conversation SET reply_ref = $2, pending_task_id = $3, pending_ask_id = $4,
		pending_questions = $5, last_turn_at = now() WHERE id = $1`,
		c.ID, refOrEmpty(c.ReplyRef), c.PendingTaskID, c.PendingAskID, c.PendingQuestions)
	return mapErr(err)
}

// MessagingConversationsForSession lists the channel conversations that drive
// a kagent session, most recently used first.
func (s *Store) MessagingConversationsForSession(ctx context.Context, sessionID string) ([]MessagingConversation, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+messagingConversationColumns+`
		FROM messaging_conversation WHERE session_id = $1 ORDER BY last_turn_at DESC LIMIT 20`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MessagingConversation
	for rows.Next() {
		c, err := scanMessagingConversation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetMessagingContact records where to reach a person on a channel.
func (s *Store) SetMessagingContact(ctx context.Context, channel, personID string, replyRef json.RawMessage) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO messaging_contact (channel, person_id, reply_ref) VALUES ($1, $2, $3)
		ON CONFLICT (channel, person_id) DO UPDATE SET reply_ref = EXCLUDED.reply_ref, updated_at = now()`,
		channel, personID, refOrEmpty(replyRef))
	return mapErr(err)
}

// MessagingContact returns where to reach a person on a channel.
func (s *Store) MessagingContact(ctx context.Context, channel, personID string) (json.RawMessage, error) {
	var ref json.RawMessage
	err := s.pool.QueryRow(ctx, `SELECT reply_ref FROM messaging_contact WHERE channel = $1 AND person_id = $2`, channel, personID).Scan(&ref)
	return ref, mapErr(err)
}

// MessagingCard is an approval card posted on a channel.
type MessagingCard struct {
	ApprovalID string
	Channel    string
	ActivityID string
	ViewerID   string
	ReplyRef   json.RawMessage
}

// AddMessagingCard records a posted approval card.
func (s *Store) AddMessagingCard(ctx context.Context, c MessagingCard) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO messaging_card (approval_id, channel, activity_id, viewer_id, reply_ref)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`, c.ApprovalID, c.Channel, c.ActivityID, c.ViewerID, refOrEmpty(c.ReplyRef))
	return mapErr(err)
}

// MessagingCards lists the cards posted for an approval.
func (s *Store) MessagingCards(ctx context.Context, approvalID string) ([]MessagingCard, error) {
	rows, err := s.pool.Query(ctx, `SELECT approval_id, channel, activity_id, viewer_id, reply_ref FROM messaging_card
		WHERE approval_id = $1 ORDER BY created_at LIMIT 100`, approvalID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MessagingCard
	for rows.Next() {
		var c MessagingCard
		if err := rows.Scan(&c.ApprovalID, &c.Channel, &c.ActivityID, &c.ViewerID, &c.ReplyRef); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
