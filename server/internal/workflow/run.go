package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Runs. A run of a published workflow is a goal made from its template:
// one task for each bot step, depending on the steps before it. The work
// ledger runs it like any other goal; this file only starts runs (from a
// routed work item, a schedule or a person), signs off the steps nobody
// has to approve, and records which task each node became.

// NodeTasks is which task each node of a run became.
type NodeTasks struct {
	// Tasks maps a bot node to its task.
	Tasks map[string]string `json:"tasks"`
	// Carrier maps every other node of the run to the bot node whose task
	// carries it out.
	Carrier map[string]string `json:"carrier,omitempty"`
	// Approvers maps a bot node to who signs off its task (maintainers or
	// requester), and Approvals to the person approval node that says so.
	Approvers map[string]string `json:"approvers,omitempty"`
	Approvals map[string]string `json:"approvals,omitempty"`
	// OnRequest are the nodes left out of the run.
	OnRequest []string `json:"onRequest,omitempty"`
}

// Run is one run of a workflow.
type Run struct {
	store.WorkflowRun
	Nodes NodeTasks
	Goal  store.WorkGoal
	Tasks []store.WorkTask
	// Spend is what each task has spent so far over all its attempts, by
	// task ID, in millionths of a dollar.
	Spend map[string]int64
	// Item is the incoming work the run is for; nil for a scheduled or
	// manual run.
	Item *store.WorkItem
	// MayControl says the person reading may stop and retry its steps.
	MayControl bool
}

func (s *Service) runView(ctx context.Context, r store.WorkflowRun) (Run, error) {
	out := Run{WorkflowRun: r}
	_ = json.Unmarshal(r.NodeTasks, &out.Nodes)
	g, err := s.Store.GetGoal(ctx, r.GoalID)
	if err != nil {
		return out, err
	}
	out.Goal = g
	if out.Tasks, err = s.Store.ListTasks(ctx, r.GoalID); err != nil {
		return out, err
	}
	if out.Spend, err = s.Store.TaskSpend(ctx, r.GoalID); err != nil {
		return out, err
	}
	if g.SourceWorkItemID != "" {
		// The item may have been cleared away since; the run still shows.
		if item, err := s.Store.GetWorkItem(ctx, g.SourceWorkItemID); err == nil {
			out.Item = &item
		}
	}
	return out, nil
}

// mayControl says whether a person may stop and retry a run's steps: the
// person the run is for, or a maintainer of the crew (a platform engineer
// counts as one).
func mayControl(c identity.Caller, role string, g store.WorkGoal) bool {
	return role == store.CrewRoleMaint || (c.ID != "" && c.ID == g.RequesterID)
}

// Stop cancels a step of a run that has not finished: its session is
// stopped and the steps after it do not start. It is the ledger's cancel.
func (s *Service) Stop(ctx context.Context, c identity.Caller, goalID, nodeID, reason string) (Run, error) {
	return s.control(ctx, c, goalID, nodeID, AuditStepStopped, "Stopped", func(a ledger.Actor, taskID string) error {
		reason = strings.TrimSpace(reason)
		if len(reason) > 500 {
			return invalid("the reason is too long")
		}
		if reason == "" {
			reason = "Stopped by " + c.ID
		}
		_, err := s.Goals.CancelTask(ctx, a, taskID, reason)
		return err
	})
}

// Retry starts a failed or stopped step of a run again. It is the ledger's
// retry.
func (s *Service) Retry(ctx context.Context, c identity.Caller, goalID, nodeID string) (Run, error) {
	return s.control(ctx, c, goalID, nodeID, AuditStepRetried, "Retried", func(a ledger.Actor, taskID string) error {
		if _, err := s.Goals.RetryTask(ctx, a, taskID); err != nil {
			return err
		}
		// The ledger cancelled the steps after a stopped or failed one,
		// since they could not run. They wait again now that it may.
		tasks, err := s.Store.ListTasks(ctx, goalID)
		if err != nil {
			return err
		}
		after := map[string]bool{taskID: true}
		for range tasks {
			for _, t := range tasks {
				if !after[t.ID] && (after[t.VerifiesTaskID] || slices.ContainsFunc(t.DependsOn, func(id string) bool { return after[id] })) {
					after[t.ID] = true
				}
			}
		}
		for _, t := range tasks {
			if t.ID != taskID && after[t.ID] && t.Status == store.TaskCancelled {
				if _, err := s.Goals.RetryTask(ctx, a, t.ID); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (s *Service) control(ctx context.Context, c identity.Caller, goalID, nodeID, event, did string, act func(ledger.Actor, string) error) (Run, error) {
	run, w, err := s.RunOf(ctx, c, goalID)
	if err != nil {
		return Run{}, err
	}
	if !run.MayControl {
		return Run{}, denied("the person this run is for, or a maintainer of the crew, stops and retries its steps")
	}
	taskID := run.Nodes.Tasks[nodeID]
	if taskID == "" {
		return Run{}, invalid("that is not a bot's step of this run")
	}
	// The person is the actor of record; Platform only lets the ledger
	// take the action from a maintainer who is not the goal's requester,
	// which the check above has already decided.
	if err := act(ledger.Actor{ID: c.ID, Platform: true}, taskID); err != nil {
		return Run{}, err
	}
	s.record(ctx, store.AuditEvent{Type: event, ActorID: c.ID, OnBehalfOfID: run.Goal.RequesterID, Surface: c.Surface,
		Summary: fmt.Sprintf("%s a step of the workflow %s", did, w.Name),
		Detail:  map[string]any{"workflow": w.ID, "goalId": goalID, "node": nodeID, "workTaskId": taskID}})
	v, _, err := s.RunOf(ctx, c, goalID)
	return v, err
}

// start makes a goal from a published workflow's template. A second start
// for the same trigger reference returns the first run.
func (s *Service) start(ctx context.Context, w store.Workflow, trigger, ref, title, description, requester, workItemID, by string) (Run, error) {
	if w.Status != store.WorkflowPublished || len(w.Published) == 0 {
		return Run{}, fmt.Errorf("%w: %s is not published, so it does not run", ErrConflict, w.Name)
	}
	if ref != "" {
		if r, err := s.Store.FindWorkflowRun(ctx, w.ID, trigger, ref); err == nil {
			return s.runView(ctx, r)
		} else if !errors.Is(err, store.ErrNotFound) {
			return Run{}, err
		}
	}
	var m library.WorkflowManifest
	if err := json.Unmarshal(w.Published, &m); err != nil {
		return Run{}, err
	}
	compiled, err := library.CompileWorkflow(w.Name, m)
	if err != nil {
		return Run{}, err
	}
	specs := make([]ledger.TaskSpec, len(compiled.Tasks))
	nodes := NodeTasks{Tasks: map[string]string{}, Carrier: map[string]string{}, Approvers: map[string]string{}, Approvals: map[string]string{}, OnRequest: compiled.OnRequest}
	for i, t := range compiled.Tasks {
		instructions := t.Instructions
		if description != "" {
			instructions += "\n\nWhat started this run:\n" + description
		}
		specs[i] = ledger.TaskSpec{Key: t.NodeID, Title: t.Title, Instructions: instructions, AssigneeKind: store.AssigneeBot, Assignee: t.Bot,
			DependsOn: t.DependsOn, VerificationKind: t.Verification, Verifies: t.Verifies, MaxAttempts: t.MaxAttempts, Deliverable: t.Deliverable}
		if t.Approver != "" {
			nodes.Approvers[t.NodeID], nodes.Approvals[t.NodeID] = t.Approver, t.ApprovalNode
		}
	}
	for node, carrier := range compiled.Carrier {
		if node != carrier {
			nodes.Carrier[node] = carrier
		}
	}
	// Whoever the work is for must be able to spend on it; the ledger
	// checks the crew's budget as each step starts.
	g, tasks, err := s.Goals.CreateGoal(ctx, ledger.Actor{ID: by}, ledger.GoalSpec{Title: title, Description: description, CrewID: w.CrewID,
		RequesterID: requester, SourceWorkItemID: workItemID, AutoStart: true, Tasks: specs})
	if err != nil {
		return Run{}, err
	}
	// Tasks come back in plan order, which is the order of the specs.
	for i, t := range compiled.Tasks {
		if i < len(tasks) {
			nodes.Tasks[t.NodeID] = tasks[i].ID
		}
	}
	raw, err := json.Marshal(nodes)
	if err != nil {
		return Run{}, err
	}
	r, err := s.Store.CreateWorkflowRun(ctx, store.WorkflowRun{GoalID: g.ID, WorkflowID: w.ID, Trigger: trigger, TriggerRef: ref, NodeTasks: raw,
		Manifest: w.Published, StartedBy: by})
	if errors.Is(err, store.ErrConflict) && ref != "" {
		// Another replica started the same run; keep theirs and stop ours.
		if first, ferr := s.Store.FindWorkflowRun(ctx, w.ID, trigger, ref); ferr == nil {
			if cerr := s.Store.SetGoalStatus(ctx, g.ID, store.GoalCancelled); cerr != nil {
				s.log().WarnContext(ctx, "cancel a duplicate workflow run", "goal", g.ID, "error", cerr)
			}
			return s.runView(ctx, first)
		}
	}
	if err != nil {
		return Run{}, err
	}
	s.record(ctx, store.AuditEvent{Type: AuditRunStarted, ActorID: by, OnBehalfOfID: requester,
		Summary: fmt.Sprintf("Started a run of the workflow %s: %s", w.Name, title),
		Detail:  map[string]any{"workflow": w.ID, "crew": w.CrewID, "goalId": g.ID, "trigger": trigger, "ref": ref}})
	return s.runView(ctx, r)
}

// Run starts a published workflow by hand. Any member of the crew may; the
// run is theirs (they are its requester).
func (s *Service) Run(ctx context.Context, c identity.Caller, id, note string) (Run, error) {
	w, err := s.Store.GetWorkflow(ctx, id)
	if err != nil {
		return Run{}, err
	}
	if _, err := s.member(ctx, c, w.CrewID); err != nil {
		return Run{}, err
	}
	note = strings.TrimSpace(note)
	if len(note) > 4000 {
		return Run{}, invalid("the note is too long")
	}
	title := fmt.Sprintf("%s (started by hand)", w.Name)
	run, err := s.start(ctx, w, store.WorkflowRunManual, "", title, note, c.ID, "", c.ID)
	// The run is for the person who started it.
	run.MayControl = err == nil
	return run, err
}

// Runs lists a workflow's runs, newest first, for a member of its crew.
func (s *Service) Runs(ctx context.Context, c identity.Caller, id string, limit int) ([]Run, error) {
	w, err := s.Store.GetWorkflow(ctx, id)
	if err != nil {
		return nil, err
	}
	role, err := s.member(ctx, c, w.CrewID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	list, err := s.Store.ListWorkflowRuns(ctx, id, store.Page{Size: limit})
	if err != nil {
		return nil, err
	}
	out := make([]Run, 0, len(list))
	for _, r := range list {
		v, err := s.runView(ctx, r)
		if err != nil {
			return nil, err
		}
		v.MayControl = mayControl(c, role, v.Goal)
		out = append(out, v)
	}
	return out, nil
}

// RunOf returns the run a goal is, for a member of the workflow's crew.
func (s *Service) RunOf(ctx context.Context, c identity.Caller, goalID string) (Run, Workflow, error) {
	r, err := s.Store.GetWorkflowRun(ctx, goalID)
	if err != nil {
		return Run{}, Workflow{}, err
	}
	w, err := s.Store.GetWorkflow(ctx, r.WorkflowID)
	if err != nil {
		return Run{}, Workflow{}, err
	}
	role, err := s.member(ctx, c, w.CrewID)
	if err != nil {
		return Run{}, Workflow{}, err
	}
	v, err := s.runView(ctx, r)
	v.MayControl = mayControl(c, role, v.Goal)
	return v, view(w), err
}

// StartWork implements ingest.BotStarter. Work a routing rule sent to a
// published workflow (the rule is named workflow-<name>) starts a run of
// it; everything else goes on to the bot the rule names.
func (s *Service) StartWork(ctx context.Context, r ingest.StartRequest) (ingest.StartResult, error) {
	name, ok := strings.CutPrefix(r.Rule, library.RuleNamePrefix)
	if !ok || r.Crew == "" {
		return s.next(ctx, r)
	}
	w, err := s.Store.FindWorkflow(ctx, r.Crew, name)
	if errors.Is(err, store.ErrNotFound) || (err == nil && w.Status != store.WorkflowPublished) {
		// The rule outlived the workflow (its removal has not merged):
		// the bot it names takes the work, as the removal says.
		return s.next(ctx, r)
	}
	if err != nil {
		return ingest.StartResult{}, err
	}
	requester := r.Item.DirectedBy
	if requester == "" {
		requester = w.SubmittedBy
	}
	title := fmt.Sprintf("%s: %s", w.Name, r.Item.Title)
	var about strings.Builder
	fmt.Fprintf(&about, "%s %s %s: %s\n", r.Item.Source, r.Item.Kind, r.Item.ExternalID, r.Item.Title)
	for _, l := range r.Item.Links {
		about.WriteString(l + "\n")
	}
	if body := strings.TrimSpace(r.Item.Body); body != "" {
		if len(body) > 4000 {
			body = body[:4000] + "…"
		}
		about.WriteString("\n" + body)
	}
	run, err := s.start(ctx, w, store.WorkflowRunWorkItem, r.WorkItemID, title, about.String(), requester, r.WorkItemID, ledger.System.ID)
	if err != nil {
		return ingest.StartResult{}, err
	}
	// The item is with the run's first step that has a session.
	for _, t := range run.Tasks {
		if t.SessionID != "" {
			return ingest.StartResult{SessionID: t.SessionID}, nil
		}
	}
	return ingest.StartResult{}, nil
}

func (s *Service) next(ctx context.Context, r ingest.StartRequest) (ingest.StartResult, error) {
	if s.Next == nil {
		return ingest.LogStarter{Log: s.Log}.StartWork(ctx, r)
	}
	return s.Next.StartWork(ctx, r)
}

// Reported is the work ledger's hook for a task that reported done and
// waits to be verified. A step of a workflow run that no person approves
// and no other step checks is done when its bot says so: Workbench signs
// it off. It reports whether it did.
func (s *Service) Reported(ctx context.Context, g store.WorkGoal, t store.WorkTask) (bool, error) {
	if t.VerificationKind != store.VerifyNone || t.VerifiesTaskID != "" || t.Status != store.TaskAwaitingVerification {
		return false, nil
	}
	r, err := s.Store.GetWorkflowRun(ctx, g.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var nodes NodeTasks
	if err := json.Unmarshal(r.NodeTasks, &nodes); err != nil {
		return false, err
	}
	for node, id := range nodes.Tasks {
		if id == t.ID && nodes.Approvers[node] != "" {
			return false, nil // a person signs this one off
		}
	}
	_, err = s.Goals.RecordVerification(ctx, ledger.Actor{ID: ledger.System.ID, Platform: true}, t.ID,
		store.Check{Kind: store.VerifyNone, Passed: true, Summary: "This step of the workflow needs no sign-off."})
	return err == nil, err
}

// SignOff records a person's answer at a person approval: approving lets
// the run go on; refusing sends the step back to its bot (while it has
// attempts left) with the note. Who may answer is the node's approver: the
// crew's maintainers, or the person the run is for.
func (s *Service) SignOff(ctx context.Context, c identity.Caller, goalID, nodeID string, approve bool, note string) (Run, error) {
	run, w, err := s.RunOf(ctx, c, goalID)
	if err != nil {
		return Run{}, err
	}
	// The approval node, or the bot node it follows, names the step.
	step := nodeID
	if _, ok := run.Nodes.Tasks[step]; !ok {
		for bot, approval := range run.Nodes.Approvals {
			if approval == nodeID {
				step = bot
			}
		}
	}
	taskID, approver := run.Nodes.Tasks[step], run.Nodes.Approvers[step]
	if taskID == "" || approver == "" {
		return Run{}, invalid("no person approves that step of the run")
	}
	role, err := s.role(ctx, c, w.CrewID)
	if err != nil {
		return Run{}, err
	}
	switch approver {
	case library.ApproverRequester:
		if c.ID != run.Goal.RequesterID {
			return Run{}, denied("the person this run is for approves this step")
		}
	default:
		if role != store.CrewRoleMaint {
			return Run{}, denied("a maintainer of the crew approves this step")
		}
	}
	note = strings.TrimSpace(note)
	if !approve && note == "" {
		return Run{}, invalid("say what should change; the bot reads it on its next attempt")
	}
	if len(note) > 2000 {
		return Run{}, invalid("the note is too long")
	}
	summary := note
	if summary == "" {
		summary = "Approved."
	}
	// The person is the actor of record; Platform only lets the ledger
	// take a sign-off from someone other than the goal's requester, which
	// the check above has already decided.
	if _, err := s.Goals.RecordVerification(ctx, ledger.Actor{ID: c.ID, Platform: true}, taskID,
		store.Check{Kind: store.VerifyNone, Passed: approve, Summary: summary}); err != nil {
		return Run{}, err
	}
	s.record(ctx, store.AuditEvent{Type: AuditSignedOff, ActorID: c.ID, OnBehalfOfID: run.Goal.RequesterID, Surface: c.Surface,
		Summary: fmt.Sprintf("%s a step of the workflow %s", map[bool]string{true: "Approved", false: "Sent back"}[approve], w.Name),
		Detail:  map[string]any{"workflow": w.ID, "goalId": goalID, "node": nodeID, "workTaskId": taskID, "note": note}})
	v, _, err := s.RunOf(ctx, c, goalID)
	return v, err
}

// Scheduler starts the runs of published workflows whose source is a
// schedule. kagent's scheduled runs start one agent; a workflow's run is a
// goal of several steps, so Workbench keeps this one clock itself. It is a
// controller-runtime Runnable.
type Scheduler struct {
	Service *Service
	// Interval between looks; default one minute.
	Interval time.Duration
	Log      *slog.Logger
}

// Start looks until ctx ends.
func (r *Scheduler) Start(ctx context.Context) error {
	every := r.Interval
	if every <= 0 {
		every = time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		r.Round(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// NeedLeaderElection keeps one scheduler across replicas.
func (*Scheduler) NeedLeaderElection() bool { return true }

// Round starts every run that has come due. A schedule that came due
// several times while nothing was looking starts one run, not one for each.
func (r *Scheduler) Round(ctx context.Context) {
	s := r.Service
	log := r.Log
	if log == nil {
		log = s.log()
	}
	list, err := s.Store.ListWorkflows(ctx, "", store.WorkflowPublished)
	if err != nil {
		log.WarnContext(ctx, "list published workflows for their schedules", "error", err)
		return
	}
	now := s.clock().UTC()
	for _, w := range list {
		if ctx.Err() != nil {
			return
		}
		var m library.WorkflowManifest
		if json.Unmarshal(w.Published, &m) != nil {
			continue
		}
		compiled, err := library.CompileWorkflow(w.Name, m)
		if err != nil || compiled.Schedule == "" {
			continue
		}
		sched, err := cron.ParseStandard(compiled.Schedule)
		if err != nil {
			log.WarnContext(ctx, "a published workflow's schedule does not parse", "workflow", w.ID, "schedule", compiled.Schedule, "error", err)
			continue
		}
		since := w.UpdatedAt
		if w.PublishedAt != nil {
			since = *w.PublishedAt
		}
		if w.LastFiredAt != nil {
			since = *w.LastFiredAt
		}
		due := sched.Next(since.UTC())
		if due.After(now) {
			continue
		}
		// The latest tick that has passed is the one this run is for.
		for next := sched.Next(due); !next.After(now); next = sched.Next(due) {
			due = next
		}
		claimed, err := s.Store.ClaimWorkflowFire(ctx, w.ID, due)
		if err != nil || !claimed {
			continue
		}
		title := fmt.Sprintf("%s (%s)", w.Name, due.Format("2 Jan 2006 15:04 MST"))
		if _, err := s.start(ctx, w, store.WorkflowRunSchedule, due.Format(time.RFC3339), title, "", w.SubmittedBy, "", ledger.System.ID); err != nil {
			log.WarnContext(ctx, "start a scheduled workflow run", "workflow", w.ID, "error", err)
		}
	}
}
