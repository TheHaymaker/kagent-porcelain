package mcptools

import (
	"context"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type oneSession struct{}

func (oneSession) Start(_ context.Context, s bot.StartSpec) (bot.Started, error) {
	return bot.Started{SessionID: "bot-sess", TaskID: "t1"}, nil
}

func TestBotRequestsChangeThroughApproval(t *testing.T) {
	tools, s, svc := setup(t)
	ctx := context.Background()
	bots := &bot.Service{Store: s, Audit: &audit.Memory{}, Approvals: svc, Sessions: oneSession{}}
	svc.Appliers = map[policy.Kind]approval.Applier{policy.BotChange: bots}
	tools.Bots = bots
	owner := bot.Person{ID: "alice"}
	b, err := bots.Create(ctx, owner, "crew_pilot", bot.Definition{APIVersion: bot.APIVersion, Kind: bot.KindBot,
		Metadata: bot.Metadata{Name: "triager"}, Spec: bot.Spec{Goal: "Triage new tickets", Agent: "crew-pilot/triager",
			ToolGrants: []store.ToolGrant{{Server: "workbench-api", Tools: []string{"bot_request_change", "bot_milestone"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bots.SetStatus(ctx, owner, b.ID, store.BotActive, ""); err != nil {
		t.Fatal(err)
	}

	// A conversation that is not a bot's cannot use the bot tools.
	plain := connect(t, tools, runtime)
	if _, isErr := call(t, plain, ToolBotMilestone, map[string]any{"title": "x"}); !isErr {
		t.Fatal("not a bot's conversation")
	}

	sid, err := bots.StartOrResume(ctx, "triager", "crew_pilot", bot.WorkItemRef{Source: "jira", ExternalID: "OPS-1", Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	cs := connect(t, tools, identity.Caller{ID: "runtime:" + sid, RuntimeSessionID: sid, CreatorID: "alice"})

	out, isErr := call(t, cs, ToolBotRequestChange, map[string]any{"reason": "I need to search Jira",
		"toolGrants": []any{map[string]any{"server": "jira-mcp", "tools": []any{"jira_search"}}}})
	if isErr || out["status"] != "pending" {
		t.Fatalf("%v", out)
	}
	if got, _ := s.GetBot(ctx, b.ID); len(got.ToolGrants) != 1 {
		t.Fatal("nothing changes before approval")
	}
	if _, err := svc.Decide(ctx, identity.Caller{ID: "bob", Groups: []string{"approvers"}}, approval.Decision{ApprovalID: out["approvalId"].(string), Approved: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetBot(ctx, b.ID); len(got.ToolGrants) != 1 || got.ToolGrants[0].Server != "jira-mcp" {
		t.Fatalf("approved change applied: %+v", got.ToolGrants)
	}

	if out, isErr := call(t, cs, ToolBotRequestChange, map[string]any{"reason": "ship faster",
		"toolGrants": []any{map[string]any{"server": "gitlab-mcp", "tools": []any{"gitlab_merge_merge_request"}}}}); !isErr {
		t.Fatalf("a bot cannot even ask to merge: %v", out)
	}

	out, isErr = call(t, cs, ToolBotMilestone, map[string]any{"title": "Backlog triaged", "status": "done", "note": "42 tickets"})
	if isErr {
		t.Fatal(out)
	}
	if ms := out["milestones"].([]any); len(ms) != 1 || ms[0].(map[string]any)["status"] != "done" {
		t.Fatalf("%v", out)
	}
}
