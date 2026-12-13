package mcptools

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type publishEffect struct{ applied []string }

func (p *publishEffect) ApplyApproved(_ context.Context, a store.Approval) error {
	p.applied = append(p.applied, a.ID)
	return nil
}
func (p *publishEffect) ReverseApproved(context.Context, store.Approval) error { return nil }

// The tool names the bot package lets only the reviewer hold are the
// tools registered here.
func TestReviewToolNames(t *testing.T) {
	if !slices.Equal(bot.ReviewTools, []string{ToolReviewGet, ToolReviewDecide}) {
		t.Fatalf("bot.ReviewTools %v", bot.ReviewTools)
	}
}

func TestReviewerBotApprovesThroughItsTools(t *testing.T) {
	tools, s, svc := setup(t)
	ctx := context.Background()
	_ = s.UpsertPerson(ctx, store.Person{ID: "carol"})
	c, err := s.CreateCrew(ctx, store.Crew{Slug: "makers", Name: "Makers", Namespace: "crew-makers", CreatedBy: "bob"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint, AddedBy: "bob"},
		{Kind: store.CrewMemberPerson, Subject: "carol", Role: store.CrewRoleMember, AddedBy: "bob"},
	})
	if err != nil {
		t.Fatal(err)
	}
	bots := &bot.Service{Store: s, Audit: &audit.Memory{}, Approvals: svc, Sessions: oneSession{}}
	effect := &publishEffect{}
	svc.Appliers = map[policy.Kind]approval.Applier{policy.WorkflowPublish: effect}
	svc.Reviewers = bots
	tools.Bots = bots
	owner := bot.Person{ID: "bob"}
	def := func(name string) bot.Definition {
		return bot.Definition{APIVersion: bot.APIVersion, Kind: bot.KindBot, Metadata: bot.Metadata{Name: name},
			Spec: bot.Spec{Goal: "Review requests", Agent: "crew-makers/" + name,
				ToolGrants: []store.ToolGrant{{Server: "workbench-api", Tools: []string{ToolReviewGet, ToolReviewDecide}}}}}
	}
	// No other bot may hold the review tools.
	if _, err := bots.Create(ctx, owner, c.ID, def("triage")); err == nil || !strings.Contains(err.Error(), approval.ReviewerBotName) {
		t.Fatalf("a triage bot with the review tools: %v", err)
	}
	b, err := bots.Create(ctx, owner, c.ID, def(approval.ReviewerBotName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bots.SetStatus(ctx, owner, b.ID, store.BotActive, ""); err != nil {
		t.Fatal(err)
	}

	// A conversation that is not a bot's cannot review.
	plain := connect(t, tools, runtime)
	if _, isErr := call(t, plain, ToolReviewGet, map[string]any{"approvalId": "x"}); !isErr {
		t.Fatal("not a bot's conversation")
	}

	a, err := svc.RequestReview(ctx, approval.ReviewRequest{Kind: policy.WorkflowPublish, CrewID: c.ID, RequesterID: "carol", ActorID: "carol",
		Agent: "workbench/concierge", Hint: "Publish my weekly digest", Call: hitl.Tool{Name: "workflow_publish"},
		Facts: policy.ReviewFacts{Declared: true, Audience: []string{"carol"}}})
	if err != nil {
		t.Fatal(err)
	}
	if a.Review.BotID != b.ID {
		t.Fatalf("not handed to the reviewer: %+v", a.Review)
	}
	cs := connect(t, tools, identity.Caller{ID: "runtime:bot-sess", RuntimeSessionID: "bot-sess", CreatorID: "bob"})
	out, isErr := call(t, cs, ToolReviewGet, map[string]any{"approvalId": a.ID})
	if isErr || out["kind"] != "workflow_publish" || out["mayApprove"] != true || out["rule"] != policy.RuleRoutine {
		t.Fatalf("%v", out)
	}
	if out, isErr := call(t, cs, ToolReviewDecide, map[string]any{"approvalId": a.ID, "verdict": "yes", "reasons": "x"}); !isErr {
		t.Fatalf("a verdict that is not approve or escalate: %v", out)
	}
	out, isErr = call(t, cs, ToolReviewDecide, map[string]any{"approvalId": a.ID, "verdict": "approve",
		"reasons": "A digest of the crew's own data, sent only to its maker."})
	if isErr || out["status"] != "approved" {
		t.Fatalf("%v", out)
	}
	if got, _ := s.GetApproval(ctx, a.ID); got.DecidedByID != "bot:"+b.ID || !slices.Contains(effect.applied, a.ID) {
		t.Fatalf("%+v", got)
	}

	// A production deploy is never the bot's, even by ID.
	prod, _, err := s.CreateApproval(ctx, store.Approval{Fingerprint: "p1", Agent: "a", RequesterID: "carol", Kind: policy.ProductionDeploy,
		Calls:          []store.Call{{Tool: hitl.Tool{ID: "c", Name: "workbench_request_promotion"}, Kind: policy.ProductionDeploy}},
		ApproverGroups: []string{"approvers"}, Review: store.Review{CrewID: c.ID, BotID: b.ID, Status: store.ReviewReviewing}})
	if err != nil {
		t.Fatal(err)
	}
	if out, isErr := call(t, cs, ToolReviewDecide, map[string]any{"approvalId": prod.ID, "verdict": "approve", "reasons": "fine"}); !isErr {
		t.Fatalf("the reviewer decided a production deploy: %v", out)
	}
	if got, _ := s.GetApproval(ctx, prod.ID); got.State != store.ApprovalPending {
		t.Fatalf("production deploy %s", got.State)
	}
}
