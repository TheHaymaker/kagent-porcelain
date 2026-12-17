package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/structpb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// botCrews turns crews on and makes two: pilot, where alice is a member,
// and sec, where bob is. It returns their ids.
func botCrews(t *testing.T, srv *Server, s *store.Store) (pilot, sec string) {
	t.Helper()
	ctx := context.Background()
	srv.Crews = &crew.Service{Store: s, Audit: srv.Audit}
	p, err := s.CreateCrew(ctx, store.Crew{Slug: "pilot", Name: "Pilot", Namespace: "crew-pilot", CreatedBy: "pat"},
		[]store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.CreateCrew(ctx, store.Crew{Slug: "sec", Name: "Sec", Namespace: "crew-sec", CreatedBy: "pat"},
		[]store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	return p.ID, q.ID
}

func TestBotService(t *testing.T) {
	srv, s, current := newServer(t)
	srv.Bots = &bot.Service{Store: s, Audit: srv.Audit, Approvals: srv.Approvals}
	pilot, sec := botCrews(t, srv, s)
	ctx := context.Background()
	*current = identity.Caller{ID: "alice", Groups: []string{"requesters"}}

	cfg, _ := structpb.NewStruct(map[string]any{"jql": "project = OPS AND status = New"})
	created, err := srv.CreateBot(ctx, &wb.CreateBotRequest{CrewId: pilot, Name: "ticket-triager", Spec: &wb.BotSpec{
		Goal: "Triage new OPS tickets", Agent: "crew-pilot/ticket-triager",
		Heartbeat:  &wb.BotHeartbeat{Interval: durationpb.New(10 * time.Minute), Watcher: "jira_jql", Config: cfg},
		ToolGrants: []*wb.ToolGrant{{Server: "jira-mcp", Tools: []string{"jira_get_issue"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	b := created.GetBot()
	if b.GetStatus() != wb.BotStatus_BOT_STATUS_DRAFT || b.GetOwner().GetId() != "alice" || b.GetSpec().GetHeartbeat().GetInterval().AsDuration() != 10*time.Minute {
		t.Fatalf("%v", b)
	}

	if _, err := srv.CreateBot(ctx, &wb.CreateBotRequest{CrewId: pilot, Name: "merger", Spec: &wb.BotSpec{Goal: "g", Agent: "a/b",
		ToolGrants: []*wb.ToolGrant{{Server: "gitlab-mcp", Tools: []string{"gitlab_merge_merge_request"}}}}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("merging bot: %v", err)
	}

	upd, err := srv.UpdateBot(ctx, &wb.UpdateBotRequest{Id: b.GetId(), Version: b.GetVersion(), Spec: &wb.BotSpec{Goal: "Triage OPS and SEC tickets"},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"goal"}}})
	if err != nil || upd.GetBot().GetSpec().GetGoal() != "Triage OPS and SEC tickets" || upd.GetBot().GetVersion() != 2 {
		t.Fatalf("%v %v", upd, err)
	}
	if _, err := srv.UpdateBot(ctx, &wb.UpdateBotRequest{Id: b.GetId(), Spec: &wb.BotSpec{}}); status.Code(err) != codes.InvalidArgument {
		t.Fatal("an update names its fields")
	}

	*current = identity.Caller{ID: "bob", Groups: []string{"requesters", "approvers"}}
	if _, err := srv.PauseBot(ctx, &wb.PauseBotRequest{Id: b.GetId()}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("someone else's bot: %v", err)
	}
	exp, err := srv.ExportBot(ctx, &wb.ExportBotRequest{Id: b.GetId()})
	if err != nil || !strings.Contains(exp.GetDocument(), "kind: Bot") || strings.Contains(exp.GetDocument(), "alice") {
		t.Fatalf("%v %v", exp, err)
	}
	imp, err := srv.ImportBot(ctx, &wb.ImportBotRequest{CrewId: sec, Document: exp.GetDocument()})
	if err != nil || imp.GetBot().GetOwner().GetId() != "bob" || imp.GetBot().GetStatus() != wb.BotStatus_BOT_STATUS_DRAFT {
		t.Fatalf("%v %v", imp, err)
	}

	*current = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	res, err := srv.ResumeBot(ctx, &wb.ResumeBotRequest{Id: b.GetId()})
	if err != nil || res.GetBot().GetStatus() != wb.BotStatus_BOT_STATUS_ACTIVE {
		t.Fatalf("%v %v", res, err)
	}
	list, err := srv.ListBots(ctx, &wb.ListBotsRequest{Mine: true})
	if err != nil || len(list.GetBots()) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	runs, err := srv.ListBotRuns(ctx, &wb.ListBotRunsRequest{BotId: b.GetId()})
	if err != nil || len(runs.GetRuns()) != 0 {
		t.Fatalf("%v %v", runs, err)
	}
	if _, err := srv.RetireBot(ctx, &wb.RetireBotRequest{Id: b.GetId(), Reason: "done"}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.ResumeBot(ctx, &wb.ResumeBotRequest{Id: b.GetId()}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("retired is final: %v", err)
	}
}

// The autonomy dial, handoff and the run cap travel over the API, and the
// dial is checked against the tools granted and the crew's default ceiling.
func TestBotServiceAutonomy(t *testing.T) {
	srv, s, current := newServer(t)
	srv.Bots = &bot.Service{Store: s, Audit: srv.Audit, Approvals: srv.Approvals}
	pilot, _ := botCrews(t, srv, s)
	ctx := context.Background()
	*current = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	grants := []*wb.ToolGrant{{Server: "gitlab-mcp", Tools: []string{"gitlab_create_branch", "gitlab_commit_files", "gitlab_create_draft_merge_request"}}}

	if _, err := srv.CreateBot(ctx, &wb.CreateBotRequest{CrewId: pilot, Name: "implementer", Spec: &wb.BotSpec{
		Goal: "Fix issues", Agent: "crew-pilot/implementer", ToolGrants: grants}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code tools without autonomy (suggest): %v", err)
	}
	created, err := srv.CreateBot(ctx, &wb.CreateBotRequest{CrewId: pilot, Name: "implementer", Spec: &wb.BotSpec{
		Goal: "Fix issues", Agent: "crew-pilot/implementer", ToolGrants: grants, Autonomy: "draft", MaxRunsPerMergeRequest: 2}})
	if err != nil {
		t.Fatal(err)
	}
	b := created.GetBot()
	if sp := b.GetSpec(); sp.GetAutonomy() != "draft" || sp.GetMaxRunsPerMergeRequest() != 2 || sp.GetHandoff() {
		t.Fatalf("%v", sp)
	}
	if _, err := srv.UpdateBot(ctx, &wb.UpdateBotRequest{Id: b.GetId(), Version: b.GetVersion(), Spec: &wb.BotSpec{Autonomy: "ready"},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"autonomy"}}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("ready above the default ceiling: %v", err)
	}
	upd, err := srv.UpdateBot(ctx, &wb.UpdateBotRequest{Id: b.GetId(), Version: b.GetVersion(), Spec: &wb.BotSpec{Handoff: true, MaxRunsPerMergeRequest: 3},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.handoff", "max_runs_per_merge_request"}}})
	if err != nil || !upd.GetBot().GetSpec().GetHandoff() || upd.GetBot().GetSpec().GetMaxRunsPerMergeRequest() != 3 {
		t.Fatalf("%v %v", upd, err)
	}
}

// Crews are a security boundary (C2): only a crew's members, by their own
// membership or a directory group, create or import its bots. Platform
// engineers may add a bot to any crew; with crews off only they may.
func TestBotCreateAndImportNeedCrewMembership(t *testing.T) {
	srv, s, current := newServer(t)
	srv.Bots = &bot.Service{Store: s, Audit: srv.Audit, Approvals: srv.Approvals}
	ctx := context.Background()
	pilot, sec := botCrews(t, srv, s)
	if err := s.AddCrewMember(ctx, sec, store.CrewMember{Kind: store.CrewMemberGroup, Subject: "sec-team", Role: store.CrewRoleMember, AddedBy: "pat"}); err != nil {
		t.Fatal(err)
	}
	create := func(crewID, name string) error {
		_, err := srv.CreateBot(ctx, &wb.CreateBotRequest{CrewId: crewID, Name: name, Spec: &wb.BotSpec{Goal: "g", Agent: name}})
		return err
	}

	*current = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if err := create(pilot, "triage"); err != nil {
		t.Fatalf("a member creates a bot in their crew: %v", err)
	}
	if err := create(sec, "intruder"); code(err) != codes.PermissionDenied {
		t.Fatalf("a non-member creates a bot in another crew: %v", err)
	}
	if err := create("crew_nope", "ghost"); code(err) != codes.PermissionDenied {
		t.Fatalf("a crew that does not exist: %v", err)
	}
	if err := create("", "nowhere"); code(err) != codes.InvalidArgument {
		t.Fatalf("no crew: %v", err)
	}
	mine, err := srv.ListBots(ctx, &wb.ListBotsRequest{Mine: true})
	if err != nil || len(mine.GetBots()) != 1 {
		t.Fatalf("only the bot in alice's own crew was made: %v %v", mine, err)
	}
	exp, err := srv.ExportBot(ctx, &wb.ExportBotRequest{Id: mine.GetBots()[0].GetId()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.ImportBot(ctx, &wb.ImportBotRequest{CrewId: sec, Document: exp.GetDocument()}); code(err) != codes.PermissionDenied {
		t.Fatalf("a non-member imports a bot into another crew: %v", err)
	}
	if _, err := srv.ImportBot(ctx, &wb.ImportBotRequest{CrewId: "", Document: exp.GetDocument()}); code(err) != codes.InvalidArgument {
		t.Fatalf("an import names its crew: %v", err)
	}

	// Membership through a directory group counts.
	*current = identity.Caller{ID: "mallory", Groups: []string{"requesters", "sec-team"}}
	if _, err := srv.ImportBot(ctx, &wb.ImportBotRequest{CrewId: sec, Document: exp.GetDocument()}); err != nil {
		t.Fatalf("a member by group imports into their crew: %v", err)
	}
	if err := create(pilot, "sneak"); code(err) != codes.PermissionDenied {
		t.Fatalf("a group member of one crew creates in another: %v", err)
	}

	// Platform engineers may add a bot to any crew.
	*current = identity.Caller{ID: "pat", Groups: []string{"requesters", "platform"}}
	if err := create(sec, "platform-made"); err != nil {
		t.Fatalf("a platform engineer creates in any crew: %v", err)
	}

	// With crews off nobody belongs to one: only platform engineers add bots.
	srv.Crews = nil
	if err := create(pilot, "crews-off-platform"); err != nil {
		t.Fatalf("a platform engineer with crews off: %v", err)
	}
	*current = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if err := create(pilot, "crews-off"); code(err) != codes.PermissionDenied {
		t.Fatalf("a requester with crews off: %v", err)
	}
	if _, err := srv.ImportBot(ctx, &wb.ImportBotRequest{CrewId: pilot, Document: exp.GetDocument()}); code(err) != codes.PermissionDenied {
		t.Fatalf("an import with crews off: %v", err)
	}
}
