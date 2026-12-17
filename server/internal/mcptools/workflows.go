package mcptools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/workflow"
)

// Words to graph (P6.5). The Concierge turns a sentence ("when a GitLab bug
// comes in, fix it and have it reviewed") into a workflow graph and saves
// it as a draft for the person to check on the canvas. It only ever saves
// a draft: there is no tool that publishes, and publishing is a person's
// request that the approval reviewer and maintainers decide (P6.2).

const (
	// ToolWorkflowBlocks lists what a crew's workflow can be made of.
	ToolWorkflowBlocks = "workflow_blocks"
	// ToolWorkflowDraft saves a workflow graph as a draft.
	ToolWorkflowDraft = "workflow_draft"
)

// WorkflowBlocksInput is workflow_blocks' input.
type WorkflowBlocksInput struct {
	Crew string `json:"crew,omitempty" jsonschema:"the crew's ID or short name; leave out for this conversation's crew"`
}

// WorkflowBot is one of the crew's bots a step can name.
type WorkflowBot struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Goal        string `json:"goal,omitempty"`
	// Autonomy is the bot's own level; a step may lower it, never raise it.
	Autonomy string `json:"autonomy"`
	Status   string `json:"status"`
}

// WorkflowTool is a connector tool the crew may use ("*" is every tool of
// the server).
type WorkflowTool struct {
	Server string `json:"server"`
	Tool   string `json:"tool"`
}

// WorkflowDraftRef is a workflow the crew already has.
type WorkflowDraftRef struct {
	WorkflowID string `json:"workflowId"`
	Name       string `json:"name"`
	Status     string `json:"status"`
}

// WorkflowBlocksOutput is workflow_blocks' result.
type WorkflowBlocksOutput struct {
	CrewID    string             `json:"crewId"`
	Crew      string             `json:"crew"`
	Bots      []WorkflowBot      `json:"bots"`
	Tools     []WorkflowTool     `json:"tools"`
	Workflows []WorkflowDraftRef `json:"workflows"`
}

// WorkflowDraftInput is workflow_draft's input.
type WorkflowDraftInput struct {
	Crew string `json:"crew,omitempty" jsonschema:"the crew's ID or short name; leave out for this conversation's crew"`
	// WorkflowID revises a draft this tool made earlier.
	WorkflowID  string                 `json:"workflowId,omitempty" jsonschema:"a draft to replace, from an earlier workflow_draft; leave out for a new workflow"`
	Name        string                 `json:"name,omitempty" jsonschema:"for a new workflow: 3 to 40 lower-case letters, digits and hyphens, starting with a letter"`
	Description string                 `json:"description" jsonschema:"one sentence, in the person's words, saying what the workflow does"`
	Nodes       []library.WorkflowNode `json:"nodes" jsonschema:"the steps; exactly one source, and at least one bot"`
	Edges       []library.WorkflowEdge `json:"edges" jsonschema:"which step follows which"`
}

// WorkflowDraftIssue is one thing wrong with a draft, for the person.
type WorkflowDraftIssue struct {
	// Severity is error (it cannot be published until fixed) or warning.
	Severity string `json:"severity"`
	NodeID   string `json:"nodeId,omitempty"`
	Message  string `json:"message"`
}

// WorkflowDraftOutput is workflow_draft's result.
type WorkflowDraftOutput struct {
	WorkflowID string `json:"workflowId"`
	Name       string `json:"name"`
	// Status is always draft: this tool never publishes.
	Status string `json:"status"`
	// OpenAt is the canvas page for the draft, a path in Workbench.
	OpenAt string `json:"openAt"`
	// Valid says the draft has no errors and could be sent for review as
	// it is, by the person, on the canvas.
	Valid  bool                 `json:"valid"`
	Issues []WorkflowDraftIssue `json:"issues"`
}

func (t *Tools) registerWorkflows(s *mcp.Server) {
	if t.Workflows == nil || t.Library == nil {
		return
	}
	no := new(false)
	mcp.AddTool(s, &mcp.Tool{Name: ToolWorkflowBlocks, Title: "What a workflow can use",
		Description: "List what a workflow for a crew can be made of: the crew's bots (a bot step names one by its name), the connector tools the crew may use, " +
			"and the workflows it already has. Call it before workflow_draft, so the draft names bots the crew really has.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no}}, t.workflowBlocks)
	mcp.AddTool(s, &mcp.Tool{Name: ToolWorkflowDraft, Title: "Draft a workflow",
		Description: "Save a workflow graph as a draft in a crew, for the person to check and change on the canvas. It never publishes and nothing runs: " +
			"publishing is the person's own request, on the canvas, which a reviewer decides. " +
			"A workflow is nodes joined by edges. Node kinds: source (where work comes in: trigger.source is gitlab, jira, alert, teams, schedule (with trigger.schedule, a cron expression) or manual; " +
			"trigger.events such as issue_opened or pipeline_failed; match by label, component, pipeline, alert, project), bot (bot: one of the crew's bots by name; instruction: what to do at this step), " +
			"connector_tool (server and tool), data_query (dataset, and optionally query), condition (question; each edge out of it has when: the answer it is for), " +
			"person_approval (approver: maintainers or requester), output (target: draft_merge_request, report_card, merge_request_note, jira_comment, teams_reply or none). " +
			"Give every node a short id and a label people will read. Edges go from to; an edge with retry (1 to 5) goes back from a checking bot to the bot it checks; " +
			"an edge with onRequest true leads to a step that only runs when someone asks. " +
			"Returns where to open the draft and what is wrong with it, if anything; say those problems to the person in plain words.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: no}}, t.workflowDraft)
}

// requester is the person a runtime call is for, as a caller with their
// directory groups, so crew membership through a group counts.
func (t *Tools) requester(ctx context.Context, c identity.Caller) identity.Caller {
	as := identity.Caller{ID: c.CreatorID, Surface: "agent"}
	if p, err := t.Store.GetPerson(ctx, c.CreatorID); err == nil {
		as.Groups = p.Groups
	}
	return as
}

// workflowCrew picks the crew a workflow tool call is about: the one
// named, else the crew of the bot running this conversation, else the
// person's only crew. The person must belong to it.
func (t *Tools) workflowCrew(ctx context.Context, c identity.Caller, ref string) (store.Crew, error) {
	return t.crewFor(ctx, c, ref, "a workflow")
}

// crewFor is workflowCrew for anything that belongs to one crew; what
// names it ("a workflow", "a bot") in what the model is told.
//
// When the crew is unclear, or the person names one they are not in, the
// error says what to ask them, with their own crews to choose from, so the
// agent asks rather than showing the error.
func (t *Tools) crewFor(ctx context.Context, c identity.Caller, ref, what string) (store.Crew, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" && t.Bots != nil {
		if b, err := t.Bots.ForSession(ctx, c.RuntimeSessionID); err == nil && b.CrewID != "" {
			ref = b.CrewID
		}
	}
	if ref == "" {
		mine, err := t.creatorCrews(ctx, c.CreatorID)
		if err != nil {
			return store.Crew{}, err
		}
		switch len(mine) {
		case 0:
			return store.Crew{}, fmt.Errorf("the person is not in a crew, and %s belongs to one. %s", what, newCrewHint)
		case 1:
			return mine[0], nil
		default:
			return store.Crew{}, fmt.Errorf("ask the person which of their crews %s is for (%s), then call again with that crew's short name as crew. "+
				"If they name a crew that is not one of these, tell them it does not exist yet. %s", what, crewSlugs(mine), newCrewHint)
		}
	}
	cr, err := t.Store.GetCrew(ctx, ref)
	if errors.Is(err, store.ErrNotFound) {
		cr, err = t.Store.GetCrewBySlug(ctx, ref)
	}
	if err == nil && !cr.Archived && t.inCrew(ctx, c.CreatorID, cr.ID) {
		return cr, nil
	}
	// Not saying whether such a crew exists: a crew the person is not in is
	// not theirs to learn of. Their own crews are, and a crew's display name
	// ("My work") is accepted for its short name.
	mine, lerr := t.creatorCrews(ctx, c.CreatorID)
	if lerr != nil {
		return store.Crew{}, lerr
	}
	for _, m := range mine {
		if strings.EqualFold(m.Name, ref) || strings.EqualFold(m.Slug, ref) {
			return m, nil
		}
	}
	if len(mine) == 0 {
		return store.Crew{}, fmt.Errorf("the person has no crew called %q and is not in any crew. Tell them so; %s", ref, newCrewHint)
	}
	return store.Crew{}, fmt.Errorf("the person has no crew called %q. Tell them so, and ask whether %s is for one of their crews (%s) instead. %s",
		ref, what, crewSlugs(mine), newCrewHint)
}

// newCrewHint says how a crew is made: there is no tool for it.
const newCrewHint = "A new crew is made on Workbench's Crews page with New crew, by a platform engineer; no tool here makes one, so do not try to."

// creatorCrews lists the crews a person is in, directly or through a
// directory group, by short name, leaving out archived ones.
func (t *Tools) creatorCrews(ctx context.Context, personID string) ([]store.Crew, error) {
	p, _ := t.Store.GetPerson(ctx, personID)
	rows, err := t.Store.MembershipsFor(ctx, personID, p.Groups)
	if err != nil {
		return nil, errors.New("the person's crews could not be read just now")
	}
	var out []store.Crew
	for _, m := range rows {
		if slices.ContainsFunc(out, func(c store.Crew) bool { return c.ID == m.CrewID }) {
			continue
		}
		if cr, err := t.Store.GetCrew(ctx, m.CrewID); err == nil && !cr.Archived {
			out = append(out, cr)
		}
	}
	slices.SortFunc(out, func(a, b store.Crew) int { return strings.Compare(a.Slug, b.Slug) })
	return out, nil
}

func crewSlugs(crews []store.Crew) string {
	names := make([]string, len(crews))
	for i, c := range crews {
		names[i] = c.Slug
	}
	return strings.Join(names, ", ")
}

func (t *Tools) workflowBlocks(ctx context.Context, _ *mcp.CallToolRequest, in WorkflowBlocksInput) (*mcp.CallToolResult, WorkflowBlocksOutput, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, WorkflowBlocksOutput{}, err
	}
	cr, err := t.workflowCrew(ctx, c, in.Crew)
	if err != nil {
		return nil, WorkflowBlocksOutput{}, err
	}
	out := WorkflowBlocksOutput{CrewID: cr.ID, Crew: cr.Name, Bots: []WorkflowBot{}, Tools: []WorkflowTool{}, Workflows: []WorkflowDraftRef{}}
	bots, err := t.Store.ListBots(ctx, store.BotFilter{CrewID: cr.ID}, store.Page{Size: 200})
	if err != nil {
		return nil, out, errors.New("the crew's bots could not be read just now")
	}
	for _, b := range bots {
		if b.Status == store.BotRetired {
			continue
		}
		out.Bots = append(out.Bots, WorkflowBot{Name: b.Name, DisplayName: b.DisplayName, Goal: b.Goal, Autonomy: b.Autonomy, Status: b.Status})
	}
	grants, err := t.Store.CrewToolGrants(ctx, cr.ID)
	if err != nil {
		return nil, out, errors.New("the crew's tools could not be read just now")
	}
	for _, g := range grants {
		out.Tools = append(out.Tools, WorkflowTool{Server: g.Server, Tool: g.Tool})
	}
	list, err := t.Workflows.List(ctx, t.requester(ctx, c), cr.ID)
	if err != nil {
		return nil, out, errors.New("the crew's workflows could not be read just now")
	}
	for _, w := range list {
		out.Workflows = append(out.Workflows, WorkflowDraftRef{WorkflowID: w.ID, Name: w.Name, Status: w.Status})
	}
	return nil, out, nil
}

func (t *Tools) workflowDraft(ctx context.Context, _ *mcp.CallToolRequest, in WorkflowDraftInput) (*mcp.CallToolResult, WorkflowDraftOutput, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, WorkflowDraftOutput{}, err
	}
	cr, err := t.workflowCrew(ctx, c, in.Crew)
	if err != nil {
		return nil, WorkflowDraftOutput{}, err
	}
	if strings.TrimSpace(in.Description) == "" {
		return nil, WorkflowDraftOutput{}, errors.New("say in one sentence what the workflow does: description is required")
	}
	if len(in.Nodes) == 0 {
		return nil, WorkflowDraftOutput{}, errors.New("a workflow needs nodes: at least a source and a bot")
	}
	// Where each node is drawn is the canvas's to decide.
	for i := range in.Nodes {
		in.Nodes[i].Position = nil
	}
	raw, err := json.Marshal(library.WorkflowManifest{Description: strings.TrimSpace(in.Description), Nodes: in.Nodes, Edges: in.Edges})
	if err != nil {
		return nil, WorkflowDraftOutput{}, err
	}
	// The draft is saved as the person, never as the agent: it is theirs.
	as := t.requester(ctx, c)
	save := workflow.Save{ID: in.WorkflowID, CrewID: cr.ID, Name: strings.TrimSpace(in.Name), Manifest: raw}
	if in.WorkflowID != "" {
		have, err := t.Workflows.Get(ctx, as, in.WorkflowID)
		if err != nil || have.CrewID != cr.ID {
			return nil, WorkflowDraftOutput{}, errors.New("there is no such draft in this crew; leave workflowId out to make a new workflow")
		}
		if have.Status != store.WorkflowDraft {
			// What is in review or published is what a person asked for;
			// an agent does not move its draft on under them.
			return nil, WorkflowDraftOutput{}, fmt.Errorf("%s is %s, so only a person changes it, on the canvas. Draft a new workflow under another name instead", have.Name, strings.ReplaceAll(have.Status, "_", " "))
		}
	}
	w, err := t.Workflows.SaveDraft(ctx, as, save)
	switch {
	case errors.Is(err, workflow.ErrInvalid), errors.Is(err, workflow.ErrConflict):
		return nil, WorkflowDraftOutput{}, errors.New(strings.TrimPrefix(strings.TrimPrefix(err.Error(), "invalid: "), "conflict: "))
	case err != nil:
		return nil, WorkflowDraftOutput{}, errors.New("the draft could not be saved just now")
	}
	out := WorkflowDraftOutput{WorkflowID: w.ID, Name: w.Name, Status: w.Status, OpenAt: "/crews/" + cr.ID + "/workflows/" + w.ID, Issues: []WorkflowDraftIssue{}}
	check, err := t.Library.CheckWorkflow(ctx, as, cr.ID, raw)
	if err != nil {
		// Saved all the same; the canvas checks it again when it opens.
		out.Issues = append(out.Issues, WorkflowDraftIssue{Severity: library.SeverityWarning, Message: "The draft was saved but could not be checked just now; the canvas checks it when it opens."})
		return nil, out, nil
	}
	out.Valid = check.Valid()
	for _, i := range check.Issues {
		out.Issues = append(out.Issues, WorkflowDraftIssue{Severity: i.Severity, NodeID: i.NodeID, Message: i.Message})
	}
	return nil, out, nil
}
