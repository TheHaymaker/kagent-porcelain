package api

import (
	"context"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestVerifyChainOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	if MethodPolicies()["/workbench.v1.AuditService/VerifyChain"] != auth.AccessRead {
		t.Fatal("VerifyChain reads")
	}
	var last store.AuditEvent
	for range 3 {
		e, err := s.AppendAudit(ctx, store.AuditEvent{Type: "x", ActorID: "alice", Summary: "s"})
		if err != nil {
			t.Fatal(err)
		}
		last = e
	}
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := srv.VerifyChain(ctx, &wb.VerifyChainRequest{}); code(err) != codes.PermissionDenied {
		t.Fatalf("requesters may not verify: %v", err)
	}
	listed, err := srv.ListAuditEvents(ctx, &wb.ListAuditEventsRequest{})
	if err != nil || len(listed.Events) != 3 || listed.Events[0].PrevHash == "" || len(listed.Events[0].Hash) != 64 {
		t.Fatalf("events carry their chain link: %v %v", err, listed)
	}

	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	r, err := srv.VerifyChain(ctx, &wb.VerifyChainRequest{Anchors: []*wb.ChainAnchor{{Seq: last.Seq, Hash: listed.Events[0].Hash}}})
	if err != nil || !r.Ok || r.Checked != 3 || r.HeadSeq != last.Seq || r.HeadHash != listed.Events[0].Hash {
		t.Fatalf("%v %+v", err, r)
	}
	if _, err := srv.VerifyChain(ctx, &wb.VerifyChainRequest{Anchors: []*wb.ChainAnchor{{Seq: 1, Hash: "zz"}}}); code(err) != codes.InvalidArgument {
		t.Fatal("a malformed anchor is refused")
	}
	wrong := "00" + listed.Events[0].Hash[2:]
	if listed.Events[0].Hash[:2] == "00" {
		wrong = "11" + listed.Events[0].Hash[2:]
	}
	r, err = srv.VerifyChain(ctx, &wb.VerifyChainRequest{Anchors: []*wb.ChainAnchor{{Seq: last.Seq, Hash: wrong}}})
	if err != nil || r.Ok || r.BrokenAtSeq != last.Seq || r.BrokenEventId != last.ID {
		t.Fatalf("a mismatched anchor is a break: %v %+v", err, r)
	}
	if got := srv.Audit.(*audit.Memory).Types(); len(got) != 1 || got[0] != audit.ChainBroken {
		t.Fatalf("a break is recorded: %v", got)
	}
}
