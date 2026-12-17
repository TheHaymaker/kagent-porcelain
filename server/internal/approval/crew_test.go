package approval

import (
	"context"
	"slices"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// crewCeilings gives session "ctx" to one crew, with a fixed effective policy.
type crewCeilings map[string]crew.Effective

func (c crewCeilings) SessionCeilings(_ context.Context, sessionID string) (map[string]crew.Effective, error) {
	if sessionID != "ctx" {
		return nil, nil
	}
	return c, nil
}

func TestCrewCeilingDeniesTool(t *testing.T) {
	e := setup(t)
	org := e.svc.Policy
	e.svc.Crews = crewCeilings{"crew_pay": crew.Ceiling{DeniedTools: []string{"jira_transition_*"}}.Effective(org)}

	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "c1", Name: "jira-mcp__jira_transition_issue"}, hitl.Tool{ID: "c2", Name: "jira_get_issue"}))
	if a.State != store.ApprovalRejected || a.DecidedByID == "" || !a.Delivered {
		t.Fatalf("a denied tool is refused at once: %+v", a)
	}
	if a.Decisions[0].Approved || a.Decisions[1].Approved {
		t.Fatalf("every call in a pause with a denied tool is refused: %+v", a.Decisions)
	}
	if len(e.k.sent) != 1 || e.k.sent[0].msg.TaskID != "t1" {
		t.Fatal("the refusal goes back to the paused task")
	}
	if len(e.n.notices["bob"]) != 0 || len(e.n.notices["alice"]) != 0 {
		t.Fatal("nobody is asked about a call nobody may allow")
	}
	// A session no crew owns runs under the organisation's policy alone.
	if err := e.svc.Observe(context.Background(), Observation{SessionID: "other", TaskID: "t9", State: hitl.StateInputRequired,
		Message: pause("t9", hitl.Tool{ID: "c1", Name: "jira_transition_issue"})}); err != nil {
		t.Fatal(err)
	}
	list, _ := e.s.ListSessionApprovals(context.Background(), "other")
	if len(list) != 1 || list[0].State != store.ApprovalPending {
		t.Fatalf("outside the crew the tool is not denied: %+v", list)
	}
}

func TestCrewCeilingNarrows(t *testing.T) {
	e := setup(t)
	org := e.svc.Policy
	no := false
	e.svc.Crews = crewCeilings{"crew_pay": crew.Ceiling{
		ExtraRules: []crew.CeilingRule{{Kind: policy.DataDeletion, Tools: []string{"gitlab_commit_files"}}},
		Overrides:  []crew.KindOverride{{Kind: policy.DataDeletion, RequesterMayDecide: &no}},
	}.Effective(org)}
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "c1", Name: "gitlab_commit_files"}))
	if a.Kind != policy.DataDeletion || a.RequesterMayDecide || !slices.Equal(a.ApproverGroups, []string{"approvers"}) {
		t.Fatalf("the crew's rule and override apply: %+v", a)
	}
}

func TestCrewCeilingAsksEveryCall(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if _, err := e.s.Remember(ctx, store.RememberedAnswer{PersonID: "alice", Scope: "always", ToolName: "gitlab_commit_files",
		Agent: "workbench/builder", Approved: true}); err != nil {
		t.Fatal(err)
	}
	e.svc.Crews = crewCeilings{"crew_pay": crew.Ceiling{AskEveryCall: true}.Effective(e.svc.Policy)}
	if a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "c1", Name: "gitlab_commit_files"})); a.State != store.ApprovalPending {
		t.Fatalf("no remembered answer applies under askEveryCall: %+v", a)
	}
}

// TestCrewCeilingNeverLoosens feeds the approval service an effective
// policy that would loosen the organisation's (as if a ceiling had skipped
// validation): no rules, the requester may decide, and an extra approver
// group. The organisation's policy still decides kind and routing.
func TestCrewCeilingNeverLoosens(t *testing.T) {
	e := setup(t)
	loose := policy.Policy{Kinds: []policy.KindPolicy{{Kind: policy.ProductionDeploy, RequesterMayDecide: true,
		ApproverGroups: []string{"approvers", "crew-pay"}, Rules: []policy.Rule{{Tools: []string{"nothing"}}}}}}
	e.svc.Crews = crewCeilings{"crew_pay": crew.Effective{Policy: loose}}
	a := e.observe(t, "t1", pause("t1", hitl.Tool{ID: "c1", Name: "workbench_request_promotion", Args: map[string]any{"appId": "app_1"}}))
	if a.Kind != policy.ProductionDeploy || a.RequesterMayDecide || !slices.Equal(a.ApproverGroups, []string{"approvers"}) {
		t.Fatalf("a ceiling can never make a call less strict: %+v", a)
	}
	if a.State != store.ApprovalPending {
		t.Fatalf("%+v", a)
	}
}
