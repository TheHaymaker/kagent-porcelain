package bot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestAgentInCrew(t *testing.T) {
	for _, c := range []struct{ agent, ns, want, problem string }{
		{"crew-pilot/triage", "crew-payments", "crew-payments/triage", ""},
		{"triage", "crew-payments", "crew-payments/triage", ""},
		{"/triage", "crew-payments", "crew-payments/triage", ""},
		{"crew-payments/triage", "crew-payments", "crew-payments/triage", ""},
		{"crew-pilot/triage", "crew-pilot", "crew-pilot/triage", ""},
		{"kagent/workbench-builder", "crew-payments", "kagent/workbench-builder", "namespace kagent"},
		{"crew-search/triage", "crew-payments", "crew-search/triage", "crew-payments"},
		// Without a crew namespace the agent is kept as written.
		{"crew-pilot/triage", "", "crew-pilot/triage", ""},
	} {
		got, problem := AgentInCrew(c.agent, c.ns)
		if got != c.want || (c.problem == "") != (problem == "") || !strings.Contains(problem, c.problem) {
			t.Errorf("AgentInCrew(%q, %q) = %q, %q", c.agent, c.ns, got, problem)
		}
	}
}

// P1.18: a seed names crew-pilot/<name>; imported into another crew, its
// bot runs as that crew's Agent. An agent outside the crew is refused.
func TestBotAgentLandsInItsCrew(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	crew, err := e.store.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "alice"},
		[]store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMaint, AddedBy: "alice"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(pack, "seeds", "triage.bot.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.svc.Import(ctx, alice, crew.ID, raw)
	if err != nil || b.AgentRef != "crew-payments/triage" {
		t.Fatalf("%v %q", err, b.AgentRef)
	}

	d := ciWatcher()
	d.Spec.Agent = "ci-watcher"
	if b, err := e.svc.Create(ctx, alice, crew.ID, d); err != nil || b.AgentRef != "crew-payments/ci-watcher" {
		t.Fatalf("a bare name: %v %q", err, b.AgentRef)
	}

	d = ciWatcher()
	d.Metadata.Name = "builder"
	d.Spec.Agent = "kagent/workbench-builder"
	_, err = e.svc.Create(ctx, alice, crew.ID, d)
	var ve *ValidationError
	if !errors.Is(err, ErrInvalid) || !errors.As(err, &ve) || !strings.Contains(ve.Problems[0], "spec.agent") {
		t.Fatalf("an agent outside the crew: %v", err)
	}
	// Import reports it with the document's other problems.
	bad := strings.Replace(string(raw), "agent: crew-pilot/triage", "agent: crew-search/triage", 1)
	bad = strings.Replace(bad, "name: triage", "name: Triage!", 1)
	if _, err := e.svc.Import(ctx, alice, crew.ID, []byte(bad)); !errors.As(err, &ve) || len(ve.Problems) != 2 {
		t.Fatalf("import: %v", err)
	}

	// A direct change to the agent is placed and checked the same way.
	other := "crew-pilot/implementer"
	if b, err = e.svc.Update(ctx, alice, b.ID, b.Version, Change{Agent: &other}); err != nil || b.AgentRef != "crew-payments/implementer" {
		t.Fatalf("%v %q", err, b.AgentRef)
	}
	outside := "kagent/workbench-builder"
	if _, err := e.svc.Update(ctx, alice, b.ID, b.Version, Change{Agent: &outside}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("update to an agent outside the crew: %v", err)
	}
}
