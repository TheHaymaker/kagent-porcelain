package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestIntegrationSetupsOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := srv.GetIntegrationSetup(ctx, &wb.GetIntegrationSetupRequest{Id: "set_x"}); code(err) != codes.Unimplemented {
		t.Fatalf("unconfigured: %v", err)
	}
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	srv.Integrations = &integration.Service{Store: s, Audit: srv.Audit, ConnectReady: func(string, string) bool { return true }}
	run, err := srv.Integrations.OfferSetup(ctx, integration.Actor{ID: "alice"}, integration.NewSetup{Kind: integration.KindGitLab,
		URL: "https://gitlab.com/platform/api", CrewID: crew.ID})
	if err != nil {
		t.Fatal(err)
	}

	got, err := srv.GetIntegrationSetup(ctx, &wb.GetIntegrationSetupRequest{Id: run.ID})
	if err != nil {
		t.Fatal(err)
	}
	g := got.Setup
	if g.Status != wb.IntegrationSetupStatus_INTEGRATION_SETUP_STATUS_OFFERED || g.WayIn != wb.IntegrationSetupWayIn_INTEGRATION_SETUP_WAY_IN_CONNECT ||
		g.Plan.GetTokenRole() != "developer" || g.Plan.GetTokenDays() != 90 || g.Plan.GetSecretName() != "gitlab-token" || g.CrewSlug != "payments" ||
		g.CanStart || !g.CanCancel || g.OfferedBy.GetId() != "alice" || len(g.Steps) != 5 ||
		g.Steps[0].State != wb.IntegrationSetupStepState_INTEGRATION_SETUP_STEP_STATE_PENDING || g.TokenExpiresOn != "" {
		t.Fatalf("member view %v", g)
	}
	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	if got, _ := srv.GetIntegrationSetup(ctx, &wb.GetIntegrationSetupRequest{Id: run.ID}); !got.GetSetup().GetCanStart() {
		t.Fatalf("a maintainer may start it: %v", got)
	}
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	if _, err := srv.GetIntegrationSetup(ctx, &wb.GetIntegrationSetupRequest{Id: run.ID}); code(err) != codes.NotFound {
		t.Fatalf("outsider: %v", err)
	}
	if _, err := srv.CancelIntegrationSetup(ctx, &wb.CancelIntegrationSetupRequest{Id: run.ID}); code(err) != codes.NotFound {
		t.Fatalf("outsider cancel: %v", err)
	}
	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	c, err := srv.CancelIntegrationSetup(ctx, &wb.CancelIntegrationSetupRequest{Id: run.ID})
	if err != nil || c.Setup.Status != wb.IntegrationSetupStatus_INTEGRATION_SETUP_STATUS_CANCELLED || c.Setup.CanCancel {
		t.Fatalf("cancel %v %v", c, err)
	}
	if _, err := srv.CancelIntegrationSetup(ctx, &wb.CancelIntegrationSetupRequest{Id: run.ID}); code(err) != codes.InvalidArgument {
		t.Fatalf("cancel twice: %v", err)
	}
}
