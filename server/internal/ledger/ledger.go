// Package ledger is the conductor and its work ledger (ADR 0008). A goal is
// split into tasks kept in the work_task table, not in any conversation.
// Each task runs as its own kagent session that Workbench starts over A2A,
// and a task is done only when an independent check passes: a
// build_run_checks result, a reviewer's verdict, a Verifier run, or a
// person's sign-off. What the assignee says about its own work is recorded
// and shown, but it never finishes the task.
package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
)

// Errors the API and tool layers map to their own codes.
var (
	ErrPermission = errors.New("permission denied")
	ErrInvalid    = errors.New("invalid")
)

// Sessions is the part of kagent the conductor drives. kagent.Loopback
// implements it; tests use a fake.
type Sessions interface {
	// Start opens a new session with agent as asPrincipal and sends msg.
	Start(ctx context.Context, asPrincipal, actorID, agent string, msg hitl.Message) (kagent.Task, error)
	Task(ctx context.Context, asPrincipal, agent, taskID string) (kagent.Task, error)
	Cancel(ctx context.Context, asPrincipal, actorID, agent, taskID string) error
	Watch(ctx context.Context, asPrincipal, agent, taskID, callbackURL string) error
}

// Bots resolves a bot to the agent (namespace/name) that runs it. A goal for
// a crew names the crew's bot; crewID is empty for other goals. bot.Service
// implements it; without one, only agents can be assigned.
type Bots interface {
	Agent(ctx context.Context, crewID, bot string) (string, error)
}

// Budget says whether whoever pays for a task may spend on it: the crew for
// a crew's goal, the requester for a personal goal (P0.6). A refusal wraps
// usage.ErrBudgetSpent and reads as its reason, e.g. "crew budget spent:
// ...". *usage.Meter implements it.
type Budget interface {
	AllowCrew(ctx context.Context, crewID string) error
	AllowPerson(ctx context.Context, personID string) error
}

// notStarted begins a ready task's last error while its payer's budget is
// spent; the next start clears it.
const notStarted = "Not started: "

// ChecksReader confirms a build_run_checks run by its build ID, so a
// tester's account of the checks is replaced by what the build recorded.
// Without one, the tester session's result (with its build ID) is used.
type ChecksReader interface {
	ChecksPassed(ctx context.Context, buildID string) (passed bool, summary string, err error)
}

// Actor is who caused a transition: a person, an agent's session, a bot, or
// Workbench itself. OnBehalfOf is filled from the goal when empty.
type Actor struct {
	ID string
	// Platform marks a platform engineer, who may act on any goal.
	Platform bool
	// SessionID is set when an agent session acts through the MCP tools.
	SessionID string
}

// System is Workbench acting on its own (push notifications, the sweeper,
// auto-start).
var System = Actor{ID: "system:workbench"}

// Conductor runs goals through their tasks.
type Conductor struct {
	Store    *store.Store
	Sessions Sessions
	Bots     Bots
	Checks   ChecksReader
	// Budget, when set, leaves a task ready, with the reason as its last
	// error, while its crew or requester has spent this month's budget.
	Budget Budget
	Audit  audit.Recorder
	// CallbackURL is where kagent posts push notifications for task sessions.
	CallbackURL string
	// Phases names the agents of the builder phase template.
	Phases PhaseAgents
	// MaxAttempts bounds automatic retries per task (default 3).
	MaxAttempts int
	// Panel, when set, runs the Review panel (P1.19) on goals made by
	// RequestReviewPanel.
	Panel *Panel
	// Reported, when set, is told of a task that reported done and now
	// awaits verification; it says whether it moved the task on itself.
	// The workflow component signs off the steps of a workflow's run that
	// nobody has to approve (P6.2).
	Reported func(ctx context.Context, g store.WorkGoal, t store.WorkTask) (bool, error)
	Log      *slog.Logger
	now      func() time.Time
}

func (c *Conductor) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

func (c *Conductor) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *Conductor) maxAttempts() int {
	if c.MaxAttempts > 0 {
		return c.MaxAttempts
	}
	return 3
}

// TaskSpec is a task as a planner or a person proposes it. Key names it
// within one proposal, so DependsOn and Verifies can refer to tasks that do
// not have IDs yet; they may also name existing task IDs in the goal.
type TaskSpec struct {
	Key              string
	Title            string
	Instructions     string
	Phase            string
	AssigneeKind     string
	Assignee         string
	DependsOn        []string
	VerificationKind string
	// Verifies makes this a check task for the named task: its verdict is
	// recorded there, and VerificationKind says which kind of check it is.
	Verifies    string
	MaxAttempts int
	ParentID    string
	// Deliverable marks the task as one of the goal's deliverables: app,
	// report, connector or change. The board draws a lane for each.
	Deliverable string
}

// GoalSpec describes a new goal.
type GoalSpec struct {
	// ID, when set, is the new goal's ID (the Review panel records it
	// first); otherwise one is made.
	ID               string
	Title            string
	Description      string
	CrewID           string
	AppID            string
	RequesterID      string
	SourceWorkItemID string
	AutoStart        bool
	// BuilderPhases expands the goal into the standard builder plan
	// (planner, builder, tester, reviewer, Verifier) before Tasks.
	BuilderPhases bool
	Tasks         []TaskSpec
}

// CreateGoal records a goal and its tasks, then makes ready whatever can
// start (and starts it, for an auto-start goal).
func (c *Conductor) CreateGoal(ctx context.Context, a Actor, spec GoalSpec) (store.WorkGoal, []store.WorkTask, error) {
	if strings.TrimSpace(spec.Title) == "" {
		return store.WorkGoal{}, nil, fmt.Errorf("%w: a goal needs a title", ErrInvalid)
	}
	if spec.RequesterID == "" {
		return store.WorkGoal{}, nil, fmt.Errorf("%w: a goal needs a requester", ErrInvalid)
	}
	specs := spec.Tasks
	if spec.BuilderPhases {
		plan, err := BuilderPlan(c.Phases, spec.Title)
		if err != nil {
			return store.WorkGoal{}, nil, err
		}
		specs = append(plan, specs...)
	}
	tasks, err := c.resolve(nil, specs)
	if err != nil {
		return store.WorkGoal{}, nil, err
	}
	if err := c.mayAssign(ctx, spec.CrewID, tasks); err != nil {
		return store.WorkGoal{}, nil, err
	}
	g, err := c.Store.CreateGoal(ctx, store.WorkGoal{ID: spec.ID, Title: spec.Title, Description: spec.Description, CrewID: spec.CrewID, AppID: spec.AppID,
		RequesterID: spec.RequesterID, CreatedBy: a.ID, SourceWorkItemID: spec.SourceWorkItemID, AutoStart: spec.AutoStart}, tasks)
	if err != nil {
		return g, nil, err
	}
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkGoalCreated, ActorID: a.ID, OnBehalfOfID: g.RequesterID, SessionID: a.SessionID,
		AppID: g.AppID, Summary: fmt.Sprintf("Goal %q with %d tasks", g.Title, len(tasks)),
		Detail: map[string]any{"goalId": g.ID, "crewId": g.CrewID, "workItemId": g.SourceWorkItemID, "tasks": taskIDs(tasks)}})
	if err := c.advance(ctx, g.ID); err != nil {
		return g, nil, err
	}
	g, _ = c.Store.GetGoal(ctx, g.ID)
	all, err := c.Store.ListTasks(ctx, g.ID)
	return g, all, err
}

// Plan adds tasks to an open goal. Agents call it through work_plan.
func (c *Conductor) Plan(ctx context.Context, a Actor, goalID string, specs []TaskSpec) ([]store.WorkTask, error) {
	g, err := c.Store.GetGoal(ctx, goalID)
	if err != nil {
		return nil, err
	}
	if g.Status != store.GoalOpen {
		return nil, fmt.Errorf("%w: the goal is %s", ErrInvalid, g.Status)
	}
	existing, err := c.Store.ListTasks(ctx, goalID)
	if err != nil {
		return nil, err
	}
	tasks, err := c.resolve(existing, specs)
	if err != nil {
		return nil, err
	}
	if err := c.mayAssign(ctx, g.CrewID, tasks); err != nil {
		return nil, err
	}
	if len(tasks) == 0 {
		return nil, fmt.Errorf("%w: propose at least one task", ErrInvalid)
	}
	if err := c.Store.AddTasks(ctx, goalID, tasks); err != nil {
		return nil, err
	}
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkTasksPlanned, ActorID: a.ID, OnBehalfOfID: g.RequesterID, SessionID: a.SessionID,
		AppID: g.AppID, Summary: fmt.Sprintf("Planned %d tasks for %q", len(tasks), g.Title), Detail: map[string]any{"goalId": g.ID, "tasks": taskIDs(tasks)}})
	if err := c.advance(ctx, goalID); err != nil {
		return nil, err
	}
	out := make([]store.WorkTask, 0, len(tasks))
	for _, t := range tasks {
		if got, err := c.Store.GetTask(ctx, t.ID); err == nil {
			out = append(out, got)
		}
	}
	return out, nil
}

// AddTasks adds tasks to an open goal for a person: the one it is for,
// whoever created it, or a platform engineer (the same people who start
// and cancel its tasks). It is Plan with that check first.
func (c *Conductor) AddTasks(ctx context.Context, a Actor, goalID string, specs []TaskSpec) ([]store.WorkTask, error) {
	g, err := c.Store.GetGoal(ctx, goalID)
	if err != nil {
		return nil, err
	}
	if !mayAct(a, g) {
		return nil, fmt.Errorf("%w: only the person the goal is for, whoever created it, or a platform engineer adds its tasks", ErrPermission)
	}
	return c.Plan(ctx, a, goalID, specs)
}

// crewNamespacePrefix begins every crew's namespace, which is "crew-" and
// the crew's slug (migration 000002).
const crewNamespacePrefix = "crew-"

// mayAssign refuses tasks a goal's crew may not hand out (H14, M31). Crews
// are a security boundary: a bot works only for its own crew's goals, so a
// personal goal (crewID empty) assigns no bots, and an agent in a crew's
// namespace runs with that crew's grants, so only that crew's goals use it.
// Agents outside crew namespaces (the builder phases, platform agents) stay
// open to every goal. Whether a named bot is in the crew is bot.Service's
// check when the task starts; this one needs no bot directory.
func (c *Conductor) mayAssign(ctx context.Context, crewID string, tasks []store.WorkTask) error {
	owners := map[string]string{} // namespace → owning crew ID ("" for none)
	for _, t := range tasks {
		switch t.AssigneeKind {
		case store.AssigneeBot:
			if crewID == "" {
				return fmt.Errorf("%w: task %q: only a crew's goal can hand tasks to bots, and this goal has no crew", ErrPermission, t.Title)
			}
		case store.AssigneeAgent:
			ns, _, _ := strings.Cut(t.Assignee, "/")
			slug, isCrew := strings.CutPrefix(ns, crewNamespacePrefix)
			if !isCrew {
				continue
			}
			owner, seen := owners[ns]
			if !seen {
				cr, err := c.Store.GetCrewBySlug(ctx, slug)
				switch {
				case err == nil:
					owner = cr.ID
				case errors.Is(err, store.ErrNotFound):
				default:
					return fmt.Errorf("find the crew for %s: %w", t.Assignee, err)
				}
				owners[ns] = owner
			}
			if owner == "" || owner != crewID {
				return fmt.Errorf("%w: task %q: agent %s runs in a crew's namespace, so only that crew's goals can use it", ErrPermission, t.Title, t.Assignee)
			}
		}
	}
	return nil
}

func taskIDs(ts []store.WorkTask) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	return out
}

var (
	phases            = []string{"", "planner", "builder", "tester", "reviewer", "verifier"}
	verificationKinds = []string{store.VerifyChecks, store.VerifyReviewer, store.VerifyVerifier, store.VerifyNone}
)

// resolve validates proposed tasks against the goal's existing ones and
// assigns IDs. It refuses a plan whose dependencies form a cycle, since such
// tasks could never become ready.
func (c *Conductor) resolve(existing []store.WorkTask, specs []TaskSpec) ([]store.WorkTask, error) {
	byKey := map[string]string{}
	known := map[string]store.WorkTask{}
	for _, t := range existing {
		known[t.ID] = t
	}
	out := make([]store.WorkTask, 0, len(specs))
	for i, s := range specs {
		id := store.NewID("task")
		key := s.Key
		if key == "" {
			key = strconv.Itoa(i + 1)
		}
		if _, dup := byKey[key]; dup {
			return nil, fmt.Errorf("%w: two tasks use the key %q", ErrInvalid, key)
		}
		byKey[key] = id
		out = append(out, store.WorkTask{ID: id})
	}
	ref := func(r string) (string, bool) {
		if id, ok := byKey[r]; ok {
			return id, true
		}
		_, ok := known[r]
		return r, ok
	}
	for i, s := range specs {
		t := &out[i]
		name := s.Title
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("%w: task %d needs a title", ErrInvalid, i+1)
		}
		kind := s.AssigneeKind
		if kind == "" {
			kind = store.AssigneeAgent
		}
		if kind != store.AssigneeAgent && kind != store.AssigneeBot {
			return nil, fmt.Errorf("%w: task %q: assignee kind must be bot or agent", ErrInvalid, name)
		}
		if kind == store.AssigneeAgent {
			if ns, n, ok := strings.Cut(s.Assignee, "/"); !ok || ns == "" || n == "" {
				return nil, fmt.Errorf("%w: task %q: an agent assignee is namespace/name", ErrInvalid, name)
			}
		} else if s.Assignee == "" {
			return nil, fmt.Errorf("%w: task %q needs an assignee", ErrInvalid, name)
		}
		vk := s.VerificationKind
		if vk == "" {
			vk = store.VerifyNone
		}
		if !slices.Contains(verificationKinds, vk) {
			return nil, fmt.Errorf("%w: task %q: verification must be checks, reviewer, verifier or none", ErrInvalid, name)
		}
		if !slices.Contains(phases, s.Phase) {
			return nil, fmt.Errorf("%w: task %q: unknown phase %q", ErrInvalid, name, s.Phase)
		}
		t.Title, t.Instructions, t.Phase, t.AssigneeKind, t.Assignee = name, s.Instructions, s.Phase, kind, s.Assignee
		t.VerificationKind, t.ParentID = vk, s.ParentID
		if s.Deliverable != "" && !slices.Contains(store.Deliverables, s.Deliverable) {
			return nil, fmt.Errorf("%w: task %q: a deliverable is app, report, connector or change", ErrInvalid, name)
		}
		// A check belongs to the deliverable it checks; it is not one itself.
		if s.Deliverable != "" && s.Verifies != "" {
			return nil, fmt.Errorf("%w: check task %q cannot be a deliverable; the task it checks is", ErrInvalid, name)
		}
		t.Deliverable = s.Deliverable
		t.MaxAttempts = s.MaxAttempts
		if t.MaxAttempts <= 0 {
			t.MaxAttempts = c.maxAttempts()
		}
		for _, d := range s.DependsOn {
			id, ok := ref(d)
			if !ok {
				return nil, fmt.Errorf("%w: task %q depends on %q, which is not in this plan or goal", ErrInvalid, name, d)
			}
			if !slices.Contains(t.DependsOn, id) {
				t.DependsOn = append(t.DependsOn, id)
			}
		}
		if s.Verifies != "" {
			target, ok := ref(s.Verifies)
			if !ok || target == t.ID {
				return nil, fmt.Errorf("%w: task %q checks %q, which is not another task in this plan or goal", ErrInvalid, name, s.Verifies)
			}
			if vk == store.VerifyNone {
				return nil, fmt.Errorf("%w: check task %q must say which check it is: checks, reviewer or verifier", ErrInvalid, name)
			}
			t.VerifiesTaskID = target
			// A check runs on the work it checks, so it waits for it.
			if !slices.Contains(t.DependsOn, target) {
				t.DependsOn = append(t.DependsOn, target)
			}
		}
	}
	// Cycle check over existing and new tasks together.
	graph := map[string][]string{}
	for _, t := range existing {
		graph[t.ID] = t.DependsOn
	}
	for _, t := range out {
		graph[t.ID] = t.DependsOn
	}
	state := map[string]int{}
	var visit func(string) bool
	visit = func(id string) bool {
		switch state[id] {
		case 1:
			return false
		case 2:
			return true
		}
		state[id] = 1
		for _, d := range graph[id] {
			if !visit(d) {
				return false
			}
		}
		state[id] = 2
		return true
	}
	for id := range graph {
		if !visit(id) {
			return nil, fmt.Errorf("%w: the plan's dependencies form a cycle", ErrInvalid)
		}
	}
	return out, nil
}

// mayAct reports whether a person may change a goal's tasks.
func mayAct(a Actor, g store.WorkGoal) bool {
	return a.Platform || (a.ID != "" && (a.ID == g.RequesterID || a.ID == g.CreatedBy))
}

// StartTask starts a ready task by hand.
func (c *Conductor) StartTask(ctx context.Context, a Actor, taskID string) (store.WorkTask, error) {
	t, g, err := c.taskAndGoal(ctx, taskID)
	if err != nil {
		return t, err
	}
	if !mayAct(a, g) {
		return t, fmt.Errorf("%w: only the person the goal is for, or a platform engineer, can start its tasks", ErrPermission)
	}
	if t.Status != store.TaskReady {
		return t, fmt.Errorf("%w: task is %s; only a ready task can start", ErrInvalid, t.Status)
	}
	return c.start(ctx, a, g, t)
}

func (c *Conductor) taskAndGoal(ctx context.Context, taskID string) (store.WorkTask, store.WorkGoal, error) {
	t, err := c.Store.GetTask(ctx, taskID)
	if err != nil {
		return t, store.WorkGoal{}, err
	}
	g, err := c.Store.GetGoal(ctx, t.GoalID)
	return t, g, err
}

// actorFor names the assignee in the audit trail: agent:ns/name or bot:name.
func actorFor(t store.WorkTask) string { return t.AssigneeKind + ":" + t.Assignee }

// start opens the task's session. The status moves to running before kagent
// is called, so two callers racing cannot start two sessions; the message ID
// is fixed per attempt, so kagent deduplicates a retried start.
func (c *Conductor) start(ctx context.Context, a Actor, g store.WorkGoal, t store.WorkTask) (store.WorkTask, error) {
	if g.Status != store.GoalOpen {
		return t, fmt.Errorf("%w: the goal is %s", ErrInvalid, g.Status)
	}
	// Checked again at start, for tasks planned before the rule (H14, M31).
	if err := c.mayAssign(ctx, g.CrewID, []store.WorkTask{t}); err != nil {
		return t, err
	}
	if err := c.allowSpend(ctx, a, g, t); err != nil {
		return t, err
	}
	agent := t.Assignee
	if t.AssigneeKind == store.AssigneeBot {
		if c.Bots == nil {
			return t, fmt.Errorf("%w: bots cannot be assigned on this server yet", ErrInvalid)
		}
		var err error
		if agent, err = c.Bots.Agent(ctx, g.CrewID, t.Assignee); err != nil {
			if errors.Is(err, usage.ErrBudgetSpent) {
				// The bot is at its own cap (P0.13): the task waits, saying so.
				return t, c.refuse(ctx, a, g, t, err)
			}
			return t, fmt.Errorf("%w: bot %s: %v", ErrInvalid, t.Assignee, err)
		}
	}
	now := c.clock()
	t, err := c.Store.UpdateTask(ctx, t.ID, []string{store.TaskReady}, func(t *store.WorkTask) error {
		t.Status, t.Attempts, t.StartedAt, t.FinishedAt = store.TaskRunning, t.Attempts+1, &now, nil
		if strings.HasPrefix(t.LastError, notStarted) {
			t.LastError = ""
		}
		t.SessionID, t.A2ATaskID, t.Report = "", "", nil
		t.Verification = store.Verification{Attempt: t.Attempts}
		return nil
	})
	if err != nil {
		return t, err
	}
	msg, err := c.message(ctx, g, t)
	if err != nil {
		return t, err
	}
	kt, err := c.Sessions.Start(ctx, g.RequesterID, a.ID, agent, msg)
	if err != nil {
		c.log().ErrorContext(ctx, "start task session", "task", t.ID, "agent", agent, "error", err)
		return c.fail(ctx, a, t, "Could not start the session: "+err.Error(), false)
	}
	t, err = c.Store.UpdateTask(ctx, t.ID, []string{store.TaskRunning}, func(t *store.WorkTask) error {
		t.SessionID, t.A2ATaskID = kt.ContextID, kt.ID
		return nil
	})
	if err != nil {
		return t, err
	}
	if t.SessionID != "" {
		// Approvals and usage find the session's requester here.
		if err := c.Store.WatchSession(ctx, store.WatchedSession{SessionID: t.SessionID, Agent: agent, RequesterID: g.RequesterID}); err != nil {
			c.log().WarnContext(ctx, "record task session", "task", t.ID, "error", err)
		}
		// Each attempt's session, so the task's spend survives a retry.
		if err := c.Store.RecordTaskSession(ctx, t.ID, t.SessionID, t.Attempts); err != nil {
			c.log().WarnContext(ctx, "record task attempt", "task", t.ID, "error", err)
		}
	}
	if kt.ID != "" && c.CallbackURL != "" && !hitl.Terminal(kt.State) {
		if err := c.Sessions.Watch(ctx, g.RequesterID, agent, kt.ID, c.CallbackURL); err != nil {
			c.log().WarnContext(ctx, "register push callback", "task", t.ID, "error", err)
		}
	}
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkTaskStarted, ActorID: a.ID, OnBehalfOfID: g.RequesterID, SessionID: t.SessionID,
		TaskID: t.A2ATaskID, AppID: g.AppID, Summary: fmt.Sprintf("Started %q with %s (attempt %d)", t.Title, actorFor(t), t.Attempts),
		Detail: map[string]any{"goalId": g.ID, "workTaskId": t.ID, "agent": agent, "attempt": t.Attempts}})
	if hitl.Terminal(kt.State) {
		return c.sessionEnded(ctx, t, kt.State)
	}
	return t, nil
}

// allowSpend refuses a start whose payer has spent its budget. The task
// stays ready and says why; the refusal is audited once, not on every
// auto-start pass, and returned wrapping usage.ErrBudgetSpent.
func (c *Conductor) allowSpend(ctx context.Context, a Actor, g store.WorkGoal, t store.WorkTask) error {
	if c.Budget == nil {
		return nil
	}
	var err error
	if g.CrewID != "" {
		err = c.Budget.AllowCrew(ctx, g.CrewID)
	} else {
		err = c.Budget.AllowPerson(ctx, g.RequesterID)
	}
	if err == nil {
		return nil
	}
	if !errors.Is(err, usage.ErrBudgetSpent) {
		return fmt.Errorf("check the budget for %q: %w", t.Title, err)
	}
	return c.refuse(ctx, a, g, t, err)
}

// Resume starts again a goal's tasks a spent budget held: on an auto-start
// goal its ready tasks start, each checked against the budget again. Tasks
// of other goals stay ready for a person to start. It returns how many
// tasks are now running that were not before.
func (c *Conductor) Resume(ctx context.Context, goalID string) (int, error) {
	count := func() (int, error) {
		tasks, err := c.Store.ListTasks(ctx, goalID)
		n := 0
		for _, t := range tasks {
			if t.Status == store.TaskRunning {
				n++
			}
		}
		return n, err
	}
	before, err := count()
	if err != nil {
		return 0, err
	}
	if err := c.advance(ctx, goalID); err != nil {
		return 0, err
	}
	after, err := count()
	return max(0, after-before), err
}

// refuse leaves a ready task waiting with a budget refusal as its reason,
// audited once, and returns it wrapped.
func (c *Conductor) refuse(ctx context.Context, a Actor, g store.WorkGoal, t store.WorkTask, err error) error {
	reason := notStarted + err.Error()
	if t.LastError != reason {
		if _, uerr := c.Store.UpdateTask(ctx, t.ID, []string{store.TaskReady}, func(t *store.WorkTask) error {
			t.LastError = reason
			return nil
		}); uerr != nil && !errors.Is(uerr, store.ErrConflict) {
			return uerr
		}
		c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkTaskRefused, ActorID: a.ID, OnBehalfOfID: g.RequesterID, AppID: g.AppID,
			Summary: fmt.Sprintf("%q did not start: %v", t.Title, err), Detail: map[string]any{"goalId": g.ID, "workTaskId": t.ID, "reason": err.Error()}})
	}
	return fmt.Errorf("%q cannot start: %w", t.Title, err)
}

// message is the task's opening message: the goal, the task, what it checks
// if it is a check task, and how to report.
func (c *Conductor) message(ctx context.Context, g store.WorkGoal, t store.WorkTask) (hitl.Message, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "You are working on one task of a Workbench goal. Workbench keeps the plan; you do this task only.\n\n")
	fmt.Fprintf(&b, "Goal: %s\n", g.Title)
	if g.Description != "" {
		fmt.Fprintf(&b, "%s\n", g.Description)
	}
	if g.AppID != "" {
		fmt.Fprintf(&b, "App: %s\n", g.AppID)
	}
	fmt.Fprintf(&b, "\nYour task (%s): %s\n", t.ID, t.Title)
	if t.Instructions != "" {
		fmt.Fprintf(&b, "%s\n", t.Instructions)
	}
	b.WriteString(c.panelContext(ctx, g, t))
	if t.Attempts > 1 && t.LastError != "" {
		fmt.Fprintf(&b, "\nThis is attempt %d. The last attempt did not pass: %s\n", t.Attempts, t.LastError)
	}
	if t.VerifiesTaskID != "" {
		target, err := c.Store.GetTask(ctx, t.VerifiesTaskID)
		if err != nil {
			return hitl.Message{}, err
		}
		report, _ := json.Marshal(target.Report)
		fmt.Fprintf(&b, "\nYou are the independent %s for task %s (%q). Its assignee reported:\n%s\n", checkNoun(t.VerificationKind), target.ID, target.Title, report)
		fmt.Fprintf(&b, "\nWhen you have checked it, call work_report with taskId %q and %s. Your verdict, not its assignee's report, decides whether that task is done.\n",
			t.ID, verdictHint(t.VerificationKind))
	} else {
		fmt.Fprintf(&b, "\nWhen you finish, call work_report with taskId %q, outcome done or failed, and a summary of what you did. Your report does not finish the task: %s.\n",
			t.ID, finishHint(t.VerificationKind))
	}
	return hitl.Message{
		MessageID: t.ID + "-" + strconv.Itoa(t.Attempts),
		Role:      "user",
		Parts:     []hitl.Part{{Text: b.String()}},
		Metadata:  map[string]any{MetadataKey: map[string]any{"goalId": g.ID, "taskId": t.ID, "attempt": t.Attempts}},
	}, nil
}

// MetadataKey marks a task session's opening message.
const MetadataKey = "workbench.work"

func checkNoun(kind string) string {
	switch kind {
	case store.VerifyChecks:
		return "tester"
	case store.VerifyReviewer:
		return "reviewer"
	case store.VerifyVerifier:
		return "Verifier"
	}
	return "checker"
}

func verdictHint(kind string) string {
	if kind == store.VerifyChecks {
		return "checks: the build ID of your build_run_checks run and whether every check passed"
	}
	return "verdict: passed true or false, a summary, and anything that must be fixed"
}

func finishHint(kind string) string {
	switch kind {
	case store.VerifyChecks:
		return "it is done when the app's checks pass in build_run_checks"
	case store.VerifyReviewer:
		return "it is done when a reviewer approves it"
	case store.VerifyVerifier:
		return "it is done when the Verifier has tried it and it works"
	}
	return "it is done when the person it is for signs it off"
}

// Report is what a task session submits through work_report.
type Report struct {
	TaskID  string
	Outcome string // done or failed
	Summary string
	Details map[string]any
	// Checks is a tester's build_run_checks result.
	Checks *ChecksResult
	// Verdict is a reviewer's or the Verifier's judgement.
	Verdict *Verdict
}

// ChecksResult is a build_run_checks run.
type ChecksResult struct {
	BuildID string
	Passed  bool
	Summary string
}

// Verdict is a reviewer's or Verifier's judgement of another task.
type Verdict struct {
	Passed   bool
	Summary  string
	MustFix  []string
	Evidence map[string]any
}

// Report records a task session's report. Only the session running the task
// may report it. A check task's verdict is recorded on the task it checks;
// any other task waits for its independent check.
func (c *Conductor) Report(ctx context.Context, a Actor, r Report) (store.WorkTask, error) {
	t, g, err := c.taskAndGoal(ctx, r.TaskID)
	if err != nil {
		return t, err
	}
	if a.SessionID == "" || a.SessionID != t.SessionID {
		return t, fmt.Errorf("%w: only the session running task %s can report it", ErrPermission, t.ID)
	}
	if r.Outcome != "done" && r.Outcome != "failed" {
		return t, fmt.Errorf("%w: outcome must be done or failed", ErrInvalid)
	}
	report := map[string]any{"outcome": r.Outcome, "summary": r.Summary, "at": c.clock().UTC().Format(time.RFC3339)}
	if len(r.Details) > 0 {
		report["details"] = r.Details
	}
	if r.Checks != nil {
		report["checks"] = map[string]any{"buildId": r.Checks.BuildID, "passed": r.Checks.Passed, "summary": r.Checks.Summary}
	}
	if r.Verdict != nil {
		report["verdict"] = map[string]any{"passed": r.Verdict.Passed, "summary": r.Verdict.Summary, "mustFix": r.Verdict.MustFix}
	}
	var check *store.Check
	if t.VerifiesTaskID != "" && r.Outcome == "done" {
		target, err := c.Store.GetTask(ctx, t.VerifiesTaskID)
		if err != nil {
			return t, err
		}
		if target.Status != store.TaskAwaitingVerification {
			return t, fmt.Errorf("%w: task %s is %s, so there is nothing to check now", ErrInvalid, target.ID, target.Status)
		}
		if check, err = c.verdictCheck(ctx, t, r); err != nil {
			return t, err
		}
	}
	// A session that ended before reporting is already awaiting
	// verification with no report; let it report then.
	from := []string{store.TaskRunning}
	if len(t.Report) == 0 || t.Report["outcome"] == nil {
		from = append(from, store.TaskAwaitingVerification)
	}
	t, err = c.Store.UpdateTask(ctx, t.ID, from, func(t *store.WorkTask) error {
		t.Report = report
		if t.Status == store.TaskRunning {
			t.Status = store.TaskAwaitingVerification
		}
		return nil
	})
	if err != nil {
		return t, err
	}
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkTaskReported, ActorID: actorFor(t), OnBehalfOfID: g.RequesterID, SessionID: t.SessionID,
		TaskID: t.A2ATaskID, AppID: g.AppID, Summary: fmt.Sprintf("%s reported %q %s: %s", actorFor(t), t.Title, r.Outcome, r.Summary),
		Detail: map[string]any{"goalId": g.ID, "workTaskId": t.ID, "report": report}})
	if r.Outcome == "failed" {
		return c.fail(ctx, Actor{ID: actorFor(t), SessionID: t.SessionID}, t, "The assignee reported failure: "+r.Summary, true)
	}
	if check != nil {
		if _, err := c.recordCheck(ctx, Actor{ID: actorFor(t), SessionID: t.SessionID}, t.VerifiesTaskID, *check); err != nil {
			return t, err
		}
		// The check task's product is its verdict, now on the target. It
		// may already have been reset for the target's next attempt.
		return c.finish(ctx, Actor{ID: actorFor(t), SessionID: t.SessionID}, t, "verdict recorded on "+t.VerifiesTaskID)
	}
	if ok, err := c.panelReported(ctx, g, t); ok || err != nil {
		return t, err
	}
	if c.Reported != nil {
		if ok, err := c.Reported(ctx, g, t); ok || err != nil {
			return t, err
		}
	}
	return t, c.advance(ctx, g.ID)
}

// verdictCheck turns a check task's report into the check it records on its
// target, refusing a report that lacks the verdict its kind needs.
func (c *Conductor) verdictCheck(ctx context.Context, t store.WorkTask, r Report) (*store.Check, error) {
	check := store.Check{Kind: t.VerificationKind, RecordedBy: actorFor(t), SourceTaskID: t.ID, At: c.clock().UTC()}
	switch t.VerificationKind {
	case store.VerifyChecks:
		if r.Checks == nil || r.Checks.BuildID == "" {
			return nil, fmt.Errorf("%w: a tester reports checks with the build ID of its build_run_checks run", ErrInvalid)
		}
		check.Passed, check.Summary = r.Checks.Passed, r.Checks.Summary
		check.Evidence = map[string]any{"buildId": r.Checks.BuildID}
		if c.Checks != nil {
			passed, summary, err := c.Checks.ChecksPassed(ctx, r.Checks.BuildID)
			if err != nil {
				return nil, fmt.Errorf("%w: could not read build %s: %v", ErrInvalid, r.Checks.BuildID, err)
			}
			check.Passed, check.Summary = passed, summary
			check.Evidence["confirmed"] = true
		}
	default:
		if r.Verdict == nil {
			return nil, fmt.Errorf("%w: a %s reports a verdict", ErrInvalid, checkNoun(t.VerificationKind))
		}
		check.Passed, check.Summary, check.Evidence = r.Verdict.Passed, r.Verdict.Summary, r.Verdict.Evidence
		if len(r.Verdict.MustFix) > 0 {
			if check.Evidence == nil {
				check.Evidence = map[string]any{}
			}
			check.Evidence["mustFix"] = r.Verdict.MustFix
		}
	}
	if check.Summary == "" {
		check.Summary = r.Summary
	}
	return &check, nil
}

// RecordVerification records a check from outside a task session: a person
// signing off a task whose check is "none", or a platform engineer (or a
// system acting as one, such as CI) recording a check result.
func (c *Conductor) RecordVerification(ctx context.Context, a Actor, taskID string, check store.Check) (store.WorkTask, error) {
	t, g, err := c.taskAndGoal(ctx, taskID)
	if err != nil {
		return t, err
	}
	if !slices.Contains(verificationKinds, check.Kind) {
		return t, fmt.Errorf("%w: unknown check kind %q", ErrInvalid, check.Kind)
	}
	switch {
	case a.Platform:
	case check.Kind == store.VerifyNone && t.VerificationKind == store.VerifyNone && a.ID == g.RequesterID:
	default:
		return t, fmt.Errorf("%w: the person the goal is for signs off tasks without a check; other checks come from their own sessions or a platform engineer", ErrPermission)
	}
	if t.VerifiesTaskID != "" {
		return t, fmt.Errorf("%w: task %s is itself a check; record the result on %s", ErrInvalid, t.ID, t.VerifiesTaskID)
	}
	check.RecordedBy, check.At = a.ID, c.clock().UTC()
	return c.recordCheck(ctx, a, taskID, check)
}

// recordCheck adds a check to the task's current attempt and moves it on:
// to done when its own kind of check passed and nothing failed, to failed
// (and maybe a retry) when a check failed.
func (c *Conductor) recordCheck(ctx context.Context, a Actor, taskID string, check store.Check) (store.WorkTask, error) {
	t, g, err := c.taskAndGoal(ctx, taskID)
	if err != nil {
		return t, err
	}
	if check.SourceTaskID == t.ID {
		return t, fmt.Errorf("%w: a task cannot check itself", ErrInvalid)
	}
	t, err = c.Store.UpdateTask(ctx, taskID, []string{store.TaskAwaitingVerification}, func(t *store.WorkTask) error {
		t.Verification.Attempt = t.Attempts
		t.Verification.Checks = append(t.Verification.Checks, check)
		return nil
	})
	if errors.Is(err, store.ErrConflict) {
		return t, fmt.Errorf("%w: task %s is %s; a check is recorded only while it awaits verification", ErrInvalid, t.ID, t.Status)
	}
	if err != nil {
		return t, err
	}
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkTaskVerification, ActorID: a.ID, OnBehalfOfID: g.RequesterID, SessionID: a.SessionID,
		AppID: g.AppID, Summary: fmt.Sprintf("%s check on %q %s: %s", check.Kind, t.Title, passWord(check.Passed), check.Summary),
		Detail: map[string]any{"goalId": g.ID, "workTaskId": t.ID, "check": check}})
	if !check.Passed {
		return c.fail(ctx, a, t, fmt.Sprintf("The %s check did not pass: %s", check.Kind, check.Summary), true)
	}
	if check.Kind != t.VerificationKind {
		return t, nil
	}
	return c.finish(ctx, a, t, check.Summary)
}

func passWord(ok bool) string {
	if ok {
		return "passed"
	}
	return "failed"
}

// finish marks a task done. Callers have established that its independent
// check passed (or that it is a check task whose verdict is recorded).
func (c *Conductor) finish(ctx context.Context, a Actor, t store.WorkTask, summary string) (store.WorkTask, error) {
	now := c.clock()
	t, err := c.Store.UpdateTask(ctx, t.ID, []string{store.TaskAwaitingVerification}, func(t *store.WorkTask) error {
		t.Status, t.FinishedAt, t.LastError = store.TaskDone, &now, ""
		if t.VerifiesTaskID == "" {
			t.Verification.Passed = new(true)
		}
		return nil
	})
	if errors.Is(err, store.ErrConflict) {
		// Moved on meanwhile (reset for a retry, say): nothing to finish.
		return t, nil
	}
	if err != nil {
		return t, err
	}
	g, _ := c.Store.GetGoal(ctx, t.GoalID)
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkTaskDone, ActorID: a.ID, OnBehalfOfID: g.RequesterID, SessionID: t.SessionID,
		TaskID: t.A2ATaskID, AppID: g.AppID, Summary: fmt.Sprintf("%q is done: %s", t.Title, summary), Detail: map[string]any{"goalId": g.ID, "workTaskId": t.ID}})
	return t, c.advance(ctx, t.GoalID)
}

// fail marks the current attempt failed. With retry, and attempts left, the
// task goes straight back to ready (and starts again on an auto-start goal);
// its check tasks are reset so they check the next attempt.
func (c *Conductor) fail(ctx context.Context, a Actor, t store.WorkTask, reason string, retry bool) (store.WorkTask, error) {
	now := c.clock()
	t, err := c.Store.UpdateTask(ctx, t.ID, []string{store.TaskRunning, store.TaskAwaitingVerification}, func(t *store.WorkTask) error {
		t.Status, t.FinishedAt, t.LastError = store.TaskFailed, &now, reason
		t.Verification.Passed = new(false)
		return nil
	})
	if errors.Is(err, store.ErrConflict) {
		return t, nil
	}
	if err != nil {
		return t, err
	}
	g, _ := c.Store.GetGoal(ctx, t.GoalID)
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkTaskFailed, ActorID: a.ID, OnBehalfOfID: g.RequesterID, SessionID: t.SessionID,
		TaskID: t.A2ATaskID, AppID: g.AppID, Summary: fmt.Sprintf("%q failed (attempt %d of %d): %s", t.Title, t.Attempts, t.MaxAttempts, reason),
		Detail: map[string]any{"goalId": g.ID, "workTaskId": t.ID, "attempt": t.Attempts}})
	if retry && t.Attempts < t.MaxAttempts {
		return c.retry(ctx, System, g, t, "automatic retry")
	}
	return t, c.advance(ctx, t.GoalID)
}

// RetryTask sends a failed or cancelled task back to ready. A person may
// retry past the automatic limit.
func (c *Conductor) RetryTask(ctx context.Context, a Actor, taskID string) (store.WorkTask, error) {
	t, g, err := c.taskAndGoal(ctx, taskID)
	if err != nil {
		return t, err
	}
	if !mayAct(a, g) {
		return t, fmt.Errorf("%w: only the person the goal is for, or a platform engineer, can retry its tasks", ErrPermission)
	}
	if t.Status != store.TaskFailed && t.Status != store.TaskCancelled {
		return t, fmt.Errorf("%w: task is %s; only a failed or cancelled task can be retried", ErrInvalid, t.Status)
	}
	if g.Status != store.GoalOpen {
		if err := c.Store.SetGoalStatus(ctx, g.ID, store.GoalOpen); err != nil {
			return t, err
		}
		g.Status = store.GoalOpen
	}
	return c.retry(ctx, a, g, t, "retried by "+a.ID)
}

func (c *Conductor) retry(ctx context.Context, a Actor, g store.WorkGoal, t store.WorkTask, why string) (store.WorkTask, error) {
	t, err := c.Store.UpdateTask(ctx, t.ID, []string{store.TaskFailed, store.TaskCancelled}, func(t *store.WorkTask) error {
		// Readiness is decided by advance; pending is always safe.
		t.Status, t.FinishedAt = store.TaskPending, nil
		return nil
	})
	if err != nil {
		return t, err
	}
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkTaskRetried, ActorID: a.ID, OnBehalfOfID: g.RequesterID, AppID: g.AppID,
		Summary: fmt.Sprintf("%q will run again (%s)", t.Title, why), Detail: map[string]any{"goalId": g.ID, "workTaskId": t.ID, "lastError": t.LastError}})
	if err := c.resetChecks(ctx, a, g, t.ID); err != nil {
		return t, err
	}
	if err := c.advance(ctx, g.ID); err != nil {
		return t, err
	}
	return c.Store.GetTask(ctx, t.ID)
}

// resetChecks sends a task's check tasks back to pending, cancelling any
// that are running: they checked an attempt that no longer counts.
func (c *Conductor) resetChecks(ctx context.Context, a Actor, g store.WorkGoal, targetID string) error {
	tasks, err := c.Store.ListTasks(ctx, g.ID)
	if err != nil {
		return err
	}
	for _, ct := range tasks {
		if ct.VerifiesTaskID != targetID || ct.Status == store.TaskCancelled || ct.Status == store.TaskPending {
			continue
		}
		if ct.Status == store.TaskRunning {
			c.cancelSession(ctx, a, g, ct)
		}
		if _, err := c.Store.UpdateTask(ctx, ct.ID, nil, func(t *store.WorkTask) error {
			t.Status, t.Report, t.FinishedAt = store.TaskPending, nil, nil
			t.Verification = store.Verification{}
			return nil
		}); err != nil {
			return err
		}
		c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkTaskReset, ActorID: a.ID, OnBehalfOfID: g.RequesterID, AppID: g.AppID,
			Summary: fmt.Sprintf("%q will check the next attempt of %s", ct.Title, targetID), Detail: map[string]any{"goalId": g.ID, "workTaskId": ct.ID}})
	}
	return nil
}

func (c *Conductor) cancelSession(ctx context.Context, a Actor, g store.WorkGoal, t store.WorkTask) {
	if t.A2ATaskID == "" {
		return
	}
	agent := t.Assignee
	if ws, err := c.Store.GetWatchedSession(ctx, t.SessionID); err == nil {
		agent = ws.Agent
	}
	if err := c.Sessions.Cancel(ctx, g.RequesterID, a.ID, agent, t.A2ATaskID); err != nil {
		c.log().WarnContext(ctx, "cancel task session", "task", t.ID, "error", err)
	}
}

// CancelTask stops a task that has not finished, and its session if running.
func (c *Conductor) CancelTask(ctx context.Context, a Actor, taskID, reason string) (store.WorkTask, error) {
	t, g, err := c.taskAndGoal(ctx, taskID)
	if err != nil {
		return t, err
	}
	if !mayAct(a, g) {
		return t, fmt.Errorf("%w: only the person the goal is for, or a platform engineer, can cancel its tasks", ErrPermission)
	}
	return c.cancel(ctx, a, g, t, reason)
}

func (c *Conductor) cancel(ctx context.Context, a Actor, g store.WorkGoal, t store.WorkTask, reason string) (store.WorkTask, error) {
	now := c.clock()
	running := t.Status == store.TaskRunning
	t, err := c.Store.UpdateTask(ctx, t.ID, []string{store.TaskPending, store.TaskReady, store.TaskRunning, store.TaskAwaitingVerification},
		func(t *store.WorkTask) error {
			t.Status, t.FinishedAt, t.LastError = store.TaskCancelled, &now, reason
			return nil
		})
	if errors.Is(err, store.ErrConflict) {
		return t, fmt.Errorf("%w: task is already %s", ErrInvalid, t.Status)
	}
	if err != nil {
		return t, err
	}
	if running {
		c.cancelSession(ctx, a, g, t)
	}
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkTaskCancelled, ActorID: a.ID, OnBehalfOfID: g.RequesterID, SessionID: t.SessionID,
		TaskID: t.A2ATaskID, AppID: g.AppID, Summary: fmt.Sprintf("Cancelled %q: %s", t.Title, firstNonEmpty(reason, "no reason given")),
		Detail: map[string]any{"goalId": g.ID, "workTaskId": t.ID}})
	return t, c.advance(ctx, g.ID)
}

// ObserveSession is called when kagent reports on an A2A task (a push
// notification, or the sweeper). If the task is the one a work task's
// current attempt started, its state is read back from kagent, which is the
// source of truth, and the work task follows it.
func (c *Conductor) ObserveSession(ctx context.Context, sessionID, a2aTaskID string) error {
	t, err := c.Store.TaskBySession(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		return nil // not a task session
	}
	if err != nil {
		return err
	}
	if t.Status != store.TaskRunning || t.A2ATaskID == "" || (a2aTaskID != "" && t.A2ATaskID != a2aTaskID) {
		return nil
	}
	g, err := c.Store.GetGoal(ctx, t.GoalID)
	if err != nil {
		return err
	}
	agent := t.Assignee
	if ws, err := c.Store.GetWatchedSession(ctx, t.SessionID); err == nil {
		agent = ws.Agent
	}
	kt, err := c.Sessions.Task(ctx, g.RequesterID, agent, t.A2ATaskID)
	if err != nil {
		return err
	}
	if !hitl.Terminal(kt.State) {
		return nil
	}
	_, err = c.sessionEnded(ctx, t, kt.State)
	return err
}

// sessionEnded moves a running task whose session finished. A completed
// session without a report still only reaches awaiting verification.
func (c *Conductor) sessionEnded(ctx context.Context, t store.WorkTask, state string) (store.WorkTask, error) {
	if state != hitl.StateCompleted {
		return c.fail(ctx, System, t, "The session ended as "+strings.ToLower(strings.TrimPrefix(state, "TASK_STATE_")), true)
	}
	t, err := c.Store.UpdateTask(ctx, t.ID, []string{store.TaskRunning}, func(t *store.WorkTask) error {
		t.Status = store.TaskAwaitingVerification
		return nil
	})
	if errors.Is(err, store.ErrConflict) {
		return t, nil
	}
	if err != nil {
		return t, err
	}
	g, _ := c.Store.GetGoal(ctx, t.GoalID)
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkTaskReported, ActorID: System.ID, OnBehalfOfID: g.RequesterID, SessionID: t.SessionID,
		TaskID: t.A2ATaskID, AppID: g.AppID, Summary: fmt.Sprintf("The session for %q finished without a report", t.Title),
		Detail: map[string]any{"goalId": g.ID, "workTaskId": t.ID}})
	if t.VerifiesTaskID != "" {
		// A check that ended without a verdict checked nothing.
		return c.fail(ctx, System, t, "The check finished without a verdict", true)
	}
	if ok, err := c.panelReported(ctx, g, t); ok || err != nil {
		return t, err
	}
	return t, c.advance(ctx, g.ID)
}

// advance makes pending tasks ready when their dependencies are met,
// cancels those whose dependencies were cancelled, starts ready tasks on an
// auto-start goal, and settles the goal's status.
func (c *Conductor) advance(ctx context.Context, goalID string) error {
	g, err := c.Store.GetGoal(ctx, goalID)
	if err != nil {
		return err
	}
	if g.Status != store.GoalOpen {
		return nil
	}
	for range 50 { // each pass may unblock more; a plan is far shallower than this
		tasks, err := c.Store.ListTasks(ctx, goalID)
		if err != nil {
			return err
		}
		byID := map[string]store.WorkTask{}
		for _, t := range tasks {
			byID[t.ID] = t
		}
		changed := false
		for _, t := range tasks {
			if t.Status != store.TaskPending {
				continue
			}
			met, blocked := true, ""
			for _, d := range t.DependsOn {
				dep := byID[d]
				switch {
				case dep.Status == store.TaskCancelled:
					blocked = dep.Title
				case dep.Status == store.TaskDone:
				case d == t.VerifiesTaskID && dep.Status == store.TaskAwaitingVerification:
				default:
					met = false
				}
			}
			if blocked != "" {
				if _, err := c.cancel(ctx, System, g, t, fmt.Sprintf("it depends on %q, which was cancelled", blocked)); err != nil && !errors.Is(err, ErrInvalid) {
					return err
				}
				return nil // cancel advanced the goal itself
			}
			if !met {
				continue
			}
			if _, err := c.Store.UpdateTask(ctx, t.ID, []string{store.TaskPending}, func(t *store.WorkTask) error {
				t.Status = store.TaskReady
				return nil
			}); err != nil {
				if errors.Is(err, store.ErrConflict) {
					continue
				}
				return err
			}
			changed = true
			c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkTaskReady, ActorID: System.ID, OnBehalfOfID: g.RequesterID, AppID: g.AppID,
				Summary: fmt.Sprintf("%q is ready", t.Title), Detail: map[string]any{"goalId": g.ID, "workTaskId": t.ID}})
		}
		if !changed {
			break
		}
	}
	tasks, err := c.Store.ListTasks(ctx, goalID)
	if err != nil {
		return err
	}
	if g.AutoStart {
		for _, t := range tasks {
			if t.Status != store.TaskReady {
				continue
			}
			if _, err := c.start(ctx, System, g, t); err != nil && !errors.Is(err, store.ErrConflict) {
				c.log().WarnContext(ctx, "auto-start task", "task", t.ID, "error", err)
			}
		}
		if tasks, err = c.Store.ListTasks(ctx, goalID); err != nil {
			return err
		}
	}
	return c.settle(ctx, g, tasks)
}

// settle closes a goal when nothing is left to do: done when every task is
// done or cancelled (and at least one is done), failed when a task failed
// with no automatic retry left.
func (c *Conductor) settle(ctx context.Context, g store.WorkGoal, tasks []store.WorkTask) error {
	if len(tasks) == 0 {
		return nil
	}
	// Pending tasks only count while something can still move: once advance
	// has run, a pending task with nothing active is waiting on a failure.
	done, active, pending, failed := 0, 0, 0, ""
	for _, t := range tasks {
		switch t.Status {
		case store.TaskDone:
			done++
		case store.TaskCancelled:
		case store.TaskFailed:
			failed = t.Title
		case store.TaskPending:
			pending++
		default:
			active++
		}
	}
	status := ""
	switch {
	case active > 0, pending > 0 && failed == "":
		return nil
	case failed != "":
		status = store.GoalFailed
	case done > 0:
		status = store.GoalDone
	default:
		status = store.GoalCancelled
	}
	if err := c.Store.SetGoalStatus(ctx, g.ID, status); err != nil {
		return err
	}
	summary := fmt.Sprintf("Goal %q is %s", g.Title, status)
	if failed != "" {
		summary += fmt.Sprintf(" (%q failed)", failed)
	}
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.WorkGoalFinished, ActorID: System.ID, OnBehalfOfID: g.RequesterID, AppID: g.AppID,
		Summary: summary, Detail: map[string]any{"goalId": g.ID, "status": status}})
	c.panelSettled(ctx, g, status, tasks)
	return nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
