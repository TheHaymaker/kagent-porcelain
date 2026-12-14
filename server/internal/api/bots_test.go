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
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
)

func TestBotService(t *testing.T) {
	srv, s, current := newServer(t)
	srv.Bots = &bot.Service{Store: s, Audit: srv.Audit, Approvals: srv.Approvals}
	ctx := context.Background()
	*current = identity.Caller{ID: "alice", Groups: []string{"requesters"}}

	cfg, _ := structpb.NewStruct(map[string]any{"jql": "project = OPS AND status = New"})
	created, err := srv.CreateBot(ctx, &wb.CreateBotRequest{CrewId: "crew_pilot", Name: "ticket-triager", Spec: &wb.BotSpec{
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

	if _, err := srv.CreateBot(ctx, &wb.CreateBotRequest{CrewId: "crew_pilot", Name: "merger", Spec: &wb.BotSpec{Goal: "g", Agent: "a/b",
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
	imp, err := srv.ImportBot(ctx, &wb.ImportBotRequest{CrewId: "crew_sec", Document: exp.GetDocument()})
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
	ctx := context.Background()
	*current = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	grants := []*wb.ToolGrant{{Server: "gitlab-mcp", Tools: []string{"gitlab_create_branch", "gitlab_commit_files", "gitlab_create_draft_merge_request"}}}

	if _, err := srv.CreateBot(ctx, &wb.CreateBotRequest{CrewId: "crew_pilot", Name: "implementer", Spec: &wb.BotSpec{
		Goal: "Fix issues", Agent: "crew-pilot/implementer", ToolGrants: grants}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code tools without autonomy (suggest): %v", err)
	}
	created, err := srv.CreateBot(ctx, &wb.CreateBotRequest{CrewId: "crew_pilot", Name: "implementer", Spec: &wb.BotSpec{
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
