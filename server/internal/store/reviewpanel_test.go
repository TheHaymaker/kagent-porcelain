package store_test

import (
	"errors"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

// A GitLab user is a Workbench person only by exact public email: never by
// a username that reads like an email's local part, nor by a person ID
// (review N1).
func TestPersonForGitLab(t *testing.T) {
	s := testdb.New(t)
	for _, p := range []store.Person{{ID: "p-dana", Email: "Dana@Example.com"}, {ID: "eve@example.com", Email: "eve.real@example.com"}} {
		if err := s.UpsertPerson(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if p, err := s.PersonForGitLab(ctx, " dana@example.com "); err != nil || p.ID != "p-dana" {
		t.Fatalf("exact email: %+v %v", p, err)
	}
	for _, email := range []string{"dana", "", "p-dana", "eve@example.com", "dana@example.co"} {
		if p, err := s.PersonForGitLab(ctx, email); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%q matched %+v (%v)", email, p, err)
		}
	}
}
