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
