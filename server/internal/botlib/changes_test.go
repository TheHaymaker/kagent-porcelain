package botlib

import (
	"slices"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestChanges(t *testing.T) {
	prev, ok := bot.Template("implementer")
	if !ok {
		t.Fatal("no implementer template")
	}
	if got := Changes(prev, prev); !slices.Equal(got, []string{"No change to the definition"}) {
		t.Fatalf("%v", got)
	}
	next, _ := bot.Template("implementer")
	next.Spec.Goal = "Something else."
	next.Spec.Autonomy = store.AutonomyDraft
	next.Spec.ToolGrants = []store.ToolGrant{{Server: "workbench-api", Tools: []string{"new_tool"}}}
	got := Changes(prev, next)
	for _, want := range []string{"Goal changed", "Tools added: workbench-api/new_tool"} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q in %v", want, got)
		}
	}
	removed := false
	for _, line := range got {
		if len(line) > 15 && line[:15] == "Tools removed: " {
			removed = true
		}
	}
	if !removed {
		t.Errorf("no tools removed line in %v", got)
	}
}
