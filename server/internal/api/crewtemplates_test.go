package api

import (
	"context"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate"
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
	if err != nil || len(list.Templates) != 1 || list.Templates[0].Name != "team" || list.Templates[0].Title != "Team crew" ||
		!slices.Equal(list.Templates[0].Bots, []string{"triage", "implementer", "mr-reviewer", "ci-watcher", "docs-writer"}) {
		t.Fatalf("%+v %v", list, err)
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
