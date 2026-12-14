package policy

import "testing"

func TestDefaultValid(t *testing.T) {
	if err := Default("approvers").Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestClassify(t *testing.T) {
	p := Default("approvers")
	cases := []struct {
		tool string
		args map[string]any
		want Kind
	}{
		{"workbench_request_promotion", nil, ProductionDeploy},
		{"kagent__workbench_request_promotion", nil, ProductionDeploy},
		{"cloudrun_deploy", map[string]any{"environment": "Production"}, ProductionDeploy},
		{"cloudrun_deploy", map[string]any{"environment": "preview"}, Ordinary},
		{"cloudrun_set_iam_invoker", nil, IAMChange},
		{"bigquery_delete_table", nil, DataDeletion},
		{"bigquery_create_dataset", nil, NewSpend},
		{"cloudrun_deploy_preview", map[string]any{"allow_create": true}, NewSpend},
		{"cloudrun_deploy_preview", map[string]any{"allow_create": false}, Ordinary},
		{"gitlab_commit_files", nil, Ordinary},
		{"read_file", nil, Ordinary},
	}
	for _, c := range cases {
		if got := p.Classify(c.tool, c.args); got != c.want {
			t.Errorf("Classify(%q, %v) = %s, want %s", c.tool, c.args, got, c.want)
		}
	}
}

func TestMostRestrictiveWins(t *testing.T) {
	// A tool matching both deletion and IAM patterns is an IAM change.
	p := Default("approvers")
	if got := p.Classify("iam_delete_binding", nil); got != IAMChange {
		t.Fatalf("got %s", got)
	}
	if Most(Ordinary, NewSpend, ProductionDeploy, DataDeletion) != ProductionDeploy {
		t.Fatal("Most")
	}
}

func TestRequesterCannotApproveOwnProductionDeploy(t *testing.T) {
	p := Default("approvers")
	r := p.Route(ProductionDeploy, "alice")
	if r.MayDecide(Decider{ID: "alice", Groups: []string{"approvers"}}) {
		t.Fatal("requester must not decide their own production deploy, even as an approver")
	}
	if !r.MayDecide(Decider{ID: "bob", Groups: []string{"approvers"}}) {
		t.Fatal("an approver must be able to decide")
	}
	if r.MayDecide(Decider{ID: "carol", Groups: []string{"requesters"}}) {
		t.Fatal("someone outside the group must not decide")
	}
	r.ApproverIDs = []string{"carol"}
	if r.MayDecide(Decider{ID: "carol"}) {
		t.Fatal("a reassignment must not make a new decider of an always-ask kind (review C1)")
	}
	r.NamedByReview = true
	if !r.MayDecide(Decider{ID: "carol"}) {
		t.Fatal("a maintainer a crew review named must be able to decide")
	}
	if r.MayDecide(Decider{}) {
		t.Fatal("an anonymous decider must never decide")
	}
}

func TestOrdinaryIsRequesterOnly(t *testing.T) {
	r := Default("approvers").Route(Ordinary, "alice")
	if !r.MayDecide(Decider{ID: "alice"}) || r.MayDecide(Decider{ID: "bob", Groups: []string{"approvers"}}) {
		t.Fatal("ordinary calls are the requester's to decide")
	}
}

func TestValidateRejectsUndecidable(t *testing.T) {
	p := Policy{Kinds: []KindPolicy{{Kind: IAMChange, Rules: []Rule{{Tools: []string{"x"}}}}}}
	if err := p.Validate(); err == nil {
		t.Fatal("a kind nobody can decide must be rejected")
	}
	p = Policy{Kinds: []KindPolicy{{Kind: Ordinary, Rules: []Rule{{Tools: []string{"x"}}}, RequesterMayDecide: true}}}
	if err := p.Validate(); err == nil {
		t.Fatal("ordinary is not configurable")
	}
}

// TestWorkbenchToolCatalog pins how the default policy classifies
// Workbench's own tools. The GCP tool servers' tools are checked, every one,
// against the tool-server table in toolservers_test.go.
func TestWorkbenchToolCatalog(t *testing.T) {
	p := Default("approvers")
	want := map[string]Kind{
		"workbench_request_promotion": ProductionDeploy, "workbench_show": Ordinary, "workbench_register_app": Ordinary,
		"workbench_record_deployment": Ordinary, "workbench_get_app": Ordinary,
	}
	for tool, kind := range want {
		if got := p.Classify(tool, nil); got != kind {
			t.Errorf("%s: got %s, want %s", tool, got, kind)
		}
	}
}

func TestLibraryPublishIsOpenedDirectly(t *testing.T) {
	p := Default("approvers")
	p.Kinds = append(p.Kinds, KindPolicy{Kind: LibraryPublish, ApproverGroups: []string{"reviewers"}})
	if err := p.Validate(); err != nil {
		t.Fatalf("library_publish without rules: %v", err)
	}
	if !LibraryPublish.Valid() || !LibraryPublish.AlwaysAsk() || !LibraryPublish.Direct() || ProductionDeploy.Direct() {
		t.Fatal("library_publish is a valid, always-ask, direct kind")
	}
	if p.Classify("library_publish", nil) != Ordinary {
		t.Fatal("no tool call is classified as a library publish")
	}
	if r := p.Route(LibraryPublish, "alice"); r.MayDecide(Decider{ID: "alice", Groups: []string{"reviewers"}}) {
		t.Fatal("the submitter decided their own publish")
	}
	bad := Default("approvers")
	bad.Kinds = append(bad.Kinds, KindPolicy{Kind: LibraryPublish, Rules: []Rule{{Tools: []string{"*"}}}, ApproverGroups: []string{"x"}})
	if bad.Validate() == nil {
		t.Fatal("library_publish with rules accepted")
	}
	bad.Kinds[len(bad.Kinds)-1] = KindPolicy{Kind: LibraryPublish, RequesterMayDecide: true}
	if bad.Validate() == nil {
		t.Fatal("self-decided library_publish accepted")
	}
}

func TestBotChangeNeedsSomeoneElse(t *testing.T) {
	p := Default("approvers")
	if got := p.Classify("workbench-api__bot_request_change", nil); got != BotChange {
		t.Fatalf("bot_request_change classified as %s", got)
	}
	if !BotChange.AlwaysAsk() {
		t.Fatal("a bot change must never be remembered")
	}
	r := p.Route(BotChange, "alice")
	if r.MayDecide(Decider{ID: "alice", Groups: []string{"approvers"}}) {
		t.Fatal("the person a bot works for must not approve its own change request")
	}
	if !r.MayDecide(Decider{ID: "bob", Groups: []string{"approvers"}}) {
		t.Fatal("an approver must be able to decide a bot change")
	}
	if Most(BotChange, DataDeletion) != BotChange || Most(BotChange, IAMChange) != IAMChange {
		t.Fatal("severity order")
	}
}

// TestWorkflowChange mirrors tools/policy's workflow_change class: Jira
// transitions always ask, and so does a reassignment, but not a label edit.
func TestWorkflowChange(t *testing.T) {
	p := Default("approvers")
	for _, c := range []struct {
		tool string
		args map[string]any
		want Kind
	}{
		{"jira-mcp__jira_transition_issue", map[string]any{"transition": "Done"}, WorkflowChange},
		{"jira_update_fields", map[string]any{"issue": "OPS-1", "assignee": "bob"}, WorkflowChange},
		{"jira_update_fields", map[string]any{"issue": "OPS-1", "assignee": ""}, Ordinary},
		{"jira_update_fields", map[string]any{"issue": "OPS-1", "labels": []any{"x"}}, Ordinary},
		{"jira_get_issue", nil, Ordinary},
	} {
		if got := p.Classify(c.tool, c.args); got != c.want {
			t.Errorf("%s %v: %s, want %s", c.tool, c.args, got, c.want)
		}
	}
	if !WorkflowChange.AlwaysAsk() || WorkflowChange.Direct() {
		t.Fatal("workflow_change is an always-ask kind matched against calls")
	}
	if !p.Route(WorkflowChange, "alice").MayDecide(Decider{ID: "alice"}) {
		t.Fatal("the person directing the work may move their own ticket")
	}
}
