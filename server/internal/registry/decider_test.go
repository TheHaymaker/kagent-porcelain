package registry

import (
	"context"
	"errors"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

// Review R1-1: Promote is the last of the three places the "who may decide"
// rule is held, so it refuses approvals that slipped past the other two.
func TestPromoteRefusesWhoCausedTheRequest(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	dep := &countingDeployer{}
	r := &Registry{Store: s, Deployer: dep, Audit: &audit.Memory{}}
	app, err := r.Register(ctx, Registration{Name: "expense-tracker", OwnerID: "alice", ActorID: "runtime"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RecordPreview(ctx, app.ID, "https://p", "r1", "europe-docker.pkg.dev/p/r/app@sha256:abc", "runtime", "s"); err != nil {
		t.Fatal(err)
	}
	a := approvedPromotion(t, s, app.ID, "bob")

	notOwners := a
	notOwners.RequesterID = "carol" // a pause in carol's session naming alice's app (M4)
	notOwners.DecidedByID = "alice"
	asker := a
	asker.RequestedBy = "bob" // bob asked and bob decided (M5)
	steerer := a
	steerer.SteererIDs = []string{"bob"} // bob steered and bob decided (M18)
	for name, forged := range map[string]store.Approval{"someone else's app": notOwners, "asker": asker, "steerer": steerer} {
		if _, err := r.Promote(ctx, forged); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("%s: must not promote: %v", name, err)
		}
	}
	if dep.calls != 0 {
		t.Fatal("nothing may be deployed")
	}
	if _, err := r.Promote(ctx, a); err != nil || dep.calls != 1 {
		t.Fatalf("an eligible approval promotes: %v", err)
	}
}
