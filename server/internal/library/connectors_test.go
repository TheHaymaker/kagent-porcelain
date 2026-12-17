package library

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const connectorManifest = `{"description":"Looks up CRM records","url":"http://crm-lookup.crew-payments.svc.cluster.local:8080/mcp",
	"egress":[{"origin":"https://crm.example.com","secretRef":{"name":"crm-lookup-upstream","key":"token","header":"Authorization","prefix":"Bearer "}}],
	"tools":[{"name":"records_search"},{"name":"records_get"},{"name":"records_add_note","policyClass":"data_deletion"}]}`

func (e *env) draftConnector(t *testing.T, scope Scope, scopeID string) (store.LibraryEntry, store.LibraryVersion) {
	t.Helper()
	ctx := context.Background()
	ent, err := e.lib.CreateEntry(ctx, alice, EntryInput{Kind: KindMCPServer, Name: "crm-lookup", Description: "CRM lookup", Scope: scope, ScopeID: scopeID})
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.lib.CreateVersion(ctx, alice, ent.ID, VersionInput{Semver: "0.1.0", Manifest: []byte(connectorManifest)})
	if err != nil {
		t.Fatal(err)
	}
	return ent, v
}

// Who may use a connector is its scope. Each scope is seen by the people it
// names and nobody else.
func TestAConnectorIsSeenByItsScope(t *testing.T) {
	stranger := identity.Caller{ID: "zed"}
	cases := []struct {
		scope   Scope
		scopeID string
		sees    map[string]bool
	}{
		{ScopePersonal, "", map[string]bool{"alice": true, "bob": false, "zed": false, "pat": true}},
		{ScopeCrew, "payments", map[string]bool{"alice": true, "bob": true, "zed": false, "pat": true}},
		{ScopeOrganisation, "", map[string]bool{"alice": true, "bob": true, "zed": true, "pat": true}},
	}
	for _, tc := range cases {
		t.Run(string(tc.scope), func(t *testing.T) {
			e := newEnv(t)
			ctx := context.Background()
			ent, _ := e.draftConnector(t, tc.scope, tc.scopeID)
			for _, c := range []identity.Caller{alice, bob, stranger, pat} {
				_, err := e.lib.GetEntry(ctx, c, ent.ID)
				if got := err == nil; got != tc.sees[c.ID] {
					t.Errorf("%s sees a %s connector: %v (%v), want %v", c.ID, tc.scope, got, err, tc.sees[c.ID])
				}
				list, err := e.lib.ListEntries(ctx, c, ListFilter{Kind: KindMCPServer}, store.Page{})
				if err != nil {
					t.Fatal(err)
				}
				if got := len(list) == 1; got != tc.sees[c.ID] {
					t.Errorf("%s lists a %s connector: %v, want %v", c.ID, tc.scope, got, tc.sees[c.ID])
				}
			}
		})
	}
}

// Sharing with everyone is reviewed by the platform group; a crew's or a
// person's connector by the ordinary reviewers.
func TestEveryoneNeedsThePlatformGroupsReview(t *testing.T) {
	for scope, group := range map[Scope]string{ScopePersonal: "approvers", ScopeCrew: "approvers", ScopeOrganisation: "platform"} {
		e := newEnv(t)
		scopeID := ""
		if scope == ScopeCrew {
			scopeID = "payments"
		}
		_, v := e.draftConnector(t, scope, scopeID)
		_, a, err := e.lib.SubmitForReview(context.Background(), alice, v.ID, "")
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		if !slices.Equal(a.ApproverGroups, []string{group}) {
			t.Errorf("%s connector is reviewed by %v, want %s", scope, a.ApproverGroups, group)
		}
	}
}

func TestWhoMayUseChangesOnlyBeforeReview(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ent, v := e.draftConnector(t, ScopePersonal, "")

	if _, err := e.lib.ChangeScope(ctx, bob, ent.ID, ScopeOrganisation, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob changed alice's personal connector: %v", err)
	}
	if _, err := e.lib.ChangeScope(ctx, alice, ent.ID, ScopeCrew, "elsewhere"); !errors.Is(err, ErrPermission) {
		t.Fatalf("alice shared with a crew she isn't in: %v", err)
	}
	if _, err := e.lib.ChangeScope(ctx, alice, ent.ID, ScopeCrew, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("crew scope without a crew: %v", err)
	}
	got, err := e.lib.ChangeScope(ctx, alice, ent.ID, ScopeCrew, "payments")
	if err != nil || got.Scope != string(ScopeCrew) || got.ScopeID != "payments" {
		t.Fatalf("to the crew: %v %+v", err, got.LibraryEntry)
	}
	if _, err := e.lib.GetEntry(ctx, bob, ent.ID); err != nil {
		t.Fatalf("a crew member can't see the crew's connector: %v", err)
	}
	// A crew member who isn't the owner can't change it.
	if _, err := e.lib.ChangeScope(ctx, bob, ent.ID, ScopeOrganisation, ""); !errors.Is(err, ErrPermission) {
		t.Fatalf("bob changed alice's connector: %v", err)
	}
	// A platform engineer can, and a personal entry stays its owner's.
	got, err = e.lib.ChangeScope(ctx, pat, ent.ID, ScopePersonal, "")
	if err != nil || got.ScopeID != "alice" {
		t.Fatalf("platform back to personal: %v %+v", err, got.LibraryEntry)
	}
	if !slices.Contains(e.audit.Types(), EntryScopeChanged) {
		t.Fatalf("no audit event: %v", e.audit.Types())
	}

	// Once a version is sent for review, the audience is fixed.
	if _, _, err := e.lib.SubmitForReview(ctx, alice, v.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.ChangeScope(ctx, alice, ent.ID, ScopeOrganisation, ""); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("changed after review began: %v", err)
	}

	// A name is unique per scope: moving onto a taken name is refused.
	e2 := newEnv(t)
	mine, _ := e2.draftConnector(t, ScopePersonal, "")
	if _, err := e2.lib.CreateEntry(ctx, bob, EntryInput{Kind: KindMCPServer, Name: "crm-lookup", Scope: ScopeCrew, ScopeID: "payments"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e2.lib.ChangeScope(ctx, alice, mine.ID, ScopeCrew, "payments"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("moved onto a taken name: %v", err)
	}
}

func TestToolChecksAreStoredPerTool(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ent, v := e.draftConnector(t, ScopeCrew, "payments")

	checks, err := e.lib.RecordToolChecks(ctx, alice, v.ID, []ToolCheckInput{
		{Tool: "records_search", Outcome: store.ToolCheckPassed, Summary: "  3 records  ", LatencyMS: 120},
		{Tool: "records_get", Outcome: store.ToolCheckFailed, Summary: "The CRM answered 500"},
	})
	if err != nil || len(checks) != 2 {
		t.Fatalf("record: %v %+v", err, checks)
	}
	// By tool name; trimmed; who and when recorded.
	if checks[0].Tool != "records_get" || checks[1].Tool != "records_search" || checks[1].Summary != "3 records" ||
		checks[1].LatencyMS != 120 || checks[1].CheckedBy != "alice" || checks[1].CheckedAt.IsZero() {
		t.Fatalf("stored: %+v", checks)
	}

	// A later call replaces that tool's result and leaves the others.
	checks, err = e.lib.RecordToolChecks(ctx, alice, v.ID, []ToolCheckInput{{Tool: "records_get", Outcome: store.ToolCheckPassed, Summary: "1 record"}})
	if err != nil || len(checks) != 2 || checks[0].Outcome != store.ToolCheckPassed || checks[1].Summary != "3 records" {
		t.Fatalf("replace: %v %+v", err, checks)
	}

	// The listing carries them, per version, and names the unchecked tool by its absence.
	got, err := e.lib.GetEntry(ctx, bob, ent.ID)
	if err != nil || len(got.Checks[v.ID]) != 2 {
		t.Fatalf("listing: %v %+v", err, got.Checks)
	}
	v2, err := e.lib.CreateVersion(ctx, alice, ent.ID, VersionInput{Semver: "0.2.0", Manifest: []byte(connectorManifest)})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := e.lib.GetEntry(ctx, alice, ent.ID); len(got.Checks[v2.ID]) != 0 || len(got.Checks[v.ID]) != 2 {
		t.Fatalf("a new version starts unchecked: %+v", got.Checks)
	}

	// The audit record counts outcomes and never quotes a summary.
	for _, ev := range e.audit.Events {
		if ev.Type == ToolsChecked && (strings.Contains(ev.Summary, "records") && strings.Contains(ev.Summary, "3 records") || ev.Detail["summary"] != nil) {
			t.Fatalf("audit quotes a result: %+v", ev)
		}
	}
	if !slices.Contains(e.audit.Types(), ToolsChecked) {
		t.Fatalf("no audit event: %v", e.audit.Types())
	}
}

func TestToolChecksAreRefused(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, v := e.draftConnector(t, ScopeCrew, "payments")
	ok := ToolCheckInput{Tool: "records_search", Outcome: store.ToolCheckPassed}
	for name, tc := range map[string]struct {
		by   identity.Caller
		in   []ToolCheckInput
		want error
	}{
		"a crew member who isn't the owner": {bob, []ToolCheckInput{ok}, ErrPermission},
		"someone outside the crew":          {identity.Caller{ID: "zed"}, []ToolCheckInput{ok}, ErrNotFound},
		"no checks":                         {alice, nil, ErrInvalid},
		"a tool the version doesn't list":   {alice, []ToolCheckInput{{Tool: "records_delete", Outcome: store.ToolCheckPassed}}, ErrInvalid},
		"the same tool twice":               {alice, []ToolCheckInput{ok, ok}, ErrInvalid},
		"an unknown outcome":                {alice, []ToolCheckInput{{Tool: "records_search", Outcome: "fine"}}, ErrInvalid},
		"a summary of several lines":        {alice, []ToolCheckInput{{Tool: "records_search", Outcome: store.ToolCheckPassed, Summary: "a\nb"}}, ErrInvalid},
		"a very long summary":               {alice, []ToolCheckInput{{Tool: "records_search", Outcome: store.ToolCheckPassed, Summary: strings.Repeat("x", 301)}}, ErrInvalid},
		"a negative latency":                {alice, []ToolCheckInput{{Tool: "records_search", Outcome: store.ToolCheckPassed, LatencyMS: -1}}, ErrInvalid},
	} {
		if _, err := e.lib.RecordToolChecks(ctx, tc.by, v.ID, tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	// One bad check stores none of them.
	if _, err := e.lib.RecordToolChecks(ctx, alice, v.ID, []ToolCheckInput{ok, {Tool: "nope", Outcome: store.ToolCheckPassed}}); err == nil {
		t.Fatal("accepted a bad batch")
	}
	if all, _ := e.store.LibraryToolChecks(ctx, []string{v.ID}); len(all[v.ID]) != 0 {
		t.Fatalf("half a batch was stored: %+v", all)
	}
	// Only a connector has tools.
	_, skill := e.draftSkill(t, ScopePersonal, "")
	if _, err := e.lib.RecordToolChecks(ctx, alice, skill.ID, []ToolCheckInput{ok}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("checked a skill's tools: %v", err)
	}
	// A platform engineer may record for the owner.
	if _, err := e.lib.RecordToolChecks(ctx, pat, v.ID, []ToolCheckInput{ok}); err != nil {
		t.Fatalf("platform: %v", err)
	}
}

// The listing says whether the crew has stored the secret a connector needs,
// and asks for a reconnect when the other system refused it. It never has
// the value.
func TestTheListingShowsTheCrewSecretsState(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	crew, err := e.store.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.lib.Crews = crewSet{crew.ID: {"alice", "bob"}}
	ent, v := e.draftConnector(t, ScopeCrew, crew.ID)
	secret := func() ConnectorSecret {
		t.Helper()
		got, err := e.lib.GetEntry(ctx, bob, ent.ID)
		if err != nil || len(got.Secrets[v.ID]) != 1 {
			t.Fatalf("listing: %v %+v", err, got.Secrets)
		}
		return got.Secrets[v.ID][0]
	}

	s := secret()
	if s.Name != "crm-lookup-upstream" || s.Origin != "https://crm.example.com" || s.CrewID != crew.ID || s.Stored || s.NeedsReconnect {
		t.Fatalf("before it is stored: %+v", s)
	}
	stored, err := e.store.CreateCrewSecret(ctx, store.CrewSecret{CrewID: crew.ID, Name: "crm-lookup-upstream", Sealed: []byte("sealed"), CreatedBy: "bob", SetBy: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	if s = secret(); !s.Stored || s.SetBy != "bob" || s.SetAt.IsZero() || s.NeedsReconnect {
		t.Fatalf("stored: %+v", s)
	}

	// The CRM refuses the secret: the listing asks for a reconnect.
	if _, err := e.lib.RecordToolChecks(ctx, alice, v.ID, []ToolCheckInput{{Tool: "records_search", Outcome: store.ToolCheckSecretRejected, Summary: "The CRM answered 401"}}); err != nil {
		t.Fatal(err)
	}
	if s = secret(); !s.NeedsReconnect {
		t.Fatalf("after a refusal: %+v", s)
	}
	// Replacing the secret clears it, until a check is refused again.
	if _, err := e.store.ReplaceCrewSecret(ctx, stored.ID, []byte("sealed again"), "", "", "alice"); err != nil {
		t.Fatal(err)
	}
	if s = secret(); s.NeedsReconnect || s.SetBy != "alice" {
		t.Fatalf("after replacing: %+v", s)
	}

	// A personal connector has no crew store to look in.
	e.lib.Crews = crewSet{crew.ID: {"alice", "bob"}}
	mine, err := e.lib.CreateEntry(ctx, alice, EntryInput{Kind: KindMCPServer, Name: "crm-mine", Scope: ScopePersonal})
	if err != nil {
		t.Fatal(err)
	}
	mv, err := e.lib.CreateVersion(ctx, alice, mine.ID, VersionInput{Semver: "0.1.0", Manifest: []byte(connectorManifest)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.lib.GetEntry(ctx, alice, mine.ID)
	if err != nil || len(got.Secrets[mv.ID]) != 1 || got.Secrets[mv.ID][0].CrewID != "" || got.Secrets[mv.ID][0].Stored {
		t.Fatalf("personal: %v %+v", err, got.Secrets)
	}
}
