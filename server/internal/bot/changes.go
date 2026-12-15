package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Change is a change to a bot's definition. Nil fields are left alone. It is
// JSON so a bot's request can travel inside its approval unchanged.
type Change struct {
	Goal           *string              `json:"goal,omitempty"`
	Model          *string              `json:"model,omitempty"`
	ToolGrants     *[]store.ToolGrant   `json:"toolGrants,omitempty"`
	Schedules      *[]store.BotSchedule `json:"schedules,omitempty"`
	Triggers       *[]string            `json:"triggers,omitempty"`
	Heartbeat      *store.BotHeartbeat  `json:"heartbeat,omitempty"`
	ClearHeartbeat bool                 `json:"clearHeartbeat,omitempty"`
	// Only a person may change these.
	Agent       *string               `json:"agent,omitempty"`
	DisplayName *string               `json:"displayName,omitempty"`
	MemoryScope *string               `json:"memoryScope,omitempty"`
	Lessons     *[]string             `json:"lessons,omitempty"`
	Skills      *[]store.SkillPin     `json:"skills,omitempty"`
	Milestones  *[]store.BotMilestone `json:"milestones,omitempty"`
	// The autonomy dial, handoff and the run cap are a person's call too:
	// a bot never raises its own autonomy.
	Autonomy               *string `json:"autonomy,omitempty"`
	Handoff                *bool   `json:"handoff,omitempty"`
	MaxRunsPerMergeRequest *int    `json:"maxRunsPerMergeRequest,omitempty"`
}

// Fields names what the change touches, in a fixed order.
func (c Change) Fields() []string {
	var f []string
	add := func(set bool, name string) {
		if set {
			f = append(f, name)
		}
	}
	add(c.Goal != nil, "goal")
	add(c.Model != nil, "model")
	add(c.ToolGrants != nil, "tool_grants")
	add(c.Schedules != nil, "schedules")
	add(c.Triggers != nil, "triggers")
	add(c.Heartbeat != nil || c.ClearHeartbeat, "heartbeat")
	add(c.Agent != nil, "agent")
	add(c.DisplayName != nil, "display_name")
	add(c.MemoryScope != nil, "memory_scope")
	add(c.Lessons != nil, "lessons")
	add(c.Skills != nil, "skills")
	add(c.Milestones != nil, "milestones")
	add(c.Autonomy != nil, "autonomy")
	add(c.Handoff != nil, "handoff")
	add(c.MaxRunsPerMergeRequest != nil, "max_runs_per_merge_request")
	return f
}

// Empty reports whether the change changes nothing.
func (c Change) Empty() bool { return len(c.Fields()) == 0 }

// botRequestable are the fields a bot may ask to change about itself. The
// rest (which agent it is, where its memory lives, which lessons bind it)
// only a person changes.
var botRequestable = []string{"goal", "model", "tool_grants", "schedules", "triggers", "heartbeat"}

func (c Change) applyTo(b store.Bot) store.Bot {
	if c.Goal != nil {
		b.Goal = strings.TrimSpace(*c.Goal)
	}
	if c.Model != nil {
		b.Model = *c.Model
	}
	if c.ToolGrants != nil {
		b.ToolGrants = *c.ToolGrants
	}
	if c.Schedules != nil {
		// Keep kagent's IDs for schedules that keep their name.
		ids := map[string]string{}
		for _, s := range b.Schedules {
			ids[s.Name] = s.ScheduledRunID
		}
		next := slices.Clone(*c.Schedules)
		for i := range next {
			next[i].ScheduledRunID = ids[next[i].Name]
		}
		b.Schedules = next
	}
	if c.Triggers != nil {
		b.Triggers = *c.Triggers
	}
	if c.ClearHeartbeat {
		b.Heartbeat = nil
	} else if c.Heartbeat != nil {
		b.Heartbeat = c.Heartbeat
	}
	if c.Agent != nil {
		b.AgentRef = *c.Agent
	}
	if c.DisplayName != nil {
		b.DisplayName = *c.DisplayName
	}
	if c.MemoryScope != nil {
		b.MemoryScope = *c.MemoryScope
	}
	if c.Lessons != nil {
		b.LessonRefs = *c.Lessons
	}
	if c.Milestones != nil {
		ms := slices.Clone(*c.Milestones)
		for i := range ms {
			if ms[i].Status == "" {
				ms[i].Status = MilestoneOpen
			}
		}
		b.Milestones = ms
	}
	if c.Skills != nil {
		b.Skills = slices.Clone(*c.Skills)
	}
	if c.Autonomy != nil {
		b.Autonomy = *c.Autonomy
	}
	if c.Handoff != nil {
		b.Handoff = *c.Handoff
	}
	if c.MaxRunsPerMergeRequest != nil {
		b.MaxRunsPerMergeRequest = *c.MaxRunsPerMergeRequest
	}
	return b
}

// pick returns the changed fields' values on a bot, for the audit record.
func (c Change) pick(b store.Bot) map[string]any {
	all := map[string]any{"goal": b.Goal, "model": b.Model, "tool_grants": b.ToolGrants, "schedules": b.Schedules,
		"triggers": b.Triggers, "heartbeat": b.Heartbeat, "agent": b.AgentRef, "display_name": b.DisplayName,
		"memory_scope": b.MemoryScope, "lessons": b.LessonRefs, "skills": b.Skills, "milestones": b.Milestones, "autonomy": b.Autonomy,
		"handoff": b.Handoff, "max_runs_per_merge_request": b.MaxRunsPerMergeRequest}
	out := map[string]any{}
	for _, f := range c.Fields() {
		out[f] = all[f]
	}
	return out
}

// ToolRequestChange is the MCP tool name the policy matches for bot_change.
const ToolRequestChange = "bot_request_change"

// BotCaller is a bot acting through Workbench's MCP tools: the bot, the
// session it runs in, and the person that session belongs to.
type BotCaller struct {
	Bot       store.Bot
	SessionID string
	// PersonID is who the session runs for: the person directing the bot.
	PersonID string
}

// RequestChange is a bot asking to change itself. Nothing changes now: the
// request becomes a bot_change approval, routed by the policy, and
// ApplyApproved writes it if someone eligible allows it.
func (s *Service) RequestChange(ctx context.Context, bc BotCaller, c Change, reason string) (store.Approval, error) {
	b := bc.Bot
	if c.Empty() {
		return store.Approval{}, fmt.Errorf("%w: nothing to change", ErrInvalid)
	}
	for _, f := range c.Fields() {
		if !slices.Contains(botRequestable, f) {
			return store.Approval{}, fmt.Errorf("%w: a bot cannot ask to change its %s; ask a person", ErrPermission, strings.ReplaceAll(f, "_", " "))
		}
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 2000 {
		return store.Approval{}, fmt.Errorf("%w: say why, in under 2000 characters", ErrInvalid)
	}
	if b.Status == store.BotRetired {
		return store.Approval{}, fmt.Errorf("%w: bot %s is retired", ErrConflict, b.Name)
	}
	// Check now, so an impossible request (a forbidden tool) never reaches
	// an approver's inbox.
	if err := validate(c.applyTo(b)); err != nil {
		return store.Approval{}, err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return store.Approval{}, err
	}
	var args map[string]any
	_ = json.Unmarshal(raw, &args)
	requester := bc.PersonID
	if requester == "" {
		requester = b.OwnerID
	}
	a, err := s.Approvals.RequestAction(ctx, approval.ActionRequest{
		Kind: policy.BotChange, RequesterID: requester, ActorID: botActor(b), Agent: b.AgentRef, SessionID: bc.SessionID,
		Hint:    fmt.Sprintf("%s wants to change its %s: %s", b.Name, strings.ReplaceAll(strings.Join(c.Fields(), ", "), "_", " "), reason),
		Call:    hitl.Tool{ID: "bot_change", Name: ToolRequestChange, Args: map[string]any{"botId": b.ID, "version": b.Version, "change": args, "reason": reason}},
		Surface: "agent",
	})
	if err != nil {
		return a, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: AuditChangeRequested, ActorID: botActor(b), OnBehalfOfID: requester,
		SessionID: bc.SessionID, ApprovalID: a.ID, Surface: "agent",
		Summary: fmt.Sprintf("Bot %s asked to change its %s", b.Name, strings.Join(c.Fields(), ", ")),
		Detail:  map[string]any{"bot": b.ID, "change": args, "reason": reason}})
	return a, nil
}

// ApplyApproved implements approval.Applier for bot_change: it writes a
// change a bot asked for, now that someone eligible allowed it. The
// decider is the actor of record; the bot and the person it works for are
// kept in the detail.
func (s *Service) ApplyApproved(ctx context.Context, a store.Approval) error {
	if a.Kind != policy.BotChange || a.State != store.ApprovalApproved || len(a.Calls) != 1 {
		return fmt.Errorf("%w: approval %s is not an approved bot change", ErrInvalid, a.ID)
	}
	args := a.Calls[0].Args
	botID, _ := args["botId"].(string)
	raw, err := json.Marshal(args["change"])
	if err != nil {
		return err
	}
	var c Change
	if err := json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("approval %s: %w", a.ID, err)
	}
	fail := func(err error) error {
		s.Audit.Record(ctx, store.AuditEvent{Type: AuditChangeFailed, ActorID: a.DecidedByID, OnBehalfOfID: a.RequesterID,
			SessionID: a.SessionID, ApprovalID: a.ID, Summary: "An approved bot change could not be applied: " + err.Error(),
			Detail: map[string]any{"bot": botID}})
		return err
	}
	b, err := s.Store.GetBot(ctx, botID)
	if err != nil {
		return fail(err)
	}
	for _, f := range c.Fields() {
		if !slices.Contains(botRequestable, f) {
			return fail(fmt.Errorf("%w: %s is not a field a bot may change", ErrPermission, f))
		}
	}
	_, err = s.applyChange(ctx, b, c, store.AuditEvent{Type: AuditChangeApplied, ActorID: a.DecidedByID, OnBehalfOfID: a.RequesterID,
		SessionID: a.SessionID, ApprovalID: a.ID, Surface: "approval"})
	if err != nil {
		return fail(err)
	}
	return nil
}

// RecordMilestone is a bot reporting progress: opening a milestone toward
// its goal, or marking one done. Progress is not a change to the bot's
// goal, so it needs no approval, but it is audited.
func (s *Service) RecordMilestone(ctx context.Context, bc BotCaller, id, title, status, note string) (store.Bot, error) {
	b, err := s.Store.GetBot(ctx, bc.Bot.ID)
	if err != nil {
		return b, err
	}
	if b.Status == store.BotRetired {
		return b, fmt.Errorf("%w: bot %s is retired", ErrConflict, b.Name)
	}
	if status == "" {
		status = MilestoneOpen
	}
	if status != MilestoneOpen && status != MilestoneDone {
		return b, fmt.Errorf("%w: status must be open or done", ErrInvalid)
	}
	if len(note) > 2000 || len(title) > 200 {
		return b, fmt.Errorf("%w: title or note is too long", ErrInvalid)
	}
	now := s.now().UTC()
	ms := slices.Clone(b.Milestones)
	i := slices.IndexFunc(ms, func(m store.BotMilestone) bool { return m.ID == id })
	if i < 0 {
		if strings.TrimSpace(title) == "" {
			return b, fmt.Errorf("%w: a new milestone needs a title", ErrInvalid)
		}
		if id == "" {
			id = store.NewID("ms")
		}
		if len(ms) >= 50 {
			return b, fmt.Errorf("%w: a bot keeps at most 50 milestones", ErrInvalid)
		}
		ms = append(ms, store.BotMilestone{ID: id, Title: title})
		i = len(ms) - 1
	} else if title != "" {
		ms[i].Title = title
	}
	ms[i].Status, ms[i].Note, ms[i].UpdatedAt = status, note, &now
	updated, err := s.Store.SetBotMilestones(ctx, b.ID, ms)
	if err != nil {
		return b, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: AuditMilestone, ActorID: botActor(b), OnBehalfOfID: bc.PersonID, SessionID: bc.SessionID,
		Surface: "agent", Summary: fmt.Sprintf("Bot %s: milestone %q is %s", b.Name, ms[i].Title, status),
		Detail: map[string]any{"bot": b.ID, "milestone": ms[i]}})
	return updated, nil
}
