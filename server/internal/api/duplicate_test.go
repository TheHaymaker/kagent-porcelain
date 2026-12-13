package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Duplicating a crew copies its bots (autonomy, caps, on/off state), tool
// grants, autonomy ceiling, budget, its integrations' routing settings and,
// when asked, its members; it copies no secret, key, credential, webhook or
// history, provisions the copy like a new crew, and lists the routing rules
// in Git that name the source (P1.27).
func TestDuplicateCrew(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	pa := crew.Actor{ID: "pat", Groups: pat.Groups, Platform: true}
	src := w.apps

	// The source crew: provisioned, with grants, a ceiling, a budget, bots
	// in each state, an integration with a credential, and history.
	if _, _, err := w.crews.Provision(ctx, pa, src.ID); err != nil {
		t.Fatal(err)
	}
	var grants []store.CrewToolGrant
	for _, name := range []string{"implementer", "mr-reviewer", "docs-writer", "triage"} {
		d, _ := bot.Template(name)
		for _, g := range d.Spec.ToolGrants {
			if cg := (store.CrewToolGrant{Server: g.Server, Tool: "*"}); !slices.Contains(grants, cg) {
				grants = append(grants, cg)
			}
		}
	}
	if _, err := w.crews.SetGrants(ctx, pa, src.ID, grants); err != nil {
		t.Fatal(err)
	}
	if _, err := w.crews.SetCeiling(ctx, pa, src.ID, crew.Ceiling{MaxAutonomy: store.AutonomyReady, DeniedTools: []string{"bigquery_drop_table"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.crews.SetBudget(ctx, pa, src.ID, 4500); err != nil {
		t.Fatal(err)
	}
	person := bot.Person{ID: "pat", Platform: true}
	made := map[string]store.Bot{}
	for _, c := range []struct{ name, autonomy, status string }{
		{"implementer", store.AutonomyReady, store.BotActive},
		{"mr-reviewer", "", store.BotActive},
		{"docs-writer", store.AutonomySuggest, store.BotPaused},
		{"triage", "", store.BotDraft},
	} {
		d, _ := bot.Template(c.name)
		if c.autonomy != "" {
			d.Spec.Autonomy = c.autonomy
		}
		if c.name == "mr-reviewer" {
			d.Spec.MaxRunsPerMergeRequest = 3
		}
		b, err := w.srv.Bots.Create(ctx, person, src.ID, d)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.status != store.BotDraft {
			if b, err = w.srv.Bots.SetStatus(ctx, person, b.ID, store.BotActive, "test"); err != nil {
				t.Fatal(err)
			}
		}
		if c.status == store.BotPaused {
			if b, err = w.srv.Bots.SetStatus(ctx, person, b.ID, store.BotPaused, "test"); err != nil {
				t.Fatal(err)
			}
		}
		made[c.name] = b
	}
	if _, err := w.srv.Bots.SetStatus(ctx, person, made["triage"].ID, store.BotRetired, "test"); err != nil {
		t.Fatal(err)
	}
	ig, err := w.s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "Sample", URL: "https://gitlab.example/g/sample",
		BaseURL: "https://gitlab.example", Target: "g/sample", CrewID: src.ID, DefaultBot: "mr-reviewer", Credential: []byte("sealed"),
		CredentialHint: "…abcd", WebhookMode: store.WebhookAutomatic, ExternalHookID: "hook-7", Enabled: true,
		Status: store.IntegrationConnected, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	ig.HandoffComments, ig.LabelFilter = false, []string{"bot", "infra"}
	if _, err := w.s.UpdateIntegration(ctx, ig); err != nil {
		t.Fatal(err)
	}
	w.arrive(t, ingest.KindMergeRequest, "opened", "m1")
	if _, err := w.s.ShareCrewSession(ctx, store.CrewSession{CrewID: src.ID, SessionID: "s1", Agent: "crew-apps/implementer", CreatorID: "bob", AddedBy: "bob"}); err != nil {
		t.Fatal(err)
	}

	// Only platform engineers duplicate, as only they create crews.
	*w.as = bobM
	if _, err := w.srv.DuplicateCrew(ctx, &wb.DuplicateCrewRequest{Id: src.ID, Slug: "apps-two", Name: "Apps two"}); code(err) != codes.PermissionDenied {
		t.Fatalf("a maintainer duplicates: %v", err)
	}
	*w.as = pat
	if _, err := w.srv.DuplicateCrew(ctx, &wb.DuplicateCrewRequest{Id: src.ID, Slug: "apps", Name: "Apps"}); code(err) != codes.AlreadyExists {
		t.Fatalf("a taken slug: %v", err)
	}
	if _, err := w.srv.DuplicateCrew(ctx, &wb.DuplicateCrewRequest{Id: src.ID, Slug: "Not A Slug", Name: "x"}); code(err) != codes.InvalidArgument {
		t.Fatalf("a bad slug: %v", err)
	}

	res, err := w.srv.DuplicateCrew(ctx, &wb.DuplicateCrewRequest{Id: src.ID, Slug: "apps-two", Name: "Apps two", IncludeMembers: true})
	if err != nil {
		t.Fatal(err)
	}
	cp := res.Crew
	if cp.Slug != "apps-two" || cp.Name != "Apps two" || cp.Namespace != "crew-apps-two" || cp.Id == src.ID {
		t.Fatalf("%+v", cp)
	}

	// Provisioned like a new crew, with its own key and credentials.
	if cp.ProvisionState != wb.CrewProvisionState_CREW_PROVISION_STATE_READY || cp.LitellmKeyRef == "" || !strings.Contains(cp.LitellmKeyRef, "crew-apps-two") {
		t.Fatalf("not provisioned on its own key: %+v", cp)
	}
	if !slices.Contains(w.creds.allowed, "crew-apps-two") {
		t.Fatalf("no crew credentials: %v", w.creds.allowed)
	}
	// Budget, grants, ceiling.
	if cp.MonthlyBudgetCents != 4500 {
		t.Fatalf("budget %d", cp.MonthlyBudgetCents)
	}
	gotGrants, _ := w.s.CrewToolGrants(ctx, cp.Id)
	if len(gotGrants) != len(grants) {
		t.Fatalf("grants %v, want %v", gotGrants, grants)
	}
	ceil, err := w.crews.GetCeiling(ctx, pa, cp.Id)
	if err != nil || ceil.Ceiling.MaxAutonomy != store.AutonomyReady || !slices.Equal(ceil.Ceiling.DeniedTools, []string{"bigquery_drop_table"}) {
		t.Fatalf("ceiling %+v %v", ceil.Ceiling, err)
	}
	// Members, and the person duplicating maintains the copy.
	members, _ := w.s.CrewMembers(ctx, cp.Id)
	role := map[string]string{}
	for _, m := range members {
		role[m.Subject] = m.Role
	}
	if role["bob"] != store.CrewRoleMaint || role["alice"] != store.CrewRoleMember || role["pat"] != store.CrewRoleMaint {
		t.Fatalf("members %v", role)
	}

	// Bots: every live one, in its state, at its autonomy and caps, in the
	// copy's namespace and owned by the person duplicating; not the retired one.
	if !slices.Equal(res.Bots, []string{"docs-writer", "implementer", "mr-reviewer"}) {
		t.Fatalf("bots %v", res.Bots)
	}
	copies, _ := w.s.ListBots(ctx, store.BotFilter{CrewID: cp.Id}, store.Page{Size: 50})
	for _, b := range copies {
		orig := made[b.Name]
		if b.Autonomy != orig.Autonomy || b.MaxRunsPerMergeRequest != orig.MaxRunsPerMergeRequest || b.Goal != orig.Goal ||
			b.Model != orig.Model || len(b.ToolGrants) != len(orig.ToolGrants) {
			t.Errorf("%s: %+v, want %+v", b.Name, b, orig)
		}
		if b.AgentRef != "crew-apps-two/"+strings.TrimPrefix(orig.AgentRef, "crew-apps/") || b.OwnerID != "pat" || b.LastRunAt != nil {
			t.Errorf("%s: agent %s owner %s", b.Name, b.AgentRef, b.OwnerID)
		}
	}
	state := map[string]string{}
	for _, b := range copies {
		state[b.Name] = b.Status
	}
	if state["implementer"] != store.BotActive || state["mr-reviewer"] != store.BotActive || state["docs-writer"] != store.BotPaused || len(copies) != 3 {
		t.Fatalf("states %v", state)
	}
	if b := copies[slices.IndexFunc(copies, func(b store.Bot) bool { return b.Name == "mr-reviewer" })]; b.MaxRunsPerMergeRequest != 3 {
		t.Fatalf("cap %d", b.MaxRunsPerMergeRequest)
	}

	// The integration's routing settings, without its credential or webhook.
	igs, _ := w.s.ListIntegrations(ctx, store.IntegrationFilter{CrewID: cp.Id}, store.Page{Size: 10})
	if len(igs) != 1 || !slices.Equal(res.Integrations, []string{"Sample"}) {
		t.Fatalf("integrations %+v", igs)
	}
	c := igs[0]
	if c.ID == ig.ID || c.Target != "g/sample" || c.DefaultBot != "mr-reviewer" || c.HandoffComments || !slices.Equal(c.LabelFilter, []string{"bot", "infra"}) {
		t.Fatalf("settings %+v", c)
	}
	if c.Credential != nil || c.CredentialHint != "" || c.ExternalHookID != "" || c.WebhookMode != store.WebhookManual || c.Enabled ||
		c.Status != store.IntegrationWaiting || c.StatusDetail != autocreate.CopiedIntegrationDetail || !c.LastDeliveryAt.IsZero() {
		t.Fatalf("carries a secret or state: %+v", c)
	}

	// No history: work items, shared sessions, runs.
	if items, _ := w.s.ListWorkItems(ctx, store.WorkItemFilter{CrewID: cp.Id}, store.Page{Size: 10}); len(items) != 0 {
		t.Fatalf("work items %v", items)
	}
	if sessions, _ := w.s.CrewSessions(ctx, cp.Id, store.Page{Size: 10}); len(sessions) != 0 {
		t.Fatalf("sessions %v", sessions)
	}
	for _, b := range copies {
		if runs, _ := w.s.ListBotRuns(ctx, b.ID, store.Page{Size: 10}); len(runs) != 0 {
			t.Fatalf("%s runs %v", b.Name, runs)
		}
	}

	// Rules in Git that name the source are reported, not copied.
	joined := strings.Join(res.NotCopied, "\n")
	if !strings.Contains(joined, "rule merge-requests sends work to crew apps") || !strings.Contains(joined, "rule odd") ||
		!strings.Contains(joined, "deploy/routing/rules.yaml") {
		t.Fatalf("not copied %v", res.NotCopied)
	}

	// Audited with its source.
	found := false
	for _, e := range w.rec.Events {
		if e.Type == autocreate.EventDuplicated && e.Detail["sourceCrewId"] == src.ID && e.Detail["crewId"] == cp.Id {
			found = true
		}
	}
	if !found {
		t.Fatal("not audited")
	}

	// Without members, the person duplicating is the copy's only member.
	res, err = w.srv.DuplicateCrew(ctx, &wb.DuplicateCrewRequest{Id: src.ID, Slug: "apps-three", Name: "Apps three"})
	if err != nil {
		t.Fatal(err)
	}
	if members, _ := w.s.CrewMembers(ctx, res.Crew.Id); len(members) != 1 || members[0].Subject != "pat" {
		t.Fatalf("members %+v", members)
	}
}
