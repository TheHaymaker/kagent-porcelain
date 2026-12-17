package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

var setupStatusToProto = map[string]wb.IntegrationSetupStatus{
	store.SetupOffered:   wb.IntegrationSetupStatus_INTEGRATION_SETUP_STATUS_OFFERED,
	store.SetupStarted:   wb.IntegrationSetupStatus_INTEGRATION_SETUP_STATUS_STARTED,
	store.SetupFinished:  wb.IntegrationSetupStatus_INTEGRATION_SETUP_STATUS_FINISHED,
	store.SetupFailed:    wb.IntegrationSetupStatus_INTEGRATION_SETUP_STATUS_FAILED,
	store.SetupCancelled: wb.IntegrationSetupStatus_INTEGRATION_SETUP_STATUS_CANCELLED,
}

var setupWayInToProto = map[string]wb.IntegrationSetupWayIn{
	store.WayInConnect: wb.IntegrationSetupWayIn_INTEGRATION_SETUP_WAY_IN_CONNECT,
	store.WayInManual:  wb.IntegrationSetupWayIn_INTEGRATION_SETUP_WAY_IN_MANUAL,
	store.WayInBrowser: wb.IntegrationSetupWayIn_INTEGRATION_SETUP_WAY_IN_BROWSER,
}

var setupStepStateToProto = map[string]wb.IntegrationSetupStepState{
	store.StepPending: wb.IntegrationSetupStepState_INTEGRATION_SETUP_STEP_STATE_PENDING,
	store.StepRunning: wb.IntegrationSetupStepState_INTEGRATION_SETUP_STEP_STATE_RUNNING,
	store.StepDone:    wb.IntegrationSetupStepState_INTEGRATION_SETUP_STEP_STATE_DONE,
	store.StepFailed:  wb.IntegrationSetupStepState_INTEGRATION_SETUP_STEP_STATE_FAILED,
	store.StepSkipped: wb.IntegrationSetupStepState_INTEGRATION_SETUP_STEP_STATE_SKIPPED,
}

// integrationSetupOut converts a setup run. A run holds no token, so none
// can leave here.
func (p people) integrationSetupOut(v integration.SetupView) *wb.IntegrationSetup {
	steps := make([]*wb.IntegrationSetupStep, 0, len(v.Steps))
	for _, st := range v.Steps {
		steps = append(steps, &wb.IntegrationSetupStep{Key: st.Key, Label: st.Label, State: setupStepStateToProto[st.State], Note: st.Note})
	}
	out := &wb.IntegrationSetup{Id: v.ID, Kind: integrationKindToProto[v.Kind], Url: v.URL, BaseUrl: v.BaseURL, Target: v.Target,
		CrewId: v.CrewID, CrewSlug: v.CrewSlug, WayIn: setupWayInToProto[v.WayIn],
		Plan: &wb.IntegrationSetupPlan{TokenName: v.TokenName, TokenRole: v.TokenRole, TokenScopes: v.TokenScopes,
			TokenDays: int32(v.TokenDays), SecretName: v.SecretName},
		Status: setupStatusToProto[v.Status], Steps: steps, Detail: v.Detail, OfferedBy: p.person(v.OfferedBy),
		StartedBy: p.person(v.StartedBy), StartedAt: tsp(v.StartedAt), IntegrationId: v.IntegrationID,
		StoredSecretName: v.StoredSecretName, CanStart: v.CanStart, CanCancel: v.CanCancel, CreatedAt: tsp(v.CreatedAt),
		UpdatedAt: tsp(v.UpdatedAt), BrowserLive: v.BrowserLive}
	if !v.ProviderTokenExpires.IsZero() {
		out.TokenExpiresOn = v.ProviderTokenExpires.Format("2006-01-02")
	}
	return out
}

func (s *Server) integrationSetupOut(ctx context.Context, v integration.SetupView) *wb.IntegrationSetup {
	return s.people(ctx, v.OfferedBy, v.StartedBy).integrationSetupOut(v)
}

// GetIntegrationSetup implements IntegrationService.
func (s *Server) GetIntegrationSetup(ctx context.Context, req *wb.GetIntegrationSetupRequest) (*wb.GetIntegrationSetupResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.Integrations.GetSetupRun(ctx, a, req.GetId())
	if err != nil {
		return nil, integrationStatus(err)
	}
	return &wb.GetIntegrationSetupResponse{Setup: s.integrationSetupOut(ctx, v)}, nil
}

// CancelIntegrationSetup implements IntegrationService.
func (s *Server) CancelIntegrationSetup(ctx context.Context, req *wb.CancelIntegrationSetupRequest) (*wb.CancelIntegrationSetupResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.Integrations.CancelSetupRun(ctx, a, req.GetId())
	if err != nil {
		return nil, integrationStatus(err)
	}
	return &wb.CancelIntegrationSetupResponse{Setup: s.integrationSetupOut(ctx, v)}, nil
}

// StartIntegrationSetup implements IntegrationService.
func (s *Server) StartIntegrationSetup(ctx context.Context, req *wb.StartIntegrationSetupRequest) (*wb.StartIntegrationSetupResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	run, err := s.Integrations.GetSetupRun(ctx, a, req.GetId())
	if err != nil {
		return nil, integrationStatus(err)
	}
	if run.WayIn == store.WayInBrowser {
		// The guided browser: Workbench opens it and drives it; the Setup
		// card shows it. No address to go to.
		v, err := s.Integrations.StartSetupBrowser(ctx, a, req.GetId())
		if err != nil {
			return nil, setupBrowserStatus(err)
		}
		return &wb.StartIntegrationSetupResponse{Setup: s.integrationSetupOut(ctx, v)}, nil
	}
	v, signIn, err := s.Integrations.StartSetupConnect(ctx, a, req.GetId())
	if err != nil {
		return nil, integrationStatus(err)
	}
	return &wb.StartIntegrationSetupResponse{Setup: s.integrationSetupOut(ctx, v), SignInUrl: signIn}, nil
}

// maxSignInField bounds what GitLab's redirect may carry back.
const maxSignInField = 2048

// CompleteIntegrationSetup implements IntegrationService.
func (s *Server) CompleteIntegrationSetup(ctx context.Context, req *wb.CompleteIntegrationSetupRequest) (*wb.CompleteIntegrationSetupResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	if len(req.GetState()) > maxSignInField || len(req.GetCode()) > maxSignInField || len(req.GetError()) > maxSignInField {
		return nil, status.Error(codes.InvalidArgument, "this sign-in wasn't started from a Workbench setup")
	}
	v, err := s.Integrations.CompleteSetupConnect(ctx, a, req.GetState(), req.GetCode(), req.GetError())
	if err != nil {
		return nil, integrationStatus(err)
	}
	return &wb.CompleteIntegrationSetupResponse{Setup: s.integrationSetupOut(ctx, v)}, nil
}

var _ integration.CrewSecretWriter = (*Server)(nil)
