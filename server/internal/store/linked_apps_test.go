package store_test

import (
	"errors"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

// The migration only adds: an app that exists is built and has no crew,
// and linking gives a project an app, its integration and its items.
func TestLinkApp(t *testing.T) {
	s := testdb.New(t)
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "e2e", Name: "E2E", Namespace: "crew-e2e", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	built, err := s.CreateApp(ctx, store.App{Name: "tracker", OwnerID: "alice"})
	if err != nil || built.Origin != store.AppBuilt || built.CrewID != "" || built.Linked() {
		t.Fatalf("a built app: %+v %v", built, err)
	}
	gl, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", URL: "https://gitlab.com/acme/sample",
		BaseURL: "https://gitlab.com", Target: "acme/sample", CrewID: crew.ID, Enabled: true, CreatedBy: "pat"})
	if err != nil || gl.AppID != "" {
		t.Fatalf("%+v %v", gl, err)
	}
	// An item that arrived before the project was linked has no app yet.
	before, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "issue", DedupeKey: "gitlab:1", Title: "Old", IntegrationID: gl.ID, CrewID: crew.ID}, nil)
	if err != nil || before.AppID != "" {
		t.Fatalf("%+v %v", before, err)
	}
	other, _, _ := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "jira", Kind: "ticket", DedupeKey: "jira:1", Title: "Elsewhere"}, nil)

	// A linked app needs a crew: the table refuses one without.
	if _, err := s.LinkApp(ctx, store.App{Name: "no-crew", OwnerID: "cara", RepositoryURL: "https://gitlab.com/acme/none"}, gl.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("linked app without a crew: %v", err)
	}
	app, err := s.LinkApp(ctx, store.App{Name: "sample", OwnerID: "cara", RepositoryURL: "https://gitlab.com/acme/sample", CrewID: crew.ID}, gl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !app.Linked() || app.CrewID != crew.ID || app.OwnerID != "cara" || app.Status != store.AppLive || app.Scaffold != "" || app.SessionID != "" {
		t.Fatalf("linked app: %+v", app)
	}
	if got, _ := s.GetIntegration(ctx, gl.ID); got.AppID != app.ID {
		t.Fatalf("the integration feeds the app: %+v", got)
	}
	// The earlier item is backfilled, a later one is stamped on receive,
	// and another source's item is left alone.
	if got, _ := s.GetWorkItem(ctx, before.ID); got.AppID != app.ID {
		t.Fatalf("backfill: %+v", got)
	}
	after, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "issue", DedupeKey: "gitlab:2", Title: "New", IntegrationID: gl.ID, CrewID: crew.ID}, nil)
	if err != nil || after.AppID != app.ID {
		t.Fatalf("stamped on receive: %+v %v", after, err)
	}
	if got, _ := s.GetWorkItem(ctx, other.ID); got.AppID != "" {
		t.Fatalf("another source's item: %+v", got)
	}
	inbox, err := s.ListWorkItems(ctx, store.WorkItemFilter{AppID: app.ID}, store.Page{})
	if err != nil || len(inbox) != 2 {
		t.Fatalf("the app's inbox: %d %v", len(inbox), err)
	}
	if n, err := s.AppWorkItemCounts(ctx, []string{app.ID, built.ID}); err != nil || n[app.ID] != 2 || n[built.ID] != 0 {
		t.Fatalf("counts: %v %v", n, err)
	}

	// One app per integration and per repository.
	if _, err := s.LinkApp(ctx, store.App{Name: "again", OwnerID: "cara", RepositoryURL: "https://gitlab.com/acme/other", CrewID: crew.ID}, gl.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("an integration feeds one app: %v", err)
	}
	gl2, _ := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "dup", URL: "https://gitlab.com/acme/sample",
		BaseURL: "https://gitlab.com", Target: "acme/sample", CrewID: crew.ID, Enabled: true, CreatedBy: "pat"})
	if _, err := s.LinkApp(ctx, store.App{Name: "sample-two", OwnerID: "cara", RepositoryURL: "https://GitLab.com/acme/sample", CrewID: crew.ID}, gl2.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("a repository is linked once: %v", err)
	}
	if got, _ := s.GetIntegration(ctx, gl2.ID); got.AppID != "" {
		t.Fatalf("a refused link must leave the integration alone: %+v", got)
	}

	// "Mine" covers a member's crew apps as well as the apps they own.
	mine, _ := s.ListApps(ctx, store.AppFilter{OwnerID: "dev", OwnerCrewIDs: []string{crew.ID}}, store.Page{})
	alone, _ := s.ListApps(ctx, store.AppFilter{OwnerID: "dev"}, store.Page{})
	alices, _ := s.ListApps(ctx, store.AppFilter{OwnerID: "alice", OwnerCrewIDs: []string{}}, store.Page{})
	if len(mine) != 1 || mine[0].ID != app.ID || len(alone) != 0 || len(alices) != 1 || alices[0].ID != built.ID {
		t.Fatalf("mine %d alone %d alice %d", len(mine), len(alone), len(alices))
	}

	// Archiving frees the integration and the repository; items keep their app.
	if err := s.SetAppStatus(ctx, app.ID, store.AppArchived); err != nil {
		t.Fatal(err)
	}
	if err := s.UnlinkAppIntegrations(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetWorkItem(ctx, before.ID); got.AppID != app.ID {
		t.Fatalf("items keep their app: %+v", got)
	}
	if _, err := s.LinkApp(ctx, store.App{Name: "sample", OwnerID: "cara", RepositoryURL: "https://gitlab.com/acme/sample", CrewID: crew.ID}, gl.ID); err != nil {
		t.Fatalf("link again after archiving: %v", err)
	}
}
