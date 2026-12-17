package mcptools

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestIntegrationSetupOfferInChat(t *testing.T) {
	tools, s, _ := setup(t)
	ctx := context.Background()
	if _, err := s.CreateCrew(ctx, store.Crew{Slug: "research", Name: "Research", Namespace: "crew-research", CreatedBy: "bob"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember, AddedBy: "bob"},
	}); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, tools, runtime)
	if names := toolNames(t, cs); slices.Contains(names, ToolIntegrationSetupOffer) {
		t.Fatalf("offered without the integrations service: %s", names)
	}

	tools.Integrations = &integration.Service{Store: s, Audit: &audit.Memory{}}
	cs = connect(t, tools, runtime)
	out, isErr := call(t, cs, ToolIntegrationSetupOffer, map[string]any{"url": "https://gitlab.com/research/census"})
	if isErr || out["setupId"] == "" || out["project"] != "research/census" || out["crew"] != "research" || out["wayIn"] != "manual" ||
		out["status"] != "offered" || out["mayStart"] != false || !strings.Contains(out["token"].(string), "developer role") ||
		!strings.Contains(out["next"].(string), "Integrations page") {
		t.Fatalf("offer: %v", out)
	}
	// Asking again shows the same run.
	again, _ := call(t, cs, ToolIntegrationSetupOffer, map[string]any{"url": "https://gitlab.com/research/census/-/issues/4", "crew": "research"})
	if again["setupId"] != out["setupId"] {
		t.Fatalf("again: %v", again)
	}
	// What GitLab isn't is refused with words the agent can pass on.
	if msg, isErr := call(t, cs, ToolIntegrationSetupOffer, map[string]any{"url": "https://gitlab.com/research"}); !isErr || msg["error"] == "" {
		t.Fatalf("a group: %v", msg)
	}
	// Someone outside the crew can't offer one for it.
	other := connect(t, tools, identity.Caller{ID: "runtime:x", RuntimeSessionID: "x", CreatorID: "mallory"})
	if msg, isErr := call(t, other, ToolIntegrationSetupOffer, map[string]any{"url": "https://gitlab.com/research/census", "crew": "research"}); !isErr {
		t.Fatalf("outsider: %v", msg)
	}
}
