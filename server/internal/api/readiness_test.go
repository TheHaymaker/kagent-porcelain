package api

import (
	"context"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/readiness"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func codesOf(checks []*wb.ReadinessCheck, st wb.ReadinessStatus) []string {
	var out []string
	for _, c := range checks {
		if c.GetStatus() == st {
			out = append(out, c.GetCode())
		}
	}
	return out
}

// Readiness answers only those who may see the subject, and a bot's crew
// checks only those who may see the crew. A new crew's GitLab integration
// with a draft default bot lists what stops it, each with its fix.
func TestReadinessOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	if _, err := srv.GetReadiness(ctx, &wb.GetReadinessRequest{Kind: wb.ReadinessKind_READINESS_KIND_CREW, Id: "x"}); code(err) != codes.Unimplemented {
		t.Fatalf("unconfigured: %v", err)
	}

	c, err := s.CreateCrew(ctx, store.Crew{Slug: "e2e", Name: "E2E", Namespace: "crew-e2e", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint}})
	if err != nil {
		t.Fatal(err)
	}
	crews := &crew.Service{Store: s, Audit: srv.Audit, Org: srv.Policy}
	srv.Crews = crews
	srv.Bots = &bot.Service{Store: s, Audit: srv.Audit, Approvals: srv.Approvals}
	srv.Integrations = &integration.Service{Store: s, Audit: srv.Audit}
	srv.Readiness = &readiness.Service{Store: s, Crews: crews}

	b, err := srv.CreateBot(ctx, &wb.CreateBotRequest{CrewId: c.ID, Name: "triage", Spec: &wb.BotSpec{Goal: "Hand items on", Agent: "crew-e2e/triage"}})
	if err != nil {
		t.Fatal(err)
	}
	ig, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "workbench-sample", URL: "https://gitlab.com/a/b", BaseURL: "https://gitlab.com", Target: "a/b",
		CrewID: c.ID, DefaultBot: "triage", Enabled: true, Status: store.IntegrationWaiting, WebhookMode: store.WebhookManual, CreatedBy: "mallory"})
	if err != nil {
		t.Fatal(err)
	}

	res, err := srv.GetReadiness(ctx, &wb.GetReadinessRequest{Kind: wb.ReadinessKind_READINESS_KIND_INTEGRATION, Id: ig.ID})
	if err != nil {
		t.Fatal(err)
	}
	needs := codesOf(res.GetChecks(), wb.ReadinessStatus_READINESS_STATUS_NEEDS_YOU)
	for _, want := range []string{readiness.IntegrationDefaultBotInactive, readiness.IntegrationNoToken, readiness.CrewNotProvisioned,
		readiness.CrewNoGatewayKey, readiness.CrewNoToolGrants, readiness.BotNoTools} {
		if !slices.Contains(needs, want) {
			t.Errorf("no %s in %v", want, needs)
		}
	}
	if res.GetReady() || !slices.Contains(codesOf(res.GetChecks(), wb.ReadinessStatus_READINESS_STATUS_OPTIONAL), readiness.IntegrationLabelFilter) {
		t.Fatalf("%v", res)
	}
	for _, ch := range res.GetChecks() {
		if ch.GetCode() == readiness.IntegrationDefaultBotInactive && (ch.GetFix().GetLink() != "/bots/"+b.GetBot().GetId() || ch.GetSubjectId() != ig.ID) {
			t.Fatalf("fix %v", ch)
		}
	}

	// Someone outside the crew sees neither the integration nor the crew,
	// and a bot's checklist without the crew's lines.
	*as = identity.Caller{ID: "eve", Groups: []string{"requesters"}}
	if _, err := srv.GetReadiness(ctx, &wb.GetReadinessRequest{Kind: wb.ReadinessKind_READINESS_KIND_INTEGRATION, Id: ig.ID}); code(err) != codes.NotFound {
		t.Fatalf("outsider integration: %v", err)
	}
	if _, err := srv.GetReadiness(ctx, &wb.GetReadinessRequest{Kind: wb.ReadinessKind_READINESS_KIND_CREW, Id: c.ID}); code(err) != codes.PermissionDenied && code(err) != codes.NotFound {
		t.Fatalf("outsider crew: %v", err)
	}
	br, err := srv.GetReadiness(ctx, &wb.GetReadinessRequest{Kind: wb.ReadinessKind_READINESS_KIND_BOT, Id: b.GetBot().GetId()})
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range br.GetChecks() {
		if ch.GetSubjectKind() != wb.ReadinessKind_READINESS_KIND_BOT {
			t.Fatalf("outsider sees %v", ch)
		}
	}
	if !slices.Contains(codesOf(br.GetChecks(), wb.ReadinessStatus_READINESS_STATUS_NEEDS_YOU), readiness.BotDraft) {
		t.Fatalf("%v", br)
	}
	if _, err := srv.GetReadiness(ctx, &wb.GetReadinessRequest{Id: c.ID}); code(err) != codes.InvalidArgument {
		t.Fatalf("no kind: %v", err)
	}

	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	cr, err := srv.GetReadiness(ctx, &wb.GetReadinessRequest{Kind: wb.ReadinessKind_READINESS_KIND_CREW, Id: c.ID})
	if err != nil || !slices.Contains(codesOf(cr.GetChecks(), wb.ReadinessStatus_READINESS_STATUS_READY), readiness.CrewBudgetSpent) {
		t.Fatalf("%v %v", cr, err)
	}
}
