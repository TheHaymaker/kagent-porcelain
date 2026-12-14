package api

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestGoalGraph(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	srv.Crews = &crew.Service{Store: s, Audit: srv.Audit, Org: srv.Policy, Kagent: srv.Kagent}
	_ = s.UpsertPerson(ctx, store.Person{ID: "alice", DisplayName: "Alice Smith", Groups: []string{"requesters"}})
	_ = s.UpsertPerson(ctx, store.Person{ID: "dana", DisplayName: "Dana Jones"})
	cr, err := s.CreateCrew(ctx, store.Crew{Slug: "clinic", Name: "Clinic", Namespace: "crew-clinic", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []store.Bot{
		{Name: "analyst", DisplayName: "Analyst", ToolGrants: []store.ToolGrant{
			{Server: "workbench-api", Tools: []string{"bot_milestone"}}, {Server: "bigquery-mcp", Tools: []string{"bigquery_query"}}}},
		{Name: maintainerBot, DisplayName: "Dependency maintainer", Schedules: []store.BotSchedule{
			{Name: "weekly", Cron: "17 6 * * 1", TimeZone: "Europe/London", Prompt: "Weekly dependency run."}}},
	} {
		b.CrewID, b.AgentRef, b.Status, b.OwnerID = cr.ID, "crew-clinic/"+b.Name, store.BotActive, "pat"
		if _, err := s.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	maintainer, err := s.FindBot(ctx, cr.ID, maintainerBot)
	if err != nil {
		t.Fatal(err)
	}
	ended := time.Now().Add(-time.Hour)
	if _, _, err := s.UpsertScheduleRun(ctx, store.BotRun{BotID: maintainer.ID, TriggerRef: "weekly-1", Summary: "2 apps reported", SessionID: "sess-weekly",
		StartedAt: ended.Add(-time.Minute), FinishedAt: &ended, Outcome: store.RunSucceeded}); err != nil {
		t.Fatal(err)
	}

	// The Library MCP server the connector runs from: 1.2.0 asked for
	// first, then 1.4.0, whose merge request is open.
	entry, err := s.CreateLibraryEntry(ctx, store.LibraryEntry{Kind: "mcp_server", Name: "bigquery-mcp", Scope: "organisation", OwnerID: "pat", AuthorID: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	for i, semver := range []string{"1.2.0", "1.4.0"} {
		v, err := s.CreateLibraryVersion(ctx, store.LibraryVersion{EntryID: entry.ID, Semver: semver, AuthorID: "pat"})
		if err != nil {
			t.Fatal(err)
		}
		in, err := s.CreateLibraryInstall(ctx, store.LibraryInstall{VersionID: v.ID, EntryID: entry.ID, CrewID: cr.ID, Namespace: cr.Namespace,
			RequestedByID: "alice", MergeRequestURL: "https://gitlab.example/mr/" + semver, Status: store.InstallOpened})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, err := s.SetLibraryInstallStatus(ctx, in.ID, store.InstallMerged); err != nil {
				t.Fatal(err)
			}
			time.Sleep(5 * time.Millisecond) // installs are listed newest first
		}
	}
	// A skill installed in the crew is not a connector's package.
	skill, _ := s.CreateLibraryEntry(ctx, store.LibraryEntry{Kind: "skill", Name: "tidy", Scope: "organisation", OwnerID: "pat", AuthorID: "pat"})
	sv, _ := s.CreateLibraryVersion(ctx, store.LibraryVersion{EntryID: skill.ID, Semver: "1.0.0", AuthorID: "pat"})
	if _, err := s.CreateLibraryInstall(ctx, store.LibraryInstall{VersionID: sv.ID, EntryID: skill.ID, CrewID: cr.ID, RequestedByID: "alice", MergeRequestURL: "https://gitlab.example/mr/skill", Status: store.InstallOpened}); err != nil {
		t.Fatal(err)
	}

	// A goal with two deliverables and a gate: the report waits for the
	// app and is finished by Alice's sign-off.
	goal, err := s.CreateGoal(ctx, store.WorkGoal{Title: "Fill tomorrow's gaps", CrewID: cr.ID, RequesterID: "alice", CreatedBy: "alice"}, []store.WorkTask{
		{ID: "t_plan", Title: "Plan", AssigneeKind: store.AssigneeBot, Assignee: "analyst", Status: store.TaskDone, VerificationKind: store.VerifyReviewer},
		{ID: "t_app", Title: "Tomorrow's gaps", AssigneeKind: store.AssigneeAgent, Assignee: "workbench/builder", Status: store.TaskRunning,
			VerificationKind: store.VerifyVerifier, Deliverable: store.DeliverableApp, DependsOn: []string{"t_plan"}},
		{ID: "t_report", Title: "No-shows by office", AssigneeKind: store.AssigneeBot, Assignee: "analyst", Status: store.TaskPending,
			VerificationKind: store.VerifyNone, Deliverable: store.DeliverableReport, DependsOn: []string{"t_app"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask(ctx, "t_app", nil, func(t *store.WorkTask) error { t.SessionID = "sess-app"; return nil }); err != nil {
		t.Fatal(err)
	}
	// The app's session asked to deploy, and said what it reads.
	apr, _, err := s.CreateApproval(ctx, store.Approval{Fingerprint: "fp-1", SessionID: "sess-app", TaskID: "a2a-1", Agent: "workbench/builder",
		RequesterID: "alice", Kind: policy.ProductionDeploy, ApproverIDs: []string{"dana"},
		Review: store.Review{CrewID: cr.ID, Status: store.ReviewEscalated, Facts: policy.ReviewFacts{Declared: true, DataSources: []string{"appointments_v2"}}}})
	if err != nil {
		t.Fatal(err)
	}

	graph := func() (map[string]*wb.GoalNode, map[string]*wb.GoalEdge, *wb.GetGoalGraphResponse) {
		t.Helper()
		r, err := srv.GetGoalGraph(ctx, &wb.GetGoalGraphRequest{GoalId: goal.ID})
		if err != nil {
			t.Fatal(err)
		}
		nodes, edges := map[string]*wb.GoalNode{}, map[string]*wb.GoalEdge{}
		for _, n := range r.GetNodes() {
			nodes[n.Id] = n
		}
		for _, e := range r.GetEdges() {
			if nodes[e.From] == nil || nodes[e.To] == nil {
				t.Fatalf("edge %s has an end not in the graph", e.Id)
			}
			edges[e.Id] = e
		}
		return nodes, edges, r
	}

	*as = identity.Caller{ID: "mallory"}
	if _, err := srv.GetGoalGraph(ctx, &wb.GetGoalGraphRequest{GoalId: goal.ID}); code(err) != codes.NotFound {
		t.Fatalf("a stranger must not see the goal's graph: %v", err)
	}
	if _, err := srv.GetGoalGraph(ctx, &wb.GetGoalGraphRequest{GoalId: "goal_missing"}); code(err) != codes.NotFound {
		t.Fatalf("a goal that does not exist: %v", err)
	}

	*as = identity.Caller{ID: "alice"}
	nodes, edges, r := graph()
	if r.Goal.GetTitle() != goal.Title || r.CrewName != "Clinic" {
		t.Fatalf("goal and crew: %+v", r)
	}
	const app, report, signOff, deploy = "deliverable:t_app", "deliverable:t_report", "gate:signoff:t_report", "gate:approval:t_app:production_deploy"
	if len(nodes) != 7 {
		t.Fatalf("two deliverables, two gates, a data source, a connector and its package: %v", r.GetNodes())
	}
	if n := nodes[app]; n == nil || n.Kind != wb.GoalNodeKind_GOAL_NODE_KIND_DELIVERABLE || n.Deliverable != wb.DeliverableKind_DELIVERABLE_KIND_APP ||
		n.State != wb.GoalNodeState_GOAL_NODE_STATE_RUNNING || n.Status != "Running" || n.Blocked || n.SessionId != "sess-app" || n.Detail != "builder, checked by the Verifier" {
		t.Fatalf("app: %+v", n)
	}
	if n := nodes[report]; n == nil || n.Deliverable != wb.DeliverableKind_DELIVERABLE_KIND_REPORT || n.State != wb.GoalNodeState_GOAL_NODE_STATE_WAITING ||
		n.Blocked || n.Detail != "Analyst, signed off by Alice Smith" {
		t.Fatalf("report: %+v", n)
	}
	if n := nodes[signOff]; n == nil || n.Kind != wb.GoalNodeKind_GOAL_NODE_KIND_GATE || n.State != wb.GoalNodeState_GOAL_NODE_STATE_WAITING || n.Blocked ||
		n.Label != "Sign-off: No-shows by office" {
		t.Fatalf("sign-off before the report is in: %+v", n)
	}
	if n := nodes[deploy]; n == nil || n.State != wb.GoalNodeState_GOAL_NODE_STATE_WAITING_FOR_PERSON || !n.Blocked || n.Status != "Waiting for Dana Jones" ||
		n.Label != "Approval: production deploy" || n.RefId != apr.ID {
		t.Fatalf("pending approval: %+v", n)
	}
	if n := nodes["data:appointments_v2"]; n == nil || n.Kind != wb.GoalNodeKind_GOAL_NODE_KIND_DATA_SOURCE || n.Status != "Waiting for approval" {
		t.Fatalf("data source: %+v", n)
	}
	if n := nodes["tool:bigquery-mcp"]; n == nil || n.Kind != wb.GoalNodeKind_GOAL_NODE_KIND_CONNECTOR || n.Detail != "May be used by Tomorrow's gaps and No-shows by office" {
		t.Fatalf("connector: %+v", n)
	}
	if nodes["tool:workbench-api"] != nil {
		t.Fatal("Workbench's own API is not a connector")
	}
	pkg := nodes["package:"+entry.ID]
	if pkg == nil || pkg.Kind != wb.GoalNodeKind_GOAL_NODE_KIND_PACKAGE || pkg.Detail != "1.2.0 → 1.4.0" || pkg.Status != "In a merge request" ||
		pkg.Url != "https://gitlab.example/mr/1.4.0" {
		t.Fatalf("package: %+v", pkg)
	}
	want := map[string][2]bool{ // optional, blocked
		app + "->" + report:                 {false, false},
		report + "->" + signOff:             {false, false},
		app + "->" + deploy:                 {false, true},
		"data:appointments_v2->" + app:      {false, false},
		"tool:bigquery-mcp->" + app:         {true, false}, // the plan before it is the Analyst's
		"tool:bigquery-mcp->" + report:      {true, false},
		pkg.Id + "->" + "tool:bigquery-mcp": {false, false},
	}
	if len(edges) != len(want) {
		t.Fatalf("edges: %v", r.GetEdges())
	}
	for id, w := range want {
		if e := edges[id]; e == nil || e.Optional != w[0] || e.Blocked != w[1] {
			t.Fatalf("edge %s: %+v", id, e)
		}
	}
	if e := edges["tool:bigquery-mcp->"+report]; e.Label != "Analyst" {
		t.Fatalf("a grant names its bots: %+v", e)
	}
	m := r.Maintainer
	if m == nil || m.Name != "Dependency maintainer" || m.Schedule != "weekly" || m.Cron != "17 6 * * 1" || m.Autonomy != "suggest" || m.BotId != maintainer.ID {
		t.Fatalf("maintainer: %+v", m)
	}
	london, _ := time.LoadLocation("Europe/London")
	if next := m.NextRun.AsTime().In(london); !next.After(time.Now()) || next.Weekday() != time.Monday || next.Hour() != 6 || next.Minute() != 17 {
		t.Fatalf("next run is the coming Monday at 06:17 in London: %v", next)
	}
	if m.LastRun == nil || m.LastRun.Outcome != store.RunSucceeded || m.LastRun.Summary != "2 apps reported" || m.LastRun.FinishedAt == nil {
		t.Fatalf("last run: %+v", m.LastRun)
	}

	// Dana approves; the app is checked and done; the report is in and
	// waits for Alice.
	if _, err := s.Decide(ctx, apr.ID, "dana", true, nil, ""); err != nil {
		t.Fatal(err)
	}
	for id, status := range map[string]string{"t_app": store.TaskDone, "t_report": store.TaskAwaitingVerification} {
		if _, err := s.UpdateTask(ctx, id, nil, func(t *store.WorkTask) error { t.Status = status; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	nodes, edges, _ = graph()
	if n := nodes[deploy]; n.State != wb.GoalNodeState_GOAL_NODE_STATE_DONE || n.Blocked || n.Detail != "Approved by Dana Jones" {
		t.Fatalf("approved: %+v", n)
	}
	if n := nodes["data:appointments_v2"]; n.Status != "Approved" {
		t.Fatalf("data source once approved: %+v", n)
	}
	if n := nodes[signOff]; n.State != wb.GoalNodeState_GOAL_NODE_STATE_WAITING_FOR_PERSON || !n.Blocked || n.Status != "Waiting for Alice Smith" {
		t.Fatalf("sign-off awaited: %+v", n)
	}
	if !edges[report+"->"+signOff].Blocked || edges[app+"->"+deploy].Blocked || edges[app+"->"+report].Blocked {
		t.Fatalf("only the report holds up its sign-off: %v", edges)
	}

	// The requester of a crew's goal who is not in the crew sees the
	// deliverables and gates, not the crew's connectors, packages or bots.
	other, err := s.CreateGoal(ctx, store.WorkGoal{Title: "For Dana", CrewID: cr.ID, RequesterID: "dana", CreatedBy: "alice"}, []store.WorkTask{
		{ID: "t_other", Title: "A report", AssigneeKind: store.AssigneeBot, Assignee: "analyst", Status: store.TaskReady, Deliverable: store.DeliverableReport}})
	if err != nil {
		t.Fatal(err)
	}
	*as = identity.Caller{ID: "dana"}
	r, err = srv.GetGoalGraph(ctx, &wb.GetGoalGraphRequest{GoalId: other.ID})
	if err != nil || len(r.Nodes) != 2 || r.Maintainer != nil {
		t.Fatalf("an outsider's view: %v %+v", err, r)
	}

	// A goal with no deliverables has nothing to draw.
	*as = identity.Caller{ID: "alice"}
	empty, err := s.CreateGoal(ctx, store.WorkGoal{Title: "Tidy", RequesterID: "alice", CreatedBy: "alice"}, []store.WorkTask{{ID: "t_tidy", Title: "Tidy up", AssigneeKind: store.AssigneeAgent, Assignee: "workbench/builder"}})
	if err != nil {
		t.Fatal(err)
	}
	r, err = srv.GetGoalGraph(ctx, &wb.GetGoalGraphRequest{GoalId: empty.ID})
	if err != nil || len(r.Nodes) != 0 || len(r.Edges) != 0 || r.Maintainer != nil || r.CrewName != "" {
		t.Fatalf("empty: %v %+v", err, r)
	}
}
