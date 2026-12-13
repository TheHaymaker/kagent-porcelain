package mcptools

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Work ledger tools (ADR 0008).
const (
	ToolWorkPlan   = "work_plan"
	ToolWorkReport = "work_report"
	ToolWorkBoard  = "work_board"
)

func (t *Tools) registerWork(s *mcp.Server) {
	if t.Work == nil {
		return
	}
	no := new(false)
	mcp.AddTool(s, &mcp.Tool{Name: ToolWorkPlan, Title: "Plan work",
		Description: "Propose tasks for a goal on the Workbench work ledger. Each task runs as its own agent session that Workbench starts, " +
			"and is done only when an independent check passes (checks = build_run_checks, reviewer, verifier, or none = the requester signs it off). " +
			"Without goalId, creates a goal for the requester. With goalId, adds to a goal your own task belongs to. " +
			"phases adds build phases (builder, tester, reviewer and Verifier tasks); tasks adds individual tasks, which name each other by key.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: no}}, t.workPlan)
	mcp.AddTool(s, &mcp.Tool{Name: ToolWorkReport, Title: "Report your task",
		Description: "Report the work-ledger task this conversation was started for: outcome done or failed and a summary. A tester includes checks " +
			"(the build ID of its build_run_checks run and whether all passed); a reviewer or Verifier includes a verdict on the task it checks. " +
			"Your report never finishes your own task: an independent check does.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, IdempotentHint: true, OpenWorldHint: no}}, t.workReport)
	mcp.AddTool(s, &mcp.Tool{Name: ToolWorkBoard, Title: "Read the board",
		Description: "Read the work ledger's board: a goal's tasks with their status, assignee, attempts and checks. " +
			"Give goalId or appId; with neither, the goal of the task this conversation is running.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no}}, t.workBoard)
}

// workActor names the calling session's agent for attribution.
func (t *Tools) workActor(ctx context.Context, c identity.Caller) ledger.Actor {
	id := c.ID
	if ws, err := t.Store.GetWatchedSession(ctx, c.RuntimeSessionID); err == nil && ws.Agent != "" {
		id = "agent:" + ws.Agent
	}
	return ledger.Actor{ID: id, SessionID: c.RuntimeSessionID}
}

// PhaseInput is one build phase for work_plan.
type PhaseInput struct {
	Title        string `json:"title"`
	Instructions string `json:"instructions,omitempty" jsonschema:"what this phase builds, what the requester can try, and its checks"`
}

// TaskInput is one task for work_plan.
type TaskInput struct {
	Key          string   `json:"key" jsonschema:"a short name other tasks in this call use to refer to it"`
	Title        string   `json:"title"`
	Instructions string   `json:"instructions,omitempty"`
	AssigneeKind string   `json:"assigneeKind,omitempty" jsonschema:"agent (default) or bot"`
	Assignee     string   `json:"assignee" jsonschema:"agent as namespace/name, or a bot name"`
	DependsOn    []string `json:"dependsOn,omitempty" jsonschema:"keys from this call, or existing task IDs"`
	Verification string   `json:"verification,omitempty" jsonschema:"checks, reviewer, verifier or none"`
	Verifies     string   `json:"verifies,omitempty" jsonschema:"makes this a check task for that task (key or ID)"`
	MaxAttempts  int      `json:"maxAttempts,omitempty"`
	Deliverable  string   `json:"deliverable,omitempty" jsonschema:"app, report, connector or change, when this task is one of the goal's deliverables; the board shows a lane for each"`
}

// PlanInput is work_plan's input.
type PlanInput struct {
	GoalID      string       `json:"goalId,omitempty" jsonschema:"add to this goal; omit to create one"`
	Title       string       `json:"title,omitempty" jsonschema:"the new goal's title"`
	Description string       `json:"description,omitempty"`
	AppID       string       `json:"appId,omitempty" jsonschema:"the requester's app the goal is for"`
	AutoStart   bool         `json:"autoStart,omitempty" jsonschema:"start tasks as soon as they are ready"`
	Phases      []PhaseInput `json:"phases,omitempty"`
	Tasks       []TaskInput  `json:"tasks,omitempty"`
}

// TaskOut is a task as agents see it.
type TaskOut struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Phase        string   `json:"phase,omitempty"`
	Status       string   `json:"status"`
	Assignee     string   `json:"assignee"`
	DependsOn    []string `json:"dependsOn,omitempty"`
	Verifies     string   `json:"verifies,omitempty"`
	Verification string   `json:"verification"`
	Outcome      string   `json:"outcome,omitempty" jsonschema:"passed or failed, once the checks decided"`
	Attempts     int      `json:"attempts"`
	LastError    string   `json:"lastError,omitempty"`
	Summary      string   `json:"summary,omitempty" jsonschema:"the assignee's reported summary"`
	Deliverable  string   `json:"deliverable,omitempty" jsonschema:"app, report, connector or change, for a task that is one of the goal's deliverables"`
}

// PlanOutput is work_plan's result.
type PlanOutput struct {
	GoalID string    `json:"goalId"`
	Tasks  []TaskOut `json:"tasks"`
}

func taskOut(t store.WorkTask) TaskOut {
	out := TaskOut{ID: t.ID, Title: t.Title, Phase: t.Phase, Status: t.Status, Assignee: t.AssigneeKind + ":" + t.Assignee, DependsOn: t.DependsOn,
		Verifies: t.VerifiesTaskID, Verification: t.VerificationKind, Attempts: t.Attempts, LastError: t.LastError, Deliverable: t.Deliverable}
	if p := t.Verification.Passed; p != nil {
		out.Outcome = "failed"
		if *p {
			out.Outcome = "passed"
		}
	}
	out.Summary, _ = t.Report["summary"].(string)
	return out
}

func specs(in []TaskInput) []ledger.TaskSpec {
	out := make([]ledger.TaskSpec, 0, len(in))
	for _, t := range in {
		out = append(out, ledger.TaskSpec{Key: t.Key, Title: t.Title, Instructions: t.Instructions, AssigneeKind: t.AssigneeKind,
			Assignee: t.Assignee, DependsOn: t.DependsOn, VerificationKind: t.Verification, Verifies: t.Verifies, MaxAttempts: t.MaxAttempts, Deliverable: t.Deliverable})
	}
	return out
}

func (t *Tools) workPlan(ctx context.Context, _ *mcp.CallToolRequest, in PlanInput) (*mcp.CallToolResult, PlanOutput, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, PlanOutput{}, err
	}
	actor := t.workActor(ctx, c)
	if in.GoalID == "" {
		if in.AppID != "" {
			if _, err := t.ownedApp(ctx, c, in.AppID); err != nil {
				return nil, PlanOutput{}, err
			}
		}
		all := specs(in.Tasks)
		if len(in.Phases) > 0 {
			phases, err := t.phaseSpecs(in.Phases, nil, 1)
			if err != nil {
				return nil, PlanOutput{}, err
			}
			all = append(phases, all...)
		}
		g, tasks, err := t.Work.CreateGoal(ctx, actor, ledger.GoalSpec{Title: in.Title, Description: in.Description, AppID: in.AppID,
			RequesterID: c.CreatorID, AutoStart: in.AutoStart, Tasks: all})
		if err != nil {
			return nil, PlanOutput{}, err
		}
		return nil, planOut(g.ID, tasks), nil
	}
	// Only a session working on the goal (its planner, say) may extend it.
	own, err := t.Store.TaskBySession(ctx, c.RuntimeSessionID)
	if err != nil || own.GoalID != in.GoalID {
		return nil, PlanOutput{}, fmt.Errorf("goal %s is not one this conversation is working on", in.GoalID)
	}
	existing, err := t.Store.ListTasks(ctx, in.GoalID)
	if err != nil {
		return nil, PlanOutput{}, err
	}
	// New phases follow the goal's last build, and number on from it.
	var after []string
	n := 1
	for _, e := range existing {
		if e.Phase == "builder" {
			after = []string{e.ID}
			n++
		}
	}
	all := specs(in.Tasks)
	if len(in.Phases) > 0 {
		phases, err := t.phaseSpecs(in.Phases, after, n)
		if err != nil {
			return nil, PlanOutput{}, err
		}
		all = append(phases, all...)
	}
	tasks, err := t.Work.Plan(ctx, actor, in.GoalID, all)
	if err != nil {
		return nil, PlanOutput{}, err
	}
	return nil, planOut(in.GoalID, tasks), nil
}

// phaseSpecs expands phases into the template's tasks, each phase after the
// previous one's build.
func (t *Tools) phaseSpecs(phases []PhaseInput, after []string, n int) ([]ledger.TaskSpec, error) {
	var out []ledger.TaskSpec
	for i, p := range phases {
		key := "p" + strconv.Itoa(n+i)
		title := p.Title
		if title == "" {
			title = "Phase " + strconv.Itoa(n+i)
		}
		tasks, err := ledger.PhaseTasks(t.Work.Phases, key, title, p.Instructions, after)
		if err != nil {
			return nil, err
		}
		out = append(out, tasks...)
		after = []string{tasks[0].Key}
	}
	return out, nil
}

func planOut(goalID string, tasks []store.WorkTask) PlanOutput {
	out := PlanOutput{GoalID: goalID, Tasks: []TaskOut{}}
	for _, t := range tasks {
		out.Tasks = append(out.Tasks, taskOut(t))
	}
	return out
}

// ReportInput is work_report's input.
type ReportInput struct {
	TaskID  string         `json:"taskId"`
	Outcome string         `json:"outcome" jsonschema:"done or failed"`
	Summary string         `json:"summary"`
	Details map[string]any `json:"details,omitempty" jsonschema:"commit, image, URLs, files changed: whatever the next task needs"`
	Checks  *struct {
		BuildID string `json:"buildId"`
		Passed  bool   `json:"passed"`
		Summary string `json:"summary,omitempty"`
	} `json:"checks,omitempty" jsonschema:"a tester's build_run_checks result"`
	Verdict *struct {
		Passed   bool           `json:"passed"`
		Summary  string         `json:"summary"`
		MustFix  []string       `json:"mustFix,omitempty"`
		Evidence map[string]any `json:"evidence,omitempty" jsonschema:"screenshots and the steps tried"`
	} `json:"verdict,omitempty" jsonschema:"a reviewer's or the Verifier's judgement of the task it checks"`
}

func (t *Tools) workReport(ctx context.Context, _ *mcp.CallToolRequest, in ReportInput) (*mcp.CallToolResult, TaskOut, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, TaskOut{}, err
	}
	r := ledger.Report{TaskID: in.TaskID, Outcome: in.Outcome, Summary: in.Summary, Details: in.Details}
	if in.Checks != nil {
		r.Checks = &ledger.ChecksResult{BuildID: in.Checks.BuildID, Passed: in.Checks.Passed, Summary: in.Checks.Summary}
	}
	if in.Verdict != nil {
		r.Verdict = &ledger.Verdict{Passed: in.Verdict.Passed, Summary: in.Verdict.Summary, MustFix: in.Verdict.MustFix, Evidence: in.Verdict.Evidence}
	}
	task, err := t.Work.Report(ctx, t.workActor(ctx, c), r)
	if errors.Is(err, store.ErrNotFound) {
		return nil, TaskOut{}, fmt.Errorf("no task %s", in.TaskID)
	}
	if err != nil {
		return nil, TaskOut{}, err
	}
	return nil, taskOut(task), nil
}

// BoardInput is work_board's input.
type BoardInput struct {
	GoalID string `json:"goalId,omitempty"`
	AppID  string `json:"appId,omitempty"`
}

// GoalOut is a goal as agents see it.
type GoalOut struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

// BoardOutput is work_board's result: goals, and tasks in board order.
type BoardOutput struct {
	Goals []GoalOut `json:"goals"`
	Tasks []TaskOut `json:"tasks"`
}

func (t *Tools) workBoard(ctx context.Context, _ *mcp.CallToolRequest, in BoardInput) (*mcp.CallToolResult, BoardOutput, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, BoardOutput{}, err
	}
	scope := ledger.BoardScope{GoalID: in.GoalID, AppID: in.AppID}
	switch {
	case in.GoalID != "":
		g, err := t.Store.GetGoal(ctx, in.GoalID)
		if err != nil || g.RequesterID != c.CreatorID {
			return nil, BoardOutput{}, fmt.Errorf("no goal %s for this requester", in.GoalID)
		}
		scope.AppID = ""
	case in.AppID != "":
		if _, err := t.ownedApp(ctx, c, in.AppID); err != nil {
			return nil, BoardOutput{}, err
		}
	default:
		own, err := t.Store.TaskBySession(ctx, c.RuntimeSessionID)
		if err != nil {
			return nil, BoardOutput{}, errors.New("this conversation is not running a task; give goalId or appId")
		}
		scope.GoalID = own.GoalID
	}
	b, err := t.Work.Board(ctx, scope)
	if err != nil {
		return nil, BoardOutput{}, err
	}
	out := BoardOutput{Goals: []GoalOut{}, Tasks: []TaskOut{}}
	for _, g := range b.Goals {
		out.Goals = append(out.Goals, GoalOut{ID: g.ID, Title: g.Title, Status: g.Status})
	}
	for _, col := range b.Columns {
		for _, task := range col.Tasks {
			out.Tasks = append(out.Tasks, taskOut(task))
		}
	}
	return nil, out, nil
}
