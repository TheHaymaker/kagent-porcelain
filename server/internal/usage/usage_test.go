package usage

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

type count struct{ n int }

func (c *count) Notify(context.Context, []string, notify.Notice) { c.n++ }

func TestLimits(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	_ = s.UpsertPerson(ctx, store.Person{ID: "alice", Groups: []string{"finance"}})
	_ = s.UpsertPerson(ctx, store.Person{ID: "bob", Groups: []string{"finance"}})
	_ = s.SetLimit(ctx, store.Limit{Subject: "team", SubjectID: "finance", MonthlyCents: 1000})
	_ = s.SetLimit(ctx, store.Limit{Subject: "person", SubjectID: "alice", MonthlyCents: 5000})
	n := &count{}
	m := &Meter{Store: s, Notify: n}
	if err := m.Record(ctx, store.UsageRecord{PersonID: "bob", Model: "m", CostMicros: 6_000_000}); err != nil {
		t.Fatal(err)
	}
	st, _ := m.Check(ctx, "alice", nil)
	if st.Over {
		t.Fatalf("not yet over: %+v", st)
	}
	_ = m.Record(ctx, store.UsageRecord{PersonID: "alice", Model: "m", CostMicros: 5_000_000})
	st, _ = m.Check(ctx, "alice", nil)
	if !st.Over || st.Subject != "team:finance" {
		t.Fatalf("team limit is spent across the team: %+v", st)
	}
	if n.n != 1 {
		t.Fatalf("alice warned once, got %d", n.n)
	}
	if err := m.Record(ctx, store.UsageRecord{PersonID: "alice", Model: "m", CostMicros: -1}); err == nil {
		t.Fatal("negative usage")
	}
	if MonthStart(time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)).Day() != 1 {
		t.Fatal("month start")
	}
}

func TestAllowRefusesOnceSpent(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	m := &Meter{Store: s}
	if err := m.AllowCrew(ctx, "crew_a"); err != nil {
		t.Fatalf("a crew with no budget: %v", err)
	}
	_ = s.SetLimit(ctx, store.Limit{Subject: "crew", SubjectID: "crew_a", MonthlyCents: 200})
	_ = s.RecordUsage(ctx, store.UsageRecord{CrewID: "crew_a", Model: "m", CostMicros: 1_990_000})
	if err := m.AllowCrew(ctx, "crew_a"); err != nil {
		t.Fatalf("under budget: %v", err)
	}
	_ = s.RecordUsage(ctx, store.UsageRecord{CrewID: "crew_a", Model: "m", CostMicros: 10_000})
	err := m.AllowCrew(ctx, "crew_a")
	if !errors.Is(err, ErrBudgetSpent) || err.Error() != "crew budget spent: the crew has spent $2.00 of its $2.00 budget this month" {
		t.Fatalf("at budget: %v", err)
	}
	// The crew's spend is not its members': a person's own limit is apart.
	_ = s.UpsertPerson(ctx, store.Person{ID: "alice"})
	if err := m.AllowPerson(ctx, "alice"); err != nil {
		t.Fatalf("no personal limit: %v", err)
	}
	_ = s.SetLimit(ctx, store.Limit{Subject: "person", SubjectID: "alice", MonthlyCents: 100})
	_ = s.RecordUsage(ctx, store.UsageRecord{PersonID: "alice", Model: "m", CostMicros: 1_000_000})
	if err := m.AllowPerson(ctx, "alice"); !errors.Is(err, ErrBudgetSpent) || !strings.Contains(err.Error(), "personal budget spent: your spend") {
		t.Fatalf("at a personal limit: %v", err)
	}
}

// A bot's cap counts only its own spend; its crew's maintainers hear once a
// month when it is reached (P0.13).
func TestBotCap(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	c, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateBot(ctx, store.Bot{Name: "implementer", CrewID: c.ID, Goal: "fix", AgentRef: "crew-apps/implementer", Status: store.BotActive, OwnerID: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	n := &count{}
	m := &Meter{Store: s, Notify: n}
	if err := m.AllowBot(ctx, b.ID); err != nil {
		t.Fatalf("no cap: %v", err)
	}
	_ = s.SetLimit(ctx, store.Limit{Subject: "bot", SubjectID: b.ID, MonthlyCents: 50})
	// Another bot's spend, and the crew's own, do not count.
	_ = m.Record(ctx, store.UsageRecord{CrewID: c.ID, BotID: "bot_other", Model: "m", CostMicros: 900_000})
	_ = m.Record(ctx, store.UsageRecord{CrewID: c.ID, Model: "m", CostMicros: 900_000})
	if err := m.AllowBot(ctx, b.ID); err != nil {
		t.Fatalf("under its cap: %v", err)
	}
	_ = m.Record(ctx, store.UsageRecord{CrewID: c.ID, BotID: b.ID, Model: "m", CostMicros: 500_000})
	err = m.AllowBot(ctx, b.ID)
	if !errors.Is(err, ErrBotCap) || !errors.Is(err, ErrBudgetSpent) || err.Error() != "bot cap reached: the bot has spent $0.50 of its $0.50 cap this month" {
		t.Fatalf("at its cap: %v", err)
	}
	_ = m.Record(ctx, store.UsageRecord{CrewID: c.ID, BotID: b.ID, Model: "m", CostMicros: 100_000})
	if n.n != 2 {
		t.Fatalf("the maintainers are told on each call at the cap, under one dedupe key: got %d", n.n)
	}
	if err := m.AllowCrew(ctx, c.ID); err != nil || errors.Is(m.AllowCrew(ctx, c.ID), ErrBotCap) {
		t.Fatalf("a bot's cap is not its crew's budget: %v", err)
	}
}
