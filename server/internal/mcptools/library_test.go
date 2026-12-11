package mcptools

import (
	"context"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
)

const searchSkill = "---\nname: triaging-ci\ndescription: Classify failed pipelines.\n---\n# Triaging CI\n"

func TestLibrarySearch(t *testing.T) {
	tools, s, svc := setup(t)
	ctx := context.Background()
	lib := &library.Service{Store: s, Approvals: svc, Pusher: &library.MemoryPusher{}, GitOps: &library.MemoryGitOps{}, Audit: tools.Audit,
		Repository: "registry.example.com/library", Crews: library.StaticCrews{}, PlatformGroups: []string{"approvers"}}
	svc.Decided = append(svc.Decided, lib.ApprovalDecided)
	tools.Library = lib

	alice := identity.Caller{ID: "alice"}
	published, _ := lib.CreateEntry(ctx, alice, library.EntryInput{Kind: library.KindSkill, Name: "triaging-ci", Description: "CI triage", Scope: library.ScopeOrganisation})
	v, err := lib.CreateVersion(ctx, alice, published.ID, library.VersionInput{Semver: "1.0.0", Files: map[string]string{"SKILL.md": searchSkill}})
	if err != nil {
		t.Fatal(err)
	}
	_, a, err := lib.SubmitForReview(ctx, alice, v.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Decide(ctx, identity.Caller{ID: "bob", Groups: []string{"approvers"}}, approval.Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	// Someone else's personal draft is invisible to alice's agent.
	if _, err := lib.CreateEntry(ctx, identity.Caller{ID: "bob"}, library.EntryInput{Kind: library.KindSkill, Name: "bobs-ci", Description: "CI notes", Scope: library.ScopePersonal}); err != nil {
		t.Fatal(err)
	}

	cs := connect(t, tools, runtime)
	out, isErr := call(t, cs, ToolLibrarySearch, map[string]any{"query": "ci"})
	if isErr {
		t.Fatal(out)
	}
	results, _ := out["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("results: %v", out)
	}
	hit := results[0].(map[string]any)
	if hit["name"] != "triaging-ci" || hit["version"] != "1.0.0" || hit["versionId"] != v.ID || hit["ociRef"] == "" {
		t.Fatalf("hit: %v", hit)
	}
	out, _ = call(t, cs, ToolLibrarySearch, map[string]any{"query": "ci", "includeUnpublished": true})
	if results, _ := out["results"].([]any); len(results) != 1 {
		t.Fatalf("bob's personal entry leaked: %v", out)
	}
	if out, isErr := call(t, cs, ToolLibrarySearch, map[string]any{"kind": "spaceship"}); !isErr {
		t.Fatalf("bad kind accepted: %v", out)
	}
	// Only agent runtimes call it.
	cs = connect(t, tools, identity.Caller{ID: "alice"})
	if out, isErr := call(t, cs, ToolLibrarySearch, nil); !isErr {
		t.Fatalf("person called an agent tool: %v", out)
	}
}
