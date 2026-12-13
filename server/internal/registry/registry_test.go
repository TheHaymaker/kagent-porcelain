package registry

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

type countingDeployer struct{ calls int }

func (c *countingDeployer) DeployProduction(_ context.Context, app store.App, image, _, _ string) (string, error) {
	c.calls++
	return "https://" + app.Name + ".prod", nil
}

func approvedPromotion(t *testing.T, s *store.Store, appID, decider string) store.Approval {
	t.Helper()
	ctx := context.Background()
	a, _, err := s.CreateApproval(ctx, store.Approval{Fingerprint: store.NewID("fp"), SessionID: "s", TaskID: "t", Agent: "a",
		RequesterID: "alice", Kind: policy.ProductionDeploy, ApproverGroups: []string{"approvers"}, AppID: appID,
		Calls: []store.Call{{Tool: hitl.Tool{ID: "1", Name: "workbench_request_promotion", Args: map[string]any{"appId": appID, "revision": "r1"}}, Kind: policy.ProductionDeploy}}})
	if err != nil {
		t.Fatal(err)
	}
	a, err = s.Decide(ctx, a.ID, decider, true, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestPromote(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	dep := &countingDeployer{}
	rec := &audit.Memory{}
	r := &Registry{Store: s, Deployer: dep, Audit: rec}
	if _, err := r.Register(ctx, Registration{Name: "Bad Name!", OwnerID: "alice"}); !errors.Is(err, ErrInvalid) {
		t.Fatal("bad names must be refused")
	}
	app, err := r.Register(ctx, Registration{Name: "expense-tracker", OwnerID: "alice", ActorID: "runtime"})
	if err != nil {
		t.Fatal(err)
	}
	a := approvedPromotion(t, s, app.ID, "bob")
	if _, err := r.Promote(ctx, a); !errors.Is(err, ErrInvalid) {
		t.Fatalf("promoting a revision never previewed must fail: %v", err)
	}
	if _, err := r.RecordPreview(ctx, app.ID, "https://p", "r1", "europe-docker.pkg.dev/p/r/app@sha256:abc", "runtime", "s"); err != nil {
		t.Fatal(err)
	}
	d, err := r.Promote(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if d.URL != "https://expense-tracker.prod" || d.ApprovalID != a.ID || d.Image == "" {
		t.Fatalf("%+v", d)
	}
	again, err := r.Promote(ctx, a)
	if err != nil || again.ID != d.ID || dep.calls != 1 {
		t.Fatalf("promotion must be idempotent per approval: %v %d", err, dep.calls)
	}
	got, _ := s.GetApp(ctx, app.ID)
	if got.Status != store.AppLive {
		t.Fatal("app must be live")
	}
	if rec.Types()[len(rec.Types())-1] != audit.AppPromoted {
		t.Fatalf("audit %v", rec.Types())
	}

	pending, _, _ := s.CreateApproval(ctx, store.Approval{Fingerprint: "x", RequesterID: "alice", Kind: policy.ProductionDeploy, AppID: app.ID, ApproverGroups: []string{"g"}})
	if _, err := r.Promote(ctx, pending); !errors.Is(err, ErrNotAllowed) {
		t.Fatal("a pending approval must not promote")
	}
	forged := a
	forged.DecidedByID = "alice"
	if _, err := r.Promote(ctx, forged); !errors.Is(err, ErrNotAllowed) {
		t.Fatal("a self-decided production approval must not promote")
	}
}

func TestCloudRunDeployer(t *testing.T) {
	var methods []string
	ready := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		switch r.Method {
		case http.MethodGet:
			if !ready && len(methods) == 1 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"uri": "https://wb-app-xyz.run.app", "reconciling": !ready})
			ready = true
		case http.MethodPost:
			var svc map[string]any
			_ = json.NewDecoder(r.Body).Decode(&svc)
			if !strings.Contains(r.URL.RawQuery, "serviceId=wb-app") || svc["labels"].(map[string]any)["wb-approval"] != "apr_1" {
				http.Error(w, "bad create", 400)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	c := &CloudRun{Config: CloudRunConfig{Project: "p", Region: "r"}, Client: srv.Client(), Endpoint: srv.URL, PollInterval: time.Millisecond}
	if _, err := c.DeployProduction(context.Background(), store.App{Name: "app"}, "img:latest", "r1", "apr_1"); err == nil {
		t.Fatal("tags must be refused; production pins digests")
	}
	url, err := c.DeployProduction(context.Background(), store.App{Name: "app"}, "img@sha256:abc", "r1", "apr_1")
	if err != nil || url != "https://wb-app-xyz.run.app" {
		t.Fatalf("%s %v %v", url, err, methods)
	}
	if methods[1] != "POST /v2/projects/p/locations/r/services" {
		t.Fatalf("missing service must be created: %v", methods)
	}
}

func TestLink(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	dep := &countingDeployer{}
	rec := &audit.Memory{}
	r := &Registry{Store: s, Deployer: dep, Audit: rec}
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "e2e", Name: "E2E", Namespace: "crew-e2e", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	integration := func(kind, target, crewID string) store.Integration {
		t.Helper()
		i, err := s.CreateIntegration(ctx, store.Integration{Kind: kind, Name: target, URL: "https://gitlab.example/" + target,
			BaseURL: "https://gitlab.example/", Target: target, CrewID: crewID, Enabled: true, CreatedBy: "pat"})
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	gl := integration(store.IntegrationGitLab, "acme/Workbench_Sample", crew.ID)

	for name, spec := range map[string]LinkSpec{
		"no contact":   {IntegrationID: gl.ID},
		"bad name":     {IntegrationID: gl.ID, ContactID: "cara", Name: "Bad Name!"},
		"not gitlab":   {IntegrationID: integration(store.IntegrationJira, "OPS", crew.ID).ID, ContactID: "cara"},
		"without crew": {IntegrationID: integration(store.IntegrationGitLab, "acme/loose", "").ID, ContactID: "cara"},
	} {
		if _, err := r.Link(ctx, spec); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := r.Link(ctx, LinkSpec{IntegrationID: "int_none", ContactID: "cara"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown integration: %v", err)
	}

	app, err := r.Link(ctx, LinkSpec{IntegrationID: gl.ID, ContactID: "cara", ActorID: "cara", Surface: "web", Description: " The sample "})
	if err != nil {
		t.Fatal(err)
	}
	// Named from the project, owned by the crew with one contact, and
	// never building or in preview: Workbench does not deploy it.
	if app.Name != "workbench-sample" || !app.Linked() || app.CrewID != crew.ID || app.OwnerID != "cara" || app.Status != store.AppLive ||
		app.RepositoryURL != "https://gitlab.example/acme/Workbench_Sample" || app.Description != "The sample" {
		t.Fatalf("linked app: %+v", app)
	}
	events := rec.Events
	if last := events[len(events)-1]; last.Type != audit.AppLinked || last.AppID != app.ID || last.ActorID != "cara" || last.Surface != "web" {
		t.Fatalf("audit: %+v", last)
	}
	if _, err := r.Link(ctx, LinkSpec{IntegrationID: gl.ID, ContactID: "cara"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("linking twice: %v", err)
	}

	// No deploys (ADR 0021 decision 10): neither a preview nor a promotion.
	if _, err := r.RecordPreview(ctx, app.ID, "https://p", "r1", "img@sha256:abc", "runtime", "s"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("a linked app has no preview: %v", err)
	}
	if _, err := r.Promote(ctx, approvedPromotion(t, s, app.ID, "bob")); !errors.Is(err, ErrNotAllowed) || dep.calls != 0 {
		t.Fatalf("a linked app is never promoted: %v, %d deploys", err, dep.calls)
	}
}

func TestNameFromProject(t *testing.T) {
	for in, want := range map[string]string{
		"acme/workbench-sample": "workbench-sample", "acme/sub/My_App.v2": "my-app-v2", "group/9lives": "lives",
		"x/ab": "", "x/---": "", "solo-project": "solo-project",
		"g/this-project-name-is-far-too-long-for-an-app-name-in-workbench": "this-project-name-is-far-too-long-for-an",
	} {
		if got := NameFromProject(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
