package api

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const (
	// maintainerBot is the Dependency maintainer's name in every crew
	// that has one (agents/bots/seeds/dependency-maintainer.bot.yaml).
	maintainerBot = "dependency-maintainer"
	// workbenchServer is how every bot reaches Workbench itself. It is not
	// a connector to another system, so the goal graph leaves it out.
	workbenchServer = "workbench-api"
)

func deliverableNodeID(taskID string) string { return "deliverable:" + taskID }
func dataNodeID(name string) string          { return "data:" + name }
func packageNodeID(entryID string) string    { return "package:" + entryID }

// goalGraph builds a goal's dependency graph, keeping node and edge IDs
// unique.
type goalGraph struct {
	out   *wb.GetGoalGraphResponse
	nodes map[string]*wb.GoalNode
	edges map[string]*wb.GoalEdge
}

func (g *goalGraph) node(n *wb.GoalNode) *wb.GoalNode {
	if have := g.nodes[n.Id]; have != nil {
		return have
	}
	g.nodes[n.Id] = n
	g.out.Nodes = append(g.out.Nodes, n)
	return n
}

func (g *goalGraph) edge(from, to string, optional bool) *wb.GoalEdge {
	id := from + "->" + to
	if e := g.edges[id]; e != nil {
		return e
	}
	e := &wb.GoalEdge{Id: id, From: from, To: to, Optional: optional}
	g.edges[id] = e
	g.out.Edges = append(g.out.Edges, e)
	return e
}

// GetGoalGraph implements FleetGraphService (P6.6): what one goal's
// deliverables depend on. Deliverables and the edges between them come
// from the goal's tasks; gates from sign-offs and from the approvals the
// tasks' sessions asked for; data sources from what those approvals said
// they read; connectors from the tool grants of the bots on the tasks;
// packages from the crew's Library installs. Whoever may see the goal
// sees its deliverables, gates and data sources; the crew's connectors,
// packages and Dependency maintainer are for the crew's members and
// auditors.
func (s *Server) GetGoalGraph(ctx context.Context, req *wb.GetGoalGraphRequest) (*wb.GetGoalGraphResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	goal, err := s.visibleGoal(ctx, c, req.GetGoalId())
	if err != nil {
		return nil, err
	}
	tasks, err := s.Store.ListTasks(ctx, goal.ID)
	if err != nil {
		return nil, workStatus(err)
	}
	dg := ledger.Deliverables(tasks)

	// Every approval the goal's current sessions asked for, by task.
	approvals := map[string][]store.Approval{}
	ids := []string{goal.RequesterID}
	for _, d := range dg.Deliverables {
		for _, t := range dg.Members[d.ID] {
			if _, done := approvals[t.ID]; done || t.SessionID == "" {
				continue
			}
			list, err := s.Store.ListSessionApprovals(ctx, t.SessionID)
			if err != nil {
				return nil, toStatus(err)
			}
			list = slices.DeleteFunc(list, func(a store.Approval) bool { return a.State == store.ApprovalSuperseded })
			approvals[t.ID] = list
			ids = append(ids, approvalIDs(list)...)
		}
		for _, t := range dg.Members[d.ID] {
			for _, ch := range t.Verification.Checks {
				ids = append(ids, ch.RecordedBy)
			}
		}
	}
	who := s.people(ctx, ids...)
	g := &goalGraph{out: &wb.GetGoalGraphResponse{Goal: who.goal(goal)}, nodes: map[string]*wb.GoalNode{}, edges: map[string]*wb.GoalEdge{}}
	if goal.CrewID != "" {
		if cr, err := s.Store.GetCrew(ctx, goal.CrewID); err == nil {
			g.out.CrewName = cr.Name
		}
	}
	insider := goal.CrewID != "" && (s.crewMember(ctx, c, goal.CrewID) || s.has(c, authz.Auditor))
	bots := map[string]*store.Bot{}
	bot := func(name string) *store.Bot {
		if b, ok := bots[name]; ok {
			return b
		}
		var out *store.Bot
		if b, err := s.Store.FindBot(ctx, goal.CrewID, name); err == nil {
			out = &b
		}
		bots[name] = out
		return out
	}

	for _, d := range dg.Deliverables {
		g.node(s.deliverableNode(d, dg.Blocked[d.ID], who, goal, bot))
	}
	for _, d := range dg.Deliverables {
		to := deliverableNodeID(d.ID)
		for _, need := range dg.Needs[d.ID] {
			g.edge(deliverableNodeID(need), to, false)
		}
		for _, t := range dg.Members[d.ID] {
			// A task no agent checks is finished by a person.
			if t.VerificationKind == store.VerifyNone && t.VerifiesTaskID == "" {
				g.edge(to, g.node(signOffNode(t, who, goal)).Id, false)
			}
			for _, gate := range approvalGates(t, approvals[t.ID], who) {
				g.edge(to, g.node(gate).Id, false)
			}
			for _, a := range approvals[t.ID] {
				for _, src := range a.Review.Facts.DataSources {
					n := g.node(&wb.GoalNode{Id: dataNodeID(src), Kind: wb.GoalNodeKind_GOAL_NODE_KIND_DATA_SOURCE, Label: src, RefId: src})
					n.Status = dataStatus(n.Status, a)
					g.edge(n.Id, to, false)
				}
			}
			if !insider || t.AssigneeKind != store.AssigneeBot {
				continue
			}
			b := bot(t.Assignee)
			if b == nil {
				continue
			}
			for _, grant := range b.ToolGrants {
				if grant.Server == workbenchServer {
					continue
				}
				n := g.node(&wb.GoalNode{Id: toolNodeID(grant.Server), Kind: wb.GoalNodeKind_GOAL_NODE_KIND_CONNECTOR, Label: grant.Server, RefId: grant.Server})
				e := g.edge(n.Id, to, true)
				if name := firstOf(b.DisplayName, b.Name); !slices.Contains(strings.Split(e.Label, ", "), name) {
					e.Label = strings.TrimPrefix(e.Label+", "+name, ", ")
				}
			}
		}
	}
	for _, n := range g.out.Nodes {
		if n.Kind == wb.GoalNodeKind_GOAL_NODE_KIND_CONNECTOR {
			n.Detail = "May be used by " + nameList(usedBy(g, n.Id))
		}
	}
	if insider {
		if err := s.goalPackages(ctx, g, goal.CrewID); err != nil {
			return nil, toStatus(err)
		}
		if g.out.Maintainer, err = s.goalMaintainer(ctx, goal.CrewID, time.Now()); err != nil {
			return nil, toStatus(err)
		}
	}
	// An edge holds up a blocked step when what it comes from is not done.
	for _, e := range g.out.Edges {
		from, to := g.nodes[e.From], g.nodes[e.To]
		e.Blocked = to.Blocked && from.State != wb.GoalNodeState_GOAL_NODE_STATE_UNSPECIFIED && from.State != wb.GoalNodeState_GOAL_NODE_STATE_DONE
	}
	return g.out, nil
}

// usedBy names the deliverables a connector has an edge to.
func usedBy(g *goalGraph, id string) []string {
	var out []string
	for _, e := range g.out.Edges {
		if e.From == id {
			out = append(out, g.nodes[e.To].Label)
		}
	}
	return out
}

// nameList joins names as a sentence does.
func nameList(names []string) string {
	switch len(names) {
	case 0:
		return "nothing"
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func goalPerson(p *wb.Person) string {
	return firstOf(firstOf(p.GetDisplayName(), p.GetEmail()), "someone")
}

var deliverableStates = map[string]struct {
	state  wb.GoalNodeState
	status string
}{
	store.TaskPending:              {wb.GoalNodeState_GOAL_NODE_STATE_WAITING, "Waiting"},
	store.TaskReady:                {wb.GoalNodeState_GOAL_NODE_STATE_READY, "Ready to start"},
	store.TaskRunning:              {wb.GoalNodeState_GOAL_NODE_STATE_RUNNING, "Running"},
	store.TaskAwaitingVerification: {wb.GoalNodeState_GOAL_NODE_STATE_CHECKING, "Checking"},
	store.TaskDone:                 {wb.GoalNodeState_GOAL_NODE_STATE_DONE, "Done"},
	store.TaskFailed:               {wb.GoalNodeState_GOAL_NODE_STATE_FAILED, "Failed"},
	store.TaskCancelled:            {wb.GoalNodeState_GOAL_NODE_STATE_CANCELLED, "Cancelled"},
}

func (s *Server) deliverableNode(t store.WorkTask, blocked bool, who people, goal store.WorkGoal, bot func(string) *store.Bot) *wb.GoalNode {
	st := deliverableStates[t.Status]
	if blocked && t.Status == store.TaskPending {
		st.status = "Blocked"
	}
	by := identity.AgentName(t.Assignee)
	if t.AssigneeKind == store.AssigneeBot {
		if b := bot(t.Assignee); b != nil && b.DisplayName != "" {
			by = b.DisplayName
		}
	}
	check := map[string]string{store.VerifyChecks: "checked by tests", store.VerifyReviewer: "checked by a reviewer",
		store.VerifyVerifier: "checked by the Verifier", store.VerifyNone: "signed off by " + goalPerson(who.person(goal.RequesterID))}[t.VerificationKind]
	return &wb.GoalNode{Id: deliverableNodeID(t.ID), Kind: wb.GoalNodeKind_GOAL_NODE_KIND_DELIVERABLE, Label: t.Title,
		Detail: strings.Join(slices.DeleteFunc([]string{by, check}, func(v string) bool { return v == "" }), ", "),
		Status: st.status, State: st.state, Blocked: blocked, Deliverable: deliverableToProto[t.Deliverable], RefId: t.ID, SessionId: t.SessionID}
}

// signOffNode is the gate of a task that a person finishes: the person
// the goal is for signs it off once the work is reported.
func signOffNode(t store.WorkTask, who people, goal store.WorkGoal) *wb.GoalNode {
	requester := goalPerson(who.person(goal.RequesterID))
	n := &wb.GoalNode{Id: "gate:signoff:" + t.ID, Kind: wb.GoalNodeKind_GOAL_NODE_KIND_GATE, Label: "Sign-off: " + t.Title,
		Detail: requester + " signs it off", RefId: t.ID, SessionId: t.SessionID,
		State: wb.GoalNodeState_GOAL_NODE_STATE_WAITING, Status: "After the work is reported"}
	var last *store.Check
	for i, ch := range t.Verification.Checks {
		if ch.Kind == store.VerifyNone {
			last = &t.Verification.Checks[i]
		}
	}
	switch {
	case t.Status == store.TaskDone:
		n.State, n.Status = wb.GoalNodeState_GOAL_NODE_STATE_DONE, "Signed off"
		if last != nil && last.Passed {
			n.Detail = "Signed off by " + goalPerson(who.person(last.RecordedBy))
		}
	case t.Status == store.TaskAwaitingVerification:
		n.State, n.Status, n.Blocked = wb.GoalNodeState_GOAL_NODE_STATE_WAITING_FOR_PERSON, "Waiting for "+requester, true
	case t.Status == store.TaskCancelled:
		n.State, n.Status = wb.GoalNodeState_GOAL_NODE_STATE_CANCELLED, "Cancelled"
	case last != nil && !last.Passed:
		n.State, n.Status, n.Blocked = wb.GoalNodeState_GOAL_NODE_STATE_REJECTED, "Sent back", true
		n.Detail = "Sent back by " + goalPerson(who.person(last.RecordedBy))
	}
	return n
}

// approvalGates makes one gate for each kind of approval a task's session
// asked for: waiting while any is pending, otherwise as the newest was
// decided.
func approvalGates(t store.WorkTask, approvals []store.Approval, who people) []*wb.GoalNode {
	var out []*wb.GoalNode
	byKind := map[string]*wb.GoalNode{}
	pending := map[string]int{}
	for _, a := range approvals {
		kind := string(a.Kind)
		n := byKind[kind]
		if n == nil {
			n = &wb.GoalNode{Id: "gate:approval:" + t.ID + ":" + kind, Kind: wb.GoalNodeKind_GOAL_NODE_KIND_GATE,
				Label: "Approval: " + strings.ReplaceAll(kind, "_", " "), SessionId: a.SessionID}
			byKind[kind] = n
			out = append(out, n)
		}
		switch {
		case a.State == store.ApprovalPending:
			pending[kind]++
			n.State, n.Blocked, n.RefId = wb.GoalNodeState_GOAL_NODE_STATE_WAITING_FOR_PERSON, true, a.ID
			n.Status = "Waiting for " + approvers(a, who)
			if pending[kind] > 1 {
				n.Status = "Waiting for people"
			}
			n.Detail = "Asked by " + t.Title
		case pending[kind] > 0:
			// A pending request outweighs what was decided after it.
		case a.State == store.ApprovalRejected || a.Reversal != nil:
			n.State, n.Blocked, n.RefId = wb.GoalNodeState_GOAL_NODE_STATE_REJECTED, true, a.ID
			n.Status, n.Detail = "Rejected", "Rejected by "+goalPerson(who.person(a.DecidedByID))
			if a.Reversal != nil {
				n.Status, n.Detail = "Reversed", "Reversed by "+goalPerson(who.person(a.Reversal.ByID))
			}
		default:
			n.State, n.Blocked, n.RefId = wb.GoalNodeState_GOAL_NODE_STATE_DONE, false, a.ID
			n.Status, n.Detail = "Approved", "Approved by "+goalPerson(who.person(a.DecidedByID))
		}
	}
	return out
}

// approvers says who a pending approval waits for.
func approvers(a store.Approval, who people) string {
	if a.Review.Status == store.ReviewReviewing {
		return "the approval reviewer"
	}
	var names []string
	for _, id := range a.ApproverIDs {
		names = append(names, goalPerson(who.person(id)))
	}
	for _, grp := range a.ApproverGroups {
		names = append(names, "the "+grp+" group")
	}
	if len(names) == 0 {
		if a.RequesterMayDecide {
			return goalPerson(who.person(a.RequesterID))
		}
		return "an approver"
	}
	return nameList(names)
}

// dataStatus is a data source's standing across the requests that named
// it: approved once any was, otherwise waiting, otherwise refused.
func dataStatus(have string, a store.Approval) string {
	const approved, waiting, refused = "Approved", "Waiting for approval", "Refused"
	next := refused
	switch {
	case a.State == store.ApprovalApproved && a.Reversal == nil:
		next = approved
	case a.State == store.ApprovalPending:
		next = waiting
	}
	rank := map[string]int{"": 0, refused: 1, waiting: 2, approved: 3}
	if rank[next] > rank[have] {
		return next
	}
	return have
}

// goalPackages adds the Library MCP servers installed in the crew that
// the graph's connectors run from, with the version asked for.
func (s *Server) goalPackages(ctx context.Context, g *goalGraph, crewID string) error {
	byEntry := map[string][]store.LibraryInstall{}
	var order []string
	for p := (store.Page{Size: 200}); ; p.Offset += p.Size {
		installs, err := s.Store.ListLibraryInstalls(ctx, store.InstallFilter{CrewID: crewID}, p)
		if err != nil {
			return err
		}
		for _, in := range installs {
			if in.Status != store.InstallOpened && in.Status != store.InstallMerged {
				continue
			}
			if byEntry[in.EntryID] == nil {
				order = append(order, in.EntryID)
			}
			byEntry[in.EntryID] = append(byEntry[in.EntryID], in)
		}
		if len(installs) < p.Size {
			break
		}
	}
	semver := func(versionID string) string {
		v, err := s.Store.GetLibraryVersion(ctx, versionID)
		if err != nil {
			return ""
		}
		return v.Semver
	}
	for _, entryID := range order {
		e, err := s.Store.GetLibraryEntry(ctx, entryID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		connector := g.nodes[toolNodeID(e.Name)]
		if library.Kind(e.Kind) != library.KindMCPServer || connector == nil {
			continue
		}
		// Newest first: the version the crew asked for last, and the one
		// it had before.
		installs := byEntry[entryID]
		newest := installs[0]
		n := &wb.GoalNode{Id: packageNodeID(e.ID), Kind: wb.GoalNodeKind_GOAL_NODE_KIND_PACKAGE, Label: e.Name, RefId: e.ID, Detail: semver(newest.VersionID)}
		for _, older := range installs[1:] {
			if older.VersionID != newest.VersionID {
				n.Detail = semver(older.VersionID) + " → " + n.Detail
				break
			}
		}
		if newest.Status == store.InstallOpened {
			n.Status, n.Url = "In a merge request", newest.MergeRequestURL
		} else {
			n.Status = "Installed"
			latest, err := s.Store.LatestPublishedVersions(ctx, []string{e.ID})
			if err != nil {
				return err
			}
			if v, ok := latest[e.ID]; ok && v.ID != newest.VersionID {
				n.Status, n.Detail = "Update available", semver(newest.VersionID)+" → "+v.Semver
			}
		}
		g.edge(g.node(n).Id, connector.Id, false)
	}
	return nil
}

// goalMaintainer describes the crew's Dependency maintainer and its
// schedule, or nil when the crew has none.
func (s *Server) goalMaintainer(ctx context.Context, crewID string, now time.Time) (*wb.GoalMaintainer, error) {
	b, err := s.Store.FindBot(ctx, crewID, maintainerBot)
	if errors.Is(err, store.ErrNotFound) || (err == nil && b.Status == store.BotRetired) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := &wb.GoalMaintainer{BotId: b.ID, Name: firstOf(b.DisplayName, b.Name), Goal: b.Goal, Autonomy: firstOf(b.Autonomy, "suggest"), Status: b.Status}
	if len(b.Schedules) > 0 {
		sch := b.Schedules[0]
		out.Schedule, out.Cron, out.TimeZone = sch.Name, sch.Cron, sch.TimeZone
		if b.Status == store.BotActive {
			out.NextRun = tsp(nextRun(sch, now))
		}
	}
	runs, err := s.Store.ListBotRuns(ctx, b.ID, store.Page{Size: 50})
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		if r.Trigger != store.RunSchedule {
			continue
		}
		out.LastRun = &wb.GoalMaintainerRun{StartedAt: tsp(r.StartedAt), Outcome: r.Outcome, Summary: r.Summary, SessionId: r.SessionID}
		if r.FinishedAt != nil {
			out.LastRun.FinishedAt = tsp(*r.FinishedAt)
		}
		break
	}
	return out, nil
}

// nextRun is when a schedule next fires after now, or the zero time when
// its expression or time zone cannot be read.
func nextRun(sch store.BotSchedule, now time.Time) time.Time {
	spec := sch.Cron
	if sch.TimeZone != "" {
		spec = "CRON_TZ=" + sch.TimeZone + " " + spec
	}
	schedule, err := cron.ParseStandard(spec)
	if err != nil {
		return time.Time{}
	}
	return schedule.Next(now)
}
