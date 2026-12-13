package api

import (
	"context"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A linked app is its crew's, with one named contact (ADR 0021 decision 9),
// and Workbench never deploys it (decision 10).
func TestLinkedAppsOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	srv.Crews = &crew.Service{Store: s, Audit: &audit.Memory{}}
	srv.Work = &ledger.Conductor{Store: s, Sessions: &workSessions{}, Audit: &audit.Memory{}}
	srv.Integrations = &integration.Service{Store: s, Audit: srv.Audit, PublicURL: "https://wb.example.com",
		IntegrationKey: []byte("an-integration-key-of-at-least-32-bytes")}
	for _, id := range []string{"mia", "dev", "cara", "mallory", "pat"} {
		_ = s.UpsertPerson(ctx, store.Person{ID: id})
	}
	person := func(id, role string) store.CrewMember {
		return store.CrewMember{Kind: "person", Subject: id, Role: role, AddedBy: "pat"}
	}
	e2e, err := s.CreateCrew(ctx, store.Crew{Slug: "e2e", Name: "E2E", Namespace: "crew-e2e", CreatedBy: "pat"},
		[]store.CrewMember{person("mia", store.CrewRoleMaint), person("dev", store.CrewRoleMember), person("cara", store.CrewRoleMember)})
	if err != nil {
		t.Fatal(err)
	}
	other, _ := s.CreateCrew(ctx, store.Crew{Slug: "other", Name: "Other", Namespace: "crew-other", CreatedBy: "pat"},
		[]store.CrewMember{person("mallory", store.CrewRoleMaint)})
	gl, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", URL: "https://gitlab.com/acme/workbench-sample",
		BaseURL: "https://gitlab.com", Target: "acme/workbench-sample", CrewID: e2e.ID, Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	for i, title := range []string{"Flaky login", "Slow page"} {
		if _, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "issue", DedupeKey: "gitlab:" + string(rune('a'+i)), Title: title,
			IntegrationID: gl.ID, CrewID: e2e.ID}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if MethodPolicies()["/workbench.v1.AppService/LinkApp"] != auth.AccessCreate {
		t.Fatal("LinkApp access mode")
	}
	link := &wb.LinkAppRequest{IntegrationId: gl.ID, ContactId: "cara", Description: "The sample project"}

	// Who may link: the crew's maintainers and platform engineers.
	*as = identity.Caller{ID: "mallory"}
	if _, err := srv.LinkApp(ctx, link); code(err) != codes.NotFound {
		t.Fatalf("another crew's maintainer must not learn of the integration: %v", err)
	}
	*as = identity.Caller{ID: "dev"}
	if _, err := srv.LinkApp(ctx, link); code(err) != codes.PermissionDenied {
		t.Fatalf("a member who is not a maintainer: %v", err)
	}
	*as = identity.Caller{ID: "mia"}
	if _, err := srv.LinkApp(ctx, &wb.LinkAppRequest{IntegrationId: gl.ID, ContactId: "mallory"}); code(err) != codes.InvalidArgument {
		t.Fatalf("the contact must be in the crew: %v", err)
	}
	if _, err := srv.LinkApp(ctx, &wb.LinkAppRequest{}); code(err) != codes.InvalidArgument {
		t.Fatalf("no integration: %v", err)
	}
	linked, err := srv.LinkApp(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	app := linked.App
	if app.Name != "workbench-sample" || app.Origin != wb.AppOrigin_APP_ORIGIN_LINKED || app.CrewId != e2e.ID || app.CrewName != "E2E" ||
		app.Owner.GetId() != "cara" || app.Status != wb.AppStatus_APP_STATUS_LIVE || app.WorkItemCount != 2 || !app.CanManage ||
		app.RepositoryUrl != "https://gitlab.com/acme/workbench-sample" {
		t.Fatalf("linked app: %+v", app)
	}
	if _, err := srv.LinkApp(ctx, link); code(err) != codes.FailedPrecondition {
		t.Fatalf("linking twice: %v", err)
	}
	if got, _ := srv.GetIntegration(ctx, &wb.GetIntegrationRequest{Id: gl.ID}); got.GetIntegration().GetAppId() != app.Id {
		t.Fatalf("the integration names its app: %+v", got)
	}
	// The app keeps its crew: its integration cannot move to another.
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	if _, err := srv.UpdateIntegration(ctx, &wb.UpdateIntegrationRequest{Id: gl.ID, CrewId: other.ID, UpdateMask: []string{"crew_id"}}); code(err) != codes.InvalidArgument {
		t.Fatalf("moving a linked integration to another crew: %v", err)
	}

	// Made: "mine" holds a member's crew apps; can_manage is the
	// maintainers' and the contact's.
	manage := map[string]bool{}
	for _, id := range []string{"mia", "dev", "cara", "mallory"} {
		*as = identity.Caller{ID: id}
		mine, err := srv.ListApps(ctx, &wb.ListAppsRequest{Mine: true})
		if err != nil {
			t.Fatal(err)
		}
		if want := id != "mallory"; (len(mine.Apps) == 1) != want {
			t.Fatalf("%s's apps: %d", id, len(mine.Apps))
		}
		got, _ := srv.GetApp(ctx, &wb.GetAppRequest{Id: app.Id})
		manage[id] = got.GetApp().GetCanManage()
	}
	if !manage["mia"] || manage["dev"] || !manage["cara"] || manage["mallory"] {
		t.Fatalf("can_manage: %v", manage)
	}

	// Changing it: maintainers and the contact, not other members or strangers.
	for id, want := range map[string]codes.Code{"dev": codes.PermissionDenied, "mallory": codes.PermissionDenied, "cara": codes.OK, "mia": codes.OK} {
		*as = identity.Caller{ID: id}
		if _, err := srv.UpdateApp(ctx, &wb.UpdateAppRequest{Id: app.Id, Description: "by " + id}); code(err) != want {
			t.Fatalf("%s updating: %v", id, err)
		}
	}
	// No deploys, whoever asks.
	for _, c := range []identity.Caller{{ID: "mia"}, {ID: "cara"}, {ID: "pat", Groups: []string{"platform"}}} {
		*as = c
		if _, err := srv.RequestPromotion(ctx, &wb.RequestPromotionRequest{AppId: app.Id}); code(err) != codes.FailedPrecondition {
			t.Fatalf("%s promoting a linked app: %v", c.ID, err)
		}
	}

	// Goals: any member of the crew sets them, and they are the crew's.
	*as = identity.Caller{ID: "mallory"}
	if _, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "x", AppId: app.Id}); code(err) != codes.PermissionDenied {
		t.Fatalf("a stranger setting a linked app's goal: %v", err)
	}
	if b, err := srv.GetBoard(ctx, &wb.GetBoardRequest{AppId: app.Id}); err != nil || len(b.Board.Goals) != 0 {
		t.Fatalf("a stranger's view of the board: %v %v", err, b)
	}
	*as = identity.Caller{ID: "dev"}
	if _, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "x", AppId: app.Id, CrewId: other.ID}); code(err) != codes.InvalidArgument {
		t.Fatalf("a linked app's goal for another crew: %v", err)
	}
	goal, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "Fix the flaky login", AppId: app.Id,
		Tasks: []*wb.TaskSpec{{Key: "fix", Title: "Fix it", Assignee: "workbench/builder"}}})
	if err != nil || goal.Goal.CrewId != e2e.ID || goal.Goal.AppId != app.Id {
		t.Fatalf("a member's goal on the crew's app: %v %+v", err, goal)
	}
	// A teammate who did not ask for it sees it on the app's board and list.
	*as = identity.Caller{ID: "cara"}
	if b, err := srv.GetBoard(ctx, &wb.GetBoardRequest{AppId: app.Id}); err != nil || len(b.Board.Goals) != 1 {
		t.Fatalf("a teammate's board: %v %v", err, b)
	}
	if l, err := srv.ListGoals(ctx, &wb.ListGoalsRequest{AppId: app.Id}); err != nil || len(l.Goals) != 1 {
		t.Fatalf("a teammate's goal list: %v %v", err, l)
	}
	if _, err := srv.GetGoal(ctx, &wb.GetGoalRequest{Id: goal.Goal.Id}); err != nil {
		t.Fatalf("a teammate reading the goal: %v", err)
	}
	*as = identity.Caller{ID: "mallory"}
	if l, err := srv.ListGoals(ctx, &wb.ListGoalsRequest{AppId: app.Id}); err != nil || len(l.Goals) != 0 {
		t.Fatalf("a stranger's goal list: %v %v", err, l)
	}

	// A built app is still its owner's alone, crew or no crew.
	built, _ := s.CreateApp(ctx, store.App{Name: "tracker", OwnerID: "alice"})
	*as = identity.Caller{ID: "mia"}
	if _, err := srv.CreateGoal(ctx, &wb.CreateGoalRequest{Title: "x", AppId: built.ID}); code(err) != codes.PermissionDenied {
		t.Fatalf("a built app is its owner's: %v", err)
	}
	if got, _ := srv.GetApp(ctx, &wb.GetAppRequest{Id: built.ID}); got.GetApp().GetOrigin() != wb.AppOrigin_APP_ORIGIN_BUILT || got.GetApp().GetCanManage() {
		t.Fatalf("built app: %+v", got)
	}

	// Archiving frees the project to be linked again.
	*as = identity.Caller{ID: "dev"}
	if _, err := srv.ArchiveApp(ctx, &wb.ArchiveAppRequest{Id: app.Id}); code(err) != codes.PermissionDenied {
		t.Fatalf("a member archiving: %v", err)
	}
	*as = identity.Caller{ID: "mia"}
	if _, err := srv.ArchiveApp(ctx, &wb.ArchiveAppRequest{Id: app.Id}); err != nil {
		t.Fatal(err)
	}
	if again, err := srv.LinkApp(ctx, &wb.LinkAppRequest{IntegrationId: gl.ID}); err != nil || again.App.Owner.GetId() != "mia" || again.App.WorkItemCount != 0 {
		t.Fatalf("link again, the caller as contact: %v %+v", err, again)
	}
}
