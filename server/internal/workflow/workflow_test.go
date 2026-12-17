package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

type nopKagent struct{}

func (nopKagent) Session(context.Context, string, string) (kagent.SessionInfo, error) {
	return kagent.SessionInfo{}, errors.New("no sessions here")
}
func (nopKagent) Task(context.Context, string, string, string) (kagent.Task, error) {
	return kagent.Task{}, errors.New("no tasks here")
}
func (nopKagent) PausedTasks(context.Context, string, string, string) ([]kagent.Task, error) {
	return nil, nil
}
func (nopKagent) Send(context.Context, string, string, string, hitl.Message) error { return nil }
func (nopKagent) Watch(context.Context, string, string, string, string) error      { return nil }

type nopNotify struct{}

func (nopNotify) Notify(context.Context, []string, notify.Notice) {}

// fakeSessions starts a session for every task, in memory.
type fakeSessions struct {
	mu      sync.Mutex
	started []string
}

func (f *fakeSessions) Start(_ context.Context, _, _, agent string, msg hitl.Message) (kagent.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, agent)
	return kagent.Task{ID: "a2a-" + msg.MessageID, ContextID: "sess-" + msg.MessageID, State: hitl.StateWorking}, nil
}
func (f *fakeSessions) Task(_ context.Context, _, _, id string) (kagent.Task, error) {
	return kagent.Task{ID: id, State: hitl.StateWorking}, nil
}
func (f *fakeSessions) Cancel(context.Context, string, string, string, string) error { return nil }
func (f *fakeSessions) Watch(context.Context, string, string, string, string) error  { return nil }

// fakeRouting stands for the crew's linked repository: it keeps the rules
// that would be in its routing file once each proposal merged.
type fakeRouting struct {
	rules     map[string]ingest.Rule
	proposals []string
	none      bool
}

func (f *fakeRouting) ProposeWorkflowRule(_ context.Context, _ string, rule ingest.Rule, _ string) (integration.RuleProposal, error) {
	if f.none {
		return integration.RuleProposal{}, integration.ErrNoRepository
	}
	out := integration.RuleProposal{IntegrationID: "int_1", Project: "acme/shop"}
	if have, ok := f.rules[rule.Name]; ok && fmt.Sprint(have) == fmt.Sprint(rule) {
		return out, nil
	}
	f.rules[rule.Name] = rule
	f.proposals = append(f.proposals, "add "+rule.Name)
	out.Changed, out.URL = true, "https://gitlab.example/acme/shop/-/merge_requests/"+fmt.Sprint(len(f.proposals))
	return out, nil
}

func (f *fakeRouting) ProposeWorkflowRuleRemoval(_ context.Context, _, name, _ string) (integration.RuleProposal, error) {
	out := integration.RuleProposal{IntegrationID: "int_1", Project: "acme/shop"}
	if _, ok := f.rules[name]; !ok {
		return out, nil
	}
	delete(f.rules, name)
	f.proposals = append(f.proposals, "remove "+name)
	out.Changed, out.URL = true, "https://gitlab.example/acme/shop/-/merge_requests/"+fmt.Sprint(len(f.proposals))
	return out, nil
}

type env struct {
	svc       *Service
	store     *store.Store
	approvals *approval.Service
	conductor *ledger.Conductor
	sessions  *fakeSessions
	routing   *fakeRouting
	next      *ingest.FakeStarter
	crew      store.Crew
}

// In the crew: bob and dave maintain it, carol and alice are members.
// Mallory is not in it.
var (
	alice   = identity.Caller{ID: "alice"}
	bob     = identity.Caller{ID: "bob"}
	carol   = identity.Caller{ID: "carol"}
	dave    = identity.Caller{ID: "dave"}
	mallory = identity.Caller{ID: "mallory"}
)

type crewDirectory struct{ members map[string][]string }

func (c crewDirectory) Crew(_ context.Context, id string) (library.Crew, error) {
	if _, ok := c.members[id]; !ok {
		return library.Crew{}, library.ErrInvalid
	}
	return library.Crew{ID: id, Namespace: "crew-" + id}, nil
}
func (c crewDirectory) IsMember(_ context.Context, crew, person string) bool {
	return slices.Contains(c.members[crew], person)
}

func setup(t *testing.T) *env {
	t.Helper()
	db := testdb.New(t)
	ctx := context.Background()
	rec := &audit.Memory{}
	for _, id := range []string{"alice", "bob", "carol", "dave", "mallory"} {
		if err := db.UpsertPerson(ctx, store.Person{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	crew, err := db.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "bob"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint, AddedBy: "bob"},
		{Kind: store.CrewMemberPerson, Subject: "dave", Role: store.CrewRoleMaint, AddedBy: "bob"},
		{Kind: store.CrewMemberPerson, Subject: "carol", Role: store.CrewRoleMember, AddedBy: "bob"},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember, AddedBy: "bob"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetCrewToolGrants(ctx, crew.ID, "bob", []store.CrewToolGrant{{Server: "bigquery-mcp", Tool: "*"}, {Server: "gitlab-mcp", Tool: "*"}}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []store.Bot{
		{Name: "triage", DisplayName: "Triage", Autonomy: store.AutonomySuggest},
		{Name: "implementer", DisplayName: "Implementer", Autonomy: store.AutonomyDraft,
			ToolGrants: []store.ToolGrant{{Server: "gitlab-mcp", Tools: []string{"gitlab_create_branch"}}}},
		{Name: "mr-reviewer", DisplayName: "MR reviewer", Autonomy: store.AutonomySuggest},
		{Name: "analyst", DisplayName: "Analyst", Autonomy: store.AutonomySuggest,
			ToolGrants: []store.ToolGrant{{Server: "bigquery-mcp", Tools: []string{"bigquery_query"}}}},
	} {
		b.CrewID, b.Status, b.OwnerID, b.AgentRef, b.Goal, b.MemoryScope = crew.ID, store.BotActive, "bob", "crew-payments/"+b.Name, "Help the crew", "bot"
		if _, err := db.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	approvals := &approval.Service{Store: db, Policy: policy.Default("approvers"), Kagent: nopKagent{}, Audit: rec, Notify: nopNotify{}}
	bots := &bot.Service{Store: db, Audit: rec}
	lib := &library.Service{Store: db, Audit: rec, Crews: crewDirectory{map[string][]string{crew.ID: {"alice", "bob", "carol", "dave"}}},
		IsPlatform: func(g []string) bool { return slices.Contains(g, "platform") }, ForbiddenTool: bot.Forbidden}
	sessions := &fakeSessions{}
	conductor := &ledger.Conductor{Store: db, Sessions: sessions, Bots: bots, Audit: rec, CallbackURL: "http://hooks/hooks/a2a"}
	e := &env{store: db, approvals: approvals, conductor: conductor, sessions: sessions, crew: crew,
		routing: &fakeRouting{rules: map[string]ingest.Rule{}}, next: &ingest.FakeStarter{}}
	e.svc = &Service{Store: db, Checker: lib, Approvals: approvals, Bots: bots, Goals: conductor, Routing: e.routing, Audit: rec, Next: e.next,
		IsPlatform: func(g []string) bool { return slices.Contains(g, "platform") },
		Role: func(ctx context.Context, person string, groups []string, crewID string) (string, error) {
			rows, err := db.MembershipsFor(ctx, person, groups)
			for _, m := range rows {
				if m.CrewID == crewID {
					return m.Role, err
				}
			}
			return "", err
		}}
	approvals.Appliers = map[policy.Kind]approval.Applier{policy.WorkflowPublish: e.svc}
	conductor.Reported = e.svc.Reported
	return e
}

func graph(nodes, edges string) []byte {
	return []byte(`{"description":"Fix bugs","nodes":[` + nodes + `],"edges":[` + edges + `]}`)
}

const (
	nSource = `{"id":"issues","kind":"source","label":"GitLab issues","trigger":{"source":"gitlab","events":["issue_opened"]},"match":{"label":"bug"}}`
	nRead   = `{"id":"read","kind":"connector_tool","label":"Read the issue","server":"gitlab-mcp","tool":"gitlab_get_issue"}`
	nTriage = `{"id":"triage","kind":"bot","label":"Triage","bot":"triage"}`
	nImpl   = `{"id":"implement","kind":"bot","label":"Implementer","bot":"implementer","instruction":"Fix it","autonomy":"draft"}`
	nReview = `{"id":"review","kind":"bot","label":"MR reviewer","bot":"mr-reviewer"}`
	nOut    = `{"id":"mr","kind":"output","label":"Draft MR","target":"draft_merge_request"}`
)

// bugWorkflow is the plan's example: GitLab issues labelled bug → Triage
// (which reads the issue) → Implementer → draft MR, with the reviewer
// sending work back.
var bugWorkflow = graph(strings.Join([]string{nSource, nRead, nTriage, nImpl, nReview, nOut}, ","),
	`{"from":"issues","to":"read"},{"from":"read","to":"triage"},{"from":"triage","to":"implement"},{"from":"implement","to":"review"},`+
		`{"from":"review","to":"implement","retry":2},{"from":"review","to":"mr"}`)

func (e *env) save(t *testing.T, c identity.Caller, name string, manifest []byte) Workflow {
	t.Helper()
	w, err := e.svc.SaveDraft(context.Background(), c, Save{CrewID: e.crew.ID, Name: name, Manifest: manifest})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// publish sends a workflow for review and has a maintainer approve it.
func (e *env) publish(t *testing.T, c identity.Caller, id string) Workflow {
	t.Helper()
	ctx := context.Background()
	w, err := e.svc.Publish(ctx, c, id)
	if err != nil {
		t.Fatal(err)
	}
	if w.Status != store.WorkflowInReview || w.ApprovalID == "" {
		t.Fatalf("after asking to publish: %s, approval %q", w.Status, w.ApprovalID)
	}
	if _, err := e.approvals.Decide(ctx, bob, approval.Decision{ApprovalID: w.ApprovalID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	w, err = e.svc.Get(ctx, c, id)
	if err != nil {
		t.Fatal(err)
	}
	if w.Status != store.WorkflowPublished {
		t.Fatalf("after approval: %s (%s)", w.Status, w.ReviewNote)
	}
	return w
}

// fleet is everything publishing may touch: each bot's grants, and the
// routing rules.
func (e *env) fleet(t *testing.T) string {
	t.Helper()
	bots, err := e.store.ListBots(context.Background(), store.BotFilter{CrewID: e.crew.ID}, store.Page{Size: 50})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, x := range bots {
		g, _ := json.Marshal(x.ToolGrants)
		fmt.Fprintf(&b, "%s %s %s %s\n", x.Name, x.Status, x.Autonomy, g)
	}
	names := make([]string, 0, len(e.routing.rules))
	for n := range e.routing.rules {
		names = append(names, n)
	}
	slices.Sort(names)
	fmt.Fprintf(&b, "rules %v\n", names)
	return b.String()
}

func (e *env) pending(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM approval WHERE kind = 'workflow_publish'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPublishThenUnpublishLeavesTheFleetAsItWas is the plan's test:
// publishing adds a routing rule and the grants the steps need;
// publishing twice changes nothing; unpublishing removes what publishing
// added and nothing else.
func TestPublishThenUnpublishLeavesTheFleetAsItWas(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	before := e.fleet(t)
	w := e.save(t, carol, "bug-fix", bugWorkflow)
	if w.Status != store.WorkflowDraft || e.fleet(t) != before {
		t.Fatalf("saving a draft changed something: %s", w.Status)
	}

	// Asking to publish opens one approval and changes nothing yet; asking
	// again does not open another.
	inReview, err := e.svc.Publish(ctx, carol, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := e.svc.Publish(ctx, carol, w.ID)
	if err != nil || again.ApprovalID != inReview.ApprovalID || e.pending(t) != 1 {
		t.Fatalf("asking twice: %v, approvals %d", err, e.pending(t))
	}
	if e.fleet(t) != before {
		t.Fatal("a workflow in review changed the fleet")
	}
	// The maker cannot approve their own workflow.
	if _, err := e.approvals.Decide(ctx, carol, approval.Decision{ApprovalID: inReview.ApprovalID, Approved: true}); err == nil {
		t.Fatal("the requester approved their own workflow")
	}
	if _, err := e.approvals.Decide(ctx, bob, approval.Decision{ApprovalID: inReview.ApprovalID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	pub, err := e.svc.Get(ctx, carol, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pub.Status != store.WorkflowPublished || pub.PublishedAt == nil {
		t.Fatalf("status %s: %s", pub.Status, pub.ReviewNote)
	}
	// Triage reads the issue, so it was granted that tool; nothing else was.
	if len(pub.Applied.Grants) != 1 || pub.Applied.Grants[0].Bot != "triage" || pub.Applied.Grants[0].Server != "gitlab-mcp" ||
		!slices.Equal(pub.Applied.Grants[0].Tools, []string{"gitlab_get_issue"}) || !pub.Applied.Grants[0].AddedServer {
		t.Fatalf("grants: %+v", pub.Applied.Grants)
	}
	triage, _ := e.store.FindBot(ctx, e.crew.ID, "triage")
	if len(triage.ToolGrants) != 1 || !slices.Equal(triage.ToolGrants[0].Tools, []string{"gitlab_get_issue"}) {
		t.Fatalf("triage grants: %+v", triage.ToolGrants)
	}
	// The rule is proposed in the crew's repository, to the first bot.
	r := pub.Applied.Route
	if r == nil || r.Target != RouteRepository || r.URL == "" || r.Rule.Name != "workflow-bug-fix" || r.Rule.Bot != "triage" || r.Rule.Crew != "payments" ||
		!slices.Equal(r.Rule.Match.Source, ingest.Values{"gitlab"}) || !slices.Equal(r.Rule.Match.Kind, ingest.Values{"issue"}) ||
		!slices.Equal(r.Rule.Match.Label, ingest.Values{"bug"}) || !strings.Contains(r.YAML, "name: workflow-bug-fix") {
		t.Fatalf("route: %+v", r)
	}
	if !slices.Equal(e.routing.proposals, []string{"add workflow-bug-fix"}) {
		t.Fatalf("proposals: %v", e.routing.proposals)
	}

	// Publishing twice changes nothing: no approval, grant or proposal.
	published := e.fleet(t)
	twice, err := e.svc.Publish(ctx, carol, w.ID)
	if err != nil || twice.Status != store.WorkflowPublished || e.pending(t) != 1 || e.fleet(t) != published || len(e.routing.proposals) != 1 {
		t.Fatalf("publishing twice: %v, %s, approvals %d, proposals %v", err, twice.Status, e.pending(t), e.routing.proposals)
	}
	// Nor does carrying out the same approval again.
	a, _ := e.store.GetApproval(ctx, pub.ApprovalID)
	if err := e.svc.ApplyApproved(ctx, a); err != nil || e.fleet(t) != published {
		t.Fatalf("applying twice: %v", err)
	}
	// A changed draft does not replace what runs without a new request.
	if _, err := e.svc.SaveDraft(ctx, alice, Save{ID: w.ID, Manifest: graph(nSource+","+nTriage, `{"from":"issues","to":"triage"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Publish(ctx, alice, w.ID); !errors.Is(err, ErrConflict) || e.fleet(t) != published {
		t.Fatalf("publishing a changed draft over a published workflow: %v", err)
	}

	// Another member cannot unpublish it; the maker and a maintainer can.
	if _, err := e.svc.Unpublish(ctx, alice, w.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("another member unpublished it: %v", err)
	}
	if _, err := e.svc.Unpublish(ctx, mallory, w.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an outsider: %v", err)
	}
	down, err := e.svc.Unpublish(ctx, dave, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if down.Status != store.WorkflowDraft || len(down.Published) != 0 || len(down.Applied.Grants) != 0 {
		t.Fatalf("after unpublishing: %s %+v", down.Status, down.Applied)
	}
	if got := e.fleet(t); got != before {
		t.Fatalf("the fleet is not as it was:\nbefore\n%s\nafter\n%s", before, got)
	}
	if !slices.Equal(e.routing.proposals, []string{"add workflow-bug-fix", "remove workflow-bug-fix"}) {
		t.Fatalf("proposals: %v", e.routing.proposals)
	}
	// Unpublishing twice changes nothing either.
	if _, err := e.svc.Unpublish(ctx, dave, w.ID); err != nil || len(e.routing.proposals) != 2 {
		t.Fatalf("unpublishing twice: %v %v", err, e.routing.proposals)
	}
	// A draft can be deleted; a published workflow cannot.
	if err := e.svc.Delete(ctx, carol, w.ID); err != nil {
		t.Fatal(err)
	}
}

// TestUnpublishKeepsWhatItDidNotAdd: a tool a bot already had, and a tool
// another published workflow needs, stay.
func TestUnpublishKeepsWhatItDidNotAdd(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	query := `{"id":"orders","kind":"data_query","label":"Orders","dataset":"sales.orders"}`
	analyst := `{"id":"analyse","kind":"bot","label":"Analyst","bot":"analyst"}`
	weekly := `{"id":"monday","kind":"source","label":"Every Monday","trigger":{"source":"schedule","schedule":"0 8 * * 1"}}`
	report := `{"id":"card","kind":"output","label":"Report","target":"report_card"}`
	digest := graph(strings.Join([]string{weekly, query, analyst, report}, ","),
		`{"from":"monday","to":"orders"},{"from":"orders","to":"analyse"},{"from":"analyse","to":"card"}`)
	before := e.fleet(t)
	a := e.publish(t, carol, e.save(t, carol, "orders-digest", digest).ID)
	// The analyst already had the query tool: nothing was granted, and a
	// schedule needs no routing rule.
	if len(a.Applied.Grants) != 0 || a.Applied.Route != nil || e.fleet(t) != before {
		t.Fatalf("applied: %+v", a.Applied)
	}
	// Two workflows that both give Triage the same tool.
	first := e.publish(t, carol, e.save(t, carol, "bug-fix", bugWorkflow).ID)
	both := e.fleet(t)
	second := e.publish(t, carol, e.save(t, carol, "bug-fix-two", bugWorkflow).ID)
	if len(first.Applied.Grants) != 1 || len(second.Applied.Grants) != 0 {
		t.Fatalf("grants: %+v then %+v", first.Applied.Grants, second.Applied.Grants)
	}
	// Unpublishing the one that added the tool leaves it for the other,
	// which takes over the record of it.
	if _, err := e.svc.Unpublish(ctx, carol, first.ID); err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(both, "rules [workflow-bug-fix]", "rules [workflow-bug-fix-two]") != e.fleet(t) {
		t.Fatalf("unpublishing the first took a tool the second uses:\n%s", e.fleet(t))
	}
	if heir, _ := e.svc.Get(ctx, carol, second.ID); len(heir.Applied.Grants) != 1 || heir.Applied.Grants[0].Bot != "triage" {
		t.Fatalf("the second did not take over the grant: %+v", heir.Applied.Grants)
	}
	if _, err := e.svc.Unpublish(ctx, carol, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Unpublish(ctx, carol, second.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.fleet(t); got != before {
		t.Fatalf("the fleet is not as it was:\nbefore\n%s\nafter\n%s", before, got)
	}
}

func TestPublishRefusals(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	// A workflow with errors is not sent for review.
	bad := e.save(t, carol, "broken", graph(nSource+`,{"id":"ghost","kind":"bot","label":"Ghost","bot":"ghost"}`, `{"from":"issues","to":"ghost"}`))
	if _, err := e.svc.Publish(ctx, carol, bad.ID); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no bot called") || e.pending(t) != 0 {
		t.Fatalf("publishing a broken workflow: %v", err)
	}
	// Outsiders see nothing.
	if _, err := e.svc.Get(ctx, mallory, bad.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("outsider get: %v", err)
	}
	if _, err := e.svc.SaveDraft(ctx, mallory, Save{CrewID: e.crew.ID, Name: "mine", Manifest: bugWorkflow}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("outsider save: %v", err)
	}
	if _, err := e.svc.SaveDraft(ctx, carol, Save{CrewID: e.crew.ID, Name: "Bad Name", Manifest: bugWorkflow}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad name: %v", err)
	}
	if _, err := e.svc.SaveDraft(ctx, carol, Save{CrewID: e.crew.ID, Name: "broken", Manifest: bugWorkflow}); !errors.Is(err, ErrConflict) {
		t.Fatalf("same name twice: %v", err)
	}
	// Two people saving over each other: the second is told.
	if _, err := e.svc.SaveDraft(ctx, alice, Save{ID: bad.ID, Version: bad.Version, Manifest: bugWorkflow}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SaveDraft(ctx, carol, Save{ID: bad.ID, Version: bad.Version, Manifest: bugWorkflow}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale save: %v", err)
	}

	// A refused request returns to a draft with the reason, and nothing changed.
	before := e.fleet(t)
	w, err := e.svc.Publish(ctx, carol, bad.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.approvals.Decide(ctx, bob, approval.Decision{ApprovalID: w.ApprovalID, Approved: false, Reason: "Triage should not read every issue."}); err != nil {
		t.Fatal(err)
	}
	w, err = e.svc.Get(ctx, carol, bad.ID)
	if err != nil || w.Status != store.WorkflowDraft || !strings.Contains(w.ReviewNote, "should not read every issue") || e.fleet(t) != before {
		t.Fatalf("after a refusal: %v %s %q", err, w.Status, w.ReviewNote)
	}
	// A request withdrawn before it is decided is not published when the
	// approval comes later.
	w, err = e.svc.Publish(ctx, carol, bad.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Unpublish(ctx, carol, bad.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.approvals.Decide(ctx, bob, approval.Decision{ApprovalID: w.ApprovalID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.svc.Get(ctx, carol, bad.ID); got.Status != store.WorkflowDraft || e.fleet(t) != before {
		t.Fatalf("a withdrawn request was published: %s", got.Status)
	}
}

// TestReversingTheApprovalUnpublishes: a maintainer reversing the
// approval takes the workflow down like unpublishing does.
func TestReversingTheApprovalUnpublishes(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	before := e.fleet(t)
	w := e.publish(t, carol, e.save(t, carol, "bug-fix", bugWorkflow).ID)
	a, err := e.store.GetApproval(ctx, w.ApprovalID)
	if err != nil {
		t.Fatal(err)
	}
	a.Reversal = &store.Reversal{ByID: "dave", Reason: "Too broad."}
	if err := e.svc.ReverseApproved(ctx, a); err != nil {
		t.Fatal(err)
	}
	got, _ := e.svc.Get(ctx, carol, w.ID)
	if got.Status != store.WorkflowDraft || !strings.Contains(got.ReviewNote, "Too broad.") || e.fleet(t) != before {
		t.Fatalf("after a reversal: %s %q\n%s", got.Status, got.ReviewNote, e.fleet(t))
	}
}

// TestNoRepositoryKeepsTheRuleForTheCentralRules: without a linked
// repository the workflow still publishes, with the rule to add by hand.
func TestNoRepositoryKeepsTheRuleForTheCentralRules(t *testing.T) {
	e := setup(t)
	e.routing.none = true
	w := e.publish(t, carol, e.save(t, carol, "bug-fix", bugWorkflow).ID)
	r := w.Applied.Route
	if r == nil || r.Target != RouteCentral || r.URL != "" || !strings.Contains(r.YAML, "crew: payments") || !strings.Contains(r.YAML, "bot: triage") {
		t.Fatalf("route: %+v", r)
	}
}

func (e *env) tasks(t *testing.T, goalID string) map[string]store.WorkTask {
	t.Helper()
	list, err := e.store.ListTasks(context.Background(), goalID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.WorkTask{}
	for _, x := range list {
		out[x.Assignee] = x
	}
	return out
}

func (e *env) report(t *testing.T, task store.WorkTask, r ledger.Report) {
	t.Helper()
	r.TaskID = task.ID
	if _, err := e.conductor.Report(context.Background(), ledger.Actor{ID: "agent:" + task.Assignee, SessionID: task.SessionID}, r); err != nil {
		t.Fatal(err)
	}
}

// TestRunFollowsTheEdges: a run is a goal whose tasks follow the edges. A
// step nobody approves is done when its bot says so; the reviewer's
// verdict passes or sends back the step it checks.
func TestRunFollowsTheEdges(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	w := e.publish(t, carol, e.save(t, carol, "bug-fix", bugWorkflow).ID)
	if _, err := e.svc.Run(ctx, mallory, w.ID, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an outsider ran it: %v", err)
	}
	run, err := e.svc.Run(ctx, alice, w.ID, "Checkout fails for carts over 99 items")
	if err != nil {
		t.Fatal(err)
	}
	if run.Goal.CrewID != e.crew.ID || run.Goal.RequesterID != "alice" || len(run.Tasks) != 3 || run.Trigger != store.WorkflowRunManual {
		t.Fatalf("run: %+v", run.Goal)
	}
	if run.Nodes.Carrier["read"] != "triage" || run.Nodes.Carrier["mr"] != "review" || len(run.Nodes.Tasks) != 3 {
		t.Fatalf("nodes: %+v", run.Nodes)
	}
	ts := e.tasks(t, run.GoalID)
	triage, impl, review := ts["triage"], ts["implementer"], ts["mr-reviewer"]
	if triage.Status != store.TaskRunning || impl.Status != store.TaskPending || review.Status != store.TaskPending {
		t.Fatalf("at the start: %s %s %s", triage.Status, impl.Status, review.Status)
	}
	if !slices.Equal(impl.DependsOn, []string{triage.ID}) || review.VerifiesTaskID != impl.ID || impl.VerificationKind != store.VerifyReviewer ||
		impl.MaxAttempts != 3 || impl.Deliverable != store.DeliverableChange {
		t.Fatalf("implement: %+v\nreview: %+v", impl, review)
	}
	if !strings.Contains(triage.Instructions, "gitlab_get_issue") || !strings.Contains(triage.Instructions, "Checkout fails") ||
		!strings.Contains(impl.Instructions, "Fix it") || !strings.Contains(impl.Instructions, "draft level") {
		t.Fatalf("instructions:\n%s\n---\n%s", triage.Instructions, impl.Instructions)
	}
	// Triage finishes: nobody approves it, so the implementer starts.
	e.report(t, triage, ledger.Report{Outcome: "done", Summary: "It is a bug in the cart total."})
	ts = e.tasks(t, run.GoalID)
	if ts["triage"].Status != store.TaskDone || ts["implementer"].Status != store.TaskRunning {
		t.Fatalf("after triage: %s %s", ts["triage"].Status, ts["implementer"].Status)
	}
	// The implementer finishes and waits for the reviewer, who sends it back.
	e.report(t, ts["implementer"], ledger.Report{Outcome: "done", Summary: "Opened a draft merge request."})
	ts = e.tasks(t, run.GoalID)
	if ts["implementer"].Status != store.TaskAwaitingVerification || ts["mr-reviewer"].Status != store.TaskRunning {
		t.Fatalf("after implementing: %s %s", ts["implementer"].Status, ts["mr-reviewer"].Status)
	}
	e.report(t, ts["mr-reviewer"], ledger.Report{Outcome: "done", Summary: "Not yet.", Verdict: &ledger.Verdict{Passed: false, Summary: "No test.", MustFix: []string{"Add a test"}}})
	ts = e.tasks(t, run.GoalID)
	if ts["implementer"].Status != store.TaskRunning || ts["implementer"].Attempts != 2 {
		t.Fatalf("after being sent back: %s, attempt %d", ts["implementer"].Status, ts["implementer"].Attempts)
	}
	e.report(t, ts["implementer"], ledger.Report{Outcome: "done", Summary: "Added the test."})
	ts = e.tasks(t, run.GoalID)
	e.report(t, ts["mr-reviewer"], ledger.Report{Outcome: "done", Summary: "Good.", Verdict: &ledger.Verdict{Passed: true, Summary: "Tested."}})
	ts = e.tasks(t, run.GoalID)
	g, _ := e.store.GetGoal(ctx, run.GoalID)
	if ts["implementer"].Status != store.TaskDone || ts["mr-reviewer"].Status != store.TaskDone || g.Status != store.GoalDone {
		t.Fatalf("at the end: %s %s, goal %s", ts["implementer"].Status, ts["mr-reviewer"].Status, g.Status)
	}
	runs, err := e.svc.Runs(ctx, carol, w.ID, 0)
	if err != nil || len(runs) != 1 || runs[0].GoalID != run.GoalID {
		t.Fatalf("runs: %v %d", err, len(runs))
	}
	// An unpublished workflow does not run.
	if _, err := e.svc.Unpublish(ctx, carol, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Run(ctx, alice, w.ID, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("running an unpublished workflow: %v", err)
	}
}

// TestPersonApprovalWaitsForThePerson: a step followed by a person
// approval waits for a maintainer, who can send it back with a note.
func TestPersonApprovalWaitsForThePerson(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	manual := `{"id":"start","kind":"source","label":"Started by hand","trigger":{"source":"manual"}}`
	gate := `{"id":"ok","kind":"person_approval","label":"Maintainer approves"}`
	flow := graph(strings.Join([]string{manual, nTriage, gate, nImpl}, ","),
		`{"from":"start","to":"triage"},{"from":"triage","to":"ok"},{"from":"ok","to":"implement"},{"from":"ok","to":"triage","retry":1}`)
	w := e.publish(t, carol, e.save(t, carol, "gated", flow).ID)
	if w.Applied.Route != nil {
		t.Fatalf("a workflow started by hand has no routing rule: %+v", w.Applied.Route)
	}
	run, err := e.svc.Run(ctx, alice, w.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	ts := e.tasks(t, run.GoalID)
	e.report(t, ts["triage"], ledger.Report{Outcome: "done", Summary: "Looks like a bug."})
	ts = e.tasks(t, run.GoalID)
	if ts["triage"].Status != store.TaskAwaitingVerification || ts["implementer"].Status != store.TaskPending {
		t.Fatalf("before the approval: %s %s", ts["triage"].Status, ts["implementer"].Status)
	}
	// A member is not the approver; a maintainer is.
	if _, err := e.svc.SignOff(ctx, carol, run.GoalID, "ok", true, ""); !errors.Is(err, ErrPermission) {
		t.Fatalf("a member approved: %v", err)
	}
	if _, err := e.svc.SignOff(ctx, bob, run.GoalID, "ok", false, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("sending back without a note: %v", err)
	}
	if _, err := e.svc.SignOff(ctx, bob, run.GoalID, "ok", false, "Say which release it broke in."); err != nil {
		t.Fatal(err)
	}
	ts = e.tasks(t, run.GoalID)
	if ts["triage"].Status != store.TaskRunning || ts["triage"].Attempts != 2 {
		t.Fatalf("after being sent back: %s, attempt %d", ts["triage"].Status, ts["triage"].Attempts)
	}
	e.report(t, ts["triage"], ledger.Report{Outcome: "done", Summary: "Broke in 4.2."})
	if _, err := e.svc.SignOff(ctx, dave, run.GoalID, "triage", true, ""); err != nil {
		t.Fatal(err)
	}
	ts = e.tasks(t, run.GoalID)
	if ts["triage"].Status != store.TaskDone || ts["implementer"].Status != store.TaskRunning {
		t.Fatalf("after the approval: %s %s", ts["triage"].Status, ts["implementer"].Status)
	}
}

// TestRoutedWorkStartsARun: work a rule sends to a published workflow
// starts one run for the item; anything else goes to the bot.
func TestRoutedWorkStartsARun(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	w := e.publish(t, carol, e.save(t, carol, "bug-fix", bugWorkflow).ID)
	item := ingest.WorkItem{Source: "gitlab", Kind: "issue", ExternalID: "acme/shop#12", Title: "Cart total is wrong", Body: "Steps to reproduce…"}
	req := ingest.StartRequest{WorkItemID: "wi_12", Item: item, Bot: "triage", Crew: e.crew.ID, Rule: "workflow-bug-fix"}
	res, err := e.svc.StartWork(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	runs, _ := e.svc.Runs(ctx, carol, w.ID, 0)
	if len(runs) != 1 || runs[0].Trigger != store.WorkflowRunWorkItem || runs[0].Goal.SourceWorkItemID != "wi_12" ||
		runs[0].Goal.RequesterID != "carol" || runs[0].Goal.Title != "bug-fix: Cart total is wrong" {
		t.Fatalf("runs: %+v", runs)
	}
	triage := e.tasks(t, runs[0].GoalID)["triage"]
	if res.SessionID == "" || res.SessionID != triage.SessionID || !strings.Contains(triage.Instructions, "acme/shop#12") {
		t.Fatalf("start result %+v, triage session %q", res, triage.SessionID)
	}
	// The same item delivered again does not start a second run.
	if _, err := e.svc.StartWork(ctx, req); err != nil {
		t.Fatal(err)
	}
	if runs, _ = e.svc.Runs(ctx, carol, w.ID, 0); len(runs) != 1 || len(e.next.Calls) != 0 {
		t.Fatalf("redelivery: %d runs, %d bot starts", len(runs), len(e.next.Calls))
	}
	// Other rules, and this rule once the workflow is unpublished, start the bot.
	other := req
	other.WorkItemID, other.Rule = "wi_13", "bugs-to-triage"
	if _, err := e.svc.StartWork(ctx, other); err != nil || len(e.next.Calls) != 1 {
		t.Fatalf("another rule: %v, %d", err, len(e.next.Calls))
	}
	if _, err := e.svc.Unpublish(ctx, carol, w.ID); err != nil {
		t.Fatal(err)
	}
	late := req
	late.WorkItemID = "wi_14"
	if _, err := e.svc.StartWork(ctx, late); err != nil || len(e.next.Calls) != 2 {
		t.Fatalf("after unpublishing: %v, %d", err, len(e.next.Calls))
	}
}

// TestScheduleStartsOneRunForEachTick: a schedule source starts a run when
// its time comes, once, however often the scheduler looks.
func TestScheduleStartsOneRunForEachTick(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	hourly := `{"id":"hourly","kind":"source","label":"Every hour","trigger":{"source":"schedule","schedule":"0 * * * *"}}`
	w := e.publish(t, carol, e.save(t, carol, "hourly-triage", graph(hourly+","+nTriage, `{"from":"hourly","to":"triage"}`)).ID)
	now := time.Now().UTC()
	e.svc.now = func() time.Time { return now }
	sched := &Scheduler{Service: e.svc}
	sched.Round(ctx)
	if runs, _ := e.svc.Runs(ctx, carol, w.ID, 0); len(runs) != 0 {
		t.Fatalf("ran before its time: %d", len(runs))
	}
	// Three hours pass with nobody looking: one run, for the latest tick.
	now = now.Add(3 * time.Hour)
	sched.Round(ctx)
	sched.Round(ctx)
	runs, _ := e.svc.Runs(ctx, carol, w.ID, 0)
	if len(runs) != 1 || runs[0].Trigger != store.WorkflowRunSchedule || runs[0].Goal.RequesterID != "carol" {
		t.Fatalf("runs after three hours: %+v", runs)
	}
	want := now.Truncate(time.Hour).Format(time.RFC3339)
	if runs[0].TriggerRef != want {
		t.Fatalf("tick %s, want %s", runs[0].TriggerRef, want)
	}
	now = now.Add(time.Hour)
	sched.Round(ctx)
	if runs, _ = e.svc.Runs(ctx, carol, w.ID, 0); len(runs) != 2 {
		t.Fatalf("runs after another hour: %d", len(runs))
	}
}

// TestStopRetryAndSpend: a run's steps show what they have spent over all
// their attempts, and the person the run is for or a maintainer can stop a
// step and retry it. Other members can look, not act.
func TestStopRetryAndSpend(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	w := e.publish(t, carol, e.save(t, carol, "bug-fix", bugWorkflow).ID)
	run, err := e.svc.Run(ctx, alice, w.ID, "Checkout fails")
	if err != nil {
		t.Fatal(err)
	}
	triage := e.tasks(t, run.GoalID)["triage"]
	if triage.SessionID == "" {
		t.Fatal("triage did not start")
	}
	spend := func(session string, micros int64) {
		t.Helper()
		if err := e.store.RecordUsage(ctx, store.UsageRecord{PersonID: "alice", SessionID: session, CrewID: e.crew.ID, Model: "m", CostMicros: micros, RequestID: session + fmt.Sprint(micros)}); err != nil {
			t.Fatal(err)
		}
	}
	spend(triage.SessionID, 1200)

	if _, err := e.svc.Stop(ctx, mallory, run.GoalID, "triage", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an outsider stopped a step: %v", err)
	}
	if _, err := e.svc.Stop(ctx, carol, run.GoalID, "triage", ""); !errors.Is(err, ErrPermission) {
		t.Fatalf("a member the run is not for stopped a step: %v", err)
	}
	seen, _, err := e.svc.RunOf(ctx, carol, run.GoalID)
	if err != nil || seen.MayControl || seen.Spend[triage.ID] != 1200 {
		t.Fatalf("a member looks: %v control=%v spend=%v", err, seen.MayControl, seen.Spend)
	}
	if _, err := e.svc.Stop(ctx, bob, run.GoalID, "issues", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("stopped a node that is not a step: %v", err)
	}
	if _, err := e.svc.Retry(ctx, bob, run.GoalID, "triage"); !errors.Is(err, ledger.ErrInvalid) {
		t.Fatalf("retried a running step: %v", err)
	}

	// A maintainer stops it; the steps after it do not start.
	stopped, err := e.svc.Stop(ctx, bob, run.GoalID, "triage", "Wrong issue")
	if err != nil {
		t.Fatal(err)
	}
	ts := e.tasks(t, run.GoalID)
	if ts["triage"].Status != store.TaskCancelled || ts["triage"].LastError != "Wrong issue" || ts["implementer"].Status != store.TaskCancelled || !stopped.MayControl {
		t.Fatalf("after stop: %s %q, implementer %s", ts["triage"].Status, ts["triage"].LastError, ts["implementer"].Status)
	}

	// The person it is for retries it: a new session, and the spend of
	// both attempts counts.
	if _, err := e.svc.Retry(ctx, alice, run.GoalID, "triage"); err != nil {
		t.Fatal(err)
	}
	ts = e.tasks(t, run.GoalID)
	again := ts["triage"]
	if ts["implementer"].Status != store.TaskPending || ts["mr-reviewer"].Status != store.TaskPending {
		t.Fatalf("the steps after it must wait again: %s %s", ts["implementer"].Status, ts["mr-reviewer"].Status)
	}
	if again.Status != store.TaskRunning || again.SessionID == "" || again.SessionID == triage.SessionID {
		t.Fatalf("after retry: %s in %q (was %q)", again.Status, again.SessionID, triage.SessionID)
	}
	spend(again.SessionID, 300)
	seen, _, err = e.svc.RunOf(ctx, alice, run.GoalID)
	if err != nil || seen.Spend[triage.ID] != 1500 || !seen.MayControl {
		t.Fatalf("spend over both attempts: %v %v", err, seen.Spend)
	}
}
