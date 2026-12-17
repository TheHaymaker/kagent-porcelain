package mcptools

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/lesson"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Learning-loop tool names. Every harness, Claude Code included, binds them
// from Workbench's /mcp, which is why lessons are not kagent memory.
const (
	ToolLessonPropose = "lesson_propose"
	ToolMemoryRecall  = "memory_recall"
)

func (t *Tools) registerLessons(s *mcp.Server) {
	if t.Lessons == nil {
		return
	}
	no := new(false)
	mcp.AddTool(s, &mcp.Tool{Name: ToolLessonPropose, Title: "Write down a lesson",
		Description: "Record a short rule you learned, so you and other agents do not repeat a mistake. Call it when the requester corrects you " +
			"(trigger \"correction\") or after a task fails and you found out why (trigger \"failed_task\"). One rule per call, at most " +
			fmt.Sprint(lesson.MaxText) + " characters, written as an instruction (\"Use UK date formats in this app\"). Scope: \"person\" (how this requester " +
			"likes things, the default), \"app\" (this app only; give appId), \"repository\" (give the repository URL), \"crew\" (give the crew id; " +
			"a crew member reviews it) or \"organisation\" (every app; the platform team reviews it). Never put secrets or personal data in a lesson.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, IdempotentHint: true, OpenWorldHint: no}}, t.lessonPropose)
	mcp.AddTool(s, &mcp.Tool{Name: ToolMemoryRecall, Title: "Recall lessons",
		Description: "Read the lessons that apply to your work before you start: the requester's own, the app's and its repository's, " +
			"your crew's, and the organisation's, most relevant first. Call it at the start of every task with a one-sentence query saying " +
			"what you are about to do, and follow the lessons it returns unless the requester says otherwise.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no}}, t.memoryRecall)
}

func runtimeActor(c identity.Caller) lesson.Actor {
	return lesson.Actor{ID: c.ID, PersonID: c.CreatorID, SessionID: c.RuntimeSessionID, Surface: "agent"}
}

// ProposeInput is lesson_propose's input.
type ProposeInput struct {
	Text    string `json:"text" jsonschema:"the rule, one or two sentences, written as an instruction"`
	Scope   string `json:"scope,omitempty" jsonschema:"person (default), app, repository, crew or organisation"`
	ScopeID string `json:"scopeId,omitempty" jsonschema:"the appId, repository URL or crew id; empty for person and organisation"`
	Trigger string `json:"trigger,omitempty" jsonschema:"correction (default) or failed_task"`
	EventID string `json:"eventId,omitempty" jsonschema:"the message or tool call the lesson came from, if known"`
}

// LessonOut is a lesson as agents see it.
type LessonOut struct {
	ID      string  `json:"id"`
	Text    string  `json:"text"`
	Scope   string  `json:"scope"`
	ScopeID string  `json:"scopeId,omitempty"`
	Status  string  `json:"status"`
	Score   float64 `json:"score,omitempty"`
	// ConflictsWith lists lessons judged to contradict this one; ask the
	// requester which applies.
	ConflictsWith []string `json:"conflictsWith,omitempty"`
}

func lessonOut(l store.Lesson) LessonOut {
	out := LessonOut{ID: l.ID, Text: l.Text, Scope: l.Scope, ScopeID: l.ScopeID, Status: l.Status, Score: l.Score}
	for _, c := range l.Conflicts {
		out.ConflictsWith = append(out.ConflictsWith, c.LessonID)
	}
	return out
}

// ProposeOutput is lesson_propose's result.
type ProposeOutput struct {
	Lesson  LessonOut `json:"lesson"`
	Created bool      `json:"created"`
	Message string    `json:"message"`
}

func (t *Tools) lessonPropose(ctx context.Context, _ *mcp.CallToolRequest, in ProposeInput) (*mcp.CallToolResult, ProposeOutput, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, ProposeOutput{}, err
	}
	scope := in.Scope
	if scope == "" {
		scope = store.ScopePerson
	}
	var failure bool
	switch in.Trigger {
	case "", "correction":
	case "failed_task":
		failure = true
	default:
		return nil, ProposeOutput{}, errors.New(`trigger must be "correction" or "failed_task"`)
	}
	l, created, err := t.Lessons.Propose(ctx, runtimeActor(c), lesson.Proposal{Text: in.Text, Scope: scope, ScopeID: in.ScopeID,
		SessionID: c.RuntimeSessionID, EventID: in.EventID, FromFailure: failure})
	if err != nil {
		return nil, ProposeOutput{}, err
	}
	msg := "Recorded. It applies from now on."
	switch {
	case !created:
		msg = "This lesson was already known; recorded that it came up again."
	case l.Status == store.LessonProposed:
		msg = "Recorded as a proposal; it applies once it is reviewed."
	}
	return nil, ProposeOutput{Lesson: lessonOut(l), Created: created, Message: msg}, nil
}

// RecallInput is memory_recall's input.
type RecallInput struct {
	Query      string   `json:"query" jsonschema:"one sentence: what you are about to do"`
	AppID      string   `json:"appId,omitempty" jsonschema:"the app you are working on, if any"`
	Repository string   `json:"repository,omitempty" jsonschema:"the repository URL you are working in, if any"`
	CrewIDs    []string `json:"crewIds,omitempty" jsonschema:"crews you are working for, if any"`
	Limit      int      `json:"limit,omitempty" jsonschema:"at most this many lessons (default 10, at most 50)"`
}

// RecallOutput is memory_recall's result.
type RecallOutput struct {
	Lessons []LessonOut `json:"lessons"`
}

func (t *Tools) memoryRecall(ctx context.Context, _ *mcp.CallToolRequest, in RecallInput) (*mcp.CallToolResult, RecallOutput, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, RecallOutput{}, err
	}
	list, err := t.Lessons.Recall(ctx, runtimeActor(c), lesson.RecallRequest{Query: in.Query, AppID: in.AppID, Repository: in.Repository,
		CrewIDs: in.CrewIDs, Limit: in.Limit})
	if err != nil {
		return nil, RecallOutput{}, err
	}
	// A bot on a work item that recalls a crew convention applied it there.
	t.Lessons.RecordApplied(ctx, c.RuntimeSessionID, list)
	out := RecallOutput{Lessons: []LessonOut{}}
	for _, l := range list {
		out.Lessons = append(out.Lessons, lessonOut(l))
	}
	return nil, out, nil
}
