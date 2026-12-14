package mcptools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Person-facing work tools (P5.8): what a person's own coding agent, or wb,
// does with their crews' work on /mcp. Each acts as the person: in the
// crews they belong to and with the role they hold there, narrowed to one
// crew for a CI key. None of them trusts an argument for who is asking.
const (
	ToolListWorkItems = "list_work_items"
	ToolReadBoard     = "read_board"
	ToolStartBot      = "start_bot"
	ToolCreateGoal    = "create_goal"
)

func (t *Tools) registerPersonWork(s *mcp.Server) {
	no := new(false)
	read := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no}
	addPersonTool(t, s, store.ScopeRead, &mcp.Tool{Name: ToolListWorkItems, Title: "List work items",
		Description: "List the work items (issues, merge requests, tickets, messages) that came in for your crews, newest first, as the " +
			"Inbox shows them. Narrow by crew (its handle) or by status (" + strings.Join(workItemStatuses, ", ") + ").",
		Annotations: read}, t.personListWorkItems)
	if t.Work != nil {
		addPersonTool(t, s, store.ScopeRead, &mcp.Tool{Name: ToolReadBoard, Title: "Read a board",
			Description: "Read a crew's board: its goals, and their tasks in board order with status, assignee and summary. Give crew " +
				"(its handle) when you are in more than one, or goalId for one goal.",
			Annotations: read}, t.personReadBoard)
		addPersonTool(t, s, store.ScopeRun, &mcp.Tool{Name: ToolCreateGoal, Title: "Create a goal",
			Description: "Create a goal for one of your crews, as New goal does. Give a title, and say in the description what done looks " +
				"like. plan is \"bot\" with a bot's name to give the whole goal to one bot, \"builder\" for the standard plan, build, test " +
				"and review phases, or empty to leave the goal for planning. autoStart starts tasks as they become ready, which " +
				"spends the crew's budget. Needs a token with the run scope.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: no}}, t.personCreateGoal)
	}
	if t.Ingest != nil {
		addPersonTool(t, s, store.ScopeRun, &mcp.Tool{Name: ToolStartBot, Title: "Start a bot on a work item",
			Description: "Start a bot on a work item, as the Inbox's Start does: give the item's ID from " + ToolListWorkItems +
				", and a bot of the item's crew by name, or none for the default bot of where the item came from. It is allowed only if " +
				"you could do it in Workbench yourself, and it spends the crew's budget. Needs a token with the run scope.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: new(true)}}, t.personStartBot)
	}
}

// personCrew picks the crew a person-facing call is about: the one ref
// names among the caller's crews, or their only crew when ref is empty.
func (t *Tools) personCrew(ctx context.Context, roles map[string]string, ref string) (store.Crew, error) {
	crews := make([]store.Crew, 0, len(roles))
	for id := range roles {
		cr, err := t.Store.GetCrew(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			return store.Crew{}, err
		}
		crews = append(crews, cr)
	}
	sort.Slice(crews, func(i, j int) bool { return crews[i].Slug < crews[j].Slug })
	handles := make([]string, len(crews))
	for i, cr := range crews {
		handles[i] = cr.Slug
	}
	ref = strings.TrimSpace(ref)
	switch {
	case len(crews) == 0:
		return store.Crew{}, errors.New("you are not in a crew this connection can act in")
	case ref == "" && len(crews) == 1:
		return crews[0], nil
	case ref == "":
		return store.Crew{}, fmt.Errorf("say which crew: %s", strings.Join(handles, ", "))
	}
	for _, cr := range crews {
		if cr.ID == ref || strings.EqualFold(cr.Slug, ref) || strings.EqualFold(cr.Name, ref) {
			return cr, nil
		}
	}
	return store.Crew{}, fmt.Errorf("no crew %q among yours: %s", ref, strings.Join(handles, ", "))
}

// PersonListInput is list_work_items' input.
type PersonListInput struct {
	Crew   string `json:"crew,omitempty" jsonschema:"a crew's handle, to list only that crew's items"`
	Status string `json:"status,omitempty" jsonschema:"a status to keep, such as unrouted"`
	Limit  int    `json:"limit,omitempty" jsonschema:"how many to return, 20 unless given, 50 at most"`
}

// PersonWorkItem is one work item in list_work_items' answer.
type PersonWorkItem struct {
	WorkItemOut
	Crew string `json:"crew,omitempty" jsonschema:"the handle of the crew it came in for"`
}

// PersonListOutput is list_work_items' output.
type PersonListOutput struct {
	Items []PersonWorkItem `json:"items"`
	More  bool             `json:"more,omitempty" jsonschema:"true when there are more than were returned"`
}

func (t *Tools) personListWorkItems(ctx context.Context, _ *mcp.CallToolRequest, in PersonListInput) (*mcp.CallToolResult, PersonListOutput, error) {
	out := PersonListOutput{Items: []PersonWorkItem{}}
	c, err := t.person(ctx, store.ScopeRead)
	if err != nil {
		return nil, out, err
	}
	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status != "" && !slices.Contains(workItemStatuses, status) {
		return nil, out, fmt.Errorf("no status %q: use one of %s", in.Status, strings.Join(workItemStatuses, ", "))
	}
	roles, err := t.personCrews(ctx, c)
	if err != nil {
		return nil, out, err
	}
	// Never nil, so the query is always narrowed to the caller's crews.
	ids := []string{}
	if strings.TrimSpace(in.Crew) != "" {
		cr, err := t.personCrew(ctx, roles, in.Crew)
		if err != nil {
			return nil, out, err
		}
		ids = append(ids, cr.ID)
	} else {
		for id := range roles {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, out, nil
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, maxWorkItems)
	items, err := t.Store.ListWorkItems(ctx, store.WorkItemFilter{Status: status, CrewIDs: ids}, store.Page{Size: limit + 1})
	if err != nil {
		return nil, out, err
	}
	if len(items) > limit {
		items, out.More = items[:limit], true
	}
	slugs := map[string]string{}
	for _, it := range items {
		if _, ok := slugs[it.CrewID]; !ok {
			cr, _ := t.Store.GetCrew(ctx, it.CrewID)
			slugs[it.CrewID] = cr.Slug
		}
		out.Items = append(out.Items, PersonWorkItem{Crew: slugs[it.CrewID], WorkItemOut: WorkItemOut{ID: it.ID, Title: it.Title, Source: it.Source,
			Kind: it.Kind, Status: it.Status, Bot: it.Bot, AppID: it.AppID, Project: it.Project, Labels: it.Labels, Links: it.Links,
			Received: it.ReceivedAt.UTC().Format(time.RFC3339)}})
	}
	return nil, out, nil
}

// PersonBoardInput is read_board's input.
type PersonBoardInput struct {
	Crew   string `json:"crew,omitempty" jsonschema:"the crew's handle; not needed when you are in one crew"`
	GoalID string `json:"goalId,omitempty" jsonschema:"one goal's ID, to read only that goal"`
}

// PersonBoardOutput is read_board's output.
type PersonBoardOutput struct {
	Crew  string    `json:"crew,omitempty"`
	Goals []GoalOut `json:"goals"`
	Tasks []TaskOut `json:"tasks"`
}

func (t *Tools) personReadBoard(ctx context.Context, _ *mcp.CallToolRequest, in PersonBoardInput) (*mcp.CallToolResult, PersonBoardOutput, error) {
	out := PersonBoardOutput{Goals: []GoalOut{}, Tasks: []TaskOut{}}
	c, err := t.person(ctx, store.ScopeRead)
	if err != nil {
		return nil, out, err
	}
	roles, err := t.personCrews(ctx, c)
	if err != nil {
		return nil, out, err
	}
	var scope ledger.BoardScope
	if id := strings.TrimSpace(in.GoalID); id != "" {
		g, err := t.Store.GetGoal(ctx, id)
		_, mine := roles[g.CrewID]
		// A person's own goal outside a crew is theirs to read, but not
		// with a CI key, which is for one crew's work.
		own := g.CrewID == "" && g.RequesterID == c.ID && (c.Token == nil || c.Token.CrewID == "")
		if err != nil || (!mine && !own) {
			return nil, out, fmt.Errorf("no goal %s among yours", id)
		}
		scope.GoalID = g.ID
		if mine {
			cr, _ := t.Store.GetCrew(ctx, g.CrewID)
			out.Crew = cr.Slug
		}
	} else {
		cr, err := t.personCrew(ctx, roles, in.Crew)
		if err != nil {
			return nil, out, err
		}
		scope.CrewID, out.Crew = cr.ID, cr.Slug
	}
	b, err := t.Work.Board(ctx, scope)
	if err != nil {
		return nil, out, err
	}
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

// PersonStartInput is start_bot's input.
type PersonStartInput struct {
	WorkItemID string `json:"workItemId" jsonschema:"the item to start, by its ID from list_work_items"`
	Bot        string `json:"bot,omitempty" jsonschema:"the name of a bot of the item's crew; empty means the default bot of where the item came from"`
}

// personActor is the person behind a call, as the Inbox's actions see
// them. It never carries platform power: /mcp acts within a person's crews.
func personActor(c identity.Caller) ingest.Actor {
	return ingest.Actor{ID: c.ID, Name: cmp.Or(c.Name, c.Email), Groups: c.Groups, Surface: personSurface(c)}
}

func (t *Tools) personStartBot(ctx context.Context, _ *mcp.CallToolRequest, in PersonStartInput) (*mcp.CallToolResult, WorkItemActionOutput, error) {
	out := WorkItemActionOutput{}
	c, err := t.person(ctx, store.ScopeRun)
	if err != nil {
		return nil, out, err
	}
	id := strings.TrimSpace(in.WorkItemID)
	if id == "" {
		return nil, out, errors.New("give workItemId: find it with " + ToolListWorkItems)
	}
	roles, err := t.personCrews(ctx, c)
	if err != nil {
		return nil, out, err
	}
	missing := errors.New("no such work item in your crews; list them with " + ToolListWorkItems)
	item, err := t.Store.GetWorkItem(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, out, missing
	}
	if err != nil {
		return nil, out, err
	}
	if _, ok := roles[item.CrewID]; !ok {
		return nil, out, missing
	}
	rec, err := t.Ingest.Direct(ctx, personActor(c), id, ingest.Action{Kind: ingest.DirectStart, Bot: strings.TrimSpace(in.Bot)})
	if errors.Is(err, store.ErrNotFound) {
		return nil, out, missing
	}
	if err != nil {
		return nil, out, actionError(err)
	}
	return nil, WorkItemActionOutput{WorkItemID: rec.ID, Status: rec.Status, Bot: rec.Bot}, nil
}

// PersonGoalInput is create_goal's input.
type PersonGoalInput struct {
	Title       string `json:"title" jsonschema:"the goal, in a line"`
	Description string `json:"description,omitempty" jsonschema:"what is wanted and what done looks like"`
	Crew        string `json:"crew,omitempty" jsonschema:"the crew's handle; not needed when you are in one crew"`
	Plan        string `json:"plan,omitempty" jsonschema:"bot, builder, or empty to leave the goal for planning"`
	Bot         string `json:"bot,omitempty" jsonschema:"for plan bot: the name of the crew's bot that takes the goal"`
	WorkItemID  string `json:"workItemId,omitempty" jsonschema:"the work item this goal is planned from, if any"`
	AutoStart   bool   `json:"autoStart,omitempty" jsonschema:"start tasks as they become ready"`
}

// PersonGoalOutput is create_goal's output.
type PersonGoalOutput struct {
	Goal  GoalOut   `json:"goal"`
	Crew  string    `json:"crew"`
	Tasks []TaskOut `json:"tasks"`
}

func (t *Tools) personCreateGoal(ctx context.Context, _ *mcp.CallToolRequest, in PersonGoalInput) (*mcp.CallToolResult, PersonGoalOutput, error) {
	out := PersonGoalOutput{Tasks: []TaskOut{}}
	c, err := t.person(ctx, store.ScopeRun)
	if err != nil {
		return nil, out, err
	}
	title, desc := strings.TrimSpace(in.Title), strings.TrimSpace(in.Description)
	if title == "" {
		return nil, out, errors.New("a goal needs a title")
	}
	roles, err := t.personCrews(ctx, c)
	if err != nil {
		return nil, out, err
	}
	cr, err := t.personCrew(ctx, roles, in.Crew)
	if err != nil {
		return nil, out, err
	}
	if cr.Archived {
		return nil, out, fmt.Errorf("%s is archived", cr.Name)
	}
	spec := ledger.GoalSpec{Title: title, Description: desc, CrewID: cr.ID, RequesterID: c.ID, AutoStart: in.AutoStart}
	switch plan := strings.ToLower(strings.TrimSpace(in.Plan)); plan {
	case "":
		if strings.TrimSpace(in.Bot) != "" {
			return nil, out, errors.New("to give the goal to a bot, set plan to bot")
		}
	case "builder":
		spec.BuilderPhases = true
	case "bot":
		name := strings.TrimSpace(in.Bot)
		if name == "" {
			return nil, out, errors.New("plan bot needs bot: the name of one of the crew's bots")
		}
		if _, err := t.Store.FindBot(ctx, cr.ID, name); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, out, fmt.Errorf("%s has no bot %q", cr.Name, name)
			}
			return nil, out, err
		}
		// As New goal does: the bot's one task is the goal itself.
		spec.Tasks = []ledger.TaskSpec{{Key: "task", Title: title, Instructions: desc, AssigneeKind: store.AssigneeBot, Assignee: name,
			VerificationKind: store.VerifyNone}}
	default:
		return nil, out, fmt.Errorf("no plan %q: use bot, builder, or leave it empty", in.Plan)
	}
	if id := strings.TrimSpace(in.WorkItemID); id != "" {
		item, err := t.Store.GetWorkItem(ctx, id)
		if err != nil || item.CrewID != cr.ID {
			return nil, out, fmt.Errorf("no work item %s in %s; list them with %s", id, cr.Name, ToolListWorkItems)
		}
		spec.SourceWorkItemID = item.ID
	}
	g, tasks, err := t.Work.CreateGoal(ctx, ledger.Actor{ID: c.ID}, spec)
	if err != nil {
		return nil, out, err
	}
	out.Goal, out.Crew = GoalOut{ID: g.ID, Title: g.Title, Status: g.Status}, cr.Slug
	for _, task := range tasks {
		out.Tasks = append(out.Tasks, taskOut(task))
	}
	return nil, out, nil
}
