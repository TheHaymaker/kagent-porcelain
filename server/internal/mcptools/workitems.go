package mcptools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// ToolReplyToWorkItem posts a bot's reply where its work item came from.
const ToolReplyToWorkItem = "workbench_reply_to_work_item"

// ToolWorkItemStart starts a bot on a work item for the requester, from
// chat (P2.11, ADR 0020 section 6).
const ToolWorkItemStart = "work_item_start"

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

// Starting and ignoring from chat (P2.11). Both run as the requester,
// through the calls the Inbox makes (ingest.Direct and DirectMany), so a
// person can do from chat exactly what they could do in the web app, and no
// more. Starting a bot spends the crew's budget, so the first start in a
// conversation asks the requester; several items at once always ask, with
// the count (ADR 0021 decision 8).

// StatusNeedsConfirmation is a tool answer that changed nothing: the agent
// must ask the requester first.
const StatusNeedsConfirmation = "needs_confirmation"

// ItemChatStartAgreed records that a requester agreed, in a conversation,
// that its agent may start bots for them.
const ItemChatStartAgreed = "work_item.chat_start_agreed"

func (t *Tools) registerRequesterActions(s *mcp.Server) {
	no := new(false)
	mcp.AddTool(s, &mcp.Tool{Name: ToolWorkItemStart, Title: "Start a bot on a work item",
		Description: "Start a bot on a work item for the requester, as the Inbox's Start does: give the item's ID from " + ToolWorkItemsList +
			", and a bot of the item's crew by name, or none for the default bot of where the item came from. It is allowed only if the " +
			"requester could do it in Workbench themselves. Starting a bot spends the crew's budget, so the first start in a conversation " +
			"answers status " + StatusNeedsConfirmation + " and changes nothing: ask the requester in plain words, and only once they agree " +
			"call again with confirmed: true. After that, single starts in this conversation go ahead. Several items at once " +
			"(workItemIds) are for crew maintainers and ask every time: the first call answers with the count, and the second must " +
			"carry confirmCount equal to it, after the requester agreed to that number.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: new(true)}}, t.startWorkItem)
	mcp.AddTool(s, &mcp.Tool{Name: ToolIgnore, Title: "Set a work item aside",
		Description: "Mark a work item as ignored in Workbench, with a one-line reason (spam, a duplicate you can name, a question " +
			"already answered). The issue itself stays open at its source: this never closes it, and anyone on the crew can take it back. " +
			"A bot sets aside the work item its conversation was started for and gives only the reason. In a person's conversation, give " +
			"workItemId (from " + ToolWorkItemsList + "); it is allowed only if the requester could do it in Workbench themselves. Several " +
			"items at once (workItemIds) are for crew maintainers and ask every time: the first call answers " + StatusNeedsConfirmation +
			" with the count, and the second must carry confirmCount equal to it, after the requester agreed to that number.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, IdempotentHint: true, OpenWorldHint: no}}, t.ignore)
}

// StartWorkItemInput is work_item_start's input.
type StartWorkItemInput struct {
	WorkItemID   string   `json:"workItemId,omitempty" jsonschema:"the item to start, by its ID from work_items_list"`
	WorkItemIDs  []string `json:"workItemIds,omitempty" jsonschema:"several items to start at once; they wait for free slots"`
	Bot          string   `json:"bot,omitempty" jsonschema:"the name of a bot of the item's crew; empty means the default bot of where the item came from"`
	Confirmed    bool     `json:"confirmed,omitempty" jsonschema:"true only after the requester agreed, in this conversation, to starting bots for them"`
	ConfirmCount int      `json:"confirmCount,omitempty" jsonschema:"for several items: the count the requester agreed to, from the first call's answer"`
}

// itemIDs merges the one-item and many-item arguments, in order, without
// blanks or repeats.
func itemIDs(one string, many []string) []string {
	ids := []string{}
	for _, id := range append([]string{one}, many...) {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// isBotSession reports whether the calling conversation is a bot's own.
func (t *Tools) isBotSession(ctx context.Context) bool {
	if t.Bots == nil {
		return false
	}
	c, err := t.runtime(ctx)
	if err != nil {
		return false
	}
	_, err = t.Bots.ForSession(ctx, c.RuntimeSessionID)
	return err == nil
}

// requesterActor is the person a conversation is for, as the Inbox's
// actions see them: their crews come from their own membership and the
// groups their last sign-in reported. Only a person's conversation has
// one; a bot's session acts as the bot.
func (t *Tools) requesterActor(ctx context.Context) (identity.Caller, ingest.Actor, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return c, ingest.Actor{}, err
	}
	if t.isBotSession(ctx) {
		return c, ingest.Actor{}, errors.New("this is a bot's conversation: a bot hands its work item on with " + ToolHandoff +
			" and does not start bots or act on other items")
	}
	p, err := t.Store.GetPerson(ctx, c.CreatorID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return c, ingest.Actor{}, err
	}
	name := p.DisplayName
	if name == "" {
		name = p.Email
	}
	return c, ingest.Actor{ID: c.CreatorID, Name: name, Groups: p.Groups, Surface: "agent",
		Platform: t.IsPlatform != nil && t.IsPlatform(p.Groups)}, nil
}

// requesterError turns the Inbox actions' errors into text for the model.
func requesterError(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("no such work item in the requester's crews; list them with " + ToolWorkItemsList)
	}
	return actionError(err)
}

func bulkOutput(r ingest.BulkResult, verb string) WorkItemActionOutput {
	if !r.Applied {
		return WorkItemActionOutput{Status: StatusNeedsConfirmation, Count: r.Count, Message: fmt.Sprintf("Nothing has changed yet. "+
			"This would %s %d work items. Tell the requester that number and ask them; if they agree, call again with the same "+
			"items and confirmCount: %d.", verb, r.Count, r.Count)}
	}
	out := WorkItemActionOutput{Status: "done", Count: r.Count, Queued: r.Queued, Done: r.Done}
	if len(r.Problems) > 0 {
		out.Problems = r.Problems
	}
	return out
}

func (t *Tools) startWorkItem(ctx context.Context, _ *mcp.CallToolRequest, in StartWorkItemInput) (*mcp.CallToolResult, WorkItemActionOutput, error) {
	out := WorkItemActionOutput{}
	c, actor, err := t.requesterActor(ctx)
	if err != nil {
		return nil, out, err
	}
	ids := itemIDs(in.WorkItemID, in.WorkItemIDs)
	switch {
	case len(ids) == 0:
		return nil, out, errors.New("give workItemId: find it with " + ToolWorkItemsList)
	case len(ids) > 1:
		// Bulk always asks: DirectMany changes nothing until the count it
		// showed comes back.
		r, err := t.Ingest.DirectMany(ctx, actor, ids, ingest.Action{Kind: ingest.DirectStart, Bot: in.Bot}, in.ConfirmCount)
		if err != nil {
			return nil, out, requesterError(err)
		}
		return nil, bulkOutput(r, "start bots on"), nil
	}
	agreed, err := t.Store.HasChatConsent(ctx, c.RuntimeSessionID, store.ConsentBotStart, c.CreatorID)
	if err != nil {
		return nil, out, err
	}
	if !agreed {
		// Refuse first what would be refused anyway, so the requester is
		// only asked about a start that can happen.
		item, b, err := t.Ingest.StartPreview(ctx, actor, ids[0], in.Bot)
		if err != nil {
			return nil, out, requesterError(err)
		}
		if !in.Confirmed {
			return nil, WorkItemActionOutput{WorkItemID: item.ID, Status: StatusNeedsConfirmation, Bot: b.Name,
				Message: fmt.Sprintf("Nothing has started yet. Starting %s on %q spends the crew's budget. Ask the requester whether "+
					"you may start bots for them in this conversation; if they agree, call again with confirmed: true. You will "+
					"not need to ask again in this conversation.", cmp.Or(b.DisplayName, b.Name), item.Title)}, nil
		}
		if first, err := t.Store.GrantChatConsent(ctx, c.RuntimeSessionID, store.ConsentBotStart, c.CreatorID); err != nil {
			return nil, out, err
		} else if first && t.Audit != nil {
			t.Audit.Record(ctx, store.AuditEvent{Type: ItemChatStartAgreed, ActorID: c.CreatorID, Surface: actor.Surface, SessionID: c.RuntimeSessionID,
				Summary: actor.Name + " agreed in chat that the agent may start bots for them in this conversation",
				Detail:  map[string]any{"workItemId": item.ID, "bot": b.Name, "reportedBy": c.ID}})
		}
	}
	rec, err := t.Ingest.Direct(ctx, actor, ids[0], ingest.Action{Kind: ingest.DirectStart, Bot: in.Bot})
	if err != nil {
		return nil, out, requesterError(err)
	}
	return nil, WorkItemActionOutput{WorkItemID: rec.ID, Status: rec.Status, Bot: rec.Bot}, nil
}

// requesterIgnore sets items aside for the requester. One item needs no
// question: it spends nothing and anyone on the crew can take it back.
func (t *Tools) requesterIgnore(ctx context.Context, ids []string, in IgnoreInput) (*mcp.CallToolResult, WorkItemActionOutput, error) {
	out := WorkItemActionOutput{}
	_, actor, err := t.requesterActor(ctx)
	if err != nil {
		return nil, out, err
	}
	switch {
	case len(ids) == 0:
		return nil, out, errors.New("give workItemId: find it with " + ToolWorkItemsList)
	case len(ids) > 1:
		r, err := t.Ingest.DirectMany(ctx, actor, ids, ingest.Action{Kind: ingest.DirectIgnore, Reason: in.Reason}, in.ConfirmCount)
		if err != nil {
			return nil, out, requesterError(err)
		}
		return nil, bulkOutput(r, "set aside"), nil
	}
	rec, err := t.Ingest.Direct(ctx, actor, ids[0], ingest.Action{Kind: ingest.DirectIgnore, Reason: in.Reason})
	if err != nil {
		return nil, out, requesterError(err)
	}
	return nil, WorkItemActionOutput{WorkItemID: rec.ID, Status: rec.Status, Bot: rec.Bot}, nil
}
