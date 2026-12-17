package store_test

import (
	"errors"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

func TestBotForSchedule(t *testing.T) {
	s := testdb.New(t)
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "finance", Name: "Finance", Namespace: "crew-finance", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateBot(ctx, store.Bot{Name: "ci-watcher", CrewID: crew.ID, Goal: "watch", AgentRef: "crew-finance/ci-watcher", Status: store.BotActive, OwnerID: "ava"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetBotSchedules(ctx, b.ID, []store.BotSchedule{{Name: "nightly", Cron: "0 2 * * *", Prompt: "check", ScheduledRunID: "sr-1"}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.BotForSchedule(ctx, "sr-1"); err != nil || got.ID != b.ID {
		t.Fatalf("%+v %v", got, err)
	}
	for _, id := range []string{"sr-2", ""} {
		if _, err := s.BotForSchedule(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("%q: %v", id, err)
		}
	}
}
