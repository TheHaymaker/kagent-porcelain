package main

import (
	"context"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

// A recorded sign-in records the person, then calls signedIn with them in
// the background (P1.25's "My work" crew); a busy client signing in again
// within five minutes records and calls nothing.
func TestSignInCallsSignedIn(t *testing.T) {
	db := testdb.New(t)
	l := &links{store: db, seen: map[string]time.Time{}}
	got := make(chan store.Person, 2)
	l.setSignedIn(func(_ context.Context, p store.Person) { got <- p })
	ctx := context.Background()

	l.Seen(ctx, "maya", "", "Maya", []string{"requesters"})
	select {
	case p := <-got:
		if p.ID != "maya" || p.DisplayName != "Maya" {
			t.Fatalf("%+v", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("signedIn was not called")
	}
	if p, err := db.GetPerson(ctx, "maya"); err != nil || p.DisplayName != "Maya" {
		t.Fatalf("not recorded first: %+v %v", p, err)
	}

	l.Seen(ctx, "maya", "", "Maya", []string{"requesters"})
	select {
	case p := <-got:
		t.Fatalf("called again within five minutes: %+v", p)
	case <-time.After(200 * time.Millisecond):
	}
}
