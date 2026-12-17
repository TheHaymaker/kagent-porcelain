package api

import (
	"context"
	"slices"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Seeding makes the Platform crew with its seven bots, owned by the
// platform engineers' groups, on the created-crew budget; seeding again
// changes nothing, keeps a bot's edits, does not bring back a retired bot,
// and adds a default bot the crew never had (P1.25).
func TestSeedDefaultCrews(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	res, err := w.srv.Missing.Seed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"triage", "implementer", "mr-reviewer", "ci-watcher", "dependency-maintainer", "docs-writer", "oncall-investigator"}
	if !res.NewCrew || res.Crew.Slug != "platform" || res.Crew.Name != "Platform" || !slices.Equal(res.Bots, want) {
		t.Fatalf("%+v", res)
	}
	c := res.Crew
	if c.ProvisionState != store.CrewReady {
		t.Fatalf("not provisioned: %+v", c)
	}
	members, _ := w.s.CrewMembers(ctx, c.ID)
	if len(members) != 1 || members[0].Kind != store.CrewMemberGroup || members[0].Subject != "platform" || members[0].Role != store.CrewRoleMaint {
		t.Fatalf("owners %+v", members)
	}
	if b, _ := w.crews.Budget(ctx, c.ID); b != 2000 {
		t.Fatalf("budget %d", b)
	}
	bots, _ := w.s.ListBots(ctx, store.BotFilter{CrewID: c.ID}, store.Page{Size: 50})
	by := map[string]store.Bot{}
	for _, b := range bots {
		by[b.Name] = b
		if b.Status != store.BotActive || b.OwnerID != identity.SystemPrincipal {
			t.Errorf("%s: %s, owned by %s", b.Name, b.Status, b.OwnerID)
		}
	}
	if by["implementer"].Autonomy != store.AutonomyDraft || by["docs-writer"].Autonomy != store.AutonomySuggest ||
		by["dependency-maintainer"].Autonomy != store.AutonomySuggest {
		t.Fatalf("autonomy %s %s %s", by["implementer"].Autonomy, by["docs-writer"].Autonomy, by["dependency-maintainer"].Autonomy)
	}
	for _, g := range by["dependency-maintainer"].ToolGrants {
		for _, tool := range g.Tools {
			if g.Server == "gitlab-mcp" && !autocreate.GitLabReadTool(tool) {
				t.Errorf("dependency maintainer can write: %s", tool)
			}
		}
	}
	if !slices.Contains(w.rec.Types(), autocreate.EventCreated) {
		t.Fatal("not audited")
	}

	// Again: nothing changes.
	res, err = w.srv.Missing.Seed(ctx)
	if err != nil || res.NewCrew || len(res.Bots) != 0 || len(res.Skipped) != 0 {
		t.Fatalf("seeded twice: %+v %v", res, err)
	}

	// A bot's edits are kept and a retired bot stays retired.
	pa := bot.Person{ID: "pat", Platform: true}
	impl := by["implementer"]
	if _, err := w.srv.Bots.Update(ctx, pa, impl.ID, impl.Version, bot.Change{Goal: ptr("Our own goal.")}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.srv.Bots.SetStatus(ctx, pa, by["oncall-investigator"].ID, store.BotRetired, "not on call"); err != nil {
		t.Fatal(err)
	}
	res, err = w.srv.Missing.Seed(ctx)
	if err != nil || res.NewCrew || len(res.Bots) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if got, _ := w.s.GetBot(ctx, impl.ID); got.Goal != "Our own goal." {
		t.Fatalf("edit lost: %q", got.Goal)
	}
	if _, err := w.s.FindBot(ctx, c.ID, "oncall-investigator"); err == nil {
		t.Fatal("a retired bot came back")
	}

	// An archived Platform crew is left alone.
	if _, err := w.crews.Archive(ctx, crew.Actor{ID: "pat", Platform: true}, c.ID); err != nil {
		t.Fatal(err)
	}
	if res, err = w.srv.Missing.Seed(ctx); err != nil || len(res.Bots) != 0 || res.NewCrew {
		t.Fatalf("%+v %v", res, err)
	}
}

// A Platform crew made by hand gets the default bots it never had, made
// paused (never active) for a person to turn on; its own bot and settings are kept, and seeding
// again changes nothing.
func TestSeedFillsAnExistingPlatformCrew(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	pc := crew.Actor{ID: "pat", Platform: true}
	c, _, err := w.crews.Create(ctx, pc, crew.NewCrew{Slug: "platform", Name: "Our platform", Grants: []store.CrewToolGrant{{Server: "gitlab-mcp", Tool: "*"}, {Server: "workbench-api", Tool: "*"}}})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := bot.Template("triage")
	d.Spec.Goal = "Triage our way."
	if _, err := w.srv.Bots.Create(ctx, bot.Person{ID: "pat", Platform: true}, c.ID, d); err != nil {
		t.Fatal(err)
	}
	res, err := w.srv.Missing.Seed(ctx)
	if err != nil || res.NewCrew || res.Crew.ID != c.ID ||
		!slices.Equal(res.Bots, []string{"implementer", "mr-reviewer", "ci-watcher", "dependency-maintainer", "docs-writer", "oncall-investigator"}) {
		t.Fatalf("%+v %v", res, err)
	}
	added, _ := w.s.ListBots(ctx, store.BotFilter{CrewID: c.ID}, store.Page{Size: 20})
	for _, b := range added {
		if b.Name != "triage" && b.Status != store.BotPaused {
			t.Errorf("%s added to an existing crew is %s, not paused", b.Name, b.Status)
		}
		// Made paused directly: never turned on, not even for a moment.
		for _, e := range w.rec.Events {
			if e.Type != bot.AuditStatusChanged || e.Detail["bot"] != b.ID {
				continue
			}
			if e.Detail["from"] != store.BotDraft || e.Detail["to"] != store.BotPaused || e.Detail["reason"] != autocreate.PausedReason {
				t.Errorf("%s: went %v → %v (%v)", b.Name, e.Detail["from"], e.Detail["to"], e.Detail["reason"])
			}
		}
		if b.Name != "triage" && b.LastRunAt != nil {
			t.Errorf("%s ran", b.Name)
		}
	}
	if again, err := w.srv.Missing.Seed(ctx); err != nil || len(again.Bots) != 0 || len(again.Skipped) != 0 {
		t.Fatalf("seeded twice: %+v %v", again, err)
	}
	got, _ := w.s.GetCrew(ctx, c.ID)
	triage, _ := w.s.FindBot(ctx, c.ID, "triage")
	if got.Name != "Our platform" || triage.Goal != "Triage our way." || triage.Status != store.BotDraft {
		t.Fatalf("changed: %q %q %s", got.Name, triage.Goal, triage.Status)
	}
}

func ptr[T any](v T) *T { return &v }

// A bot made paused can be turned on by a person like any paused bot.
func TestCreatePausedResumes(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	pa := crew.Actor{ID: "pat", Platform: true}
	c, _, err := w.crews.Create(ctx, pa, crew.NewCrew{Slug: "docs", Name: "Docs", Grants: []store.CrewToolGrant{{Server: "gitlab-mcp", Tool: "*"}, {Server: "workbench-api", Tool: "*"}}})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := bot.Template("docs-writer")
	person := bot.Person{ID: "pat", Platform: true}
	b, err := w.srv.Bots.CreatePaused(ctx, person, c.ID, d, "test")
	if err != nil || b.Status != store.BotPaused {
		t.Fatalf("%+v %v", b, err)
	}
	if b, err = w.srv.Bots.SetStatus(ctx, person, b.ID, store.BotActive, "turned on"); err != nil || b.Status != store.BotActive {
		t.Fatalf("%+v %v", b, err)
	}
}
