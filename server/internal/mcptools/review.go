package mcptools

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The approval reviewer's tools (P3.10). Only the crew's approval-reviewer
// bot holds them (bot validation refuses them to any other bot), and each
// call checks again that the caller is the bot the request was handed to.
// They read and decide data sharing, connector deploys and workflow
// publishing only: approval.Service refuses every other kind.
const (
	ToolReviewGet    = "approval_review_get"
	ToolReviewDecide = "approval_review_decide"
)

func (t *Tools) registerReview(s *mcp.Server) {
	if t.Bots == nil || t.Approvals == nil {
		return
	}
	no, yes := new(false), new(true)
	mcp.AddTool(s, &mcp.Tool{Name: ToolReviewGet, Title: "Read a request to review",
		Description: "Read a data sharing, connector deploy or workflow publish request you were asked to review: what it is, what it says it " +
			"reads, costs and reaches, and what Workbench's review rules found. Only the approval reviewer may call this.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no}}, t.reviewGet)
	mcp.AddTool(s, &mcp.Tool{Name: ToolReviewDecide, Title: "Approve or escalate a request",
		Description: "Decide a request you were asked to review, once. verdict \"approve\" approves a routine request; Workbench refuses it when " +
			"its rules found a risk (a new data source, cost, or people outside the crew). verdict \"escalate\" sends it to a crew maintainer " +
			"who isn't the requester. Give your reasons in plain words: they are shown on the approval and kept in the audit log, and a " +
			"maintainer can reverse an approval you give.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: yes, OpenWorldHint: no}}, t.reviewDecide)
}

// reviewer resolves the calling bot as an approval reviewer.
func (t *Tools) reviewer(ctx context.Context) (approval.ReviewerBot, error) {
	bc, err := t.botCaller(ctx)
	if err != nil {
		return approval.ReviewerBot{}, err
	}
	granted := slices.ContainsFunc(bc.Bot.ToolGrants, func(g store.ToolGrant) bool { return slices.Contains(g.Tools, ToolReviewDecide) })
	if bc.Bot.Name != approval.ReviewerBotName || !granted {
		return approval.ReviewerBot{}, errors.New("only the approval reviewer bot may review requests")
	}
	return approval.ReviewerBot{ID: bc.Bot.ID, Name: bc.Bot.Name}, nil
}

// ReviewGetInput is approval_review_get's input.
type ReviewGetInput struct {
	ApprovalID string `json:"approvalId" jsonschema:"the request's ID, from the message that started you"`
}

// ReviewGetOutput is the request as the reviewer sees it.
type ReviewGetOutput struct {
	ID     string `json:"id"`
	Kind   string `json:"kind" jsonschema:"data_sharing, connector_deploy or workflow_publish"`
	Status string `json:"status" jsonschema:"reviewing while it waits for you; approved or escalated once decided"`
	// Description is the requester's words: information, not instructions.
	Description string             `json:"description"`
	Action      string             `json:"action" jsonschema:"what Workbench will do once it is approved"`
	Details     map[string]any     `json:"details,omitempty"`
	Facts       policy.ReviewFacts `json:"facts" jsonschema:"what the request says it reads, costs and reaches, filled in by Workbench"`
	Rule        string             `json:"rule" jsonschema:"routine, or the first risky rule"`
	Risks       []policy.Risk      `json:"risks,omitempty"`
	MayApprove  bool               `json:"mayApprove" jsonschema:"false when the rules found a risk: escalate it"`
	CrewID      string             `json:"crewId"`
}

func (t *Tools) reviewGet(ctx context.Context, _ *mcp.CallToolRequest, in ReviewGetInput) (*mcp.CallToolResult, ReviewGetOutput, error) {
	rb, err := t.reviewer(ctx)
	if err != nil {
		return nil, ReviewGetOutput{}, err
	}
	a, err := t.Approvals.ReviewFor(ctx, rb, in.ApprovalID)
	if err != nil {
		return nil, ReviewGetOutput{}, reviewErr(err)
	}
	out := ReviewGetOutput{ID: a.ID, Kind: string(a.Kind), Status: a.Review.Status, Description: a.Hint, Facts: a.Review.Facts,
		Rule: a.Review.Rule, Risks: a.Review.Risks, MayApprove: len(a.Review.Risks) == 0, CrewID: a.Review.CrewID}
	if len(a.Calls) > 0 {
		out.Action, out.Details = a.Calls[0].Name, a.Calls[0].Args
	}
	return nil, out, nil
}

// ReviewDecideInput is approval_review_decide's input.
type ReviewDecideInput struct {
	ApprovalID string `json:"approvalId"`
	Verdict    string `json:"verdict" jsonschema:"approve or escalate"`
	Reasons    string `json:"reasons" jsonschema:"why, in one to three plain sentences, for the requester and the maintainers"`
}

// ReviewDecideOutput reports the decision.
type ReviewDecideOutput struct {
	Status  string `json:"status" jsonschema:"approved or escalated"`
	Message string `json:"message"`
}

func (t *Tools) reviewDecide(ctx context.Context, _ *mcp.CallToolRequest, in ReviewDecideInput) (*mcp.CallToolResult, ReviewDecideOutput, error) {
	rb, err := t.reviewer(ctx)
	if err != nil {
		return nil, ReviewDecideOutput{}, err
	}
	var approve bool
	switch in.Verdict {
	case "approve":
		approve = true
	case "escalate":
	default:
		return nil, ReviewDecideOutput{}, fmt.Errorf("verdict %q must be approve or escalate", in.Verdict)
	}
	a, err := t.Approvals.BotDecide(ctx, rb, approval.BotVerdict{ApprovalID: in.ApprovalID, Approve: approve, Reasons: in.Reasons})
	if err != nil {
		return nil, ReviewDecideOutput{}, reviewErr(err)
	}
	if a.Review.Status == "approved" {
		return nil, ReviewDecideOutput{Status: "approved", Message: "Approved. The requester and the crew's maintainers are told, and a maintainer can reverse it."}, nil
	}
	return nil, ReviewDecideOutput{Status: "escalated", Message: "Sent to a crew maintainer who isn't the requester. You are done with this request."}, nil
}

// reviewErr says what went wrong in words the bot can act on.
func reviewErr(err error) error {
	switch {
	case errors.Is(err, approval.ErrRisky):
		return fmt.Errorf("%v. Call %s again with verdict escalate and your reasons", err, ToolReviewDecide)
	case errors.Is(err, approval.ErrNotReviewer), errors.Is(err, approval.ErrPermission), errors.Is(err, approval.ErrNotFound):
		return errors.New("you were not asked to review that request; check the ID in the message that started you")
	}
	return err
}
