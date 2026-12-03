package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	kagentv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
)

// A2A headers, as the web app sends them (web/src/api/transport.ts and
// web/src/api/chat/hitl.ts). The HITL extension must be active on the call
// that sends a turn, or a question the agent asks carries no structured
// payload and can never be answered.
const (
	a2aVersionHeader    = "a2a-version"
	a2aExtensionsHeader = "a2a-extensions"
	hitlExtensionURI    = "https://kagent.dev/extensions/hitl/v1"
	metaThought         = "kagent.dev/a2a/thought"
	metaPartType        = "kagent.dev/a2a/part-type"
)

// chat sends one message to an agent and streams the reply. Without
// --session it starts a new conversation, as the web app's home page does
// (SessionService.CreateSession, then A2A SendStreamingMessage into it).
// Approvals the turn raises are decided with `wb approvals`, or in the web
// app, which shows the same conversation.
func (a *app) chat(ctx context.Context, args []string) error {
	fs := a.flags("chat")
	agent := fs.String("agent", "", "agent as namespace/name (default: the configured agent)")
	sessionID := fs.String("session", "", "continue this conversation")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	text := strings.TrimSpace(strings.Join(pos, " "))
	if text == "" || text == "-" {
		b, err := io.ReadAll(a.stdin)
		if err != nil {
			return err
		}
		text = strings.TrimSpace(string(b))
	}
	if text == "" {
		return errors.New("usage: wb chat [--agent ns/name] [--session ID] MESSAGE (or the message on stdin)")
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	sessions := kagentv1.NewSessionServiceClient(c)

	name := *agent
	if *sessionID == "" {
		if name == "" {
			name = c.settings.Agent
		}
		ns, n, ok := strings.Cut(name, "/")
		if !ok || ns == "" || n == "" {
			return errors.New("which agent? pass --agent namespace/name, or set one with `wb login --agent`")
		}
		title := text
		if r := []rune(title); len(r) > 60 {
			title = string(r[:57]) + "…"
		}
		resp, err := sessions.CreateSession(ctx, &kagentv1.CreateSessionRequest{
			Agent: &kagentv1.ResourceReference{Namespace: ns, Name: n}, RequestId: newID(), Name: title})
		if err != nil {
			return fmt.Errorf("start conversation: %w", err)
		}
		*sessionID = resp.GetSession().GetId()
		fmt.Fprintf(a.stderr, "Conversation %s (%s/c/%s)\n", *sessionID, strings.TrimRight(c.settings.Server, "/"), *sessionID)
	} else if name == "" {
		resp, err := sessions.GetSession(ctx, &kagentv1.GetSessionRequest{SessionId: *sessionID})
		if err != nil {
			return fmt.Errorf("read conversation: %w", err)
		}
		ref := resp.GetSession().GetAgent().GetRef()
		name = ref.GetNamespace() + "/" + ref.GetName()
	}

	ctx = metadata.AppendToOutgoingContext(ctx, a2aVersionHeader, "1.0", a2aExtensionsHeader, hitlExtensionURI)
	stream, err := a2apb.NewA2AServiceClient(c).SendStreamingMessage(ctx, &a2apb.SendMessageRequest{
		Tenant: name,
		Message: &a2apb.Message{MessageId: newID(), ContextId: *sessionID, Role: a2apb.Role_ROLE_USER,
			Parts: []*a2apb.Part{{Content: &a2apb.Part_Text{Text: text}}}},
	})
	if err != nil {
		return err
	}
	r := &replyPrinter{out: a.stdout, info: a.stderr, json: a.jsonOut, atLineStart: true}
	for {
		frame, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if err := r.frame(frame); err != nil {
			return err
		}
	}
	r.finish(c.settings.Server, *sessionID)
	return nil
}

// replyPrinter renders A2A frames as plain text, following the web app's
// FrameReader in the rules that matter on a terminal: appended artifact
// chunks stream as they come, and an artifact repeating the status text
// already shown is not printed twice.
type replyPrinter struct {
	out, info   io.Writer
	json        bool
	statusReply string
	seen        map[string]bool
	state       a2apb.TaskState
	atLineStart bool
}

func (r *replyPrinter) frame(f *a2apb.StreamResponse) error {
	if r.json {
		b, err := protojson.Marshal(f)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(r.out, string(b))
		return err
	}
	if r.seen == nil {
		r.seen = map[string]bool{}
	}
	switch p := f.GetPayload().(type) {
	case *a2apb.StreamResponse_StatusUpdate:
		st := p.StatusUpdate.GetStatus()
		r.state = st.GetState()
		m := st.GetMessage()
		if m != nil && m.GetRole() == a2apb.Role_ROLE_AGENT && !r.seen[m.GetMessageId()] {
			r.seen[m.GetMessageId()] = true
			text := r.parts(m.GetParts())
			if text != "" {
				r.statusReply = text
				r.write(text)
			}
		}
	case *a2apb.StreamResponse_ArtifactUpdate:
		art := p.ArtifactUpdate.GetArtifact()
		text := r.parts(art.GetParts())
		if text == "" {
			return nil
		}
		if p.ArtifactUpdate.GetAppend() {
			r.write(text)
			return nil
		}
		if text == r.statusReply {
			r.statusReply = ""
			return nil
		}
		r.write(text)
	case *a2apb.StreamResponse_Message:
		if text := r.parts(p.Message.GetParts()); text != "" {
			r.write(text)
		}
	case *a2apb.StreamResponse_Task:
		r.state = p.Task.GetStatus().GetState()
	}
	return nil
}

// parts returns the visible text; tool calls are noted on stderr.
func (r *replyPrinter) parts(parts []*a2apb.Part) string {
	var b strings.Builder
	for _, part := range parts {
		meta := part.GetMetadata().GetFields()
		switch c := part.GetContent().(type) {
		case *a2apb.Part_Text:
			if meta[metaThought].GetBoolValue() {
				continue
			}
			b.WriteString(c.Text)
		case *a2apb.Part_Data:
			if meta[metaPartType].GetStringValue() == "function_call" {
				name := c.Data.GetStructValue().GetFields()["name"].GetStringValue()
				if name != "" && name != "ask_user" && name != "adk_request_confirmation" {
					r.note("tool: " + name)
				}
			}
		}
	}
	return b.String()
}

func (r *replyPrinter) write(s string) {
	fmt.Fprint(r.out, s)
	r.atLineStart = strings.HasSuffix(s, "\n")
}

func (r *replyPrinter) note(s string) {
	if !r.atLineStart {
		fmt.Fprintln(r.out)
		r.atLineStart = true
	}
	fmt.Fprintf(r.info, "· %s\n", s)
}

func (r *replyPrinter) finish(server, sessionID string) {
	if r.json {
		return
	}
	if !r.atLineStart {
		fmt.Fprintln(r.out)
	}
	switch r.state {
	case a2apb.TaskState_TASK_STATE_INPUT_REQUIRED, a2apb.TaskState_TASK_STATE_AUTH_REQUIRED:
		fmt.Fprintf(r.info, "The agent is waiting: answer or approve in the web app (%s/c/%s) or with `wb approvals list`.\n",
			strings.TrimRight(server, "/"), sessionID)
	case a2apb.TaskState_TASK_STATE_FAILED, a2apb.TaskState_TASK_STATE_REJECTED:
		fmt.Fprintln(r.info, "The turn failed.")
	case a2apb.TaskState_TASK_STATE_CANCELED:
		fmt.Fprintln(r.info, "The turn was cancelled.")
	}
	fmt.Fprintf(r.info, "Continue with: wb chat --session %s MESSAGE\n", sessionID)
}

func newID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
