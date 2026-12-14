package api

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/preview"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The preview link (requirement 32): only whoever may use the app gets a
// ticket for the preview proxy, and only for a test version it will fetch.
func TestGetPreviewLink(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	if MethodPolicies()["/workbench.v1.AppService/GetPreviewLink"] != auth.AccessRead {
		t.Fatal("GetPreviewLink is a read")
	}
	app, err := s.CreateApp(ctx, store.App{Name: "tracker", OwnerID: "alice", SessionID: "sess-1"})
	if err != nil {
		t.Fatal(err)
	}
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	req := &wb.GetPreviewLinkRequest{AppId: app.ID}
	if _, err := srv.GetPreviewLink(ctx, req); code(err) != codes.FailedPrecondition {
		t.Fatalf("without a proxy: %v", err)
	}
	signer, _ := preview.NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	origin, _ := preview.ParseOrigin("https://preview.example.com")
	srv.Previews = &preview.Linker{Signer: signer, Origin: origin}
	if _, err := srv.GetPreviewLink(ctx, req); code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "no test version") {
		t.Fatalf("before a deploy: %v", err)
	}
	if _, err := s.RecordDeployment(ctx, store.Deployment{AppID: app.ID, Environment: store.EnvPreview, URL: "https://wb-preview-tracker-abc-uc.a.run.app", Revision: "r1", Image: "img", DeployedBy: "alice"}); err != nil {
		t.Fatal(err)
	}
	resp, err := srv.GetPreviewLink(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(resp.GetUrl())
	if u.Scheme+"://"+u.Host != "https://preview.example.com" || u.Path != preview.OpenPath || resp.GetExpiresAt() == nil {
		t.Fatalf("link: %s", resp.GetUrl())
	}
	c, err := signer.Redeem(u.Query().Get("t"))
	if err != nil || c.AppID != app.ID || c.Viewer != "alice" {
		t.Fatalf("ticket: %v %+v", err, c)
	}
	// The proxy reads the same test version the link was made for.
	if pa, err := (PreviewApps{Store: s}).PreviewApp(ctx, app.ID); err != nil || pa.Name != "tracker" || pa.PreviewURL != "https://wb-preview-tracker-abc-uc.a.run.app" {
		t.Fatalf("proxy's view of the app: %v %+v", err, pa)
	}

	*as = identity.Caller{ID: "bob", Groups: []string{"requesters", "approvers"}}
	if _, err := srv.GetPreviewLink(ctx, req); code(err) != codes.PermissionDenied {
		t.Fatalf("someone else's app: %v", err)
	}
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	if _, err := srv.GetPreviewLink(ctx, req); err != nil {
		t.Fatalf("a platform engineer may preview any app: %v", err)
	}
	*as = identity.Caller{}
	if _, err := srv.GetPreviewLink(ctx, req); code(err) != codes.Unauthenticated {
		t.Fatalf("signed out: %v", err)
	}
}
