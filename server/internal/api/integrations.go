package api

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// integrationActor is the caller as the integrations domain sees them.
func (s *Server) integrationActor(ctx context.Context) (integration.Actor, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return integration.Actor{}, err
	}
	if s.Integrations == nil {
		return integration.Actor{}, status.Error(codes.Unimplemented, "integrations are not set up on this deployment")
	}
	return integration.Actor{ID: c.ID, Groups: c.Groups, Surface: c.Surface, Platform: s.has(c, authz.PlatformEngineer),
		Name: c.Name, Email: c.Email}, nil
}

func integrationStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, integration.ErrPermission):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, integration.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, integration.ErrUnavailable):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return toStatus(err)
}

var integrationKindToProto = map[string]wb.IntegrationKind{
	integration.KindGitLab: wb.IntegrationKind_INTEGRATION_KIND_GITLAB, integration.KindJira: wb.IntegrationKind_INTEGRATION_KIND_JIRA,
	integration.KindCloudMonitoring: wb.IntegrationKind_INTEGRATION_KIND_CLOUD_MONITORING, integration.KindGrafana: wb.IntegrationKind_INTEGRATION_KIND_GRAFANA,
}

func integrationKindFromProto(k wb.IntegrationKind) string {
	for s, p := range integrationKindToProto {
		if p == k {
			return s
		}
	}
	return ""
}

var integrationStatusToProto = map[string]wb.IntegrationStatus{
	store.IntegrationWaiting: wb.IntegrationStatus_INTEGRATION_STATUS_WAITING, store.IntegrationConnected: wb.IntegrationStatus_INTEGRATION_STATUS_CONNECTED,
	store.IntegrationNeedsAttention: wb.IntegrationStatus_INTEGRATION_STATUS_NEEDS_ATTENTION,
}

var webhookModeToProto = map[string]wb.WebhookMode{store.WebhookAutomatic: wb.WebhookMode_WEBHOOK_MODE_AUTOMATIC, store.WebhookManual: wb.WebhookMode_WEBHOOK_MODE_MANUAL}

// integrationOut converts an integration. The credential never leaves:
// only whether one is stored, and its hint.
func (p people) integrationOut(v integration.View) *wb.Integration {
	st := integrationStatusToProto[v.Status]
	if !v.Enabled {
		st = wb.IntegrationStatus_INTEGRATION_STATUS_DISABLED
	}
	return &wb.Integration{Id: v.ID, Kind: integrationKindToProto[v.Kind], Name: v.Name, Url: v.URL, BaseUrl: v.BaseURL, Target: v.Target,
		CrewId: v.CrewID, DefaultBot: v.DefaultBot, HasCredential: v.Credential != nil, CredentialHint: v.CredentialHint,
		WebhookMode: webhookModeToProto[v.WebhookMode], Status: st, StatusDetail: v.StatusDetail, WebhookUrl: v.WebhookURL,
		LastDeliveryAt: tsp(v.LastDeliveryAt), CreatedBy: p.person(v.CreatedBy), CreatedAt: tsp(v.CreatedAt), UpdatedAt: tsp(v.UpdatedAt),
		CanManage: v.CanManage, HandoffComments: v.HandoffComments, LabelFilter: v.LabelFilter, AppId: v.AppID}
}

func (s *Server) integrationOut(ctx context.Context, v integration.View) *wb.Integration {
	return s.people(ctx, v.CreatedBy).integrationOut(v)
}

func setupOut(st integration.Setup) *wb.WebhookSetup {
	return &wb.WebhookSetup{Url: st.URL, Secret: st.Secret, SourceSettingsUrl: st.SourceSettingsURL, Steps: st.Steps,
		AddedAutomatically: st.AddedAutomatically}
}

func credentialIn(c *wb.IntegrationCredential) *integration.Credential {
	if c == nil {
		return nil
	}
	return &integration.Credential{Username: c.GetUsername(), Token: c.GetToken()}
}

// ParseIntegrationURL implements IntegrationService.
func (s *Server) ParseIntegrationURL(ctx context.Context, req *wb.ParseIntegrationURLRequest) (*wb.ParseIntegrationURLResponse, error) {
	if _, err := s.integrationActor(ctx); err != nil {
		return nil, err
	}
	p := s.Integrations.Parse(req.GetUrl(), integrationKindFromProto(req.GetKind()))
	return &wb.ParseIntegrationURLResponse{Kind: integrationKindToProto[p.Kind], BaseUrl: p.BaseURL, Target: p.Target,
		SuggestedName: p.SuggestedName, Problem: p.Problem, CredentialHelp: p.CredentialHelp}, nil
}

// CreateIntegration implements IntegrationService.
func (s *Server) CreateIntegration(ctx context.Context, req *wb.CreateIntegrationRequest) (*wb.CreateIntegrationResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	v, st, err := s.Integrations.Create(ctx, a, integration.NewIntegration{Kind: integrationKindFromProto(req.GetKind()), URL: req.GetUrl(),
		Name: req.GetName(), CrewID: req.GetCrewId(), DefaultBot: req.GetDefaultBot(), Credential: credentialIn(req.GetCredential()),
		AddWebhook: req.GetAddWebhook()})
	if err != nil {
		return nil, integrationStatus(err)
	}
	return &wb.CreateIntegrationResponse{Integration: s.integrationOut(ctx, v), Setup: setupOut(st)}, nil
}

// GetIntegration implements IntegrationService.
func (s *Server) GetIntegration(ctx context.Context, req *wb.GetIntegrationRequest) (*wb.GetIntegrationResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.Integrations.Get(ctx, a, req.GetId())
	if err != nil {
		return nil, integrationStatus(err)
	}
	return &wb.GetIntegrationResponse{Integration: s.integrationOut(ctx, v)}, nil
}

// ListIntegrations implements IntegrationService.
func (s *Server) ListIntegrations(ctx context.Context, req *wb.ListIntegrationsRequest) (*wb.ListIntegrationsResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	pg := page(req.GetPage())
	list, err := s.Integrations.List(ctx, a, req.GetCrewId(), integrationKindFromProto(req.GetKind()), pg)
	if err != nil {
		return nil, integrationStatus(err)
	}
	var ids []string
	for _, v := range list {
		ids = append(ids, v.CreatedBy)
	}
	p := s.people(ctx, ids...)
	out := &wb.ListIntegrationsResponse{Page: nextPage(pg, len(list))}
	for _, v := range list {
		out.Integrations = append(out.Integrations, p.integrationOut(v))
	}
	return out, nil
}

// UpdateIntegration implements IntegrationService.
func (s *Server) UpdateIntegration(ctx context.Context, req *wb.UpdateIntegrationRequest) (*wb.UpdateIntegrationResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.Integrations.Update(ctx, a, req.GetId(), req.GetUpdateMask(), integration.Update{Name: req.GetName(), CrewID: req.GetCrewId(),
		DefaultBot: req.GetDefaultBot(), Enabled: req.GetEnabled(), Credential: credentialIn(req.GetCredential()),
		HandoffComments: req.GetHandoffComments(), LabelFilter: req.GetLabelFilter()})
	if err != nil {
		return nil, integrationStatus(err)
	}
	return &wb.UpdateIntegrationResponse{Integration: s.integrationOut(ctx, v)}, nil
}

// RotateWebhookSecret implements IntegrationService.
func (s *Server) RotateWebhookSecret(ctx context.Context, req *wb.RotateWebhookSecretRequest) (*wb.RotateWebhookSecretResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	v, st, err := s.Integrations.Rotate(ctx, a, req.GetId())
	if err != nil {
		return nil, integrationStatus(err)
	}
	return &wb.RotateWebhookSecretResponse{Integration: s.integrationOut(ctx, v), Setup: setupOut(st)}, nil
}

// GetWebhookSetup implements IntegrationService.
func (s *Server) GetWebhookSetup(ctx context.Context, req *wb.GetWebhookSetupRequest) (*wb.GetWebhookSetupResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	st, err := s.Integrations.GetSetup(ctx, a, req.GetId())
	if err != nil {
		return nil, integrationStatus(err)
	}
	return &wb.GetWebhookSetupResponse{Setup: setupOut(st)}, nil
}

// TestIntegration implements IntegrationService.
func (s *Server) TestIntegration(ctx context.Context, req *wb.TestIntegrationRequest) (*wb.TestIntegrationResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	r, v, err := s.Integrations.Test(ctx, a, req.GetId())
	if err != nil {
		return nil, integrationStatus(err)
	}
	checks := make([]*wb.IntegrationCheck, 0, len(r.Checks))
	for _, c := range r.Checks {
		checks = append(checks, &wb.IntegrationCheck{State: checkStateToProto[c.State], Message: c.Message})
	}
	return &wb.TestIntegrationResponse{Ok: r.OK(), Results: r.Lines(), Checks: checks, Outcome: checkStateToProto[r.Outcome()],
		Integration: s.integrationOut(ctx, v)}, nil
}

var checkStateToProto = map[string]wb.IntegrationCheckState{
	integration.CheckPassed: wb.IntegrationCheckState_INTEGRATION_CHECK_STATE_PASSED, integration.CheckFailed: wb.IntegrationCheckState_INTEGRATION_CHECK_STATE_FAILED,
	integration.CheckSkipped: wb.IntegrationCheckState_INTEGRATION_CHECK_STATE_SKIPPED,
}

// SendSampleWorkItem implements IntegrationService.
func (s *Server) SendSampleWorkItem(ctx context.Context, req *wb.SendSampleWorkItemRequest) (*wb.SendSampleWorkItemResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	w, v, err := s.Integrations.SendSample(ctx, a, req.GetId())
	if err != nil {
		return nil, integrationStatus(err)
	}
	return &wb.SendSampleWorkItemResponse{Title: w.Title, DedupeKey: w.DedupeKey, ExternalId: w.ExternalID, Integration: s.integrationOut(ctx, v)}, nil
}

// ImportOpenIssues implements IntegrationService.
func (s *Server) ImportOpenIssues(ctx context.Context, req *wb.ImportOpenIssuesRequest) (*wb.ImportOpenIssuesResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	r, v, err := s.Integrations.ImportOpenIssues(ctx, a, req.GetId())
	if err != nil {
		return nil, integrationStatus(err)
	}
	return &wb.ImportOpenIssuesResponse{Found: int32(r.Found), Queued: int32(r.Queued), AlreadyPresent: int32(r.AlreadyPresent),
		Skipped: int32(r.Skipped), Remaining: int32(r.Remaining), Capped: r.Capped, Anonymous: r.Anonymous, Integration: s.integrationOut(ctx, v),
		Warning: r.Warning}, nil
}

// DeleteIntegration implements IntegrationService.
func (s *Server) DeleteIntegration(ctx context.Context, req *wb.DeleteIntegrationRequest) (*wb.DeleteIntegrationResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.Integrations.Delete(ctx, a, req.GetId()); err != nil {
		return nil, integrationStatus(err)
	}
	return &wb.DeleteIntegrationResponse{}, nil
}

var _ wb.IntegrationServiceServer = (*Server)(nil)
