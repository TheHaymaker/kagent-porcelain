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

// TestListAuditEventsBySurface: the API shows every event under one of the
// named surfaces, filters by them, and refuses a surface it does not know.
func TestListAuditEventsBySurface(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	for _, e := range []store.AuditEvent{
		{Type: "approval.decided", ActorID: "alice", Surface: "web", Summary: "web"},
		{Type: "approval.decided", ActorID: "alice", Surface: "cli", Summary: "wb"},
		{Type: "mcp.tool_called", ActorID: "alice", Surface: "mcp", Summary: "mcp"},
		{Type: "work_item.received", ActorID: identity.SystemPrincipal, OnBehalfOfID: "alice", Surface: "gitlab", Summary: "webhook"},
		{Type: "bot.run_started", ActorID: "bot:b1", OnBehalfOfID: "alice", Detail: map[string]any{"trigger": "schedule"}, Summary: "schedule"},
		{Type: "work_item.handed_off", ActorID: "bot:b1", OnBehalfOfID: "alice", Surface: "mcp", Summary: "handoff"},
	} {
		if _, err := s.AppendAudit(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	// A row from before the surfaces had these names.
	if _, err := s.Pool().Exec(ctx, `INSERT INTO audit_event (id, type, actor_id, on_behalf_of_id, session_id, task_id, app_id, approval_id, summary, detail, surface)
		VALUES ('evt_old', 'app.registered', 'alice', '', '', '', '', '', 'web', '{}', 'agent')`); err != nil {
		t.Fatal(err)
	}
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	all, err := srv.ListAuditEvents(ctx, &wb.ListAuditEventsRequest{})
	if err != nil || len(all.Events) != 7 {
		t.Fatalf("%v %d", err, len(all.Events))
	}
	for _, e := range all.Events {
		// Each fixture's summary names the surface it should show.
		if e.Surface != e.Summary {
			t.Errorf("%s by %s shows %q, want %q", e.Type, e.Actor.GetId(), e.Surface, e.Summary)
		}
	}
	for surfaces, want := range map[string]int{"web": 2, "wb": 1, "/mcp": 1, "MCP": 1, "webhook": 1, "schedule": 1, "handoff": 1, "mobile": 0} {
		got, err := srv.ListAuditEvents(ctx, &wb.ListAuditEventsRequest{Surfaces: []string{surfaces}})
		if err != nil || len(got.Events) != want {
			t.Errorf("%s: %d events, want %d (%v)", surfaces, len(got.Events), want, err)
		}
	}
	if got, err := srv.ListAuditEvents(ctx, &wb.ListAuditEventsRequest{Surfaces: []string{"wb", "mcp"}, TypePrefix: "mcp."}); err != nil || len(got.Events) != 1 {
		t.Fatalf("surfaces combine with the other filters: %v %v", got, err)
	}
	if _, err := srv.ListAuditEvents(ctx, &wb.ListAuditEventsRequest{Surfaces: []string{"fax"}}); code(err) != codes.InvalidArgument {
		t.Fatalf("an unknown surface is refused: %v", err)
	}
}
