package registry

import (
	"context"
	"errors"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/preview"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

// With the preview proxy on, the builder can record only the app's own test
// version as its preview: the proxy opens that address as the server.
func TestRecordPreviewRefusesAnotherServicesAddress(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	r := &Registry{Store: s, Deployer: LogDeployer{}, Audit: &audit.Memory{}, PreviewAddress: (&preview.Linker{}).CheckAddress}
	app, err := r.Register(ctx, Registration{Name: "expense-tracker", OwnerID: "alice", ActorID: "runtime"})
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{
		"https://wb-preview-payroll-abc123-uc.a.run.app",
		"https://internal-admin-abc123-uc.a.run.app",
		"https://wb-preview-expense-tracker-admin-abc123-uc.a.run.app",
		"https://example.com",
	} {
		if _, err := r.RecordPreview(ctx, app.ID, other, "r1", "img@sha256:abc", "runtime", "s"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s must be refused: %v", other, err)
		}
	}
	if got, _ := s.GetApp(ctx, app.ID); len(got.Environments) != 0 {
		t.Fatalf("nothing may be recorded: %+v", got.Environments)
	}
	own := "https://wb-preview-expense-tracker-abc123-uc.a.run.app"
	if _, err := r.RecordPreview(ctx, app.ID, own, "r1", "img@sha256:abc", "runtime", "s"); err != nil {
		t.Fatalf("the app's own test version: %v", err)
	}
	// A deploy recorded with no address yet is still allowed.
	if _, err := r.RecordPreview(ctx, app.ID, "", "r2", "img@sha256:abc", "runtime", "s"); err != nil {
		t.Fatal(err)
	}
}
