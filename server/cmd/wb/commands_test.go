package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/improbable-eng/grpc-web/go/grpcweb"
	kagentv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	workbenchv1 "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
)

// fakeAPI is an in-process Workbench: the workbench.v1 services the CLI
// uses, kagent's SessionService and A2A, behind a bearer-token check like
// the real server's. It is served over gRPC-Web (as through the public
// ingress, by the same wrapper kagent uses) or native gRPC.
type fakeAPI struct {
	workbenchv1.UnimplementedIdentityServiceServer
	workbenchv1.UnimplementedApprovalServiceServer
	workbenchv1.UnimplementedAppServiceServer
	workbenchv1.UnimplementedAuditServiceServer
	workbenchv1.UnimplementedUsageServiceServer
	workbenchv1.UnimplementedAccessServiceServer
	workbenchv1.UnimplementedCrewServiceServer
	kagentv1.UnimplementedSessionServiceServer
	a2apb.UnimplementedA2AServiceServer

	token     string
	acceptAny bool
	webConfig string

	mu          sync.Mutex
	lastSurface string
	decide      *workbenchv1.DecideRequest
	audit       *workbenchv1.ListAuditEventsRequest
	sent        *a2apb.SendMessageRequest
	a2aHeaders  metadata.MD
	created     *kagentv1.CreateSessionRequest
	tokenReq    *workbenchv1.CreateAccessTokenRequest
	revoked     string
}

func (f *fakeAPI) authorize(ctx context.Context) error {
	md, _ := metadata.FromIncomingContext(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := md.Get("x-workbench-surface"); len(s) > 0 {
		f.lastSurface = s[0]
	}
	auth := md.Get("authorization")
	if len(auth) != 1 {
		return status.Error(codes.Unauthenticated, "unauthenticated")
	}
	raw, ok := strings.CutPrefix(auth[0], "Bearer ")
	if !ok {
		return status.Error(codes.Unauthenticated, "unauthenticated")
	}
	if f.acceptAny {
		if c, ok := jwtClaims(raw); ok && c["sub"] == "alice" {
			return nil
		}
		return status.Error(codes.Unauthenticated, "unauthenticated")
	}
	if raw != f.token {
		return status.Error(codes.Unauthenticated, "unauthenticated")
	}
	return nil
}

func (f *fakeAPI) GetMe(context.Context, *workbenchv1.GetMeRequest) (*workbenchv1.GetMeResponse, error) {
	return &workbenchv1.GetMeResponse{Person: alice, Groups: []string{"requesters", "approvers"},
		Roles: []workbenchv1.Role{workbenchv1.Role_ROLE_REQUESTER, workbenchv1.Role_ROLE_APPROVER}, Surface: f.lastSurface}, nil
}

var alice = &workbenchv1.Person{Id: "p-alice", Email: "alice@example.com", DisplayName: "Alice"}

var approval = &workbenchv1.Approval{Id: "apr_1", State: workbenchv1.ApprovalState_APPROVAL_STATE_PENDING,
	Kind: workbenchv1.ActionKind_ACTION_KIND_PRODUCTION_DEPLOY, Requester: alice, Agent: "team/builder", SessionId: "s-1",
	Hint: "Deploy shop to production", CallerMayDecide: true, ApproverGroups: []string{"approvers"},
	CreatedAt: timestamppb.New(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)),
	Calls:     []*workbenchv1.ToolCall{{Id: "c1", Name: "cloudrun_deploy", Args: mustStruct(map[string]any{"service": "shop"})}}}

func mustStruct(m map[string]any) *structpb.Struct {
	s, err := structpb.NewStruct(m)
	if err != nil {
		panic(err)
	}
	return s
}

func (f *fakeAPI) ListInbox(_ context.Context, r *workbenchv1.ListInboxRequest) (*workbenchv1.ListInboxResponse, error) {
	if r.GetView() != workbenchv1.InboxView_INBOX_VIEW_TO_DECIDE {
		return &workbenchv1.ListInboxResponse{}, nil
	}
	return &workbenchv1.ListInboxResponse{Approvals: []*workbenchv1.Approval{approval}}, nil
}

func (f *fakeAPI) GetApproval(_ context.Context, r *workbenchv1.GetApprovalRequest) (*workbenchv1.GetApprovalResponse, error) {
	if r.GetId() != approval.GetId() {
		return nil, status.Error(codes.NotFound, "no such approval")
	}
	return &workbenchv1.GetApprovalResponse{Approval: approval}, nil
}

func (f *fakeAPI) Decide(_ context.Context, r *workbenchv1.DecideRequest) (*workbenchv1.DecideResponse, error) {
	f.mu.Lock()
	f.decide = r
	f.mu.Unlock()
	state := workbenchv1.ApprovalState_APPROVAL_STATE_REJECTED
	if r.GetApproved() {
		state = workbenchv1.ApprovalState_APPROVAL_STATE_APPROVED
	}
	return &workbenchv1.DecideResponse{Approval: &workbenchv1.Approval{Id: r.GetApprovalId(), State: state}}, nil
}

func (f *fakeAPI) ListApps(_ context.Context, r *workbenchv1.ListAppsRequest) (*workbenchv1.ListAppsResponse, error) {
	return &workbenchv1.ListAppsResponse{Apps: []*workbenchv1.App{{Id: "app_1", Name: "shop", Owner: alice,
		Status: workbenchv1.AppStatus_APP_STATUS_LIVE, CostCentsMtd: 1234}}}, nil
}

func (f *fakeAPI) GetApp(_ context.Context, r *workbenchv1.GetAppRequest) (*workbenchv1.GetAppResponse, error) {
	return &workbenchv1.GetAppResponse{App: &workbenchv1.App{Id: r.GetId(), Name: "shop", Status: workbenchv1.AppStatus_APP_STATUS_LIVE,
		Environments: []*workbenchv1.Environment{{Name: workbenchv1.EnvironmentName_ENVIRONMENT_NAME_PRODUCTION, Url: "https://shop.example.com", Revision: "r7"}}}}, nil
}

func (f *fakeAPI) ListAuditEvents(_ context.Context, r *workbenchv1.ListAuditEventsRequest) (*workbenchv1.ListAuditEventsResponse, error) {
	f.mu.Lock()
	f.audit = r
	f.mu.Unlock()
	return &workbenchv1.ListAuditEventsResponse{Events: []*workbenchv1.AuditEvent{{Id: "ev1", Type: "approval.decided",
		Actor: alice, Surface: "cli", Summary: "approved deploy", Time: timestamppb.Now()}}}, nil
}

func (f *fakeAPI) GetUsageSummary(_ context.Context, r *workbenchv1.GetUsageSummaryRequest) (*workbenchv1.GetUsageSummaryResponse, error) {
	return &workbenchv1.GetUsageSummaryResponse{Lines: []*workbenchv1.UsageLine{{Key: "gemini-2.5-pro", InputTokens: 1000, OutputTokens: 200, CostCents: 150}},
		TotalCostCents: 150}, nil
}

func (f *fakeAPI) CreateSession(_ context.Context, r *kagentv1.CreateSessionRequest) (*kagentv1.CreateSessionResponse, error) {
	f.mu.Lock()
	f.created = r
	f.mu.Unlock()
	return &kagentv1.CreateSessionResponse{Session: &kagentv1.Session{Id: "s-new"}}, nil
}

func (f *fakeAPI) GetSession(_ context.Context, r *kagentv1.GetSessionRequest) (*kagentv1.GetSessionResponse, error) {
	return &kagentv1.GetSessionResponse{Session: &kagentv1.Session{Id: r.GetSessionId(),
		Agent: &kagentv1.AgentProvenance{Ref: &kagentv1.ResourceReference{Namespace: "team", Name: "other"}}}}, nil
}

func (f *fakeAPI) SendStreamingMessage(r *a2apb.SendMessageRequest, s grpc.ServerStreamingServer[a2apb.StreamResponse]) error {
	md, _ := metadata.FromIncomingContext(s.Context())
	f.mu.Lock()
	f.sent, f.a2aHeaders = r, md
	f.mu.Unlock()
	text := func(t string) []*a2apb.Part { return []*a2apb.Part{{Content: &a2apb.Part_Text{Text: t}}} }
	frames := []*a2apb.StreamResponse{
		{Payload: &a2apb.StreamResponse_Task{Task: &a2apb.Task{Id: "t1", ContextId: r.GetMessage().GetContextId(),
			Status: &a2apb.TaskStatus{State: a2apb.TaskState_TASK_STATE_SUBMITTED}}}},
		{Payload: &a2apb.StreamResponse_ArtifactUpdate{ArtifactUpdate: &a2apb.TaskArtifactUpdateEvent{TaskId: "t1",
			Artifact: &a2apb.Artifact{ArtifactId: "a1", Parts: []*a2apb.Part{{
				Content:  &a2apb.Part_Data{Data: structpb.NewStructValue(mustStruct(map[string]any{"name": "gitlab_search"}))},
				Metadata: mustStruct(map[string]any{metaPartType: "function_call"})}}}}}},
		{Payload: &a2apb.StreamResponse_ArtifactUpdate{ArtifactUpdate: &a2apb.TaskArtifactUpdateEvent{TaskId: "t1", Append: true,
			Artifact: &a2apb.Artifact{ArtifactId: "a2", Parts: text("Hello ")}}}},
		{Payload: &a2apb.StreamResponse_ArtifactUpdate{ArtifactUpdate: &a2apb.TaskArtifactUpdateEvent{TaskId: "t1", Append: true,
			Artifact: &a2apb.Artifact{ArtifactId: "a2", Parts: text("there.")}}}},
		{Payload: &a2apb.StreamResponse_StatusUpdate{StatusUpdate: &a2apb.TaskStatusUpdateEvent{TaskId: "t1",
			Status: &a2apb.TaskStatus{State: a2apb.TaskState_TASK_STATE_COMPLETED}}}},
	}
	for _, fr := range frames {
		if err := s.Send(fr); err != nil {
			return err
		}
	}
	return nil
}

type testEnv struct {
	t      *testing.T
	api    *fakeAPI
	app    *app
	server string
	out    *bytes.Buffer
	errOut *bytes.Buffer
}

// newTestEnv starts a fake server on the given transport and, when signedIn,
// stores settings and a valid token for it.
func newTestEnv(t *testing.T, transport string, signedIn bool) *testEnv {
	t.Helper()
	api := &fakeAPI{token: fakeJWT(map[string]any{"sub": "alice", "exp": time.Now().Add(time.Hour).Unix()})}
	auth := func(ctx context.Context) error { return api.authorize(ctx) }
	gs := grpc.NewServer(
		grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			if err := auth(ctx); err != nil {
				return nil, err
			}
			return h(ctx, req)
		}),
		grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, h grpc.StreamHandler) error {
			if err := auth(ss.Context()); err != nil {
				return err
			}
			return h(srv, ss)
		}))
	workbenchv1.RegisterIdentityServiceServer(gs, api)
	workbenchv1.RegisterApprovalServiceServer(gs, api)
	workbenchv1.RegisterAppServiceServer(gs, api)
	workbenchv1.RegisterAuditServiceServer(gs, api)
	workbenchv1.RegisterUsageServiceServer(gs, api)
	workbenchv1.RegisterAccessServiceServer(gs, api)
	workbenchv1.RegisterCrewServiceServer(gs, api)
	kagentv1.RegisterSessionServiceServer(gs, api)
	a2apb.RegisterA2AServiceServer(gs, api)
	t.Cleanup(gs.Stop)

	env := &testEnv{t: t, api: api, out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}
	env.app = newApp(strings.NewReader(""), env.out, env.errOut)
	env.app.dir = t.TempDir()
	env.app.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }

	switch transport {
	case transportGRPCWeb:
		// What nginx and kagent's HandlerOr do: /api/<pkg.Service>/<Method>
		// is gRPC-Web; /config.json is the web app's runtime configuration.
		web := grpcweb.WrapServer(gs)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/config.json" && api.webConfig != "" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(api.webConfig))
				return
			}
			if p, ok := strings.CutPrefix(r.URL.Path, "/api/"); ok && web.IsGrpcWebRequest(r) {
				r.URL.Path = "/" + p
				web.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(srv.Close)
		env.server = srv.URL
		env.app.http = srv.Client()
	case transportGRPC:
		lis, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = gs.Serve(lis) }()
		env.server = "http://" + lis.Addr().String()
	}
	if signedIn {
		s := Settings{Server: env.server, Transport: transport, Issuer: "https://issuer.test", ClientID: "wb-cli", Agent: "team/builder"}
		if err := writeJSON(env.app.dir, settingsFile, s); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(env.app.dir, tokensFile, Tokens{IDToken: api.token, Issuer: s.Issuer, ClientID: s.ClientID}); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

func (e *testEnv) run(args ...string) (string, error) {
	e.out.Reset()
	e.errOut.Reset()
	// Global flags do not leak from one run into the next.
	e.app.server, e.app.transport, e.app.jsonOut = "", "", false
	err := e.app.run(context.Background(), args)
	return e.out.String(), err
}

func (e *testEnv) mustRun(args ...string) string {
	e.t.Helper()
	out, err := e.run(args...)
	if err != nil {
		e.t.Fatalf("wb %s: %v (stderr %q)", strings.Join(args, " "), err, e.errOut.String())
	}
	return out
}

func forEachTransport(t *testing.T, f func(t *testing.T, env *testEnv)) {
	for _, tr := range []string{transportGRPCWeb, transportGRPC} {
		t.Run(tr, func(t *testing.T) { f(t, newTestEnv(t, tr, true)) })
	}
}

func TestWhoami(t *testing.T) {
	forEachTransport(t, func(t *testing.T, env *testEnv) {
		out := env.mustRun("whoami")
		for _, want := range []string{"Alice <alice@example.com>", "requesters, approvers", "requester, approver", "cli"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in\n%s", want, out)
			}
		}
		out = env.mustRun("whoami", "--json")
		var v map[string]any
		if err := json.Unmarshal([]byte(out), &v); err != nil || v["surface"] != "cli" {
			t.Fatalf("json %q: %v", out, err)
		}
	})
}

func TestRejectedToken(t *testing.T) {
	forEachTransport(t, func(t *testing.T, env *testEnv) {
		env.api.token = "something-else"
		_, err := env.run("whoami")
		if status.Code(err) != codes.Unauthenticated {
			t.Fatalf("err %v", err)
		}
		if !strings.Contains(describe(err), "wb login") {
			t.Fatalf("describe %q", describe(err))
		}
	})
}

func TestApprovals(t *testing.T) {
	forEachTransport(t, func(t *testing.T, env *testEnv) {
		out := env.mustRun("approvals", "list")
		for _, want := range []string{"apr_1", "pending", "production deploy", "Deploy shop to production"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in\n%s", want, out)
			}
		}
		if out := env.mustRun("approvals", "list", "--view", "mine"); !strings.Contains(out, "No approvals.") {
			t.Fatalf("mine: %s", out)
		}
		out = env.mustRun("approvals", "show", "apr_1")
		for _, want := range []string{"cloudrun_deploy", `"service": "shop"`, "You may decide:", "approvers"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in\n%s", want, out)
			}
		}
		if _, err := env.run("approvals", "show", "apr_404"); status.Code(err) != codes.NotFound {
			t.Fatalf("err %v", err)
		}

		out = env.mustRun("approvals", "approve", "apr_1", "--remember", "conversation")
		if !strings.Contains(out, "approved") || !env.api.decide.GetApproved() ||
			env.api.decide.GetRemember() != workbenchv1.RememberScope_REMEMBER_SCOPE_CONVERSATION {
			t.Fatalf("approve: %s %v", out, env.api.decide)
		}
		if _, err := env.run("approvals", "refuse", "apr_1"); err == nil || !strings.Contains(err.Error(), "--reason") {
			t.Fatalf("a refusal without a reason must be stopped: %v", err)
		}
		out = env.mustRun("approvals", "refuse", "apr_1", "--reason", "not on a Friday")
		if !strings.Contains(out, "rejected") || env.api.decide.GetApproved() || env.api.decide.GetReason() != "not on a Friday" {
			t.Fatalf("refuse: %s %v", out, env.api.decide)
		}
	})
}

func TestAppsAuditUsage(t *testing.T) {
	forEachTransport(t, func(t *testing.T, env *testEnv) {
		if out := env.mustRun("apps", "list"); !strings.Contains(out, "shop") || !strings.Contains(out, "$12.34") || !strings.Contains(out, "live") {
			t.Fatalf("apps list:\n%s", out)
		}
		if out := env.mustRun("apps", "show", "app_1"); !strings.Contains(out, "https://shop.example.com") || !strings.Contains(out, "production") {
			t.Fatalf("apps show:\n%s", out)
		}
		out := env.mustRun("audit", "list", "--type", "approval.", "--since", "7d", "--json")
		if !strings.Contains(out, `"approval.decided"`) {
			t.Fatalf("audit json:\n%s", out)
		}
		since := env.api.audit.GetSince().AsTime()
		if env.api.audit.GetTypePrefix() != "approval." || time.Since(since) < 167*time.Hour || time.Since(since) > 169*time.Hour {
			t.Fatalf("audit request %v", env.api.audit)
		}
		env.mustRun("audit", "list", "--surface", "wb, mcp")
		if got := env.api.audit.GetSurfaces(); len(got) != 2 || got[0] != "wb" || got[1] != "mcp" {
			t.Fatalf("audit surfaces %v", got)
		}
		if out := env.mustRun("usage", "summary", "--by", "model"); !strings.Contains(out, "gemini-2.5-pro") || !strings.Contains(out, "TOTAL") || !strings.Contains(out, "$1.50") {
			t.Fatalf("usage:\n%s", out)
		}
		if _, err := env.run("usage", "summary", "--by", "planet"); err == nil {
			t.Fatal("a bad --by must be refused before calling")
		}
	})
}

func TestChatStreamsReply(t *testing.T) {
	forEachTransport(t, func(t *testing.T, env *testEnv) {
		out := env.mustRun("chat", "why", "is", "the", "build", "red?")
		if out != "Hello there.\n" {
			t.Fatalf("reply %q", out)
		}
		if !strings.Contains(env.errOut.String(), "tool: gitlab_search") || !strings.Contains(env.errOut.String(), "wb chat --session s-new") {
			t.Fatalf("stderr %q", env.errOut.String())
		}
		c := env.api.created
		if c.GetAgent().GetNamespace() != "team" || c.GetAgent().GetName() != "builder" || c.GetRequestId() == "" {
			t.Fatalf("create %v", c)
		}
		s := env.api.sent
		if s.GetTenant() != "team/builder" || s.GetMessage().GetContextId() != "s-new" ||
			s.GetMessage().GetParts()[0].GetText() != "why is the build red?" || s.GetMessage().GetRole() != a2apb.Role_ROLE_USER {
			t.Fatalf("sent %v", s)
		}
		if h := env.api.a2aHeaders; first(h, "a2a-version") != "1.0" || first(h, "a2a-extensions") != hitlExtensionURI {
			t.Fatalf("a2a headers %v", h)
		}

		// Continuing a conversation reads its agent; nothing new is created.
		env.api.created = nil
		env.mustRun("chat", "--session", "s-9", "and now?")
		if env.api.created != nil || env.api.sent.GetTenant() != "team/other" || env.api.sent.GetMessage().GetContextId() != "s-9" {
			t.Fatalf("continue: created %v sent %v", env.api.created, env.api.sent)
		}
	})
}

func TestCallGeneric(t *testing.T) {
	forEachTransport(t, func(t *testing.T, env *testEnv) {
		out := env.mustRun("call", "ApprovalService/GetApproval", "--json", `{"id":"apr_1"}`)
		if !strings.Contains(out, `"hint": "Deploy shop to production"`) || !strings.Contains(out, `"APPROVAL_STATE_PENDING"`) {
			t.Fatalf("call:\n%s", out)
		}
		env.app.stdin = strings.NewReader(`{"approvalId":"apr_1","approved":true,"remember":"REMEMBER_SCOPE_ONCE"}`)
		env.mustRun("call", "workbench.v1.ApprovalService/Decide", "--json", "-")
		if !env.api.decide.GetApproved() {
			t.Fatalf("decide %v", env.api.decide)
		}
		// Server streaming, through a service outside workbench.v1.
		out = env.mustRun("call", "/lf.a2a.v1.A2AService/SendStreamingMessage", "--json",
			`{"tenant":"team/builder","message":{"messageId":"m1","role":"ROLE_USER","parts":[{"text":"hi"}]}}`)
		if lines := strings.Split(strings.TrimSpace(out), "\n"); len(lines) != 5 {
			t.Fatalf("stream lines %d:\n%s", len(lines), out)
		}
		if _, err := env.run("call", "NoSuchService/Foo"); err == nil || !strings.Contains(err.Error(), "no service") {
			t.Fatalf("err %v", err)
		}
		if _, err := env.run("call", "ApprovalService/GetApproval", "--json", `{"nope":1}`); err == nil {
			t.Fatal("an unknown field must be refused before calling")
		}
	})
}

func TestCallListsEveryWorkbenchMethod(t *testing.T) {
	env := newTestEnv(t, transportGRPCWeb, true)
	out := env.mustRun("call")
	// Every registered workbench.v1 service appears, including ones this
	// file never names: the list comes from the descriptors.
	for _, want := range []string{"ApprovalService/Decide", "ComponentService/", "NotificationService/", "UsageService/SetLimit"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
}

func TestTokenCommand(t *testing.T) {
	env := newTestEnv(t, transportGRPCWeb, true)
	if out := env.mustRun("token"); strings.TrimSpace(out) != env.api.token {
		t.Fatalf("token %q", out)
	}
	var h map[string]string
	if err := json.Unmarshal([]byte(env.mustRun("token", "--header-json")), &h); err != nil ||
		h["Authorization"] != "Bearer "+env.api.token || h[surfaceHeader] != "mcp" {
		t.Fatalf("header json %v %v", h, err)
	}
}

func TestParseTime(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"24h":                  now.Add(-24 * time.Hour),
		"7d":                   now.Add(-7 * 24 * time.Hour),
		"2026-11-01T00:00:00Z": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
	} {
		got, err := parseTime(in, now)
		if err != nil || !got.AsTime().Equal(want) {
			t.Fatalf("%s: %v %v", in, got.AsTime(), err)
		}
	}
	if _, err := parseTime("last week", now); err == nil {
		t.Fatal("nonsense must be refused")
	}
}
