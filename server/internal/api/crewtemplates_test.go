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
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A platform engineer makes a team's crew from the Team crew template in
// one step: the crew, provisioned, with the template's five bots turned on
// at most at the crew's ceiling and the tools they need granted (P1.25).
func TestCreateCrewFromTeamTemplate(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	*w.as = aliceR
	list, err := w.srv.ListCrewTemplates(ctx, &wb.ListCrewTemplatesRequest{})
	if err != nil || len(list.Templates) != 3 || list.Templates[0].Name != "team" || list.Templates[0].Title != "Team crew" ||
		!slices.Equal(list.Templates[0].Bots, []string{"triage", "implementer", "mr-reviewer", "ci-watcher", "docs-writer"}) {
		t.Fatalf("%+v %v", list, err)
	}
	if f := list.Templates[1]; f.Name != "factory" || f.Title != "Software factory" || f.DefaultBot != "triage" ||
		!slices.Equal(f.Bots, []string{"triage", "implementer", "docs-writer", "mr-reviewer", "ci-watcher", "dependency-maintainer"}) ||
		!slices.Equal(f.IfAlertSource, []string{"oncall-investigator"}) {
		t.Fatalf("%+v", f)
	}
	if _, err := w.srv.CreateCrew(ctx, &wb.CreateCrewRequest{Slug: "payments", Name: "Payments", Template: "team"}); code(err) != codes.PermissionDenied {
		t.Fatalf("a requester creates crews: %v", err)
	}

	*w.as = pat
	if _, err := w.srv.CreateCrew(ctx, &wb.CreateCrewRequest{Slug: "payments", Name: "Payments", Template: "nope"}); code(err) != codes.InvalidArgument {
		t.Fatalf("unknown template: %v", err)
	}
	if _, err := w.s.GetCrewBySlug(ctx, "payments"); err == nil {
		t.Fatal("an unknown template made a crew")
	}
	res, err := w.srv.CreateCrew(ctx, &wb.CreateCrewRequest{Slug: "payments", Name: "Payments", Template: "team",
		Members: []*wb.CrewMember{{Kind: wb.CrewMemberKind_CREW_MEMBER_KIND_GROUP, Subject: "payments-eng", Role: wb.CrewRole_CREW_ROLE_MEMBER}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Crew.Slug != "payments" || res.Crew.ProvisionState != wb.CrewProvisionState_CREW_PROVISION_STATE_READY ||
		!slices.Equal(res.Bots, []string{"triage", "implementer", "mr-reviewer", "ci-watcher", "docs-writer"}) {
		t.Fatalf("%+v", res)
	}
	bots, _ := w.s.ListBots(ctx, store.BotFilter{CrewID: res.Crew.Id}, store.Page{Size: 20})
	for _, b := range bots {
		if b.Status != store.BotActive || b.OwnerID != "pat" || store.AutonomyRank(b.Autonomy) > store.AutonomyRank(store.AutonomyDraft) {
			t.Errorf("%s: %s %s %s", b.Name, b.Status, b.OwnerID, b.Autonomy)
		}
		if b.Name == "docs-writer" && b.Autonomy != store.AutonomySuggest {
			t.Errorf("docs writer at %s", b.Autonomy)
		}
		for _, g := range b.ToolGrants {
			for _, tool := range g.Tools {
				if ok, _ := w.crews.Allowed(ctx, res.Crew.Id, g.Server, tool); !ok {
					t.Errorf("%s: %s/%s not granted", b.Name, g.Server, tool)
				}
			}
		}
	}
	if len(bots) != 5 {
		t.Fatalf("%d bots", len(bots))
	}
	if members, _ := w.s.CrewMembers(ctx, res.Crew.Id); len(members) != 2 {
		t.Fatalf("members %+v", members)
	}
	if !slices.Contains(w.rec.Types(), autocreate.EventFromTemplate) {
		t.Fatal("not audited")
	}
}

// The Software factory preset applied to a crew that exists (P5.6): its
// missing bots are made at the dial defaults (draft for code-changing
// bots, suggest for the Docs writer), with their tools granted; Triage
// becomes the GitLab integration's default; the crew's own bot is kept;
// the On-call investigator comes only with an alert source; applying it
// twice changes nothing.
func TestApplySoftwareFactoryPreset(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	pa := crew.Actor{ID: "pat", Groups: pat.Groups, Platform: true}
	apps := w.apps
	d, _ := bot.Template("implementer")
	d.Spec.Goal = "Implement our way."
	var grants []store.CrewToolGrant
	for _, g := range d.Spec.ToolGrants {
		grants = append(grants, store.CrewToolGrant{Server: g.Server, Tool: "*"})
	}
	if _, err := w.crews.SetGrants(ctx, pa, apps.ID, grants); err != nil {
		t.Fatal(err)
	}
	if _, err := w.srv.Bots.Create(ctx, bot.Person{ID: "bob"}, apps.ID, d); err != nil {
		t.Fatal(err)
	}
	gitlab, err := w.s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "Sample", BaseURL: "https://gitlab.example",
		Target: "g/sample", CrewID: apps.ID, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	jira, err := w.s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationJira, Name: "Jira", BaseURL: "https://jira.example",
		Target: "OPS", CrewID: apps.ID, DefaultBot: "implementer", CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}

	*w.as = bobM
	if _, err := w.srv.ApplyCrewTemplate(ctx, &wb.ApplyCrewTemplateRequest{CrewId: apps.ID, Template: "factory"}); code(err) != codes.PermissionDenied {
		t.Fatalf("a maintainer applies: %v", err)
	}
	*w.as = pat
	if _, err := w.srv.ApplyCrewTemplate(ctx, &wb.ApplyCrewTemplateRequest{CrewId: apps.ID, Template: "nope"}); code(err) != codes.InvalidArgument {
		t.Fatalf("unknown template: %v", err)
	}
	res, err := w.srv.ApplyCrewTemplate(ctx, &wb.ApplyCrewTemplateRequest{CrewId: apps.ID, Template: "factory"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Bots, []string{"triage", "docs-writer", "mr-reviewer", "ci-watcher", "dependency-maintainer"}) ||
		!slices.Equal(res.Integrations, []string{"Sample"}) {
		t.Fatalf("%+v", res)
	}
	level := map[string]string{}
	bots, _ := w.s.ListBots(ctx, store.BotFilter{CrewID: apps.ID}, store.Page{Size: 20})
	for _, b := range bots {
		level[b.Name] = b.Autonomy
		for _, g := range b.ToolGrants {
			for _, tool := range g.Tools {
				if ok, _ := w.crews.Allowed(ctx, apps.ID, g.Server, tool); !ok {
					t.Errorf("%s: %s/%s not granted", b.Name, g.Server, tool)
				}
			}
		}
		if b.Name == "implementer" && (b.Goal != "Implement our way." || b.OwnerID != "bob" || b.Status != store.BotDraft) {
			t.Errorf("the crew's own implementer changed: %+v", b)
		}
	}
	// The factory's maintainer is the crew's own (P1.22): draft, with the
	// tools to open a draft merge request on the crew's linked repositories.
	if level["docs-writer"] != store.AutonomySuggest || level["ci-watcher"] != store.AutonomyDraft || level["dependency-maintainer"] != store.AutonomyDraft {
		t.Fatalf("dial %v", level)
	}
	for _, b := range bots {
		if b.Name != "dependency-maintainer" {
			continue
		}
		drafts := slices.ContainsFunc(b.ToolGrants, func(g store.ToolGrant) bool {
			return g.Server == "gitlab-mcp" && slices.Contains(g.Tools, "gitlab_create_branch") && slices.Contains(g.Tools, "gitlab_commit_files") &&
				slices.Contains(g.Tools, "gitlab_create_draft_merge_request")
		})
		if !drafts || !strings.Contains(b.Goal, autocreate.LinkedReposNote) || strings.Contains(b.Goal, autocreate.ReportOnlyNote) {
			t.Errorf("the factory's maintainer: %v %q", b.ToolGrants, b.Goal)
		}
	}
	if got, _ := w.s.GetIntegration(ctx, gitlab.ID); got.DefaultBot != "triage" {
		t.Fatalf("gitlab default %q", got.DefaultBot)
	}
	if got, _ := w.s.GetIntegration(ctx, jira.ID); got.DefaultBot != "implementer" {
		t.Fatalf("jira's own default changed to %q", got.DefaultBot)
	}

	// Twice: nothing changes, and nothing is audited.
	events := len(w.rec.Events)
	again, err := w.srv.ApplyCrewTemplate(ctx, &wb.ApplyCrewTemplateRequest{CrewId: apps.ID, Template: "factory"})
	if err != nil || len(again.Bots) != 0 || len(again.Integrations) != 0 || len(again.Skipped) != 0 || len(w.rec.Events) != events {
		t.Fatalf("applied twice: %+v %v, %d new events", again, err, len(w.rec.Events)-events)
	}
	if after, _ := w.s.ListBots(ctx, store.BotFilter{CrewID: apps.ID}, store.Page{Size: 20}); len(after) != len(bots) {
		t.Fatalf("%d bots, then %d", len(bots), len(after))
	}

	// An alert source brings the On-call investigator.
	if _, err := w.s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGrafana, Name: "Alerts", CrewID: apps.ID, CreatedBy: "pat"}); err != nil {
		t.Fatal(err)
	}
	res, err = w.srv.ApplyCrewTemplate(ctx, &wb.ApplyCrewTemplateRequest{CrewId: apps.ID, Template: "factory"})
	if err != nil || !slices.Equal(res.Bots, []string{"oncall-investigator"}) {
		t.Fatalf("%+v %v", res, err)
	}
}

// The Maker workspace preset (P5.6) is what every signed-in person's "My
// work" crew gets: the Concierge and the Analyst. Applied to a crew that
// exists it adds them, turned on, with the tools they need, at suggest;
// applying it twice changes nothing and audits nothing.
func TestApplyMakerWorkspacePreset(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	d, _ := autocreate.LoadDefaults()
	preset, ok := d.Template("maker")
	if !ok || preset.Title != "Maker workspace" || d.MyWork == nil || d.MyWork.Preset != "maker" {
		t.Fatalf("%+v %+v", preset, d.MyWork)
	}
	*w.as = pat
	list, err := w.srv.ListCrewTemplates(ctx, &wb.ListCrewTemplatesRequest{})
	if err != nil || !slices.ContainsFunc(list.Templates, func(t *wb.CrewTemplate) bool { return t.Name == "maker" && t.Title == "Maker workspace" }) {
		t.Fatalf("not offered: %v", err)
	}
	apps := w.apps
	res, err := w.srv.ApplyCrewTemplate(ctx, &wb.ApplyCrewTemplateRequest{CrewId: apps.ID, Template: "maker"})
	if err != nil || !slices.Equal(res.Bots, []string{"concierge", "analyst"}) || len(res.Skipped) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	bots, _ := w.s.ListBots(ctx, store.BotFilter{CrewID: apps.ID}, store.Page{Size: 20})
	for _, b := range bots {
		if b.Status != store.BotActive || b.Autonomy != store.AutonomySuggest {
			t.Errorf("%s: %s at %s", b.Name, b.Status, b.Autonomy)
		}
		for _, g := range b.ToolGrants {
			for _, tool := range g.Tools {
				if ok, _ := w.crews.Allowed(ctx, apps.ID, g.Server, tool); !ok {
					t.Errorf("%s: %s/%s not granted", b.Name, g.Server, tool)
				}
			}
		}
	}
	events := len(w.rec.Events)
	again, err := w.srv.ApplyCrewTemplate(ctx, &wb.ApplyCrewTemplateRequest{CrewId: apps.ID, Template: "maker"})
	if err != nil || len(again.Bots) != 0 || len(again.Skipped) != 0 || len(w.rec.Events) != events {
		t.Fatalf("applied twice: %+v %v, %d new events", again, err, len(w.rec.Events)-events)
	}

	// A My work crew has the preset's bots, so applying it there changes nothing.
	mine, err := w.srv.Missing.MyWork(ctx, store.Person{ID: "maya"})
	if err != nil || !slices.Equal(mine.Bots, []string{"concierge", "analyst"}) {
		t.Fatalf("%+v %v", mine, err)
	}
	events = len(w.rec.Events)
	if again, err := w.srv.ApplyCrewTemplate(ctx, &wb.ApplyCrewTemplateRequest{CrewId: mine.Crew.ID, Template: "maker"}); err != nil || len(again.Bots) != 0 || len(w.rec.Events) != events {
		t.Fatalf("on My work: %+v %v", again, err)
	}
}
