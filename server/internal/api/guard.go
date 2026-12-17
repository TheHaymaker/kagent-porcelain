package api

import (
	"context"
	"slices"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// roleFree lists the methods a signed-in person with no Workbench role may
// still call. GetMe tells them who they are and that they hold no role, so
// the web app can say so; it reads nothing but their own sign-in.
var roleFree = map[string]bool{
	"/workbench.v1.IdentityService/GetMe": true,
}

// errNoRole is what a signed-in person without a Workbench role sees.
var errNoRole = status.Error(codes.PermissionDenied,
	"your account has no Workbench role yet; ask a platform engineer to add you to a Workbench group")

// authorizeRPC is the one role check every Workbench method passes before its
// handler runs (review M1). kagent's authentication interceptor has already
// verified the credential; this refuses what a verified credential alone must
// not reach: no sign-in, an access token (those work on /mcp only), an agent
// runtime, and a person who holds no Workbench role. Handlers then make their
// own per-object checks, as before.
func (s *Server) authorizeRPC(ctx context.Context, method string) error {
	c, err := s.caller(ctx)
	if err != nil {
		return err
	}
	if roleFree[method] {
		return nil
	}
	if s.Authz == nil || len(s.Authz.Roles(c.Groups)) == 0 {
		return errNoRole
	}
	return nil
}

// guardedRegistrar wraps every method of every service registered through it
// so authorizeRPC runs after the server's own interceptors (kagent's
// authentication among them) and before the handler. Wrapping at
// registration means a new method cannot be added without the check.
type guardedRegistrar struct {
	next grpc.ServiceRegistrar
	s    *Server
}

func (g guardedRegistrar) RegisterService(desc *grpc.ServiceDesc, impl any) {
	d := *desc
	d.Methods = slices.Clone(desc.Methods)
	d.Streams = slices.Clone(desc.Streams)
	for i := range d.Methods {
		d.Methods[i].Handler = g.unary(d.Methods[i].Handler)
	}
	for i := range d.Streams {
		d.Streams[i].Handler = g.stream("/"+d.ServiceName+"/"+d.Streams[i].StreamName, d.Streams[i].Handler)
	}
	g.next.RegisterService(&d, impl)
}

func (g guardedRegistrar) unary(next grpc.MethodHandler) grpc.MethodHandler {
	check := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if err := g.s.authorizeRPC(ctx, info.FullMethod); err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
	return func(srv any, ctx context.Context, dec func(any) error, outer grpc.UnaryServerInterceptor) (any, error) {
		if outer == nil {
			return next(srv, ctx, dec, check)
		}
		// The server's chain runs first, then the check, then the handler.
		return next(srv, ctx, dec, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			return outer(ctx, req, info, func(ctx context.Context, req any) (any, error) { return check(ctx, req, info, handler) })
		})
	}
}

// stream wraps a stream handler. The server runs its stream interceptors
// around the handler, so the check here already sees the authenticated
// context.
func (g guardedRegistrar) stream(method string, next grpc.StreamHandler) grpc.StreamHandler {
	return func(srv any, ss grpc.ServerStream) error {
		if err := g.s.authorizeRPC(ss.Context(), method); err != nil {
			return err
		}
		return next(srv, ss)
	}
}
