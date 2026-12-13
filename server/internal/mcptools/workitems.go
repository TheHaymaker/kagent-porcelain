package mcptools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// ToolReplyToWorkItem posts a bot's reply where its work item came from.
const ToolReplyToWorkItem = "workbench_reply_to_work_item"

// ToolWorkItemsList reads work items for the requester (ADR 0020 §6).
const ToolWorkItemsList = "work_items_list"

func (t *Tools) registerWorkItems(s *mcp.Server) {
	no := new(false)
	mcp.AddTool(s, &mcp.Tool{Name: ToolWorkItemsList, Title: "List work items",
		Description: "List the work items (issues, merge requests, tickets, messages) that came in for the requester's crews, newest first. " +
			"Narrow by app (a name or an ID: an app the requester owns or a project one of their crews linked), by integration ID, " +
			"or by status (" + strings.Join(workItemStatuses, ", ") + "). The requester sees only their crews' items, as in the Inbox.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no}}, t.listWorkItems)
	if t.Bots == nil || t.WriteBack == nil {
		return
	}
	mcp.AddTool(s, &mcp.Tool{Name: ToolReplyToWorkItem, Title: "Reply on the work item",
		Description: "Post a reply where the work item you are working on came from: a comment on the GitLab merge request or issue, a Jira " +
			"comment, or a reply in the Teams thread. Workbench adds a line saying which bot posted it and who directed the work. " +
			"You can only reply on the work item this conversation was started for. Write for the people who will read it there.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: new(true)}}, t.replyToWorkItem)
}

// ReplyInput is workbench_reply_to_work_item's input.
type ReplyInput struct {
	Text string `json:"text" jsonschema:"the reply, in Markdown"`
}

// ReplyOutput says where the reply went.
type ReplyOutput struct {
	WorkItemID string `json:"workItemId"`
	Source     string `json:"source"`
	Ref        string `json:"ref,omitempty" jsonschema:"what the source created, such as a note or comment URL"`
}

// replyToWorkItem posts on the work item bound to the calling session, and
// no other: the session decides which item, never the arguments, and the
// item must have been routed to this bot in its crew.
func (t *Tools) replyToWorkItem(ctx context.Context, _ *mcp.CallToolRequest, in ReplyInput) (*mcp.CallToolResult, ReplyOutput, error) {
	bc, err := t.botCaller(ctx)
	if err != nil {
		return nil, ReplyOutput{}, err
	}
	if strings.TrimSpace(in.Text) == "" {
		return nil, ReplyOutput{}, errors.New("write something to reply with")
	}
	item, err := t.Store.WorkItemForSession(ctx, bc.SessionID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ReplyOutput{}, errors.New("this conversation was not started for a work item, so there is nowhere to reply")
	}
	if err != nil {
		return nil, ReplyOutput{}, err
	}
	if item.Bot != bc.Bot.Name || item.CrewID != bc.Bot.CrewID {
		return nil, ReplyOutput{}, fmt.Errorf("work item %s is not yours to answer", item.ID)
	}
	name := ""
	if item.DirectedBy != "" {
		if p, err := t.Store.GetPerson(ctx, item.DirectedBy); err == nil {
			name = p.DisplayName
		}
	}
	msg := writeback.ForWorkItem(item, in.Text, name)
	msg.SessionID = bc.SessionID
	msg.By.BotID = bc.Bot.ID
	if c, err := t.Store.GetCrew(ctx, item.CrewID); err == nil {
		msg.By.Crew = c.Slug // readers know a crew by its handle
	}
	ref, err := t.WriteBack.Write(ctx, msg)
	if errors.Is(err, writeback.ErrNoTarget) {
		return nil, ReplyOutput{}, fmt.Errorf("replies to %s work items are not set up on this server: %w", item.Source, err)
	}
	if err != nil {
		return nil, ReplyOutput{}, fmt.Errorf("the reply was not posted: %w", err)
	}
	return nil, ReplyOutput{WorkItemID: item.ID, Source: item.Source, Ref: ref}, nil
}

// workItemStatuses are the statuses work_items_list filters by.
var workItemStatuses = []string{store.WorkReceived, store.WorkRouted, store.WorkStarted, store.WorkUnrouted, store.WorkIgnored, store.WorkFailed}

// maxWorkItems caps one work_items_list answer.
const maxWorkItems = 50

// ListWorkItemsInput is work_items_list's input.
type ListWorkItemsInput struct {
	App           string `json:"app,omitempty" jsonschema:"an app's name or ID, to list only that app's Inbox"`
	IntegrationID string `json:"integrationId,omitempty" jsonschema:"an integration's ID, to list only what it brought in"`
	Status        string `json:"status,omitempty" jsonschema:"a status to keep, such as unrouted"`
	Limit         int    `json:"limit,omitempty" jsonschema:"how many to return, 20 unless given, 50 at most"`
}

// WorkItemOut is one work item in a list.
type WorkItemOut struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Source   string   `json:"source"`
	Kind     string   `json:"kind"`
	Status   string   `json:"status"`
	Bot      string   `json:"bot,omitempty" jsonschema:"the bot it was routed to"`
	AppID    string   `json:"appId,omitempty"`
	Project  string   `json:"project,omitempty"`
	Labels   []string `json:"labels,omitempty"`
	Links    []string `json:"links,omitempty" jsonschema:"where it lives in its source"`
	Received string   `json:"received"`
}

// ListWorkItemsOutput is work_items_list's output.
type ListWorkItemsOutput struct {
	App   string        `json:"app,omitempty" jsonschema:"the app the list is for"`
	AppID string        `json:"appId,omitempty"`
	Items []WorkItemOut `json:"items"`
	More  bool          `json:"more,omitempty" jsonschema:"true when there are more than were returned"`
}

// listWorkItems lists the requester's crews' work items: the scope the
// Inbox gives a crew member, whatever the arguments ask for.
func (t *Tools) listWorkItems(ctx context.Context, _ *mcp.CallToolRequest, in ListWorkItemsInput) (*mcp.CallToolResult, ListWorkItemsOutput, error) {
	out := ListWorkItemsOutput{Items: []WorkItemOut{}}
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, out, err
	}
	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status != "" && !slices.Contains(workItemStatuses, status) {
		return nil, out, fmt.Errorf("no status %q: use one of %s", in.Status, strings.Join(workItemStatuses, ", "))
	}
	crews, err := t.crewIDsOf(ctx, c.CreatorID)
	if err != nil {
		return nil, out, err
	}
	f := store.WorkItemFilter{Status: status, IntegrationID: strings.TrimSpace(in.IntegrationID), CrewIDs: crews}
	if ref := strings.TrimSpace(in.App); ref != "" {
		app, err := t.appByRef(ctx, c, ref, crews)
		if err != nil {
			return nil, out, err
		}
		f.AppID, out.App, out.AppID = app.ID, app.Name, app.ID
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, maxWorkItems)
	items, err := t.Store.ListWorkItems(ctx, f, store.Page{Size: limit + 1})
	if err != nil {
		return nil, out, err
	}
	if len(items) > limit {
		items, out.More = items[:limit], true
	}
	for _, it := range items {
		out.Items = append(out.Items, WorkItemOut{ID: it.ID, Title: it.Title, Source: it.Source, Kind: it.Kind, Status: it.Status, Bot: it.Bot,
			AppID: it.AppID, Project: it.Project, Labels: it.Labels, Links: it.Links, Received: it.ReceivedAt.UTC().Format(time.RFC3339)})
	}
	return nil, out, nil
}

// crewIDsOf lists the crews a person belongs to, by their own membership
// or their groups'. It is never nil, so it always narrows a query.
func (t *Tools) crewIDsOf(ctx context.Context, personID string) ([]string, error) {
	ids := []string{}
	p, err := t.Store.GetPerson(ctx, personID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return ids, err
	}
	rows, err := t.Store.MembershipsFor(ctx, personID, p.Groups)
	if err != nil {
		return ids, err
	}
	for _, m := range rows {
		if !slices.Contains(ids, m.CrewID) {
			ids = append(ids, m.CrewID)
		}
	}
	return ids, nil
}

// appByRef finds an app the requester may use by ID or by name: one they
// own, or a project one of their crews linked. A miss names what they have.
func (t *Tools) appByRef(ctx context.Context, c identity.Caller, ref string, crews []string) (store.App, error) {
	if _, err := t.Store.GetApp(ctx, ref); err == nil {
		return t.ownedApp(ctx, c, ref)
	}
	apps, err := t.Store.ListApps(ctx, store.AppFilter{OwnerID: c.CreatorID, OwnerCrewIDs: crews}, store.Page{Size: 200})
	if err != nil {
		return store.App{}, err
	}
	names := make([]string, 0, len(apps))
	for _, a := range apps {
		if strings.EqualFold(a.Name, ref) {
			return a, nil
		}
		names = append(names, fmt.Sprintf("%s (%s)", a.Name, a.ID))
	}
	if len(names) == 0 {
		return store.App{}, fmt.Errorf("the requester has no app called %q, and no apps yet", ref)
	}
	return store.App{}, fmt.Errorf("the requester has no app called %q. Their apps: %s", ref, strings.Join(names, ", "))
}
