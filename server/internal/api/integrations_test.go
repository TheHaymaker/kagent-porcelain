package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protojson"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestIntegrationMethodPolicies(t *testing.T) {
	p := MethodPolicies()
	for m, want := range map[string]auth.AccessMode{
		"/workbench.v1.IntegrationService/ParseIntegrationURL":      auth.AccessRead,
		"/workbench.v1.IntegrationService/CreateIntegration":        auth.AccessCreate,
		"/workbench.v1.IntegrationService/ListIntegrations":         auth.AccessRead,
		"/workbench.v1.IntegrationService/GetWebhookSetup":          auth.AccessRead,
		"/workbench.v1.IntegrationService/UpdateIntegration":        auth.AccessUpdate,
		"/workbench.v1.IntegrationService/RotateWebhookSecret":      auth.AccessUpdate,
		"/workbench.v1.IntegrationService/TestIntegration":          auth.AccessUpdate,
		"/workbench.v1.IntegrationService/SendSampleWorkItem":       auth.AccessUpdate,
		"/workbench.v1.IntegrationService/ImportOpenIssues":         auth.AccessCreate,
		"/workbench.v1.IntegrationService/DeleteIntegration":        auth.AccessDelete,
		"/workbench.v1.IntegrationService/GetIntegrationSetup":      auth.AccessRead,
		"/workbench.v1.IntegrationService/CancelIntegrationSetup":   auth.AccessUpdate,
		"/workbench.v1.IntegrationService/StartIntegrationSetup":    auth.AccessUpdate,
		"/workbench.v1.IntegrationService/CompleteIntegrationSetup": auth.AccessUpdate,
	} {
		if p[m] != want {
			t.Errorf("%s: %v, want %v", m, p[m], want)
		}
	}
}

func TestIntegrationsOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}

	// Without the service configured, every method says so.
	if _, err := srv.ParseIntegrationURL(ctx, &wb.ParseIntegrationURLRequest{Url: "https://gitlab.com/a/b"}); code(err) != codes.Unimplemented {
		t.Fatalf("unconfigured: %v", err)
	}
	if _, err := srv.ListIntegrations(ctx, &wb.ListIntegrationsRequest{}); code(err) != codes.Unimplemented {
		t.Fatalf("unconfigured list: %v", err)
	}

	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	var hooks []map[string]any
	gl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "glpat-0123456789abcd" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("X-Next-Page", "")
			_, _ = w.Write([]byte(`[{"iid":7,"title":"Flaky login","state":"opened","web_url":"https://x/platform/api/-/issues/7",` +
				`"updated_at":"2026-12-01T10:00:00.000Z","author":{"username":"dana"}},{"iid":8,"title":"Secret","confidential":true}]`))
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"id":42,"path_with_namespace":"platform/api"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/hooks"):
			var h map[string]any
			_ = json.NewDecoder(r.Body).Decode(&h)
			hooks = append(hooks, h)
			_, _ = w.Write([]byte(`{"id":9}`))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer gl.Close()
	sealer, _ := integration.NewSealer(bytes.Repeat([]byte{1}, 32))
	key := []byte("an-integration-key-of-at-least-32-bytes")
	srv.Integrations = &integration.Service{Store: s, Audit: srv.Audit, PublicURL: "https://wb.example.com", IntegrationKey: key,
		Sealer: sealer, Guard: integration.Guard{AllowInsecure: true}}

	parsed, err := srv.ParseIntegrationURL(ctx, &wb.ParseIntegrationURLRequest{Url: "https://acme.atlassian.net/browse/OPS-12"})
	if err != nil || parsed.Kind != wb.IntegrationKind_INTEGRATION_KIND_JIRA || parsed.Target != "OPS" || parsed.BaseUrl != "https://acme.atlassian.net" ||
		parsed.CredentialHelp == "" || parsed.Problem != "" {
		t.Fatalf("parse %v %v", parsed, err)
	}
	if p, _ := srv.ParseIntegrationURL(ctx, &wb.ParseIntegrationURLRequest{Url: "https://code.example.com/a/b"}); p.Problem == "" {
		t.Fatal("an address that does not say what it is needs a kind")
	}

	created, err := srv.CreateIntegration(ctx, &wb.CreateIntegrationRequest{Kind: wb.IntegrationKind_INTEGRATION_KIND_GITLAB,
		Url: gl.URL + "/platform/api", CrewId: crew.ID, Credential: &wb.IntegrationCredential{Token: "glpat-0123456789abcd"}, AddWebhook: true})
	if err != nil {
		t.Fatal(err)
	}
	ig := created.Integration
	if ig.WebhookMode != wb.WebhookMode_WEBHOOK_MODE_AUTOMATIC || ig.Status != wb.IntegrationStatus_INTEGRATION_STATUS_WAITING || !ig.HasCredential ||
		ig.CredentialHint != "token …abcd" || !ig.CanManage || ig.CreatedBy.GetId() != "mallory" || len(hooks) != 1 ||
		ig.WebhookUrl != "https://wb.example.com/hooks/ingest/gitlab/"+ig.Id+".1" || created.Setup.Secret != hooks[0]["token"] {
		t.Fatalf("created %v %v", created, hooks)
	}
	// The credential never goes out, in any form.
	b, _ := protojson.Marshal(created)
	if strings.Contains(string(b), "glpat-0123456789abcd") {
		t.Fatalf("credential returned: %s", b)
	}

	if _, err := srv.CreateIntegration(ctx, &wb.CreateIntegrationRequest{Kind: wb.IntegrationKind_INTEGRATION_KIND_GITLAB, Url: gl.URL + "/platform"}); code(err) != codes.InvalidArgument {
		t.Fatalf("bad url: %v", err)
	}
	if _, err := srv.CreateIntegration(ctx, &wb.CreateIntegrationRequest{Kind: wb.IntegrationKind_INTEGRATION_KIND_GRAFANA}); code(err) != codes.PermissionDenied {
		t.Fatalf("crewless by a maintainer: %v", err)
	}

	// A member sees it, cannot manage it.
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	got, err := srv.GetIntegration(ctx, &wb.GetIntegrationRequest{Id: ig.Id})
	if err != nil || got.Integration.CanManage {
		t.Fatalf("member %v %v", got, err)
	}
	if _, err := srv.GetWebhookSetup(ctx, &wb.GetWebhookSetupRequest{Id: ig.Id}); code(err) != codes.PermissionDenied {
		t.Fatalf("member setup: %v", err)
	}
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters", "approvers"}}
	if _, err := srv.GetIntegration(ctx, &wb.GetIntegrationRequest{Id: ig.Id}); code(err) != codes.NotFound {
		t.Fatalf("outsider: %v", err)
	}

	// Platform engineers see and manage everything.
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	cm, err := srv.CreateIntegration(ctx, &wb.CreateIntegrationRequest{Kind: wb.IntegrationKind_INTEGRATION_KIND_CLOUD_MONITORING})
	if err != nil || !strings.Contains(cm.Setup.Url, "?auth_token=") || strings.Contains(cm.Integration.WebhookUrl, "auth_token") {
		t.Fatalf("cloud monitoring %v %v", cm, err)
	}
	list, err := srv.ListIntegrations(ctx, &wb.ListIntegrationsRequest{})
	if err != nil || len(list.Integrations) != 2 {
		t.Fatalf("list %v %v", list, err)
	}
	if l, _ := srv.ListIntegrations(ctx, &wb.ListIntegrationsRequest{Kind: wb.IntegrationKind_INTEGRATION_KIND_GITLAB}); len(l.Integrations) != 1 {
		t.Fatalf("by kind %d", len(l.Integrations))
	}

	up, err := srv.UpdateIntegration(ctx, &wb.UpdateIntegrationRequest{Id: cm.Integration.Id, UpdateMask: []string{"enabled", "name"}, Name: "Prod alerts"})
	if err != nil || up.Integration.Status != wb.IntegrationStatus_INTEGRATION_STATUS_DISABLED || up.Integration.Name != "Prod alerts" {
		t.Fatalf("disable %v %v", up, err)
	}
	if _, err := srv.UpdateIntegration(ctx, &wb.UpdateIntegrationRequest{Id: cm.Integration.Id, UpdateMask: []string{"kind"}}); code(err) != codes.InvalidArgument {
		t.Fatalf("bad mask: %v", err)
	}
	if !ig.HandoffComments {
		t.Fatal("handoff comments are on for a new integration")
	}
	lf, err := srv.UpdateIntegration(ctx, &wb.UpdateIntegrationRequest{Id: ig.Id, UpdateMask: []string{"label_filter", "handoff_comments"},
		LabelFilter: []string{"workbench"}, HandoffComments: false})
	if err != nil || lf.Integration.HandoffComments || len(lf.Integration.LabelFilter) != 1 || lf.Integration.LabelFilter[0] != "workbench" {
		t.Fatalf("label filter %v %v", lf, err)
	}
	if _, err := srv.UpdateIntegration(ctx, &wb.UpdateIntegrationRequest{Id: cm.Integration.Id, UpdateMask: []string{"label_filter"},
		LabelFilter: []string{"x"}}); code(err) != codes.InvalidArgument {
		t.Fatalf("alerts have no label filter: %v", err)
	}
	rot, err := srv.RotateWebhookSecret(ctx, &wb.RotateWebhookSecretRequest{Id: ig.Id})
	if err != nil || !strings.HasSuffix(rot.Integration.WebhookUrl, ".2") || rot.Setup.Secret == created.Setup.Secret {
		t.Fatalf("rotate %v %v", rot, err)
	}
	setup, err := srv.GetWebhookSetup(ctx, &wb.GetWebhookSetupRequest{Id: ig.Id})
	if err != nil || setup.Setup.Secret != rot.Setup.Secret || setup.Setup.Secret != ingest.HookSecret(key, "gitlab", ig.Id+".2") {
		t.Fatalf("setup %v %v", setup, err)
	}
	test, err := srv.TestIntegration(ctx, &wb.TestIntegrationRequest{Id: ig.Id})
	if err != nil || !test.Ok || len(test.Results) == 0 || test.Outcome != wb.IntegrationCheckState_INTEGRATION_CHECK_STATE_PASSED ||
		len(test.Checks) != len(test.Results) || test.Checks[0].State != wb.IntegrationCheckState_INTEGRATION_CHECK_STATE_PASSED {
		t.Fatalf("test %v %v", test, err)
	}
	// Cloud Monitoring has nothing to check: skipped, not failed.
	skipped, err := srv.TestIntegration(ctx, &wb.TestIntegrationRequest{Id: cm.Integration.Id})
	if err != nil || !skipped.Ok || skipped.Outcome != wb.IntegrationCheckState_INTEGRATION_CHECK_STATE_SKIPPED ||
		skipped.Checks[0].State != wb.IntegrationCheckState_INTEGRATION_CHECK_STATE_SKIPPED {
		t.Fatalf("skipped test %v %v", skipped, err)
	}

	// A sample needs the queue; it goes through the integration's address.
	if _, err := srv.SendSampleWorkItem(ctx, &wb.SendSampleWorkItemRequest{Id: ig.Id}); code(err) != codes.FailedPrecondition {
		t.Fatalf("sample without a queue: %v", err)
	}
	q := &ingest.Memory{}
	srv.Integrations.Publisher = q
	sample, err := srv.SendSampleWorkItem(ctx, &wb.SendSampleWorkItemRequest{Id: ig.Id})
	if err != nil || !strings.HasPrefix(sample.Title, integration.SamplePrefix) || sample.DedupeKey == "" || sample.Integration.GetId() != ig.Id {
		t.Fatalf("sample %v %v", sample, err)
	}
	if _, err := srv.SendSampleWorkItem(ctx, &wb.SendSampleWorkItemRequest{Id: cm.Integration.Id}); code(err) != codes.InvalidArgument {
		t.Fatalf("sample through a turned-off integration: %v", err)
	}
	// Importing open issues: GitLab only; confidential ones are skipped.
	imp, err := srv.ImportOpenIssues(ctx, &wb.ImportOpenIssuesRequest{Id: ig.Id})
	if err != nil || imp.Found != 2 || imp.Queued != 1 || imp.Skipped != 1 || imp.AlreadyPresent != 0 || imp.Capped || imp.Anonymous ||
		imp.Integration.GetId() != ig.Id {
		t.Fatalf("import %v %v", imp, err)
	}
	if _, err := srv.ImportOpenIssues(ctx, &wb.ImportOpenIssuesRequest{Id: cm.Integration.Id}); code(err) != codes.InvalidArgument {
		t.Fatalf("import from Cloud Monitoring: %v", err)
	}
	if _, err := srv.DeleteIntegration(ctx, &wb.DeleteIntegrationRequest{Id: ig.Id}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.GetIntegration(ctx, &wb.GetIntegrationRequest{Id: ig.Id}); code(err) != codes.NotFound {
		t.Fatalf("deleted: %v", err)
	}
	if _, err := srv.DeleteIntegration(ctx, &wb.DeleteIntegrationRequest{}); code(err) != codes.InvalidArgument {
		t.Fatalf("no id: %v", err)
	}
}
