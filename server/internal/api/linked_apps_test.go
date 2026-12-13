package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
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
		IntegrationKey: []byte("an-integration-key-of-at-least-32-bytes"), Guard: integration.Guard{AllowInsecure: true}}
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
	repo := newRepoGitLab(t, "acme/workbench-sample")
	gl, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", URL: repo.URL + "/acme/workbench-sample",
		BaseURL: repo.URL, Target: "acme/workbench-sample", CrewID: e2e.ID, Enabled: true, CreatedBy: "pat"})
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
		app.RepositoryUrl != repo.URL+"/acme/workbench-sample" {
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

	// The app's Inbox: its crew's members see the items, a stranger sees
	// none, and a platform engineer sees them all.
	srv.WorkCrews = srv.Crews
	if MethodPolicies()["/workbench.v1.AppService/ListAppWorkItems"] != auth.AccessRead {
		t.Fatal("ListAppWorkItems access mode")
	}
	for _, c := range []identity.Caller{{ID: "dev"}, {ID: "mallory"}, {ID: "pat", Groups: []string{"platform"}}} {
		*as = c
		inbox, err := srv.ListAppWorkItems(ctx, &wb.ListAppWorkItemsRequest{AppId: app.Id})
		if err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{true: 0, false: 2}[c.ID == "mallory"]; len(inbox.Items) != want {
			t.Fatalf("%s's inbox for the app: %d items", c.ID, len(inbox.Items))
		}
	}
	*as = identity.Caller{ID: "dev"}
	if inbox, _ := srv.ListAppWorkItems(ctx, &wb.ListAppWorkItemsRequest{AppId: app.Id, Status: store.WorkIgnored}); len(inbox.GetItems()) != 0 {
		t.Fatalf("the inbox by status: %+v", inbox)
	}
	if _, err := srv.ListAppWorkItems(ctx, &wb.ListAppWorkItemsRequest{AppId: "nope"}); code(err) != codes.NotFound {
		t.Fatalf("no such app: %v", err)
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

// repoGitLab serves one project's default branch and its routing file.
type repoGitLab struct {
	*httptest.Server
	mu     sync.Mutex
	file   string // "" means the repository has no routing file
	commit string
}

func newRepoGitLab(t *testing.T, project string) *repoGitLab {
	f := &repoGitLab{}
	ref := "/api/v4/projects/" + url.PathEscape(project)
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.EscapedPath() {
		case ref:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "path_with_namespace": project, "default_branch": "main"})
		case ref + "/repository/files/.workbench%2Frouting.yaml":
			if f.file == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(f.file)),
				"last_commit_id": f.commit})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *repoGitLab) set(file, commit string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.file, f.commit = file, commit
}

// A linked app's routing rules live in its repository (P5.16): Workbench
// shows them read-only with the file's commit, and says why a newer file
// was not taken.
func TestAppRoutingOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	srv.Crews = &crew.Service{Store: s, Audit: &audit.Memory{}}
	srv.Integrations = &integration.Service{Store: s, Audit: srv.Audit, PublicURL: "https://wb.example.com",
		IntegrationKey: []byte("an-integration-key-of-at-least-32-bytes"), Guard: integration.Guard{AllowInsecure: true}}
	for _, id := range []string{"mia", "dev", "mallory"} {
		_ = s.UpsertPerson(ctx, store.Person{ID: id})
	}
	e2e, err := s.CreateCrew(ctx, store.Crew{Slug: "e2e", Name: "E2E", Namespace: "crew-e2e", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: "person", Subject: "mia", Role: store.CrewRoleMaint, AddedBy: "pat"}, {Kind: "person", Subject: "dev", Role: store.CrewRoleMember, AddedBy: "pat"}})
	if err != nil {
		t.Fatal(err)
	}
	repo := newRepoGitLab(t, "acme/sample")
	repo.set("rules:\n  - name: bugs\n    match: {kind: issue, label: [bug, urgent]}\n    bot: implementer\n  - name: quiet\n    match: {kind: pipeline, state: success}\n    action: ignore\ndefault: {action: route, bot: triage}\n", "1111111111aaaaaaaaaa")
	gl, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", URL: repo.URL + "/acme/sample",
		BaseURL: repo.URL, Target: "acme/sample", CrewID: e2e.ID, Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	if p := MethodPolicies(); p["/workbench.v1.AppService/GetAppRouting"] != auth.AccessRead || p["/workbench.v1.AppService/SyncAppRouting"] != auth.AccessUpdate {
		t.Fatal("routing access modes")
	}

	// Linking reads the repository's file straight away.
	*as = identity.Caller{ID: "mia"}
	linked, err := srv.LinkApp(ctx, &wb.LinkAppRequest{IntegrationId: gl.ID})
	if err != nil {
		t.Fatal(err)
	}
	app := linked.App
	// (The fake serves plain http, and only an https repository gets a commit link.)
	*as = identity.Caller{ID: "dev"}
	got, err := srv.GetAppRouting(ctx, &wb.GetAppRoutingRequest{AppId: app.Id})
	if err != nil {
		t.Fatal(err)
	}
	r := got.Routing
	if !r.InForce || !r.Checked || r.File != ".workbench/routing.yaml" || r.Commit != "1111111111aaaaaaaaaa" || r.Version == "" || r.Problem != "" ||
		r.CommitUrl != "" || !strings.Contains(r.RulesYaml, "name: bugs") ||
		len(r.Rules) != 2 || r.Rules[0].Name != "bugs" || r.Rules[0].Match != "kind issue; label bug or urgent" || r.Rules[0].Action != "route" ||
		r.Rules[0].Bot != "implementer" || r.Rules[1].Action != "ignore" || r.Default != "route to triage" {
		t.Fatalf("routing: %+v", r)
	}

	// An invalid newer file: the last good rules stay, with the reason.
	repo.set("rules:\n  - name: x\n    match: {kind: issue}\n    bot: triage\n    crew: payments\n", "2222222222bbbbbbbbbb")
	synced, err := srv.SyncAppRouting(ctx, &wb.SyncAppRoutingRequest{AppId: app.Id})
	if err != nil {
		t.Fatal(err)
	}
	if r := synced.Routing; !r.InForce || r.Commit != "1111111111aaaaaaaaaa" || len(r.Rules) != 2 || r.ProblemCommit != "2222222222bbbbbbbbbb" ||
		!strings.Contains(r.Problem, "not this repository's crew") {
		t.Fatalf("invalid file: %+v", r)
	}

	// Who may read and re-read: the app's crew; auditors and platform
	// engineers read; strangers neither.
	*as = identity.Caller{ID: "mallory"}
	if _, err := srv.GetAppRouting(ctx, &wb.GetAppRoutingRequest{AppId: app.Id}); code(err) != codes.PermissionDenied {
		t.Fatalf("a stranger reading: %v", err)
	}
	if _, err := srv.SyncAppRouting(ctx, &wb.SyncAppRoutingRequest{AppId: app.Id}); code(err) != codes.PermissionDenied {
		t.Fatalf("a stranger re-reading: %v", err)
	}
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	if _, err := srv.GetAppRouting(ctx, &wb.GetAppRoutingRequest{AppId: app.Id}); err != nil {
		t.Fatalf("a platform engineer reading: %v", err)
	}
	// A built app has no repository rules.
	built, _ := s.CreateApp(ctx, store.App{Name: "tracker", OwnerID: "alice"})
	if _, err := srv.GetAppRouting(ctx, &wb.GetAppRoutingRequest{AppId: built.ID}); code(err) != codes.FailedPrecondition {
		t.Fatalf("a built app: %v", err)
	}

	// A repository with no file is routed by the central rules.
	repo.set("", "")
	*as = identity.Caller{ID: "dev"}
	synced, err = srv.SyncAppRouting(ctx, &wb.SyncAppRoutingRequest{AppId: app.Id})
	if err != nil || synced.Routing.InForce || len(synced.Routing.Rules) != 0 || synced.Routing.Problem != "" || !synced.Routing.Checked {
		t.Fatalf("no file: %v %+v", err, synced)
	}
}
