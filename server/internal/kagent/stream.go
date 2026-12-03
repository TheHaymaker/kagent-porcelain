package kagent

import (
	"context"
	"fmt"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	kagentv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"google.golang.org/grpc"

	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
)

// Part is one part of a streamed message or artifact.
type Part struct {
	Text      string
	Data      any
	MediaType string
	Metadata  map[string]any
}

// Event kinds, one per A2A stream frame type.
const (
	EventStatus   = "status"
	EventArtifact = "artifact"
	EventMessage  = "message"
	EventTask     = "task"
)

// Event is one frame of an A2A stream in a form that does not tie callers to
// a2a-go. Messaging surfaces (Teams) read these; the web app reads the same
// frames in TypeScript.
type Event struct {
	Kind      string
	TaskID    string
	ContextID string
	// State is set on status and task frames.
	State string
	// Message is the status message, for reading a HITL request from it.
	Message *hitl.Message
	// Parts are the status message's, the artifact's or the message's parts.
	Parts      []Part
	Role       string
	MessageID  string
	ArtifactID string
	Append     bool
	// Artifacts are a task frame's artifacts, in order.
	Artifacts [][]Part
}

// CreateSession starts a kagent session for agent (namespace/name) owned by
// asPrincipal, as if that person had started it in the web app.
func (l *Loopback) CreateSession(ctx context.Context, as, agent, name string) (string, error) {
	ns, n, ok := strings.Cut(agent, "/")
	if !ok || ns == "" || n == "" {
		return "", fmt.Errorf("agent %q is not namespace/name", agent)
	}
	creds := grpc.PerRPCCredentials(bearer{l.minter.Mint(as, "", "create-session")})
	resp, err := kagentv1.NewSessionServiceClient(l.conn).CreateSession(ctx, &kagentv1.CreateSessionRequest{
		Agent: &kagentv1.ResourceReference{Namespace: ns, Name: n}, Name: name}, creds)
	if err != nil {
		return "", err
	}
	return resp.GetSession().GetId(), nil
}

// Stream sends a user message as asPrincipal and calls yield for each frame
// of the reply until the turn stops (finishes, fails or pauses). A yield
// error ends the stream and is returned.
func (l *Loopback) Stream(ctx context.Context, as, agent string, msg hitl.Message, yield func(Event) error) error {
	c, err := l.a2a(ctx, agent)
	if err != nil {
		return err
	}
	ctx = context.WithValue(ctx, tokenKey{}, l.minter.Mint(as, "", "converse"))
	return drain(c.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: ToA2AMessage(msg)}), yield)
}

// Follow re-attaches to a task (one resumed by an approval, say) as
// asPrincipal and streams it to its next stop.
func (l *Loopback) Follow(ctx context.Context, as, agent, taskID string, yield func(Event) error) error {
	c, err := l.a2a(ctx, agent)
	if err != nil {
		return err
	}
	ctx = context.WithValue(ctx, tokenKey{}, l.minter.Mint(as, "", "follow-task"))
	return drain(c.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: a2a.TaskID(taskID)}), yield)
}

func drain(seq func(func(a2a.Event, error) bool), yield func(Event) error) error {
	var out error
	seq(func(ev a2a.Event, err error) bool {
		if err != nil {
			out = err
			return false
		}
		if ev == nil {
			return true
		}
		if err := yield(FromA2AEvent(ev)); err != nil {
			out = err
			return false
		}
		return true
	})
	return out
}

// FromA2AEvent converts one a2a-go stream frame.
func FromA2AEvent(ev a2a.Event) Event {
	switch e := ev.(type) {
	case *a2a.TaskStatusUpdateEvent:
		out := Event{Kind: EventStatus, TaskID: string(e.TaskID), ContextID: e.ContextID, State: string(e.Status.State)}
		if m := e.Status.Message; m != nil {
			out.Message = hitlMessage(m)
			out.Parts, out.Role, out.MessageID = parts(m.Parts), string(m.Role), m.ID
		}
		return out
	case *a2a.TaskArtifactUpdateEvent:
		out := Event{Kind: EventArtifact, TaskID: string(e.TaskID), ContextID: e.ContextID, Append: e.Append}
		if e.Artifact != nil {
			out.ArtifactID, out.Parts = string(e.Artifact.ID), parts(e.Artifact.Parts)
		}
		return out
	case *a2a.Message:
		return Event{Kind: EventMessage, TaskID: string(e.TaskID), ContextID: e.ContextID, Parts: parts(e.Parts),
			Role: string(e.Role), MessageID: e.ID}
	case *a2a.Task:
		out := Event{Kind: EventTask, TaskID: string(e.ID), ContextID: e.ContextID, State: string(e.Status.State)}
		if m := e.Status.Message; m != nil {
			out.Message = hitlMessage(m)
			out.Parts, out.Role, out.MessageID = parts(m.Parts), string(m.Role), m.ID
		}
		for _, a := range e.Artifacts {
			if a != nil {
				out.Artifacts = append(out.Artifacts, parts(a.Parts))
			}
		}
		return out
	}
	return Event{}
}

func hitlMessage(m *a2a.Message) *hitl.Message {
	hm := &hitl.Message{MessageID: m.ID, ContextID: m.ContextID, TaskID: string(m.TaskID), Role: string(m.Role),
		Metadata: m.Metadata, Extensions: m.Extensions}
	for _, p := range m.Parts {
		hm.Parts = append(hm.Parts, hitl.Part{Text: p.Text(), Data: p.Data(), Metadata: p.Metadata})
	}
	return hm
}

func parts(in a2a.ContentParts) []Part {
	out := make([]Part, 0, len(in))
	for _, p := range in {
		if p == nil {
			continue
		}
		out = append(out, Part{Text: p.Text(), Data: p.Data(), MediaType: p.MediaType, Metadata: p.Metadata})
	}
	return out
}
