package ingest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// slugCrews resolves crews by slug or ID from the store, as crew.Service does.
type slugCrews struct{ s *store.Store }

func (c slugCrews) CrewID(ctx context.Context, ref string) (string, error) {
	if cr, err := c.s.GetCrew(ctx, ref); err == nil {
		return cr.ID, nil
	}
	cr, err := c.s.GetCrewBySlug(ctx, ref)
	return cr.ID, err
}

// byExternal finds the item a delivery made.
func byExternal(t *testing.T, s *store.Store, id string) store.WorkItem {
	t.Helper()
	items, err := s.ListWorkItems(context.Background(), store.WorkItemFilter{}, store.Page{Size: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.ExternalID == id {
			return it
		}
	}
	t.Fatalf("no item %s", id)
	return store.WorkItem{}
}

func latestDecision(t *testing.T, s *store.Store, id string) store.RoutingDecision {
	t.Helper()
	ds, err := s.ListRoutingDecisions(context.Background(), store.RoutingFilter{WorkItemID: id}, store.Page{Size: 1})
	if err != nil || len(ds) == 0 {
		t.Fatalf("%v %v", ds, err)
	}
	return ds[0]
}

// P1.24: a rule naming a crew or bot that does not exist no longer ends
// "could not start": the item waits, unrouted, with a code the pages offer
// Create on, and nothing is created.
func TestRuleNamingMissingCrewOrBot(t *testing.T) {
	c, s, st, _, _ := newConsumer(t)
	ctx := context.Background()
	c.Crews = slugCrews{s}
	c.HasTemplate = func(n string) bool { return n == "ci-watcher" }

	// testRules send failed pipelines to ci-watcher in crew platform.
	if err := c.Handle(ctx, pipeline("31", "failed")); err != nil {
		t.Fatal(err)
	}
	it := byExternal(t, s, "31")
	d := latestDecision(t, s, it.ID)
	if it.Status != store.WorkUnrouted || it.Bot != "" || it.LastError != "" || len(st.Calls) != 0 {
		t.Fatalf("%+v", it)
	}
	if d.Code != CodeCrewMissing || d.MissingCrew != "platform" || d.MissingBot != "ci-watcher" || d.CrewID != "" || d.Rule != "ci" ||
		!strings.Contains(d.Reason, "rule ci names crew platform, which does not exist") {
		t.Fatalf("%+v", d)
	}
	if _, err := s.GetCrewBySlug(ctx, "platform"); err == nil {
		t.Fatal("created silently")
	}

	// Without a template, the reason says nothing can be made.
	c.HasTemplate = nil
	if err := c.Handle(ctx, pipeline("32", "failed")); err != nil {
		t.Fatal(err)
	}
	it = byExternal(t, s, "32")
	if d := latestDecision(t, s, it.ID); d.Code != CodeNoTemplate || !strings.Contains(d.Reason, "no template makes") {
		t.Fatalf("%+v", d)
	}

	// The crew exists but lacks the bot.
	c.HasTemplate = func(n string) bool { return n == "ci-watcher" }
	cr, err := s.CreateCrew(ctx, store.Crew{Slug: "platform", Name: "Platform", Namespace: "crew-platform", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Handle(ctx, pipeline("33", "failed")); err != nil {
		t.Fatal(err)
	}
	it = byExternal(t, s, "33")
	d = latestDecision(t, s, it.ID)
	if it.Status != store.WorkUnrouted || it.CrewID != cr.ID || d.Code != CodeBotMissing || d.CrewID != cr.ID || d.MissingBot != "ci-watcher" || d.MissingCrew != "" {
		t.Fatalf("%+v %+v", it, d)
	}

	// Once the bot is there, a replay routes and starts it.
	if _, err := s.CreateBot(ctx, store.Bot{Name: "ci-watcher", CrewID: cr.ID, Goal: "ci", AgentRef: "crew-platform/ci-watcher", Status: store.BotActive, OwnerID: "pat"}); err != nil {
		t.Fatal(err)
	}
	got, err := c.Replay(ctx, identity.Caller{ID: "pat"}, it.ID)
	if err != nil || got.Status != store.WorkStarted || got.Bot != "ci-watcher" || got.CrewID != cr.ID {
		t.Fatalf("%+v %v", got, err)
	}
}

// A handoff to a bot the crew lacks but a template makes leaves the item
// for a person with bot.missing, so the work item page can offer Create; the
// crew's maintainers are told.
func TestHandoffToMissingBot(t *testing.T) {
	f := newHandoffFixture(t)
	ctx := context.Background()
	f.c.HasTemplate = func(n string) bool { return n == "docs-writer" }
	it := f.issue(t, 1, "open")
	_, err := f.c.Direct(ctx, f.as("triage", it), it.ID, Action{Kind: DirectHandoff, Bot: "docs-writer", Reason: "a docs change"})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "no bot named docs-writer") {
		t.Fatalf("%v", err)
	}
	got, _ := f.s.GetWorkItem(ctx, it.ID)
	d := latestDecision(t, f.s, it.ID)
	if got.Status != store.WorkUnrouted || got.Bot != "" || d.Code != CodeBotMissing || d.MissingBot != "docs-writer" || d.CrewID != f.crew || d.Rule != "handoff:triage" {
		t.Fatalf("%+v %+v", got, d)
	}
	if !slices.Contains(f.note.to, "mallory") {
		t.Fatalf("maintainers not told: %v", f.note.to)
	}
}
