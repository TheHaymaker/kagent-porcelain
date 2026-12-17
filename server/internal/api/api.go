// Package api serves Workbench's gRPC services on kagent's own gRPC server,
// so they share its transport (gRPC and gRPC-Web), authenticator and
// interceptors. Each handler translates between the wire and the domain
// packages; no rule lives here.
package api

import (
	"context"
	"errors"
	"log/slog"
	"strconv"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/accesstoken"
	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/botlib"
	"github.com/thehaymaker/kagent-porcelain/server/internal/components"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/evidence"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/images"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/lesson"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/mcptools"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/preview"
	"github.com/thehaymaker/kagent-porcelain/server/internal/readiness"
	"github.com/thehaymaker/kagent-porcelain/server/internal/registry"
	"github.com/thehaymaker/kagent-porcelain/server/internal/schedule"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
	"github.com/thehaymaker/kagent-porcelain/server/internal/workflow"
)

// LinkVerifier checks tokens presented to LinkIdentity.
type LinkVerifier interface {
	VerifyLinkToken(ctx context.Context, raw string) (issuer, subject, hint string, err error)
}

// BotModels lists the chat models the model gateway serves. crew.LiteLLM
// implements it.
type BotModels interface {
	ChatModels(ctx context.Context) ([]string, error)
}

// Server implements every Workbench service.
type Server struct {
	wb.UnimplementedIdentityServiceServer
	wb.UnimplementedApprovalServiceServer
	wb.UnimplementedSettingsServiceServer
	wb.UnimplementedAppServiceServer
	wb.UnimplementedAuditServiceServer
	wb.UnimplementedNotificationServiceServer
	wb.UnimplementedUsageServiceServer
	wb.UnimplementedComponentServiceServer
	wb.UnimplementedCrewServiceServer
	wb.UnimplementedWorkServiceServer
	wb.UnimplementedWorkItemServiceServer
	wb.UnimplementedLibraryServiceServer
	wb.UnimplementedLessonServiceServer
	wb.UnimplementedBotServiceServer
	wb.UnimplementedIntegrationServiceServer
	wb.UnimplementedScheduleServiceServer
	wb.UnimplementedReadinessServiceServer
	wb.UnimplementedPreferenceServiceServer
	wb.UnimplementedSearchServiceServer
	wb.UnimplementedFleetGraphServiceServer
	wb.UnimplementedEvidenceServiceServer
	wb.UnimplementedCrewSecretServiceServer
	wb.UnimplementedWorkflowServiceServer
	wb.UnimplementedEstimateServiceServer
	wb.UnimplementedAccessServiceServer
	wb.UnimplementedImageServiceServer

	Store      *store.Store
	Authz      *authz.Authorizer
	Approvals  *approval.Service
	Registry   *registry.Registry
	Meter      *usage.Meter
	Components *components.Validator
	Links      LinkVerifier
	Kagent     kagent.Client
	Audit      audit.Recorder
	Policy     policy.Policy
	// Crews is nil when crews are not wired; CrewService then answers Unimplemented.
	Crews *crew.Service
	// Work is the conductor behind WorkService (ADR 0008).
	Work *ledger.Conductor
	// Ingest replays work items; nil when ingestion is off.
	Ingest *ingest.Consumer
	// WorkCrews widens work item visibility to crew members; optional.
	WorkCrews CrewMemberships
	// Library is the definitions registry (ADR 0012); nil leaves
	// LibraryService unimplemented.
	Library *library.Service
	// Lessons is the learning loop (requirement 37).
	Lessons *lesson.Service
	Bots    *bot.Service
	// Models lists the model gateway's chat models for a bot's model
	// field; nil when no gateway is configured.
	Models BotModels
	// DefaultBotModel is the model a bot with no model of its own runs on
	// (crews.liteLLM.agentModel).
	DefaultBotModel string
	// BotModelList is the organisation's model list (crews.liteLLM.models,
	// plan P0.10): when set, ListBotModels offers only these and the
	// default, of those the gateway serves.
	BotModelList []string
	// HiddenBotModels are gateway aliases ListBotModels leaves out.
	HiddenBotModels []string
	// Integrations connects sources from inside the app (ADR 0017); nil
	// leaves IntegrationService unimplemented.
	Integrations *integration.Service
	// Secrets encrypts crew secrets (P4.4); nil refuses storing one.
	Secrets *integration.Sealer
	// Schedules changes kagent scheduled runs and audits each change; nil
	// leaves ScheduleService unimplemented.
	Schedules *schedule.Service
	// Readiness checks integrations, crews and bots (ADR 0020 section 3);
	// nil leaves ReadinessService unimplemented.
	Readiness *readiness.Service
	// Evidence reads the screenshots checks cite (P2.9); nil answers
	// GetEvidence with Unavailable.
	Evidence evidence.Store
	// Missing creates the crews and bots routing names but Workbench does
	// not have, when someone presses Create (P1.24); nil leaves
	// CreateMissing unimplemented and offers no Create.
	Missing *autocreate.Service
	// BotLibrary shares bots between crews through the Library (P1.26);
	// nil leaves its methods unimplemented.
	BotLibrary *botlib.Service
	// Workflows keeps, publishes and runs crews' workflow graphs (P6.2);
	// nil leaves WorkflowService unimplemented.
	Workflows *workflow.Service
	// Tokens issues personal tokens and CI keys (P5.14); nil leaves
	// AccessService unimplemented.
	Tokens *accesstoken.Service
	// Previews makes links to apps' test versions on the preview proxy
	// (requirement 32); nil answers GetPreviewLink with FailedPrecondition.
	Previews *preview.Linker
	// Images are the Designer's images (plan P0.14); nil answers GetImage
	// with Unavailable.
	Images *images.Service
	// PersonTools are the tools on /mcp a person may call, for the CLI and
	// /mcp screen.
	PersonTools []mcptools.PersonTool
	// callerFrom is replaced in tests.
	callerFrom func(context.Context) (identity.Caller, bool)
}

// Register adds the services to kagent's gRPC server. It is app.Options.GRPCServices.
// Every method it adds runs authorizeRPC before its handler.
func (s *Server) Register(r grpc.ServiceRegistrar) {
	r = guardedRegistrar{next: r, s: s}
	wb.RegisterIdentityServiceServer(r, s)
	wb.RegisterApprovalServiceServer(r, s)
	wb.RegisterAppServiceServer(r, s)
	wb.RegisterAuditServiceServer(r, s)
	wb.RegisterNotificationServiceServer(r, s)
	wb.RegisterUsageServiceServer(r, s)
	wb.RegisterComponentServiceServer(r, s)
	wb.RegisterCrewServiceServer(r, s)
	wb.RegisterWorkServiceServer(r, s)
	wb.RegisterWorkItemServiceServer(r, s)
	wb.RegisterAccessServiceServer(r, s)
	wb.RegisterLibraryServiceServer(r, s)
	wb.RegisterLessonServiceServer(r, s)
	wb.RegisterBotServiceServer(r, s)
	wb.RegisterIntegrationServiceServer(r, s)
	wb.RegisterScheduleServiceServer(r, s)
	wb.RegisterReadinessServiceServer(r, s)
	wb.RegisterPreferenceServiceServer(r, s)
	wb.RegisterSearchServiceServer(r, s)
	wb.RegisterFleetGraphServiceServer(r, s)
	wb.RegisterCrewSecretServiceServer(r, s)
	wb.RegisterSettingsServiceServer(r, s)
	wb.RegisterEvidenceServiceServer(r, s)
	wb.RegisterWorkflowServiceServer(r, s)
	wb.RegisterEstimateServiceServer(r, s)
	wb.RegisterImageServiceServer(r, s)
}

// MethodPolicies declares access for every method Register adds. kagent's
// authentication interceptor refuses a method without a policy, so a method
// missing here is closed, never open. Workbench's handlers then apply their
// own per-object checks.
func MethodPolicies() map[string]auth.AccessMode {
	out := map[string]auth.AccessMode{}
	for _, sd := range []grpc.ServiceDesc{wb.IdentityService_ServiceDesc, wb.ApprovalService_ServiceDesc, wb.AppService_ServiceDesc,
		wb.AuditService_ServiceDesc, wb.NotificationService_ServiceDesc, wb.UsageService_ServiceDesc, wb.ComponentService_ServiceDesc,
		wb.CrewService_ServiceDesc, wb.WorkService_ServiceDesc, wb.WorkItemService_ServiceDesc, wb.LibraryService_ServiceDesc, wb.LessonService_ServiceDesc, wb.BotService_ServiceDesc,
		wb.IntegrationService_ServiceDesc, wb.ScheduleService_ServiceDesc, wb.ReadinessService_ServiceDesc, wb.PreferenceService_ServiceDesc, wb.SearchService_ServiceDesc, wb.FleetGraphService_ServiceDesc, wb.CrewSecretService_ServiceDesc,
		wb.SettingsService_ServiceDesc, wb.EvidenceService_ServiceDesc, wb.WorkflowService_ServiceDesc, wb.EstimateService_ServiceDesc, wb.AccessService_ServiceDesc,
		wb.ImageService_ServiceDesc} {
		for _, m := range sd.Methods {
			out["/"+sd.ServiceName+"/"+m.MethodName] = accessFor(m.MethodName)
		}
		for _, st := range sd.Streams {
			out["/"+sd.ServiceName+"/"+st.StreamName] = accessFor(st.StreamName)
		}
	}
	return out
}

func accessFor(method string) auth.AccessMode {
	for _, p := range []struct {
		prefix string
		mode   auth.AccessMode
	}{{"Get", auth.AccessRead}, {"List", auth.AccessRead}, {"Verify", auth.AccessRead}, {"Watch", auth.AccessRead}, {"Unlink", auth.AccessDelete}, {"Forget", auth.AccessDelete}, {"Archive", auth.AccessDelete}, {"Create", auth.AccessCreate}, {"Request", auth.AccessCreate}, {"Register", auth.AccessCreate}, {"Link", auth.AccessCreate}, {"Export", auth.AccessRead}, {"Import", auth.AccessCreate}, {"Parse", auth.AccessRead}, {"Check", auth.AccessRead}, {"Delete", auth.AccessDelete}} {
		if len(method) >= len(p.prefix) && method[:len(p.prefix)] == p.prefix {
			return p.mode
		}
	}
	return auth.AccessUpdate
}

func (s *Server) caller(ctx context.Context) (identity.Caller, error) {
	from := s.callerFrom
	if from == nil {
		from = identity.FromContext
	}
	c, ok := from(ctx)
	if !ok || c.ID == "" {
		if any, _ := identity.AnyFromContext(ctx); any.Token != nil {
			return c, status.Error(codes.PermissionDenied, "personal tokens and CI keys work on /mcp only; sign in for the rest of Workbench")
		}
		return c, status.Error(codes.Unauthenticated, "sign in to Workbench")
	}
	if c.IsRuntime() {
		return c, status.Error(codes.PermissionDenied, "agents use Workbench through its MCP tools")
	}
	return c, nil
}

func (s *Server) has(c identity.Caller, r authz.Role) bool { return s.Authz.Has(c.Groups, r) }

// toStatus maps domain errors to gRPC status codes, keeping their messages,
// which are written for the person who will read them.
func toStatus(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return status.Error(codes.NotFound, "not found")
	case errors.Is(err, approval.ErrPermission):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, approval.ErrInvalid), errors.Is(err, registry.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, store.ErrConflict), errors.Is(err, registry.ErrNotAllowed):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "canceled")
	}
	// The caller is told only that something broke; the cause goes to the log,
	// or nobody can find out what it was.
	slog.Error("request failed with an unmapped error", "error", err)
	return status.Error(codes.Internal, "internal error")
}

func page(p *wb.PageRequest) store.Page {
	off, _ := strconv.Atoi(p.GetPageToken())
	if off < 0 {
		off = 0
	}
	return store.Page{Size: int(p.GetPageSize()), Offset: off}
}

func nextPage(p store.Page, got int) *wb.PageResponse {
	size := p.Size
	if size <= 0 || size > 200 {
		size = 50
	}
	if got < size {
		return &wb.PageResponse{}
	}
	return &wb.PageResponse{NextPageToken: strconv.Itoa(p.Offset + got)}
}

func toStruct(m map[string]any) *structpb.Struct {
	if m == nil {
		return nil
	}
	st, err := structpb.NewStruct(normalize(m).(map[string]any))
	if err != nil {
		return nil
	}
	return st
}

// normalize converts values structpb cannot take (typed slices, ints) into
// JSON-like ones.
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = normalize(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = normalize(val)
		}
		return out
	case []string:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = val
		}
		return out
	case []map[string]any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = normalize(val)
		}
		return out
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case int32:
		return float64(x)
	}
	return v
}
