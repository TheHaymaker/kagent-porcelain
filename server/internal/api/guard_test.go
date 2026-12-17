package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"github.com/lestrrat-go/jwx/jwa"
	"github.com/lestrrat-go/jwx/jwk"
	"github.com/lestrrat-go/jwx/jwt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
)

// These tests call every registered Workbench method over a real gRPC
// connection, with Workbench's real authenticator, real method policies and
// real registration (review T1). kagent's own server and its interceptors
// live in an internal package Workbench cannot import, so kagentAuthn below
// mirrors kagent's authentication interceptor (core/internal/grpcserver,
// authenticate): a method with no policy is refused, the bearer token is
// verified by the authenticator, and the session is put on the context.

const guardIssuer = "https://login.example.com"

type guardKeys struct{ set jwk.Set }

func (k guardKeys) Keys(context.Context, identity.Issuer) (jwk.Set, error) { return k.set, nil }

type guardLinks struct{}

func (guardLinks) ResolveLink(context.Context, string, string) (string, error) {
	return "", errors.New("no link")
}
func (guardLinks) PersonGroups(context.Context, string) (string, string, []string, error) {
	// The person behind an access token holds a role: the token, not the
	// person, is what must be refused.
	return "alice@example.com", "Alice", []string{"requesters"}, nil
}
func (guardLinks) Seen(context.Context, string, string, string, []string) {}

type guardTokens struct{}

func (guardTokens) VerifyAccessToken(_ context.Context, raw string) (string, identity.Grant, error) {
	if raw != "wbp_good" {
		return "", identity.Grant{}, errors.New("unknown")
	}
	return "alice", identity.Grant{TokenID: "tok_1", Kind: "personal", Name: "laptop", Scope: "read"}, nil
}

type guardEnv struct {
	conn    *grpc.ClientConn
	methods []guardMethod
	key     jwk.Key
}

type guardMethod struct {
	name   string
	stream bool
}

func kagentAuthn(a auth.AuthProvider, policies map[string]auth.AccessMode, method string, ctx context.Context) (context.Context, error) {
	if _, ok := policies[method]; !ok {
		return ctx, status.Error(codes.PermissionDenied, "RPC authorization policy is not configured")
	}
	h := http.Header{}
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		for _, v := range md.Get("authorization") {
			h.Add("Authorization", v)
		}
	}
	s, err := a.Authenticate(ctx, h, url.Values{})
	if err != nil || s == nil {
		return ctx, status.Error(codes.Unauthenticated, "invalid credentials")
	}
	return auth.AuthSessionTo(ctx, s), nil
}

type wrappedStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (w wrappedStream) Context() context.Context { return w.ctx }

func newGuardEnv(t *testing.T) *guardEnv {
	t.Helper()
	raw, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := jwk.New(raw)
	_ = key.Set(jwk.KeyIDKey, "k1")
	_ = key.Set(jwk.AlgorithmKey, jwa.RS256)
	pub, _ := jwk.PublicKeyOf(key)
	set := jwk.NewSet()
	set.Add(pub)

	authn, err := identity.New([]identity.Issuer{{Kind: identity.Company, URL: guardIssuer, Audiences: []string{"workbench"}}},
		guardKeys{set}, guardLinks{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	authn.Tokens = guardTokens{}
	az, err := authz.New(authz.Config{PlatformGroups: []string{"platform"}, RequesterGroups: []string{"requesters"},
		AuditorGroups: []string{"audit"}, AgentNamespaces: []string{"workbench"}}, []string{"approvers"})
	if err != nil {
		t.Fatal(err)
	}
	// No store and no services: a call the check lets through by mistake
	// reaches a handler with nothing behind it and fails loudly.
	srv := &Server{Authz: az}
	policies := MethodPolicies()

	recovered := func(err *error) {
		if r := recover(); r != nil {
			*err = status.Error(codes.Internal, fmt.Sprint("handler reached and panicked: ", r))
		}
	}
	gs := grpc.NewServer(
		grpc.ChainUnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
			defer recovered(&err)
			ctx, err = kagentAuthn(authn, policies, info.FullMethod, ctx)
			if err != nil {
				return nil, err
			}
			return handler(ctx, req)
		}),
		grpc.ChainStreamInterceptor(func(srvImpl any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
			defer recovered(&err)
			ctx, err := kagentAuthn(authn, policies, info.FullMethod, ss.Context())
			if err != nil {
				return err
			}
			return handler(srvImpl, wrappedStream{ss, ctx})
		}),
	)
	srv.Register(gs)

	env := &guardEnv{key: key}
	for svc, info := range gs.GetServiceInfo() {
		for _, m := range info.Methods {
			env.methods = append(env.methods, guardMethod{name: "/" + svc + "/" + m.Name, stream: m.IsServerStream || m.IsClientStream})
		}
	}
	sort.Slice(env.methods, func(i, j int) bool { return env.methods[i].name < env.methods[j].name })

	lis := bufconn.Listen(1 << 20)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	env.conn = conn
	return env
}

// signIn returns a company sign-in token for a person in groups.
func (e *guardEnv) signIn(t *testing.T, sub string, groups ...string) string {
	t.Helper()
	tok := jwt.New()
	for k, v := range map[string]any{"iss": guardIssuer, "sub": sub, "aud": "workbench", "exp": time.Now().Add(time.Hour).Unix(),
		"email": sub + "@example.com", "groups": groups} {
		_ = tok.Set(k, v)
	}
	b, err := jwt.Sign(tok, jwa.RS256, e.key)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (e *guardEnv) call(bearer string, m guardMethod) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if bearer != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+bearer)
	}
	if !m.stream {
		return e.conn.Invoke(ctx, m.name, &emptypb.Empty{}, &emptypb.Empty{})
	}
	st, err := e.conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, m.name)
	if err != nil {
		return err
	}
	if err := st.SendMsg(&emptypb.Empty{}); err != nil {
		return err
	}
	_ = st.CloseSend()
	return st.RecvMsg(&emptypb.Empty{})
}

func TestEveryRegisteredMethodHasAPolicy(t *testing.T) {
	env := newGuardEnv(t)
	policies := MethodPolicies()
	if len(env.methods) != len(policies) {
		t.Fatalf("registered %d methods, policies for %d", len(env.methods), len(policies))
	}
	for _, m := range env.methods {
		if _, ok := policies[m.name]; !ok {
			t.Errorf("%s is registered without a policy", m.name)
		}
	}
}

// A verified credential alone reaches no Workbench method (review M1).
func TestEveryMethodRefusesCallersWithoutARole(t *testing.T) {
	env := newGuardEnv(t)
	if len(env.methods) < 30 {
		t.Fatalf("expected every Workbench method, got %d", len(env.methods))
	}
	stranger := env.signIn(t, "stranger", "some-other-team")
	nobody := env.signIn(t, "nobody")
	for _, m := range env.methods {
		if err := env.call("", m); status.Code(err) != codes.Unauthenticated {
			t.Errorf("%s with no credentials: %v", m.name, err)
		}
		if err := env.call("not-a-token", m); status.Code(err) != codes.Unauthenticated {
			t.Errorf("%s with a bad credential: %v", m.name, err)
		}
		// A personal token works on /mcp only, even for a person with a role.
		if err := env.call("wbp_good", m); status.Code(err) != codes.PermissionDenied || !strings.Contains(status.Convert(err).Message(), "/mcp") {
			t.Errorf("%s with a personal token: %v", m.name, err)
		}
		for name, tok := range map[string]string{"stranger": stranger, "nobody": nobody} {
			err := env.call(tok, m)
			if roleFree[m.name] {
				if err != nil {
					t.Errorf("%s by %s, who has no role: %v", m.name, name, err)
				}
				continue
			}
			if status.Code(err) != codes.PermissionDenied || status.Convert(err).Message() != status.Convert(errNoRole).Message() {
				t.Errorf("%s by %s, who has no role: %v", m.name, name, err)
			}
		}
	}
}

func TestRoleFreeMethodsStaySmall(t *testing.T) {
	if len(roleFree) != 1 || !roleFree[wb.IdentityService_GetMe_FullMethodName] {
		t.Fatalf("only GetMe may be called without a role: %v", roleFree)
	}
}

// The check lets anyone with a Workbench role through to the handler,
// whichever role it is.
func TestCallersWithARoleReachTheHandler(t *testing.T) {
	env := newGuardEnv(t)
	getMe := guardMethod{name: wb.IdentityService_GetMe_FullMethodName}
	getAccess := guardMethod{name: wb.AccessService_GetAccess_FullMethodName}
	for name, groups := range map[string][]string{"requester": {"requesters"}, "approver": {"approvers"},
		"platform": {"platform"}, "auditor": {"audit"}} {
		tok := env.signIn(t, name, groups...)
		if err := env.call(tok, getMe); err != nil {
			t.Errorf("%s GetMe: %v", name, err)
		}
		// This server has no token service, so reaching the handler answers
		// Unimplemented; the role check would answer PermissionDenied.
		if err := env.call(tok, getAccess); status.Code(err) != codes.Unimplemented {
			t.Errorf("%s GetAccess must reach the handler: %v", name, err)
		}
	}

	// GetMe tells a person with no role that they have none.
	ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+env.signIn(t, "stranger", "some-other-team"))
	me, err := wb.NewIdentityServiceClient(env.conn).GetMe(ctx, &wb.GetMeRequest{})
	if err != nil || len(me.GetRoles()) != 0 || me.GetPerson().GetEmail() != "stranger@example.com" {
		t.Fatalf("%v %v", err, me)
	}
}
