package schedule

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type fakeKagent struct {
	runs  map[string]kagent.Schedule
	calls []string
	n     int
}

func (f *fakeKagent) CreateSchedule(_ context.Context, as, agent string, c kagent.ScheduleConfig) (kagent.Schedule, error) {
	f.n++
	s := kagent.Schedule{ID: "sr" + strconv.Itoa(f.n), Agent: agent, Creator: as, Etag: "1", Config: c}
	f.runs[s.ID] = s
	f.calls = append(f.calls, "create as "+as)
	return s, nil
}

func (f *fakeKagent) GetSchedule(_ context.Context, as, id string) (kagent.Schedule, error) {
	s, ok := f.runs[id]
	if !ok || s.Creator != as {
		return s, store.ErrNotFound
	}
	return s, nil
}

func (f *fakeKagent) UpdateSchedule(_ context.Context, as, id, etag string, c kagent.ScheduleConfig) (kagent.Schedule, error) {
	s := f.runs[id]
	if etag != s.Etag {
		return s, store.ErrConflict
	}
	s.Config, s.Etag = c, s.Etag+"'"
	f.runs[id] = s
	f.calls = append(f.calls, "update as "+as)
	return s, nil
}

func (f *fakeKagent) DeleteSchedule(_ context.Context, as, id string) error {
	delete(f.runs, id)
	f.calls = append(f.calls, "delete as "+as)
	return nil
}

type bots map[string]string

func (b bots) BotForSchedule(_ context.Context, id string) (store.Bot, error) {
	if name, ok := b[id]; ok {
		return store.Bot{Name: name}, nil
	}
	return store.Bot{}, store.ErrNotFound
}

func TestScheduleChangesAreAudited(t *testing.T) {
	ctx := context.Background()
	k := &fakeKagent{runs: map[string]kagent.Schedule{}}
	rec := &audit.Memory{}
	owned := bots{}
	svc := &Service{Kagent: k, Bots: owned, Audit: rec}
	ava := Person{ID: "ava", Surface: "web"}

	if _, err := svc.Create(ctx, ava, "kagent/builder", kagent.ScheduleConfig{Cron: "0 9 * * 1"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no prompt: %v", err)
	}
	if _, err := svc.Create(ctx, ava, "builder", kagent.ScheduleConfig{Cron: "0 9 * * 1", Prompt: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad agent: %v", err)
	}
	if _, err := svc.Create(ctx, ava, "kagent/builder", kagent.ScheduleConfig{Cron: "every monday", Prompt: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad cron: %v", err)
	}
	sch, err := svc.Create(ctx, ava, "kagent/builder", kagent.ScheduleConfig{Name: "Overdue invoices", Cron: "0 9 * * 1", TimeZone: "Europe/London",
		Prompt: "List overdue invoices."})
	if err != nil || k.calls[0] != "create as ava" {
		t.Fatalf("%+v %v %v", sch, err, k.calls)
	}

	// Pausing, resuming and other changes each say what happened.
	if _, err := svc.Update(ctx, ava, sch.ID, []string{"paused"}, Update{Paused: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, ava, sch.ID, []string{"paused"}, Update{Paused: false}); err != nil {
		t.Fatal(err)
	}
	up, err := svc.Update(ctx, ava, sch.ID, []string{"cron", "prompt"}, Update{Cron: "0 8 * * 1", Prompt: "List overdue invoices by customer."})
	if err != nil || up.Config.Cron != "0 8 * * 1" || up.Config.Name != "Overdue invoices" {
		t.Fatalf("%+v %v", up, err)
	}
	// Nothing changed: nothing written, nothing recorded.
	if _, err := svc.Update(ctx, ava, sch.ID, []string{"paused"}, Update{Paused: false}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, ava, sch.ID, nil, Update{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty mask: %v", err)
	}
	if _, err := svc.Update(ctx, ava, sch.ID, []string{"agent"}, Update{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad mask: %v", err)
	}
	// kagent's authorization still applies: another person cannot see it.
	if _, err := svc.Update(ctx, Person{ID: "bob"}, sch.ID, []string{"paused"}, Update{Paused: true}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("someone else's: %v", err)
	}
	if err := svc.Delete(ctx, ava, sch.ID); err != nil {
		t.Fatal(err)
	}

	want := []string{EventCreated, EventPaused, EventResumed, EventUpdated, EventDeleted}
	if !slices.Equal(rec.Types(), want) {
		t.Fatalf("audit %v", rec.Types())
	}
	for _, e := range rec.Events {
		if e.ActorID != "ava" || e.Surface != "web" || e.Detail["scheduleId"] != sch.ID || e.Detail["agent"] != "kagent/builder" {
			t.Fatalf("%+v", e)
		}
	}
	if s := rec.Events[0].Summary; !strings.Contains(s, `"Overdue invoices"`) || !strings.Contains(s, "kagent/builder") {
		t.Fatalf("created summary %q", s)
	}
	if s := rec.Events[1].Summary; s != `Paused schedule "Overdue invoices"` {
		t.Fatalf("paused summary %q", s)
	}
	if f := rec.Events[3].Detail["fields"]; !slices.Equal(f.([]string), []string{"cron", "prompt"}) {
		t.Fatalf("updated fields %v", f)
	}

	// A bot's schedule is changed on the bot, which keeps the two in step.
	botSch, _ := svc.Create(ctx, ava, "crew-finance/ci-watcher", kagent.ScheduleConfig{Name: "nightly", Cron: "0 2 * * *", Prompt: "check"})
	owned[botSch.ID] = "ci-watcher"
	n := len(rec.Events)
	if _, err := svc.Update(ctx, ava, botSch.ID, []string{"paused"}, Update{Paused: true}); !errors.Is(err, ErrBotOwned) || !strings.Contains(err.Error(), "ci-watcher") {
		t.Fatalf("bot's schedule paused here: %v", err)
	}
	if err := svc.Delete(ctx, ava, botSch.ID); !errors.Is(err, ErrBotOwned) {
		t.Fatalf("bot's schedule deleted here: %v", err)
	}
	if len(rec.Events) != n || k.runs[botSch.ID].Config.Paused {
		t.Fatal("a refused change was made or recorded")
	}
}
