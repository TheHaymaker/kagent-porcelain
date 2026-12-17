package mcptools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// Tool names for Triage (ADR 0020 section 8).
const (
	// ToolHandoff hands the session's work item to another bot of the
	// crew, or leaves it for a person.
	ToolHandoff = "work_item_handoff"
	// ToolIgnore sets the session's work item aside in Workbench.
	ToolIgnore = "work_item_ignore"
)

func (t *Tools) registerHandoff(s *mcp.Server) {
	if t.Ingest == nil {
		return
	}
	no, yes := new(false), new(true)
	t.registerRequesterActions(s)
	if t.Bots == nil {
		return
	}
	mcp.AddTool(s, &mcp.Tool{Name: ToolHandoff, Title: "Hand the work item to a bot",
		Description: "Hand the work item this conversation was started for to another active bot of your crew, by its name, with a " +
			"one-line reason people will read on the item and on the issue. The bot you choose starts its own session; you no longer " +
			"hold the item. Each item is handed off once, and only by a bot allowed to hand off. Leave `to` empty when you cannot tell " +
			"who should take it: the item then waits for a person, with your reason, and the crew's maintainers are told. " +
			"On a merge request on a bot's own branch (bot/<bot>/<issue>-...), handing it to that bot hands it back for a fix: the " +
			"bot continues its own session, the merge request's next update comes back to the reviewer, and after two review/fix " +
			"rounds it is left for a person.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: yes}}, t.handoff)
}

// HandoffInput is work_item_handoff's input.
type HandoffInput struct {
	To     string `json:"to,omitempty" jsonschema:"the name of the crew's bot to hand the item to; empty leaves it for a person"`
	Reason string `json:"reason" jsonschema:"one plain line, shown to people on the item and the issue: why that bot, or what a person must decide"`
}

// IgnoreInput is work_item_ignore's input.
type IgnoreInput struct {
	Reason string `json:"reason" jsonschema:"one plain line, shown to people: why this is not work"`
	// The rest is for a person's conversation (workitems.go); a bot's
	// session decides which item, never the arguments.
	WorkItemID   string   `json:"workItemId,omitempty" jsonschema:"in a person's conversation: the item to set aside, by its ID from work_items_list"`
	WorkItemIDs  []string `json:"workItemIds,omitempty" jsonschema:"in a person's conversation: several items to set aside at once"`
	ConfirmCount int      `json:"confirmCount,omitempty" jsonschema:"for several items: the count the requester agreed to, from the first call's answer"`
}

// WorkItemActionOutput says what became of the item.
type WorkItemActionOutput struct {
	WorkItemID string `json:"workItemId,omitempty"`
	Status     string `json:"status" jsonschema:"routed or started (a bot has it), unrouted (waits for a person), ignored, done (several items), or needs_confirmation: nothing changed yet, read message"`
	Bot        string `json:"bot,omitempty" jsonschema:"the bot that holds it now"`
	Message    string `json:"message,omitempty" jsonschema:"what to tell or ask the requester"`
	// For several items at once.
	Count    int               `json:"count,omitempty" jsonschema:"how many items the action covers"`
	Queued   int               `json:"queued,omitempty" jsonschema:"starts waiting for a free slot"`
	Done     int               `json:"done,omitempty" jsonschema:"items the action was carried out on"`
	Problems map[string]string `json:"problems,omitempty" jsonschema:"items the action could not be applied to, by ID, with why"`
}

// heldItem returns the bot behind the call and the work item its session
// holds: the session decides which item, never the arguments.
func (t *Tools) heldItem(ctx context.Context) (bot.BotCaller, store.WorkItem, error) {
	bc, err := t.botCaller(ctx)
	if err != nil {
		return bc, store.WorkItem{}, err
	}
	item, err := t.Store.WorkItemForSession(ctx, bc.SessionID)
	if errors.Is(err, store.ErrNotFound) {
		return bc, item, errors.New("this conversation was not started for a work item")
	}
	if err != nil {
		return bc, item, err
	}
	if item.Bot != bc.Bot.Name || item.CrewID != bc.Bot.CrewID {
		return bc, item, fmt.Errorf("work item %s is not yours any more", item.ID)
	}
	return bc, item, nil
}

func botActor(bc bot.BotCaller) ingest.Actor {
	b := bc.Bot
	return ingest.Actor{ID: writeback.BotPrincipal(b.ID), Name: b.Name, Surface: "mcp", Bot: &ingest.ActingBot{ID: b.ID, Name: b.Name,
		DisplayName: b.DisplayName, CrewID: b.CrewID, OwnerID: b.OwnerID, SessionID: bc.SessionID, Handoff: b.Handoff}}
}

// actionError turns the consumer's errors into text for the model.
func actionError(err error) error {
	msg := err.Error()
	for _, e := range []error{ingest.ErrInvalid, ingest.ErrConflict, ingest.ErrPermission, ingest.ErrStartFailed} {
		msg = strings.TrimPrefix(msg, e.Error()+": ")
	}
	return errors.New(msg)
}

func (t *Tools) handoff(ctx context.Context, _ *mcp.CallToolRequest, in HandoffInput) (*mcp.CallToolResult, WorkItemActionOutput, error) {
	bc, item, err := t.heldItem(ctx)
	if err != nil {
		return nil, WorkItemActionOutput{}, err
	}
	act := ingest.Action{Kind: ingest.DirectHandoff, Bot: strings.TrimSpace(in.To), Reason: in.Reason}
	if act.Bot == "" {
		act.Kind = ingest.DirectWait
	}
	rec, err := t.Ingest.Direct(ctx, botActor(bc), item.ID, act)
	if err != nil {
		return nil, WorkItemActionOutput{}, actionError(err)
	}
	return nil, WorkItemActionOutput{WorkItemID: rec.ID, Status: rec.Status, Bot: rec.Bot}, nil
}

func (t *Tools) ignore(ctx context.Context, _ *mcp.CallToolRequest, in IgnoreInput) (*mcp.CallToolResult, WorkItemActionOutput, error) {
	ids := itemIDs(in.WorkItemID, in.WorkItemIDs)
	if !t.isBotSession(ctx) {
		return t.requesterIgnore(ctx, ids, in)
	}
	bc, item, err := t.heldItem(ctx)
	if err != nil {
		return nil, WorkItemActionOutput{}, err
	}
	// A bot acts only on the item its session holds: naming another one
	// would let it act as the person it works for.
	if len(ids) > 1 || (len(ids) == 1 && ids[0] != item.ID) {
		return nil, WorkItemActionOutput{}, fmt.Errorf("a bot sets aside only the work item its conversation was started for (%s)", item.ID)
	}
	rec, err := t.Ingest.Direct(ctx, botActor(bc), item.ID, ingest.Action{Kind: ingest.DirectIgnore, Reason: in.Reason})
	if err != nil {
		return nil, WorkItemActionOutput{}, actionError(err)
	}
	return nil, WorkItemActionOutput{WorkItemID: rec.ID, Status: rec.Status, Bot: rec.Bot}, nil
}
