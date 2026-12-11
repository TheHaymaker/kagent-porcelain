package mcptools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/duration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Bot tool names. The approval policy matches bot_change on
// ToolBotRequestChange, so renaming it is a policy change.
const (
	ToolBotRequestChange = bot.ToolRequestChange
	ToolBotMilestone     = "bot_milestone"
)

func (t *Tools) registerBots(s *mcp.Server) {
	if t.Bots == nil {
		return
	}
	no := new(false)
	mcp.AddTool(s, &mcp.Tool{Name: ToolBotRequestChange, Title: "Ask to change this bot",
		Description: "Ask for a change to your own goal, model, tools, schedules, triggers or heartbeat. Nothing changes now: someone other than " +
			"the person you work for must approve it in Workbench, and you are told the approval ID. Only include the fields you want changed, " +
			"each as its complete new value. Tools that merge, approve, deploy, change access or delete are never granted to bots.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: no}}, t.botRequestChange)
	mcp.AddTool(s, &mcp.Tool{Name: ToolBotMilestone, Title: "Record a milestone",
		Description: "Record progress toward your goal: open a new milestone (give a title), or update one by id (status open or done, with a short note).",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, IdempotentHint: true, OpenWorldHint: no}}, t.botMilestone)
}

// botCaller resolves the bot a runtime call comes from, by its session.
func (t *Tools) botCaller(ctx context.Context) (bot.BotCaller, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return bot.BotCaller{}, err
	}
	b, err := t.Bots.ForSession(ctx, c.RuntimeSessionID)
	if err != nil {
		return bot.BotCaller{}, errors.New("these tools are for bots, and this conversation is not a bot's")
	}
	return bot.BotCaller{Bot: b, SessionID: c.RuntimeSessionID, PersonID: c.CreatorID}, nil
}

// ScheduleIn is a schedule in a change request.
type ScheduleIn struct {
	Name     string `json:"name"`
	Cron     string `json:"cron" jsonschema:"five-field cron expression"`
	TimeZone string `json:"timeZone,omitempty"`
	Prompt   string `json:"prompt"`
}

// HeartbeatIn is a heartbeat in a change request.
type HeartbeatIn struct {
	Interval string         `json:"interval" jsonschema:"how often to check, e.g. 15m"`
	Watcher  string         `json:"watcher" jsonschema:"gitlab_pipeline, gitlab_merge_requests, jira_jql or http_alert"`
	Config   map[string]any `json:"config" jsonschema:"the watcher's settings, e.g. project and ref; never credentials"`
}

// RequestChangeInput is bot_request_change's input.
type RequestChangeInput struct {
	Reason         string            `json:"reason" jsonschema:"why you need the change, for the approver"`
	Goal           string            `json:"goal,omitempty"`
	Model          string            `json:"model,omitempty"`
	ToolGrants     []store.ToolGrant `json:"toolGrants,omitempty" jsonschema:"your complete new list of tool grants"`
	Schedules      []ScheduleIn      `json:"schedules,omitempty" jsonschema:"your complete new list of schedules"`
	Triggers       []string          `json:"triggers,omitempty" jsonschema:"your complete new list of routing targets"`
	Heartbeat      *HeartbeatIn      `json:"heartbeat,omitempty"`
	ClearHeartbeat bool              `json:"clearHeartbeat,omitempty"`
}

// RequestChangeOutput reports the approval a request opened.
type RequestChangeOutput struct {
	Status     string `json:"status" jsonschema:"pending"`
	ApprovalID string `json:"approvalId"`
	Message    string `json:"message"`
}

func (t *Tools) botRequestChange(ctx context.Context, _ *mcp.CallToolRequest, in RequestChangeInput) (*mcp.CallToolResult, RequestChangeOutput, error) {
	bc, err := t.botCaller(ctx)
	if err != nil {
		return nil, RequestChangeOutput{}, err
	}
	var c bot.Change
	if in.Goal != "" {
		c.Goal = &in.Goal
	}
	if in.Model != "" {
		c.Model = &in.Model
	}
	if in.ToolGrants != nil {
		c.ToolGrants = &in.ToolGrants
	}
	if in.Triggers != nil {
		c.Triggers = &in.Triggers
	}
	if in.Schedules != nil {
		s := make([]store.BotSchedule, 0, len(in.Schedules))
		for _, x := range in.Schedules {
			s = append(s, store.BotSchedule{Name: x.Name, Cron: x.Cron, TimeZone: x.TimeZone, Prompt: x.Prompt})
		}
		c.Schedules = &s
	}
	if in.Heartbeat != nil {
		iv, err := time.ParseDuration(in.Heartbeat.Interval)
		if err != nil {
			return nil, RequestChangeOutput{}, fmt.Errorf("heartbeat interval %q is not a duration like 15m", in.Heartbeat.Interval)
		}
		c.Heartbeat = &store.BotHeartbeat{Interval: duration.Duration(iv), Watcher: in.Heartbeat.Watcher, Config: in.Heartbeat.Config}
	}
	c.ClearHeartbeat = in.ClearHeartbeat
	a, err := t.Bots.RequestChange(ctx, bc, c, in.Reason)
	if err != nil {
		return nil, RequestChangeOutput{}, err
	}
	return nil, RequestChangeOutput{Status: "pending", ApprovalID: a.ID,
		Message: "Nothing has changed yet. Someone in " + strings.Join(a.ApproverGroups, ", ") + " must approve it; carry on with your current definition."}, nil
}

// MilestoneInput is bot_milestone's input.
type MilestoneInput struct {
	ID     string `json:"id,omitempty" jsonschema:"the milestone to update; empty opens a new one"`
	Title  string `json:"title,omitempty"`
	Status string `json:"status,omitempty" jsonschema:"open or done"`
	Note   string `json:"note,omitempty" jsonschema:"one or two sentences of evidence"`
}

// MilestoneOut is one milestone.
type MilestoneOut struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
}

// MilestoneOutput lists the bot's milestones after the change.
type MilestoneOutput struct {
	Milestones []MilestoneOut `json:"milestones"`
}

func (t *Tools) botMilestone(ctx context.Context, _ *mcp.CallToolRequest, in MilestoneInput) (*mcp.CallToolResult, MilestoneOutput, error) {
	bc, err := t.botCaller(ctx)
	if err != nil {
		return nil, MilestoneOutput{}, err
	}
	b, err := t.Bots.RecordMilestone(ctx, bc, in.ID, in.Title, in.Status, in.Note)
	if err != nil {
		return nil, MilestoneOutput{}, err
	}
	out := MilestoneOutput{Milestones: []MilestoneOut{}}
	for _, m := range b.Milestones {
		out.Milestones = append(out.Milestones, MilestoneOut{ID: m.ID, Title: m.Title, Status: m.Status, Note: m.Note})
	}
	return nil, out, nil
}
