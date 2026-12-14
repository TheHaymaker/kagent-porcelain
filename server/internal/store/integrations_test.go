package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

func TestIntegrationLifecycle(t *testing.T) {
	s := testdb.New(t)
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	gl, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "platform/api", URL: "https://gitlab.com/platform/api",
		BaseURL: "https://gitlab.com", Target: "platform/api", CrewID: crew.ID, DefaultBot: "ci-watcher", Credential: []byte{1, 2, 3},
		CredentialHint: "token …abcd", Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	if gl.Generation != 1 || gl.Status != store.IntegrationWaiting || gl.WebhookMode != store.WebhookManual || !gl.LastDeliveryAt.IsZero() ||
		gl.CrewID != crew.ID || len(gl.Credential) != 3 {
		t.Fatalf("created %+v", gl)
	}
	cm, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationCloudMonitoring, Name: "alerts", Enabled: true, CreatedBy: "pat"})
	if err != nil || cm.CrewID != "" {
		t.Fatalf("crewless alert source: %+v %v", cm, err)
	}

	// The table refuses what makes no sense.
	for name, bad := range map[string]store.Integration{
		"bot without crew":       {Kind: store.IntegrationGrafana, Name: "g", DefaultBot: "x", CreatedBy: "pat"},
		"gitlab without target":  {Kind: store.IntegrationGitLab, Name: "g", BaseURL: "https://gitlab.com", CreatedBy: "pat"},
		"unknown kind":           {Kind: "github", Name: "g", CreatedBy: "pat"},
		"hint without secret":    {Kind: store.IntegrationGrafana, Name: "g", CredentialHint: "x", CreatedBy: "pat"},
		"automatic without hook": {Kind: store.IntegrationGrafana, Name: "g", WebhookMode: store.WebhookAutomatic, CreatedBy: "pat"},
	} {
		if _, err := s.CreateIntegration(ctx, bad); !errors.Is(err, store.ErrConflict) {
			t.Errorf("%s: %v", name, err)
		}
	}

	all, err := s.ListIntegrations(ctx, store.IntegrationFilter{}, store.Page{})
	if err != nil || len(all) != 2 {
		t.Fatalf("all %d %v", len(all), err)
	}
	mine, _ := s.ListIntegrations(ctx, store.IntegrationFilter{CrewIDs: []string{crew.ID}}, store.Page{})
	none, _ := s.ListIntegrations(ctx, store.IntegrationFilter{CrewIDs: []string{}}, store.Page{})
	kind, _ := s.ListIntegrations(ctx, store.IntegrationFilter{Kind: store.IntegrationCloudMonitoring}, store.Page{})
	polled, _ := s.ListIntegrations(ctx, store.IntegrationFilter{Polled: true}, store.Page{})
	if len(mine) != 1 || mine[0].ID != gl.ID || len(none) != 0 || len(kind) != 1 || kind[0].ID != cm.ID || len(polled) != 1 {
		t.Fatalf("filters: mine %d none %d kind %d polled %d", len(mine), len(none), len(kind), len(polled))
	}

	gl.Name, gl.WebhookMode, gl.ExternalHookID, gl.Credential, gl.CredentialHint = "API", store.WebhookAutomatic, "77", nil, ""
	gl.CrewID, gl.DefaultBot = "", ""
	up, err := s.UpdateIntegration(ctx, gl)
	if err != nil || up.Name != "API" || up.ExternalHookID != "77" || up.Credential != nil || up.CrewID != "" || !up.UpdatedAt.After(gl.CreatedAt.Add(-time.Second)) {
		t.Fatalf("update %+v %v", up, err)
	}
	rot, err := s.RotateIntegration(ctx, gl.ID)
	if err != nil || rot.Generation != 2 {
		t.Fatalf("rotate %+v %v", rot, err)
	}

	if _, err := s.SetIntegrationStatus(ctx, gl.ID, store.IntegrationNeedsAttention, "could not add the webhook"); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	if err := s.IntegrationDelivered(ctx, gl.ID, at); err != nil {
		t.Fatal(err)
	}
	// An older delivery processed late does not move the stamp back.
	if err := s.IntegrationDelivered(ctx, gl.ID, at.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetIntegration(ctx, gl.ID)
	if got.Status != store.IntegrationConnected || got.StatusDetail != "" || !got.LastDeliveryAt.Equal(at) {
		t.Fatalf("delivered %+v", got)
	}

	if err := s.DeleteIntegration(ctx, gl.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetIntegration(ctx, gl.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted: %v", err)
	}
	if err := s.DeleteIntegration(ctx, gl.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	if err := s.IntegrationDelivered(ctx, gl.ID, at); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("delivery for a deleted integration: %v", err)
	}
}
