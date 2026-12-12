package kagent

import (
	"context"
	"errors"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
)

// Start sends msg to agent as a new conversation, as asPrincipal (who becomes
// the session's creator) on behalf of actorID. kagent creates the session
// from a message that names no context, and deduplicates on the message ID,
// so a retried Start with the same ID lands in the same session. It returns
// the A2A task the message started; its ContextID is the session.
func (l *Loopback) Start(ctx context.Context, as, actor, agent string, msg hitl.Message) (Task, error) {
	c, err := l.a2a(ctx, agent)
	if err != nil {
		return Task{}, err
	}
	ctx = context.WithValue(ctx, tokenKey{}, l.minter.Mint(as, actor, "start-task"))
	m := ToA2AMessage(msg)
	m.ContextID, m.TaskID = "", ""
	res, err := c.SendMessage(ctx, &a2a.SendMessageRequest{Message: m, Config: &a2a.SendMessageConfig{ReturnImmediately: true}})
	if err != nil {
		return Task{}, err
	}
	switch r := res.(type) {
	case *a2a.Task:
		return FromA2ATask(r), nil
	case *a2a.Message:
		// The agent answered without starting a task: the conversation
		// exists but there is nothing to watch.
		return Task{ContextID: r.ContextID, State: hitl.StateCompleted}, nil
	}
	return Task{}, errors.New("kagent returned neither a task nor a message")
}

// Cancel cancels an A2A task as asPrincipal on behalf of actorID.
func (l *Loopback) Cancel(ctx context.Context, as, actor, agent, taskID string) error {
	c, err := l.a2a(ctx, agent)
	if err != nil {
		return err
	}
	ctx = context.WithValue(ctx, tokenKey{}, l.minter.Mint(as, actor, "cancel-task"))
	_, err = c.CancelTask(ctx, &a2a.CancelTaskRequest{ID: a2a.TaskID(taskID)})
	return err
}
