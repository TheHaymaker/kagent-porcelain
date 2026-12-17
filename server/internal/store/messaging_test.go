package store_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

func TestMessagingConversations(t *testing.T) {
	s := testdb.New(t)
	if err := s.UpsertPerson(ctx, store.Person{ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetMessagingConversation(ctx, "teams", "k", "alice"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("want not found, got %v", err)
	}
	c, created, err := s.CreateMessagingConversation(ctx, store.MessagingConversation{Channel: "teams", ConversationKey: "k",
		PersonID: "alice", SessionID: "s1", Agent: "ns/a", ReplyRef: json.RawMessage(`{"a":1}`)})
	if err != nil || !created || c.ID == "" {
		t.Fatalf("%+v %v %v", c, created, err)
	}
	// A racing second create keeps the first session.
	again, created, err := s.CreateMessagingConversation(ctx, store.MessagingConversation{Channel: "teams", ConversationKey: "k",
		PersonID: "alice", SessionID: "s2", Agent: "ns/a"})
	if err != nil || created || again.SessionID != "s1" {
		t.Fatalf("%+v %v %v", again, created, err)
	}
	c.PendingTaskID, c.PendingAskID, c.PendingQuestions = "t", "q", 2
	if err := s.TouchMessagingConversation(ctx, c); err != nil {
		t.Fatal(err)
	}
	list, err := s.MessagingConversationsForSession(ctx, "s1")
	if err != nil || len(list) != 1 || list[0].PendingAskID != "q" || list[0].PendingQuestions != 2 {
		t.Fatalf("%+v %v", list, err)
	}

	if _, err := s.MessagingContact(ctx, "teams", "alice"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	_ = s.SetMessagingContact(ctx, "teams", "alice", json.RawMessage(`{"v":1}`))
	_ = s.SetMessagingContact(ctx, "teams", "alice", json.RawMessage(`{"v":2}`))
	if ref, err := s.MessagingContact(ctx, "teams", "alice"); err != nil || string(ref) != `{"v": 2}` {
		t.Fatalf("%s %v", ref, err)
	}

	card := store.MessagingCard{ApprovalID: "apr_1", Channel: "teams", ActivityID: "a1", ViewerID: "alice", ReplyRef: json.RawMessage(`{}`)}
	_ = s.AddMessagingCard(ctx, card)
	_ = s.AddMessagingCard(ctx, card)
	if cards, err := s.MessagingCards(ctx, "apr_1"); err != nil || len(cards) != 1 {
		t.Fatalf("%+v %v", cards, err)
	}
}
