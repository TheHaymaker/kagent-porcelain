package mcptools

import (
	"context"
	"slices"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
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

// offerCrews lists who is in each crew.
type offerCrews map[string][]string

func (c offerCrews) Crew(ctx context.Context, id string) (library.Crew, error) {
	return library.StaticCrews{}.Crew(ctx, id)
}

func (c offerCrews) IsMember(_ context.Context, crew, person string) bool {
	return slices.Contains(c[crew], person)
}

func offerManifest(description string) []byte {
	return []byte(`{"description":"` + description + `","url":"http://rooms.crew-payments.svc.cluster.local:8080/mcp",
		"tools":[{"name":"rooms_list_bookings","description":"Lists a day's room bookings"},{"name":"rooms_find_free","description":"Finds free rooms"}]}`)
}

// The Concierge is offered what the person may use from the Library:
// published connectors and skills that are theirs, their crew's or
// everyone's, and nothing else (P5.9).
func TestLibraryOffersOnlyWhatThePersonMayUse(t *testing.T) {
	tools, s, svc := setup(t)
	ctx := context.Background()
	for _, id := range []string{"carol", "dana"} {
		_ = s.UpsertPerson(ctx, store.Person{ID: id})
	}
	lib := &library.Service{Store: s, Approvals: svc, Pusher: &library.MemoryPusher{}, GitOps: &library.MemoryGitOps{}, Audit: tools.Audit,
		Repository: "registry.example.com/library", Crews: offerCrews{"payments": {"alice", "bob"}, "finance": {"carol"}},
		PlatformGroups: []string{"approvers"}}
	svc.Decided = append(svc.Decided, lib.ApprovalDecided)
	tools.Library = lib
	reviewer := identity.Caller{ID: "dana", Groups: []string{"approvers"}}

	add := func(by, name string, kind library.Kind, scope library.Scope, scopeID string, publish bool) {
		t.Helper()
		c := identity.Caller{ID: by}
		e, err := lib.CreateEntry(ctx, c, library.EntryInput{Kind: kind, Name: name, Description: name + " entry", Scope: scope, ScopeID: scopeID})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		in := library.VersionInput{Semver: "1.0.0", Manifest: offerManifest("Reads the " + name + " system")}
		if kind == library.KindSkill {
			in = library.VersionInput{Semver: "1.0.0", Files: map[string]string{"SKILL.md": "---\nname: " + name + "\ndescription: How to do " + name + ".\n---\n# " + name + "\n"}}
		}
		v, err := lib.CreateVersion(ctx, c, e.ID, in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !publish {
			return
		}
		_, a, err := lib.SubmitForReview(ctx, c, v.ID, "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := svc.Decide(ctx, reviewer, approval.Decision{ApprovalID: a.ID, Approved: true}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	add("bob", "room-bookings", library.KindMCPServer, library.ScopeOrganisation, "", true)
	add("bob", "crm-lookup", library.KindMCPServer, library.ScopeCrew, "payments", true)
	add("alice", "my-notes", library.KindMCPServer, library.ScopePersonal, "", true)
	add("bob", "writing-minutes", library.KindSkill, library.ScopeOrganisation, "", true)
	// Not alice's to use: another crew's, someone else's own, and a draft.
	add("carol", "ledger-export", library.KindMCPServer, library.ScopeCrew, "finance", true)
	add("bob", "bobs-diary", library.KindMCPServer, library.ScopePersonal, "", true)
	add("bob", "payroll-draft", library.KindMCPServer, library.ScopeOrganisation, "", false)

	cs := connect(t, tools, runtime)
	out, isErr := call(t, cs, ToolLibraryOffers, nil)
	if isErr {
		t.Fatal(out)
	}
	got := map[string]map[string]any{}
	offers, _ := out["offers"].([]any)
	for _, o := range offers {
		m := o.(map[string]any)
		got[m["name"].(string)] = m
	}
	want := map[string]string{"room-bookings": "everyone", "crm-lookup": "your crew", "my-notes": "your own chats", "writing-minutes": "everyone"}
	if len(got) != len(want) {
		t.Fatalf("offers: %v", out)
	}
	for name, who := range want {
		if got[name] == nil || got[name]["whoMayUse"] != who {
			t.Errorf("%s: %v, want whoMayUse %q", name, got[name], who)
		}
	}
	rooms := got["room-bookings"]
	toolList, _ := rooms["tools"].([]any)
	if rooms["kind"] != "connector" || rooms["description"] != "Reads the room-bookings system" || rooms["version"] != "1.0.0" || len(toolList) != 2 {
		t.Errorf("connector offer: %v", rooms)
	}
	if got["crm-lookup"]["crewId"] != "payments" {
		t.Errorf("crew offer: %v", got["crm-lookup"])
	}
	if skill := got["writing-minutes"]; skill["kind"] != "skill" || skill["tools"] != nil {
		t.Errorf("skill offer: %v", skill)
	}
	// Connectors come before skills.
	if last := offers[len(offers)-1].(map[string]any); last["kind"] != "skill" {
		t.Errorf("order: %v", offers)
	}

	// need narrows by plain words, matching tools as well as names.
	out, _ = call(t, cs, ToolLibraryOffers, map[string]any{"need": "is a room free on Friday?"})
	if offers, _ := out["offers"].([]any); len(offers) != 3 {
		// Every connector here has a rooms_find_free tool; the skill has none.
		t.Fatalf("narrowed by a tool's words: %v", out)
	}
	out, _ = call(t, cs, ToolLibraryOffers, map[string]any{"need": "minutes of a meeting"})
	if offers, _ := out["offers"].([]any); len(offers) != 1 || offers[0].(map[string]any)["name"] != "writing-minutes" {
		t.Fatalf("narrowed: %v", out)
	}
	out, _ = call(t, cs, ToolLibraryOffers, map[string]any{"need": "payroll"})
	if offers, _ := out["offers"].([]any); len(offers) != 0 {
		t.Fatalf("a draft was offered: %v", out)
	}

	// Carol's agent sees her crew's connector and not the payments crew's.
	_ = s.WatchSession(ctx, store.WatchedSession{SessionID: "ctx-carol", Agent: "workbench/concierge", RequesterID: "carol"})
	cs = connect(t, tools, identity.Caller{ID: "runtime:ctx-carol", RuntimeSessionID: "ctx-carol", CreatorID: "carol"})
	out, _ = call(t, cs, ToolLibraryOffers, map[string]any{"need": "ledger crm notes diary"})
	offers, _ = out["offers"].([]any)
	if len(offers) != 1 || offers[0].(map[string]any)["name"] != "ledger-export" {
		t.Fatalf("carol's offers: %v", out)
	}
	// Only agent runtimes call it.
	cs = connect(t, tools, identity.Caller{ID: "alice"})
	if out, isErr := call(t, cs, ToolLibraryOffers, nil); !isErr {
		t.Fatalf("person called an agent tool: %v", out)
	}
}
