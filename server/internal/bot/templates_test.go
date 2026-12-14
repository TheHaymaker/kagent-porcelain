package bot

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot/templates"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The templates built into the server are the seeds, byte for byte: every
// seed but the retiring ones has a copy, and no copy is stale.
func TestTemplatesAreTheSeeds(t *testing.T) {
	seeds, _ := filepath.Glob(filepath.Join(pack, "seeds", "*.bot.yaml"))
	copies, err := fs.Glob(templates.FS, "*.bot.yaml")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{}
	for _, s := range seeds {
		name := filepath.Base(s)
		if slices.Contains(templates.Retiring, strings.TrimSuffix(name, ".bot.yaml")) {
			continue
		}
		want = append(want, name)
		seed, err := os.ReadFile(s)
		if err != nil {
			t.Fatal(err)
		}
		cp, err := fs.ReadFile(templates.FS, name)
		if err != nil {
			t.Errorf("%s has no copy in server/internal/bot/templates: copy it there", name)
			continue
		}
		if !bytes.Equal(seed, cp) {
			t.Errorf("server/internal/bot/templates/%s differs from agents/bots/seeds/%s: copy the seed again", name, name)
		}
	}
	if !slices.Equal(want, copies) {
		t.Errorf("templates %v, want the seeds %v", copies, want)
	}
}

// Every template makes a valid bot that a new crew may use, on the bot
// pack's Agent of the same name.
func TestTemplates(t *testing.T) {
	defs, err := Templates()
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, d := range defs {
		names = append(names, d.Metadata.Name)
		var b store.Bot
		d.apply(&b)
		if err := validate(b); err != nil {
			t.Errorf("%s: %v", d.Metadata.Name, err)
		}
		if err := WithinCeiling(b.Autonomy, ""); err != nil {
			t.Errorf("%s: %v", d.Metadata.Name, err)
		}
		if d.Spec.Agent != "crew-pilot/"+d.Metadata.Name {
			t.Errorf("%s: agent %s", d.Metadata.Name, d.Spec.Agent)
		}
	}
	for _, want := range []string{"triage", "implementer", "docs-writer", "mr-reviewer", "ci-watcher", "dependency-maintainer", "oncall-investigator", "concierge", "analyst", "review-panel", "review-panel-oss", "designer"} {
		if !slices.Contains(names, want) {
			t.Errorf("no %s template in %v", want, names)
		}
	}
	if slices.Contains(names, "ticket-triager") {
		t.Error("the retiring ticket triager is offered")
	}
}

func TestToolAutonomy(t *testing.T) {
	ta := ToolAutonomy()
	if ta["gitlab_create_draft_merge_request"] != store.AutonomyDraft || ta["gitlab_mark_merge_request_ready"] != store.AutonomyReady || ta["gitlab_get_file"] != "" {
		t.Fatal(ta)
	}
}

func TestTemplateAtMost(t *testing.T) {
	d, ok := Template("implementer")
	if !ok || !HasTemplate("triage") || HasTemplate("no-such-bot") {
		t.Fatal("templates")
	}
	same, dropped := d.AtMost(store.AutonomyDraft)
	if same.Spec.Autonomy != store.AutonomyDraft || len(dropped) != 0 {
		t.Fatalf("%v %v", same.Spec.Autonomy, dropped)
	}
	low, dropped := d.AtMost(store.AutonomySuggest)
	if low.Spec.Autonomy != store.AutonomySuggest || len(dropped) == 0 {
		t.Fatalf("%v %v", low.Spec.Autonomy, dropped)
	}
	b := low.Record()
	if err := validate(b); err != nil {
		t.Fatalf("a lowered template is still valid: %v", err)
	}
	// The template itself is untouched.
	if again, _ := Template("implementer"); again.Spec.Autonomy != store.AutonomyDraft {
		t.Fatal("template changed")
	}
}
