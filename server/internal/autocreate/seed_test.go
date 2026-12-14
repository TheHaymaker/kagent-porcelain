package autocreate

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate/defaults"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The server's copy of the default crews is agents/crews/defaults.yaml.
func TestDefaultsAreTheFile(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", "..", "agents", "crews", "defaults.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, defaults.YAML) {
		t.Error("server/internal/autocreate/defaults/defaults.yaml differs from agents/crews/defaults.yaml: copy the file again")
	}
}

// The defaults give the Platform crew its seven bots (P1.25), each from a
// template, and they are the bots Create makes for crew platform.
func TestDefaultPlatformCrew(t *testing.T) {
	d, err := LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	if d.Platform.Slug != PlatformCrew || d.Platform.Name != "Platform" {
		t.Fatalf("%+v", d.Platform)
	}
	want := []PlatformBot{{Name: "triage"}, {Name: "implementer", Autonomy: store.AutonomyDraft}, {Name: "mr-reviewer"}, {Name: "ci-watcher"},
		{Name: "dependency-maintainer", Autonomy: store.AutonomySuggest}, {Name: "docs-writer", Autonomy: store.AutonomySuggest}, {Name: "oncall-investigator"}}
	if !slices.Equal(PlatformBots, want) {
		t.Fatalf("PlatformBots %+v", PlatformBots)
	}
}

func TestParseDefaultsRefuses(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{"version: 1\nplatform: {slug: platform, name: Platform, bots: [{name: nobody}]}", "no template makes bot nobody"},
		{"version: 1\nplatform: {slug: platform, name: Platform, bots: [{name: triage}, {name: triage}]}", "listed twice"},
		{"version: 1\nplatform: {slug: platform, name: Platform, bots: [{name: triage, autonomy: wild}]}", "must be suggest, draft or ready"},
		{"version: 1\nplatform: {slug: Platform!, name: Platform, bots: [{name: triage}]}", "slug"},
		{"version: 1\nplatform: {slug: platform, name: Platform, bots: [{name: triage}]}\nextra: 1", "unknown field"},
		{"platform: {slug: platform, name: Platform, bots: [{name: triage}]}", "version"},
		{"version: 1\nplatform: {slug: platform, name: Platform, bots: [{name: triage}]}\ntemplates: [{name: team, title: Team, bots: [{name: nobody}]}]", "template team: no template makes bot nobody"},
		{"version: 1\nplatform: {slug: platform, name: Platform, bots: [{name: triage}]}\ntemplates: [{name: team, title: Team, bots: [{name: triage}]}, {name: team, title: T, bots: [{name: triage}]}]", "listed twice"},
		{"version: 1\nplatform: {slug: platform, name: Platform, bots: [{name: triage}]}\ntemplates: [{name: team, title: Team, bots: []}]", "template team: no bots"},
		{"version: 1\nplatform: {slug: platform, name: Platform, bots: [{name: triage}]}\ntemplates: [{name: team, title: Team, defaultBot: implementer, bots: [{name: triage}]}]", "default bot implementer is not one of its bots"},
	} {
		if _, err := ParseDefaults([]byte(c.raw)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want %q", c.raw, err, c.want)
		}
	}
}

// The defaults give every maker a "My work" crew with the Concierge and the
// Analyst (P1.25), each from a template; its bots are checked like any
// other crew's.
func TestDefaultMyWorkCrew(t *testing.T) {
	d, err := LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	if d.MyWork == nil || d.MyWork.Name != "My work" || d.MyWork.Preset != "maker" {
		t.Fatalf("%+v", d.MyWork)
	}
	var names []string
	for _, b := range d.MyWorkBots() {
		names = append(names, b.Name)
	}
	if !slices.Equal(names, []string{"concierge", "analyst"}) {
		t.Fatalf("bots %v", names)
	}
	for _, bad := range []string{
		"version: 1\nplatform: {slug: platform, name: P, bots: [{name: triage}]}\nmyWork: {name: '', bots: [{name: concierge}]}\n",
		"version: 1\nplatform: {slug: platform, name: P, bots: [{name: triage}]}\nmyWork: {name: Mine, bots: [{name: no-such-bot}]}\n",
		"version: 1\nplatform: {slug: platform, name: P, bots: [{name: triage}]}\nmyWork: {name: Mine, bots: [{name: analyst, ifAlertSource: true}]}\n",
		"version: 1\nplatform: {slug: platform, name: P, bots: [{name: triage}]}\nmyWork: {name: Mine, preset: nope}\n",
		"version: 1\nplatform: {slug: platform, name: P, bots: [{name: triage}]}\nmyWork: {name: Mine, preset: m, bots: [{name: analyst}]}\ntemplates: [{name: m, title: M, bots: [{name: analyst}]}]\n",
		"version: 1\nplatform: {slug: platform, name: P, bots: [{name: triage}]}\nmyWork: {name: Mine, preset: m}\ntemplates: [{name: m, title: M, bots: [{name: oncall-investigator, ifAlertSource: true}]}]\n",
	} {
		if _, err := ParseDefaults([]byte(bad)); err == nil || !strings.Contains(err.Error(), "myWork") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if a, b := MyWorkSlug("maya"), MyWorkSlug("omar"); a == b || a != MyWorkSlug("maya") || len(a) > 40 {
		t.Fatalf("slugs %s %s", a, b)
	}
}
