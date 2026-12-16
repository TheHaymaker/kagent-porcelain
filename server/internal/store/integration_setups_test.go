package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

func TestIntegrationSetupLifecycle(t *testing.T) {
	s := testdb.New(t)
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan := store.IntegrationSetup{CrewID: crew.ID, Kind: store.IntegrationGitLab, URL: "https://gitlab.com/platform/api",
		BaseURL: "https://gitlab.com", Target: "platform/api", WayIn: store.WayInConnect, TokenName: "workbench-payments",
		TokenRole: "developer", TokenScopes: []string{"api"}, TokenDays: 90, SecretName: "gitlab-token", OfferedBy: "alice",
		Steps: []store.SetupStep{{Key: "sign_in", Label: "Sign in to GitLab", State: store.StepPending}}}
	run, err := s.CreateIntegrationSetup(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.SetupOffered || run.ID == "" || len(run.Steps) != 1 || run.Steps[0].Key != "sign_in" ||
		!run.StartedAt.IsZero() || run.TokenScopes[0] != "api" {
		t.Fatalf("created %+v", run)
	}

	// The table refuses what makes no sense.
	for name, mut := range map[string]func(*store.IntegrationSetup){
		"unknown kind":    func(r *store.IntegrationSetup) { r.Kind = "grafana" },
		"no scopes":       func(r *store.IntegrationSetup) { r.TokenScopes = nil },
		"owner role":      func(r *store.IntegrationSetup) { r.TokenRole = "owner" },
		"year-long token": func(r *store.IntegrationSetup) { r.TokenDays = 400 },
		"bad secret name": func(r *store.IntegrationSetup) { r.SecretName = "Gitlab_Token" },
		"started by none": func(r *store.IntegrationSetup) { r.Status = store.SetupStarted },
	} {
		bad := plan
		mut(&bad)
		if _, err := s.CreateIntegrationSetup(ctx, bad); !errors.Is(err, store.ErrConflict) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Starting moves it on once; a second press that read the old status loses.
	run.Status, run.StartedBy, run.StartedAt = store.SetupStarted, "mallory", time.Now()
	run.OAuthStateHash, run.OAuthVerifier, run.OAuthExpiresAt = []byte{1}, []byte{2}, time.Now().Add(10*time.Minute)
	run.Steps[0].State = store.StepRunning
	started, err := s.UpdateIntegrationSetup(ctx, run, store.SetupOffered)
	if err != nil {
		t.Fatal(err)
	}
	if started.Status != store.SetupStarted || started.StartedBy != "mallory" || started.Steps[0].State != store.StepRunning ||
		len(started.OAuthStateHash) != 1 || started.OAuthExpiresAt.IsZero() {
		t.Fatalf("started %+v", started)
	}
	if _, err := s.UpdateIntegrationSetup(ctx, run, store.SetupOffered); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("second start: %v", err)
	}
	// A sign-in can't outlive the start.
	done := started
	done.Status = store.SetupFinished
	if _, err := s.UpdateIntegrationSetup(ctx, done, store.SetupStarted); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("finished with sign-in in flight: %v", err)
	}
	done.OAuthStateHash, done.OAuthVerifier, done.OAuthExpiresAt = nil, nil, time.Time{}
	done.ProviderTokenID, done.ProviderTokenExpires, done.StoredSecretName = "123", time.Now().AddDate(0, 0, 90), "gitlab-token"
	// The plan never changes.
	done.TokenRole = "guest"
	fin, err := s.UpdateIntegrationSetup(ctx, done, store.SetupStarted)
	if err != nil {
		t.Fatal(err)
	}
	if fin.Status != store.SetupFinished || fin.ProviderTokenID != "123" || fin.ProviderTokenExpires.IsZero() || fin.TokenRole != "developer" ||
		fin.OAuthStateHash != nil {
		t.Fatalf("finished %+v", fin)
	}
	if _, err := s.UpdateIntegrationSetup(ctx, store.IntegrationSetup{ID: "set_nope", Status: store.SetupCancelled}, store.SetupOffered); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing run: %v", err)
	}
	got, err := s.GetIntegrationSetup(ctx, run.ID)
	if err != nil || got.Status != store.SetupFinished {
		t.Fatalf("get %+v %v", got, err)
	}
}

func TestIntegrationSetupBrowser(t *testing.T) {
	s := testdb.New(t)
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan := store.IntegrationSetup{CrewID: crew.ID, Kind: store.IntegrationGitLab, URL: "https://gitlab.com/platform/api",
		BaseURL: "https://gitlab.com", Target: "platform/api", WayIn: store.WayInBrowser, TokenName: "workbench-payments",
		TokenRole: "developer", TokenScopes: []string{"api"}, TokenDays: 90, SecretName: "gitlab-token", OfferedBy: "alice"}
	run, err := s.CreateIntegrationSetup(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	if run.WayIn != store.WayInBrowser || run.BrowserPod != "" || run.BrowserKey != nil {
		t.Fatalf("created %+v", run)
	}
	lease := time.Now().Add(time.Minute)
	run.Status, run.StartedBy, run.StartedAt = store.SetupStarted, "alice", time.Now()
	run.BrowserPod, run.BrowserKey, run.BrowserLeaseUntil = "setup-browser-x", []byte{9}, lease
	started, err := s.UpdateIntegrationSetup(ctx, run, store.SetupOffered)
	if err != nil {
		t.Fatal(err)
	}
	if started.BrowserPod != "setup-browser-x" || len(started.BrowserKey) != 1 || started.BrowserLeaseUntil.IsZero() {
		t.Fatalf("started %+v", started)
	}
	list, err := s.ListIntegrationSetupBrowsers(ctx)
	if err != nil || len(list) != 1 || list[0].ID != run.ID {
		t.Fatalf("list %v %+v", err, list)
	}
	if err := s.RenewIntegrationSetupBrowser(ctx, run.ID, "setup-browser-x", lease.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.RenewIntegrationSetupBrowser(ctx, run.ID, "another-pod", lease); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("renew on another pod: %v", err)
	}
	// Ending the run lets go of the browser, whatever the caller left set.
	started.Status = store.SetupCancelled
	ended, err := s.UpdateIntegrationSetup(ctx, started, store.SetupStarted)
	if err != nil {
		t.Fatal(err)
	}
	if ended.BrowserPod != "" || ended.BrowserKey != nil || !ended.BrowserLeaseUntil.IsZero() {
		t.Fatalf("ended %+v", ended)
	}
	if err := s.RenewIntegrationSetupBrowser(ctx, run.ID, "setup-browser-x", lease); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("renew after end: %v", err)
	}
	if list, _ := s.ListIntegrationSetupBrowsers(ctx); len(list) != 0 {
		t.Fatalf("list after end %+v", list)
	}
	// Only a started browser run holds a pod.
	other := plan
	other.WayIn, other.Target = store.WayInManual, "platform/web"
	o, err := s.CreateIntegrationSetup(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	o.Status, o.StartedBy, o.BrowserPod = store.SetupStarted, "alice", "setup-browser-y"
	if _, err := s.UpdateIntegrationSetup(ctx, o, store.SetupOffered); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("manual run with a pod: %v", err)
	}
}
