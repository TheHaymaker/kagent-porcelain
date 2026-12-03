package mcptools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// ToolReplyToWorkItem posts a bot's reply where its work item came from.
const ToolReplyToWorkItem = "workbench_reply_to_work_item"

func (t *Tools) registerWorkItems(s *mcp.Server) {
	if t.Bots == nil || t.WriteBack == nil {
		return
	}
	no := new(false)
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
