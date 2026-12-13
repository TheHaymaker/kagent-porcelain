package api

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A new maker gets their own "My work" crew on first sign-in (P1.25): they
// are its only maintainer and own its Concierge and Analyst, which are
// turned on and run on the crew's budget. Signing in again changes
// nothing, keeps an edited bot and leaves a retired one retired; each
// person gets their own crew.
func TestMyWorkOnFirstSignIn(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	maya := store.Person{ID: "maya", DisplayName: "Maya"}
	res, err := w.srv.Missing.MyWork(ctx, maya)
	if err != nil {
		t.Fatal(err)
	}
	c := res.Crew
	if !res.NewCrew || c.Slug != autocreate.MyWorkSlug("maya") || c.Name != "My work" || !slices.Equal(res.Bots, []string{"concierge", "analyst"}) {
		t.Fatalf("%+v", res)
	}
	if c.ProvisionState != store.CrewReady {
		t.Fatalf("not provisioned: %+v", c)
	}
	members, _ := w.s.CrewMembers(ctx, c.ID)
	if len(members) != 1 || members[0].Kind != store.CrewMemberPerson || members[0].Subject != "maya" || members[0].Role != store.CrewRoleMaint {
		t.Fatalf("members %+v", members)
	}
	if b, _ := w.crews.Budget(ctx, c.ID); b != 2000 {
		t.Fatalf("budget %d", b)
	}
	bots, _ := w.s.ListBots(ctx, store.BotFilter{CrewID: c.ID}, store.Page{Size: 20})
	by := map[string]store.Bot{}
	for _, b := range bots {
		by[b.Name] = b
		if b.Status != store.BotActive || b.OwnerID != "maya" || b.Autonomy != store.AutonomySuggest {
			t.Errorf("%s: %s at %s, owned by %s", b.Name, b.Status, b.Autonomy, b.OwnerID)
		}
		if b.AgentRef != c.Namespace+"/"+b.Name {
			t.Errorf("%s runs as %s, not in the crew's namespace", b.Name, b.AgentRef)
		}
	}
	if len(by) != 2 {
		t.Fatalf("bots %v", by)
	}
	if !slices.Contains(w.rec.Types(), autocreate.EventMyWork) {
		t.Fatal("not audited")
	}

	// Again: nothing changes.
	if again, err := w.srv.Missing.MyWork(ctx, maya); err != nil || again.NewCrew || again.Crew.ID != c.ID || len(again.Bots) != 0 || len(again.Skipped) != 0 {
		t.Fatalf("signed in twice: %+v %v", again, err)
	}

	// Her edits are kept and a bot she retired stays retired.
	me := bot.Person{ID: "maya"}
	con := by["concierge"]
	if _, err := w.srv.Bots.Update(ctx, me, con.ID, con.Version, bot.Change{Goal: ptr("Help me plan my week's goals.")}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.srv.Bots.SetStatus(ctx, me, by["analyst"].ID, store.BotRetired, "no reports for me"); err != nil {
		t.Fatal(err)
	}
	if again, err := w.srv.Missing.MyWork(ctx, maya); err != nil || again.NewCrew || len(again.Bots) != 0 {
		t.Fatalf("%+v %v", again, err)
	}
	if got, _ := w.s.GetBot(ctx, con.ID); got.Goal != "Help me plan my week's goals." {
		t.Fatalf("edit lost: %q", got.Goal)
	}
	if _, err := w.s.FindBot(ctx, c.ID, "analyst"); err == nil {
		t.Fatal("a retired bot came back")
	}

	// Someone else gets a crew of their own.
	other, err := w.srv.Missing.MyWork(ctx, store.Person{ID: "omar"})
	if err != nil || !other.NewCrew || other.Crew.ID == c.ID || other.Crew.Slug != autocreate.MyWorkSlug("omar") {
		t.Fatalf("%+v %v", other, err)
	}

	// An archived My work crew is left alone.
	if _, err := w.crews.Archive(ctx, crew.Actor{ID: "pat", Platform: true}, c.ID); err != nil {
		t.Fatal(err)
	}
	if again, err := w.srv.Missing.MyWork(ctx, maya); err != nil || again.NewCrew || len(again.Bots) != 0 {
		t.Fatalf("%+v %v", again, err)
	}
}

// A My work crew that lacks a default bot (one added to the defaults
// later) gets it at its owner's next sign-in, with the tools it needs,
// made paused for them to turn on. A crew under that slug that the person
// does not maintain is refused, and nothing is made for no one.
func TestMyWorkFillsAnExistingCrew(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	pc := crew.Actor{ID: "pat", Platform: true}
	c, _, err := w.crews.Create(ctx, pc, crew.NewCrew{Slug: autocreate.MyWorkSlug("maya"), Name: "Maya's work",
		Owners: []store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "maya"}},
		Grants: []store.CrewToolGrant{{Server: "workbench-api", Tool: "*"}}})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := bot.Template("concierge")
	if _, err := w.srv.Bots.Create(ctx, bot.Person{ID: "maya"}, c.ID, d); err != nil {
		t.Fatal(err)
	}
	res, err := w.srv.Missing.MyWork(ctx, store.Person{ID: "maya"})
	if err != nil || res.NewCrew || res.Crew.ID != c.ID || !slices.Equal(res.Bots, []string{"analyst"}) {
		t.Fatalf("%+v %v", res, err)
	}
	a, err := w.s.FindBot(ctx, c.ID, "analyst")
	if err != nil || a.Status != store.BotPaused || a.OwnerID != "maya" {
		t.Fatalf("%+v %v", a, err)
	}
	for _, e := range w.rec.Events {
		if e.Type == bot.AuditStatusChanged && e.Detail["bot"] == a.ID && (e.Detail["from"] != store.BotDraft || e.Detail["to"] != store.BotPaused) {
			t.Errorf("went %v → %v", e.Detail["from"], e.Detail["to"])
		}
	}
	if ok, _ := w.crews.Allowed(ctx, c.ID, "bigquery-mcp", "bigquery_run_query"); !ok {
		t.Fatal("the Analyst's tools were not granted")
	}
	if got, _ := w.s.GetCrew(ctx, c.ID); got.Name != "Maya's work" {
		t.Fatalf("the crew was changed: %q", got.Name)
	}
	if again, err := w.srv.Missing.MyWork(ctx, store.Person{ID: "maya"}); err != nil || len(again.Bots) != 0 || len(again.Skipped) != 0 {
		t.Fatalf("%+v %v", again, err)
	}

	// Someone else's crew under the slug is not theirs.
	if _, _, err := w.crews.Create(ctx, pc, crew.NewCrew{Slug: autocreate.MyWorkSlug("zed"), Name: "Not Zed's"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.srv.Missing.MyWork(ctx, store.Person{ID: "zed"}); !errors.Is(err, crew.ErrPermission) {
		t.Fatalf("someone else's crew: %v", err)
	}
	if _, err := w.srv.Missing.MyWork(ctx, store.Person{}); err == nil {
		t.Fatal("a crew for no one")
	}
}
