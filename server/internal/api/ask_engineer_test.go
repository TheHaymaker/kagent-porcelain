package api

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Ask an engineer (P5.4, requirement 35): one action puts a maker's app,
// its repository and its goal history in an engineering crew's Inbox. The
// maker keeps the app, and only they may ask.
func TestAskAnEngineerOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	rec := &audit.Memory{}
	crews := &crew.Service{Store: s, Audit: rec}
	srv.Crews, srv.WorkCrews = crews, crews
	_ = s.UpsertPerson(ctx, store.Person{ID: "alice", DisplayName: "Alice Smith", Groups: []string{"requesters"}})
	_ = s.UpsertPerson(ctx, store.Person{ID: "eve"})
	eng, err := s.CreateCrew(ctx, store.Crew{Slug: "platform-eng", Name: "Platform engineering", Description: "Keeps apps running", Namespace: crew.Namespace("platform-eng"), CreatedBy: "pat"},
		[]store.CrewMember{{Kind: "person", Subject: "eve", Role: store.CrewRoleMember, AddedBy: "pat"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(autocreate.MyWorkSlug("alice"), crew.PersonalSlugPrefix) {
		t.Fatal("a My work crew's slug must start with crew.PersonalSlugPrefix")
	}
	mine, _ := s.CreateCrew(ctx, store.Crew{Slug: autocreate.MyWorkSlug("alice"), Name: "My work", Namespace: crew.Namespace(autocreate.MyWorkSlug("alice")), CreatedBy: "alice"}, nil)
	gone, _ := s.CreateCrew(ctx, store.Crew{Slug: "gone", Name: "Gone", Namespace: crew.Namespace("gone"), CreatedBy: "pat"}, nil)
	if _, err := s.ArchiveCrew(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	app, _ := s.CreateApp(ctx, store.App{Name: "tracker", Description: "Tracks parcels", OwnerID: "alice", SessionID: "sess-build",
		RepositoryURL: "https://gitlab.com/acme/tracker"})
	if _, err := s.CreateGoal(ctx, store.WorkGoal{Title: "Add due dates", AppID: app.ID, RequesterID: "alice", CreatedBy: "alice"}, nil); err != nil {
		t.Fatal(err)
	}
	if MethodPolicies()["/workbench.v1.AppService/RequestEngineerHelp"] != auth.AccessCreate ||
		MethodPolicies()["/workbench.v1.AppService/ListEngineerCrews"] != auth.AccessRead {
		t.Fatal("access modes")
	}

	// A maker sees the engineering crews, not personal or archived ones.
	*as = identity.Caller{ID: "alice"}
	list, err := srv.ListEngineerCrews(ctx, &wb.ListEngineerCrewsRequest{})
	if err != nil || len(list.Crews) != 1 || list.Crews[0].Id != eng.ID || list.Crews[0].Name != "Platform engineering" {
		t.Fatalf("engineering crews: %+v %v", list, err)
	}

	ask := &wb.RequestEngineerHelpRequest{AppId: app.ID, CrewId: eng.ID, Note: "Logins fail\nsince Monday"}
	*as = identity.Caller{ID: "bob"}
	if _, err := srv.RequestEngineerHelp(ctx, ask); code(err) != codes.PermissionDenied {
		t.Fatalf("someone else's app: %v", err)
	}
	*as = identity.Caller{ID: "alice"}
	for name, bad := range map[string]*wb.RequestEngineerHelpRequest{
		"a personal crew": {AppId: app.ID, CrewId: mine.ID},
		"no crew":         {AppId: app.ID},
		"a long note":     {AppId: app.ID, CrewId: eng.ID, Note: strings.Repeat("x", crew.MaxHandoffNote+1)},
	} {
		if _, err := srv.RequestEngineerHelp(ctx, bad); code(err) != codes.InvalidArgument {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := srv.RequestEngineerHelp(ctx, &wb.RequestEngineerHelpRequest{AppId: app.ID, CrewId: gone.ID}); code(err) != codes.FailedPrecondition {
		t.Fatalf("an archived crew: %v", err)
	}
	if _, err := srv.RequestEngineerHelp(ctx, &wb.RequestEngineerHelpRequest{AppId: "nope", CrewId: eng.ID}); code(err) != codes.NotFound {
		t.Fatalf("no such app: %v", err)
	}

	got, err := srv.RequestEngineerHelp(ctx, ask)
	if err != nil {
		t.Fatal(err)
	}
	h := got.Handoff
	if h.AppId != app.ID || h.CrewId != eng.ID || h.CrewName != "Platform engineering" || h.AskedBy.GetId() != "alice" || !h.Waiting ||
		h.WorkItemStatus != store.WorkUnrouted || h.WorkItemId == "" {
		t.Fatalf("handoff: %+v", h)
	}
	item, err := s.GetWorkItem(ctx, h.WorkItemId)
	if err != nil {
		t.Fatal(err)
	}
	if item.CrewID != eng.ID || item.AppID != app.ID || item.Source != store.WorkSourceWorkbench || item.Kind != store.WorkKindHandoff ||
		item.Status != store.WorkUnrouted || item.Title != "Help with tracker" || item.Reporter != "Alice Smith" {
		t.Fatalf("the item in the crew's Inbox: %+v", item)
	}
	for _, want := range []string{"Alice Smith asked", "> Logins fail\n> since Monday", "Tracks parcels", "https://gitlab.com/acme/tracker", "sess-build", "Add due dates"} {
		if !strings.Contains(item.Body, want) {
			t.Fatalf("the item's body lacks %q:\n%s", want, item.Body)
		}
	}
	if len(rec.Events) != 1 || rec.Events[0].Type != crew.EventEngineerAsked || rec.Events[0].AppID != app.ID {
		t.Fatalf("audit: %+v", rec.Events)
	}

	// The crew sees it in its Inbox and on the app's; the maker keeps the app.
	*as = identity.Caller{ID: "eve"}
	inbox, err := srv.ListWorkItems(ctx, &wb.ListWorkItemsRequest{})
	if err != nil || len(inbox.Items) != 1 || inbox.Items[0].Id != h.WorkItemId {
		t.Fatalf("the crew's Inbox: %+v %v", inbox, err)
	}
	if of, _ := srv.ListAppWorkItems(ctx, &wb.ListAppWorkItemsRequest{AppId: app.ID}); len(of.GetItems()) != 1 {
		t.Fatalf("the app's Inbox for the crew: %+v", of)
	}
	if _, err := srv.UpdateApp(ctx, &wb.UpdateAppRequest{Id: app.ID, Description: "mine now"}); code(err) != codes.PermissionDenied {
		t.Fatalf("the crew gets no rights over the app: %v", err)
	}
	*as = identity.Caller{ID: "alice"}
	out, _ := srv.GetApp(ctx, &wb.GetAppRequest{Id: app.ID})
	if a := out.GetApp(); a.Owner.GetId() != "alice" || a.Origin != wb.AppOrigin_APP_ORIGIN_BUILT || a.CrewId != "" ||
		a.LatestHandoff.GetId() != h.Id || !a.LatestHandoff.GetWaiting() || a.LatestHandoff.GetCrewName() != "Platform engineering" {
		t.Fatalf("the app after asking: %+v", a)
	}

	// Asking again waits until someone has taken the first ask up.
	if _, err := srv.RequestEngineerHelp(ctx, ask); code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "already has this in its Inbox") {
		t.Fatalf("asking twice: %v", err)
	}
	if _, err := s.UpdateWorkItem(ctx, h.WorkItemId, store.WorkItemUpdate{Status: store.WorkIgnored, CrewID: eng.ID}); err != nil {
		t.Fatal(err)
	}
	if out, _ := srv.GetApp(ctx, &wb.GetAppRequest{Id: app.ID}); out.GetApp().GetLatestHandoff().GetWaiting() {
		t.Fatal("an ignored ask is no longer waiting")
	}
	if _, err := srv.RequestEngineerHelp(ctx, ask); err != nil {
		t.Fatalf("asking again once the first was dealt with: %v", err)
	}

	// A linked project is a crew's already.
	gl, _ := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", URL: "https://gitlab.com/acme/sample",
		BaseURL: "https://gitlab.com", Target: "acme/sample", CrewID: eng.ID, Enabled: true, CreatedBy: "pat"})
	linked, err := s.LinkApp(ctx, store.App{Name: "sample", OwnerID: "alice", CrewID: eng.ID, RepositoryURL: "https://gitlab.com/acme/sample"}, gl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.RequestEngineerHelp(ctx, &wb.RequestEngineerHelpRequest{AppId: linked.ID, CrewId: eng.ID}); code(err) != codes.InvalidArgument {
		t.Fatalf("a linked project: %v", err)
	}
}
