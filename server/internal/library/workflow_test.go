package library

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// recordCrews is a Crews over real crew records, whose IDs are not names.
type recordCrews map[string][]string

func (c recordCrews) Crew(_ context.Context, id string) (Crew, error) {
	if _, ok := c[id]; !ok {
		return Crew{}, ErrInvalid
	}
	return Crew{ID: id, Namespace: "crew-" + id, GitOpsPath: "crews/" + id}, nil
}

func (c recordCrews) IsMember(_ context.Context, crew, person string) bool {
	return slices.Contains(c[crew], person)
}

// graphJSON builds a graph-form manifest from nodes and edges written as
// JSON fragments.
func graphJSON(nodes, edges string) string {
	return `{"description":"Fix bugs","nodes":[` + nodes + `],"edges":[` + edges + `]}`
}

const (
	nSource = `{"id":"issues","kind":"source","label":"GitLab issues","trigger":{"source":"gitlab","events":["issue_opened"]},"match":{"label":"bug"}}`
	nTriage = `{"id":"triage","kind":"bot","label":"Triage","bot":"triage"}`
	nImpl   = `{"id":"implement","kind":"bot","label":"Implementer","bot":"implementer","instruction":"Fix it","autonomy":"draft"}`
	nReview = `{"id":"review","kind":"bot","label":"MR reviewer","bot":"mr-reviewer"}`
	nOut    = `{"id":"mr","kind":"output","label":"Draft MR","target":"draft_merge_request"}`
)

// bugWorkflow is the plan's engineer example: GitLab issues labelled bug
// → Triage → Implementer → draft MR, with the reviewer sending work back.
var bugWorkflow = graphJSON(strings.Join([]string{nSource, nTriage, nImpl, nReview, nOut}, ","),
	`{"from":"issues","to":"triage"},{"from":"triage","to":"implement"},{"from":"implement","to":"review"},`+
		`{"from":"review","to":"implement","retry":2},{"from":"review","to":"mr"}`)

func TestGraphWorkflowValidates(t *testing.T) {
	out, err := ValidateManifest(KindWorkflow, "bug-fix", []byte(bugWorkflow), nil, rules)
	if err != nil {
		t.Fatal(err)
	}
	var m WorkflowManifest
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Nodes) != 5 || len(m.Edges) != 5 || m.Bot != "" || m.Trigger != nil {
		t.Fatalf("canonical form: %s", out)
	}
	// The canonical form reads back as the same manifest.
	again, err := ValidateManifest(KindWorkflow, "bug-fix", out, nil, rules)
	if err != nil || string(again) != string(out) {
		t.Fatalf("canonical form is not stable: %v\n%s\n%s", err, out, again)
	}
}

// TestLinearWorkflowReadsAsChain: the linear form is still accepted
// unchanged, and reads as a chain from its trigger through its steps to
// its write-back.
func TestLinearWorkflowReadsAsChain(t *testing.T) {
	raw := goodManifests()[KindWorkflow]
	out, err := ValidateManifest(KindWorkflow, "triaging-ci", []byte(raw), nil, rules)
	if err != nil {
		t.Fatal(err)
	}
	var want, got map[string]any
	_ = json.Unmarshal([]byte(raw), &want)
	_ = json.Unmarshal(out, &got)
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(got)
	if string(a) != string(b) {
		t.Fatalf("the linear form's canonical manifest changed:\n%s\n%s", a, b)
	}
	var m WorkflowManifest
	_ = json.Unmarshal(out, &m)
	g := m.Graph()
	var ids []string
	for _, n := range g.Nodes {
		ids = append(ids, n.ID+":"+n.Kind)
	}
	if !g.Linear || strings.Join(ids, " ") != "trigger:source step-1:bot step-2:bot write-back:output" {
		t.Fatalf("chain: %v", ids)
	}
	for i, e := range g.Edges {
		if e.From != g.Nodes[i].ID || e.To != g.Nodes[i+1].ID {
			t.Fatalf("edge %d: %+v", i, e)
		}
	}
	if g.Nodes[1].Bot != "ci-watcher" || g.Nodes[1].Instruction != "Read the log" || g.Nodes[0].Match["pipeline"] != "payments-*" {
		t.Fatalf("chain nodes: %+v", g.Nodes)
	}
	// A linear manifest whose own problems the chain would hide is still refused.
	if e := (&WorkflowManifest{Description: "x", Bot: "b", Agent: "a"}); e.validate() == nil {
		t.Fatal("a linear workflow with no trigger was accepted")
	}
}

// TestGraphRefusals: each refusal says, in words a person can act on,
// what is wrong.
func TestGraphRefusals(t *testing.T) {
	chain := `{"from":"issues","to":"triage"},{"from":"triage","to":"mr"}`
	cases := []struct {
		name, raw, code, want string
	}{
		{"no source", graphJSON(nTriage+","+nOut, `{"from":"triage","to":"mr"}`), IssueEntry, "starts at a source, but it starts at Triage"},
		{"two sources", graphJSON(nSource+`,{"id":"alerts","kind":"source","label":"Alerts","trigger":{"source":"alert"}},`+nTriage,
			`{"from":"issues","to":"triage"},{"from":"alerts","to":"triage"}`), IssueEntry, "starts at one source"},
		{"second entry", graphJSON(nSource+","+nTriage+","+nImpl+","+nOut, chain+`,{"from":"implement","to":"mr"}`), IssueEntry, "nothing leads into Implementer"},
		{"cycle", graphJSON(nSource+","+nTriage+","+nImpl, `{"from":"issues","to":"triage"},{"from":"triage","to":"implement"},{"from":"implement","to":"triage"}`),
			IssueCycle, "Triage → Implementer lead back round to Triage"},
		{"retry too many", graphJSON(nSource+","+nTriage+","+nImpl, `{"from":"issues","to":"triage"},{"from":"triage","to":"implement"},{"from":"implement","to":"triage","retry":9}`),
			IssueRetry, "between 1 and 5 times"},
		{"retry forwards", graphJSON(nSource+","+nTriage+","+nImpl+","+nReview,
			`{"from":"issues","to":"triage"},{"from":"triage","to":"implement"},{"from":"triage","to":"review"},{"from":"implement","to":"review","retry":1}`),
			IssueRetry, "MR reviewer does not come before Implementer"},
		{"retry to a source", graphJSON(nSource+","+nTriage, `{"from":"issues","to":"triage"},{"from":"triage","to":"issues","retry":1}`), IssueEdge, "nothing can lead into it"},
		{"unknown node", graphJSON(nSource+","+nTriage, `{"from":"issues","to":"triage"},{"from":"triage","to":"nowhere"}`), IssueEdge, "there is no such node"},
		{"self loop", graphJSON(nSource+","+nTriage, `{"from":"issues","to":"triage"},{"from":"triage","to":"triage"}`), IssueEdge, "joined to itself"},
		{"after an output", graphJSON(nSource+","+nTriage+","+nOut+","+nImpl, chain+`,{"from":"mr","to":"implement"}`), IssueEdge, "nothing can follow it"},
		{"no bot", graphJSON(nSource+","+nOut, `{"from":"issues","to":"mr"}`), IssueNoBot, "at least one bot"},
		{"duplicate id", graphJSON(nSource+","+nTriage+","+nTriage, `{"from":"issues","to":"triage"}`), IssueNode, "two nodes are called"},
		{"bad kind", graphJSON(nSource+`,{"id":"x","kind":"magic"},`+nTriage, `{"from":"issues","to":"triage"},{"from":"triage","to":"x"}`), IssueNode, "not \"magic\""},
		{"bot without a name", graphJSON(nSource+`,{"id":"triage","kind":"bot","label":"Triage"}`, `{"from":"issues","to":"triage"}`), IssueNode, "choose which of the crew's bots"},
		{"schedule without cron", graphJSON(`{"id":"monday","kind":"source","trigger":{"source":"schedule"}},`+nTriage, `{"from":"monday","to":"triage"}`), IssueNode, "schedule"},
		{"wrong field", graphJSON(nSource+`,{"id":"triage","kind":"bot","bot":"triage","target":"report_card"}`, `{"from":"issues","to":"triage"}`), IssueNode, "a bot node has no target"},
		{"condition without answers", graphJSON(nSource+","+nTriage+`,{"id":"big","kind":"condition","label":"Big change?","question":"More than 200 lines?"},`+nOut,
			`{"from":"issues","to":"triage"},{"from":"triage","to":"big"},{"from":"big","to":"mr"}`), IssueEdge, "say which answer"},
		{"answer off a bot", graphJSON(nSource+","+nTriage+","+nOut, `{"from":"issues","to":"triage"},{"from":"triage","to":"mr","when":"yes"}`), IssueEdge, "only an edge out of a condition"},
		{"both forms", `{"description":"x","bot":"b","agent":"a","nodes":[` + nSource + "," + nTriage + `],"edges":[{"from":"issues","to":"triage"}]}`, IssueNode, "describes everything as nodes and edges"},
		{"unreachable", graphJSON(nSource+","+nTriage+","+nImpl+","+nReview,
			`{"from":"issues","to":"triage"},{"from":"implement","to":"review"},{"from":"review","to":"implement","retry":1}`), IssueEntry, "nothing leads into Implementer"},
	}
	for _, c := range cases {
		var m WorkflowManifest
		if err := decodeStrict([]byte(c.raw), &m); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		issues := m.graphProblems()
		ok := slices.ContainsFunc(issues, func(i WorkflowIssue) bool {
			return i.Code == c.code && i.Severity == SeverityError && strings.Contains(i.Message, c.want)
		})
		if !ok {
			t.Errorf("%s: want a %s issue saying %q, got %+v", c.name, c.code, c.want, issues)
		}
		// And the manifest is refused as a version, with the same words.
		_, err := ValidateManifest(KindWorkflow, "w", []byte(c.raw), nil, rules)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: ValidateManifest accepted it: %v", c.name, err)
		}
	}
}

func TestConditionAndApprovalValidate(t *testing.T) {
	raw := graphJSON(strings.Join([]string{nSource, nTriage,
		`{"id":"big","kind":"condition","label":"Big change?","question":"Does it touch more than one service?"}`,
		`{"id":"ok","kind":"person_approval","label":"Maintainer says go","approver":"maintainers"}`, nImpl, nOut}, ","),
		`{"from":"issues","to":"triage"},{"from":"triage","to":"big"},{"from":"big","to":"ok","when":"yes"},{"from":"big","to":"implement","when":"no"},`+
			`{"from":"ok","to":"implement"},{"from":"implement","to":"mr"}`)
	if _, err := ValidateManifest(KindWorkflow, "w", []byte(raw), nil, rules); err != nil {
		t.Fatal(err)
	}
}

// workflowCrew makes a crew with the bug workflow's three bots.
func workflowCrew(t *testing.T, e *env) store.Crew {
	t.Helper()
	ctx := context.Background()
	c, err := e.store.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []store.Bot{
		{Name: "triage", DisplayName: "Triage", Autonomy: store.AutonomySuggest},
		{Name: "implementer", DisplayName: "Implementer", Autonomy: store.AutonomyDraft},
		{Name: "mr-reviewer", DisplayName: "MR reviewer", Autonomy: store.AutonomySuggest},
		{Name: "analyst", DisplayName: "Analyst", Autonomy: store.AutonomySuggest,
			ToolGrants: []store.ToolGrant{{Server: "bigquery-mcp", Tools: []string{"bigquery_query"}}}},
	} {
		b.CrewID, b.Status, b.OwnerID, b.AgentRef = c.ID, store.BotActive, "pat", "crew-payments/"+b.Name
		if _, err := e.store.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	e.lib.Crews = recordCrews{c.ID: {"alice", "bob"}}
	return c
}

func codes(issues []WorkflowIssue, severity string) []string {
	var out []string
	for _, i := range issues {
		if i.Severity == severity {
			out = append(out, i.Code+"@"+i.NodeID)
		}
	}
	slices.Sort(out)
	return out
}

func TestCheckWorkflowAgainstCrew(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	crew := workflowCrew(t, e)
	e.lib.ForbiddenTool = func(tool string) bool { return strings.Contains(tool, "merge_merge_request") }

	// The bug workflow is valid for a crew that has its bots.
	check, err := e.lib.CheckWorkflow(ctx, alice, crew.ID, []byte(bugWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	if !check.Valid() || len(check.Graph.Nodes) != 5 || check.Graph.Linear {
		t.Fatalf("issues: %+v", check.Issues)
	}
	// Nobody outside the crew learns anything about it.
	if _, err := e.lib.CheckWorkflow(ctx, identity.Caller{ID: "mallory"}, crew.ID, []byte(bugWorkflow)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("outsider: %v", err)
	}
	if _, err := e.lib.CheckWorkflow(ctx, pat, crew.ID, []byte(bugWorkflow)); err != nil {
		t.Fatalf("platform engineer: %v", err)
	}

	// A bot that is paused, one the crew lacks, and autonomy above the
	// bot's own level and above the crew's ceiling.
	paused, _ := e.store.FindBot(ctx, crew.ID, "triage")
	if _, err := e.store.SetBotStatus(ctx, paused.ID, []string{store.BotActive}, store.BotPaused); err != nil {
		t.Fatal(err)
	}
	raw := graphJSON(strings.Join([]string{nSource, nTriage,
		`{"id":"implement","kind":"bot","label":"Implementer","bot":"implementer","autonomy":"ready"}`,
		`{"id":"review","kind":"bot","label":"MR reviewer","bot":"mr-reviewer","autonomy":"draft"}`,
		`{"id":"docs","kind":"bot","label":"Docs writer","bot":"docs-writer"}`}, ","),
		`{"from":"issues","to":"triage"},{"from":"triage","to":"implement"},{"from":"implement","to":"review"},{"from":"review","to":"docs"}`)
	check, err = e.lib.CheckWorkflow(ctx, alice, crew.ID, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"autonomy@implement", "autonomy@review", "bot_inactive@triage", "bot_missing@docs"}
	if got := codes(check.Issues, SeverityError); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v\n%+v", got, want, check.Issues)
	}
	for _, i := range check.Issues {
		switch i.NodeID + ":" + i.Code {
		case "triage:bot_inactive":
			mustSay(t, i, "Triage is paused", "Start it on its page first")
		case "docs:bot_missing":
			mustSay(t, i, `the crew has no bot called "docs-writer"`)
		case "implement:autonomy":
			mustSay(t, i, "ready is above the crew's ceiling, draft")
		case "review:autonomy":
			mustSay(t, i, "MR reviewer is set to suggest", "cannot raise that to draft")
		}
	}

	// Raising the crew's ceiling clears the ceiling refusal; the bot's own
	// level still holds.
	if _, err := e.store.SetCrewPolicyCeiling(ctx, crew.ID, "pat", json.RawMessage(`{"maxAutonomy":"ready"}`)); err != nil {
		t.Fatal(err)
	}
	check, _ = e.lib.CheckWorkflow(ctx, alice, crew.ID, []byte(raw))
	if i := slices.IndexFunc(check.Issues, func(i WorkflowIssue) bool { return i.NodeID == "implement" && i.Code == IssueAutonomy }); i < 0 ||
		!strings.Contains(check.Issues[i].Message, "Implementer is set to draft") {
		t.Fatalf("after raising the ceiling: %+v", check.Issues)
	}
}

func mustSay(t *testing.T, i WorkflowIssue, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(i.Message, p) {
			t.Errorf("%s on %s should say %q: %s", i.Code, i.NodeID, p, i.Message)
		}
	}
}

func TestCheckWorkflowTools(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	crew := workflowCrew(t, e)
	e.lib.ForbiddenTool = func(tool string) bool { return tool == "gitlab_merge_merge_request" }
	// The maker's example: every Monday → the bookings dataset → Analyst →
	// a report card, with a connector call and a forbidden one.
	raw := graphJSON(strings.Join([]string{
		`{"id":"monday","kind":"source","label":"Every Monday","trigger":{"source":"schedule","schedule":"0 8 * * 1"}}`,
		`{"id":"bookings","kind":"data_query","label":"Bookings","dataset":"clinic.bookings"}`,
		`{"id":"analyse","kind":"bot","label":"Analyst","bot":"analyst"}`,
		`{"id":"lookup","kind":"connector_tool","label":"Booking system","server":"booking-mcp","tool":"list_bookings"}`,
		`{"id":"merge","kind":"connector_tool","label":"Merge it","server":"gitlab-mcp","tool":"gitlab_merge_merge_request"}`,
		`{"id":"card","kind":"output","label":"Report card","target":"report_card"}`}, ","),
		`{"from":"monday","to":"bookings"},{"from":"bookings","to":"analyse"},{"from":"analyse","to":"lookup"},{"from":"lookup","to":"merge"},{"from":"merge","to":"card"}`)

	check, err := e.lib.CheckWorkflow(ctx, alice, crew.ID, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"tool_forbidden@merge", "tool_not_granted@bookings", "tool_not_granted@lookup"}
	if got := codes(check.Issues, SeverityError); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v\n%+v", got, want, check.Issues)
	}
	for _, i := range check.Issues {
		switch i.NodeID {
		case "lookup":
			mustSay(t, i, "the crew has not been granted list_bookings on booking-mcp", "A platform engineer grants it")
		case "bookings":
			mustSay(t, i, "the crew has not been granted bigquery-mcp")
		case "merge":
			mustSay(t, i, "no bot may call gitlab_merge_merge_request")
		}
	}

	// Granted to the crew: the data query is fine (the Analyst holds
	// bigquery-mcp already); the connector is granted on publishing.
	if err := e.store.SetCrewToolGrants(ctx, crew.ID, "pat", []store.CrewToolGrant{{Server: "bigquery-mcp", Tool: "*"}, {Server: "booking-mcp", Tool: "list_bookings"}}); err != nil {
		t.Fatal(err)
	}
	check, _ = e.lib.CheckWorkflow(ctx, alice, crew.ID, []byte(raw))
	if got := codes(check.Issues, SeverityError); !slices.Equal(got, []string{"tool_forbidden@merge"}) {
		t.Fatalf("after granting: %v", got)
	}
	if got := codes(check.Issues, SeverityWarning); !slices.Contains(got, "bot_grant@lookup") || slices.Contains(got, "bot_grant@bookings") {
		t.Fatalf("warnings: %v", got)
	}
}

func TestWorkflowEstimate(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	crew := workflowCrew(t, e)
	// Triage has cost 1000 and 3000 micros a run; the Implementer 40000;
	// the reviewer has no finished runs.
	run := func(bot string, cost int64, n int) {
		b, _ := e.store.FindBot(ctx, crew.ID, bot)
		session := "s-" + bot + "-" + string(rune('a'+n))
		r, err := e.store.StartBotRun(ctx, store.BotRun{BotID: b.ID, Trigger: "manual", TriggerRef: session, SessionID: session})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.store.RecordUsage(ctx, store.UsageRecord{PersonID: "bot", SessionID: session, CostMicros: cost, BotID: b.ID, CrewID: crew.ID}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.store.FinishBotRun(ctx, r.ID, "succeeded", "", time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	run("triage", 1000, 0)
	run("triage", 3000, 1)
	run("implementer", 40000, 0)

	check, err := e.lib.CheckWorkflow(ctx, alice, crew.ID, []byte(bugWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	est := check.Estimate
	// Typical: triage 2000 + implementer 40000. The retry edge (twice)
	// goes round the Implementer and the reviewer, not Triage.
	if est.TypicalMicros != 42000 || est.MaxMicros != 2000+3*40000 || est.Complete {
		t.Fatalf("estimate: %+v", est)
	}
	attempts := map[string]int{}
	for _, s := range est.Steps {
		attempts[s.NodeID] = s.Attempts
	}
	if attempts["triage"] != 1 || attempts["implement"] != 3 || attempts["review"] != 3 {
		t.Fatalf("attempts: %v", attempts)
	}
	if got := codes(check.Issues, SeverityWarning); !slices.Equal(got, []string{"no_history@review"}) {
		t.Fatalf("warnings: %v", got)
	}
	if !check.Valid() {
		t.Fatalf("a missing estimate must not refuse the workflow: %+v", check.Issues)
	}
}

// TestInstallChecksGraphAgainstCrew: a published graph workflow installs
// only into a crew it can run in; the linear form installs as before.
func TestInstallChecksGraphAgainstCrew(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	crew := workflowCrew(t, e)
	publish := func(name, manifest string) store.LibraryVersion {
		t.Helper()
		ent, err := e.lib.CreateEntry(ctx, alice, EntryInput{Kind: KindWorkflow, Name: name, Description: name, Scope: ScopeOrganisation})
		if err != nil {
			t.Fatal(err)
		}
		v, err := e.lib.CreateVersion(ctx, alice, ent.ID, VersionInput{Semver: "1.0.0", Manifest: json.RawMessage(manifest)})
		if err != nil {
			t.Fatal(err)
		}
		_, a, err := e.lib.SubmitForReview(ctx, alice, v.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.approvals.Decide(ctx, pat, approval.Decision{ApprovalID: a.ID, Approved: true}); err != nil {
			t.Fatal(err)
		}
		v, _ = e.store.GetLibraryVersion(ctx, v.ID)
		if v.Status != store.LibraryPublished {
			t.Fatalf("%s is %s", name, v.Status)
		}
		return v
	}
	graph := publish("bug-fix", bugWorkflow)
	inst, err := e.lib.Install(ctx, alice, InstallInput{VersionID: graph.ID, CrewID: crew.ID})
	if err != nil {
		t.Fatal(err)
	}
	mr := e.gitops.MergeRequests[len(e.gitops.MergeRequests)-1]
	dir := InstallDir(Crew{ID: crew.ID, GitOpsPath: "crews/" + crew.ID}, KindWorkflow, "bug-fix") + "/"
	files := e.gitops.Branches[inst.Branch]
	if _, ok := files[dir+"workflow.yaml"]; !ok || !strings.Contains(files[dir+"routing-rules.yaml"], "bot: triage") ||
		!strings.Contains(files[dir+"routing-rules.yaml"], "label: bug") || mr.Branch != inst.Branch {
		t.Fatalf("installed files: %v", files)
	}

	// The same workflow does not install where its bots are missing.
	other, _ := e.store.CreateCrew(ctx, store.Crew{Slug: "empty", Name: "Empty", Namespace: "crew-empty", CreatedBy: "pat"}, nil)
	e.lib.Crews = recordCrews{crew.ID: {"alice"}, other.ID: {"alice"}}
	_, err = e.lib.Install(ctx, alice, InstallInput{VersionID: graph.ID, CrewID: other.ID})
	if !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), `the crew has no bot called "triage"`) {
		t.Fatalf("install into a crew without the bots: %v", err)
	}

	// An old linear manifest still installs, into any crew.
	linear := publish("triaging-ci", goodManifests()[KindWorkflow])
	inst, err = e.lib.Install(ctx, alice, InstallInput{VersionID: linear.ID, CrewID: other.ID})
	if err != nil {
		t.Fatalf("linear install: %v", err)
	}
	files = e.gitops.Branches[inst.Branch]
	dir = InstallDir(Crew{ID: other.ID, GitOpsPath: "crews/" + other.ID}, KindWorkflow, "triaging-ci") + "/"
	if _, ok := files[dir+"bot.yaml"]; !ok || !strings.Contains(files[dir+"routing-rules.yaml"], "payments-*") {
		t.Fatalf("linear files: %v", files)
	}
}
