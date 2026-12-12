package messaging

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/components"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
)

// kagent's A2A part metadata keys (the web app reads the same ones).
const (
	metaPartType = "kagent.dev/a2a/part-type"
	metaThought  = "kagent.dev/a2a/thought"
)

// pieceKind says what a stream frame contributed.
type pieceKind int

const (
	// pieceText adds text to the reply. newBlock starts a new paragraph.
	pieceText pieceKind = iota
	// pieceSurface carries A2UI messages.
	pieceSurface
	// pieceStatus reports the task's state.
	pieceStatus
)

type piece struct {
	kind     pieceKind
	text     string
	newBlock bool
	a2ui     []map[string]any
	state    string
	taskID   string
	message  *hitl.Message
}

// reader turns A2A frames into pieces of a reply. It is a Go port of the web
// app's FrameReader, keeping the fixes learned against a live controller:
// a status message that repeats the artifact text is shown once, artifact
// appends are how tokens stream, a status message carrying a HITL request is
// not shown as prose, and runtime control traffic is hidden.
type reader struct {
	statusReply string
	delivered   map[string]bool
	artifacts   map[string]string
	sawContent  bool
}

func newReader() *reader {
	return &reader{delivered: map[string]bool{}, artifacts: map[string]string{}}
}

func (r *reader) read(ev kagent.Event) []piece {
	var out []piece
	switch ev.Kind {
	case kagent.EventStatus:
		_, hitlReq := hitl.ReadRequest(ev.TaskID, ev.ContextID, ev.Message)
		if ev.Message != nil && !hitlReq && ev.Role != "ROLE_USER" && ev.Role != "user" {
			id := ev.MessageID
			if id == "" || !r.delivered[id] {
				if id != "" {
					r.delivered[id] = true
				}
				text, surfaces := r.content(ev.Parts)
				if text != "" {
					r.statusReply = text
					out = append(out, piece{kind: pieceText, text: text, newBlock: true})
				}
				out = append(out, surfaces...)
			}
		}
		out = append(out, piece{kind: pieceStatus, state: ev.State, taskID: ev.TaskID, message: ev.Message})
	case kagent.EventArtifact:
		text, surfaces := r.content(ev.Parts)
		out = append(out, surfaces...)
		if text == "" {
			return out
		}
		prev, seen := r.artifacts[ev.ArtifactID]
		switch {
		case seen && ev.Append:
			r.artifacts[ev.ArtifactID] = prev + text
			out = append(out, piece{kind: pieceText, text: text})
		case seen && strings.HasPrefix(text, prev):
			// A full re-send of a growing artifact: show what is new.
			r.artifacts[ev.ArtifactID] = text
			if rest := text[len(prev):]; rest != "" {
				out = append(out, piece{kind: pieceText, text: rest})
			}
		case !seen && r.statusReply != "" && text == r.statusReply:
			// The artifact repeats the status message already shown.
			r.statusReply = ""
			r.artifacts[ev.ArtifactID] = text
		default:
			r.statusReply = ""
			r.artifacts[ev.ArtifactID] = text
			out = append(out, piece{kind: pieceText, text: text, newBlock: true})
		}
	case kagent.EventMessage:
		if ev.Role == "ROLE_USER" || ev.Role == "user" || (ev.MessageID != "" && r.delivered[ev.MessageID]) {
			return nil
		}
		if ev.MessageID != "" {
			r.delivered[ev.MessageID] = true
		}
		text, surfaces := r.content(ev.Parts)
		if text != "" {
			out = append(out, piece{kind: pieceText, text: text, newBlock: true})
		}
		out = append(out, surfaces...)
	case kagent.EventTask:
		// A task frame is a snapshot. Its artifacts matter only when the
		// stream showed nothing else (a server that does not stream).
		if !r.sawContent {
			for _, a := range ev.Artifacts {
				text, surfaces := r.content(a)
				if text != "" {
					out = append(out, piece{kind: pieceText, text: text, newBlock: true})
				}
				out = append(out, surfaces...)
			}
		}
		out = append(out, piece{kind: pieceStatus, state: ev.State, taskID: ev.TaskID, message: ev.Message})
	}
	return out
}

// content splits parts into visible text and A2UI surfaces.
func (r *reader) content(parts []kagent.Part) (string, []piece) {
	var text strings.Builder
	var surfaces []piece
	for _, p := range parts {
		if thought, _ := p.Metadata[metaThought].(bool); thought {
			continue
		}
		if p.Data == nil {
			text.WriteString(p.Text)
			continue
		}
		if msgs := a2uiFromPart(p); len(msgs) > 0 {
			surfaces = append(surfaces, piece{kind: pieceSurface, a2ui: msgs})
		}
	}
	if text.Len() > 0 || len(surfaces) > 0 {
		r.sawContent = true
	}
	return text.String(), surfaces
}

// a2uiFromPart finds A2UI messages in a part by either route agents use: a
// DataPart typed application/a2ui+json, or the result of a workbench_show
// tool call.
func a2uiFromPart(p kagent.Part) []map[string]any {
	mime := p.MediaType
	if mime == "" {
		mime, _ = p.Metadata["mimeType"].(string)
	}
	mime = strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]))
	if mime == components.MimeType {
		return messageList(p.Data, "")
	}
	data, ok := p.Data.(map[string]any)
	if !ok {
		return nil
	}
	if pt, _ := p.Metadata[metaPartType].(string); pt != "function_response" {
		return nil
	}
	if !isWorkbenchShow(data["name"]) {
		return nil
	}
	return a2uiFromToolResponse(data["response"])
}

var showToolRE = regexp.MustCompile(`(^|[_.:/-])workbench_show$`)

func isWorkbenchShow(name any) bool {
	s, ok := name.(string)
	return ok && showToolRE.MatchString(s)
}

// a2uiFromToolResponse reads {"a2ui": {"surfaceId", "messages"}} from an MCP
// CallToolResult, wherever the runtime left it.
func a2uiFromToolResponse(resp any) []map[string]any {
	var candidates []any
	switch x := resp.(type) {
	case map[string]any:
		candidates = append(candidates, x["structuredContent"], x, x["result"])
		if content, ok := x["content"].([]any); ok {
			for _, item := range content {
				if m, ok := item.(map[string]any); ok && m["type"] == "text" {
					if s, ok := m["text"].(string); ok {
						var v any
						if json.Unmarshal([]byte(s), &v) == nil {
							candidates = append(candidates, v)
						}
					}
				}
			}
		}
	case string:
		var v any
		if json.Unmarshal([]byte(x), &v) == nil {
			candidates = append(candidates, v)
		}
	}
	for _, c := range candidates {
		m, ok := c.(map[string]any)
		if !ok {
			continue
		}
		env, ok := m["a2ui"].(map[string]any)
		if !ok {
			continue
		}
		sid, _ := env["surfaceId"].(string)
		if msgs := messageList(env["messages"], sid); len(msgs) > 0 {
			return msgs
		}
	}
	return nil
}

// messageList reads A2UI messages, filling in a surfaceId the envelope named.
func messageList(v any, surfaceID string) []map[string]any {
	var list []any
	switch x := v.(type) {
	case []any:
		list = x
	case map[string]any:
		list = []any{x}
	case []map[string]any:
		for _, m := range x {
			list = append(list, m)
		}
	}
	var out []map[string]any
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if surfaceID != "" {
			for _, k := range []string{"createSurface", "updateComponents", "updateDataModel", "deleteSurface"} {
				if body, ok := m[k].(map[string]any); ok {
					if _, has := body["surfaceId"]; !has {
						body["surfaceId"] = surfaceID
					}
				}
			}
		}
		out = append(out, m)
	}
	return out
}
