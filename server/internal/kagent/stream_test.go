package kagent

import (
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
)

func TestFromA2AEvent(t *testing.T) {
	msg := &a2a.Message{ID: "m1", Role: a2a.MessageRoleAgent, Parts: a2a.ContentParts{a2a.NewTextPart("Need approval")},
		Extensions: []string{hitl.ExtensionURI}, Metadata: map[string]any{hitl.ExtensionURI: map[string]any{"type": "ask_user_request", "id": "q"}}}
	st := FromA2AEvent(&a2a.TaskStatusUpdateEvent{TaskID: "t1", ContextID: "c1", Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired, Message: msg}})
	if st.Kind != EventStatus || st.TaskID != "t1" || st.State != hitl.StateInputRequired || st.MessageID != "m1" || len(st.Parts) != 1 {
		t.Fatalf("%+v", st)
	}
	if _, ok := hitl.ReadRequest(st.TaskID, st.ContextID, st.Message); !ok {
		t.Fatal("the status message must carry the HITL request through")
	}
	data := a2a.NewDataPart(map[string]any{"x": 1.0})
	data.MediaType = "application/a2ui+json"
	art := FromA2AEvent(&a2a.TaskArtifactUpdateEvent{TaskID: "t1", Append: true, Artifact: &a2a.Artifact{ID: "a1", Parts: a2a.ContentParts{a2a.NewTextPart("hi"), data}}})
	if art.Kind != EventArtifact || art.ArtifactID != "a1" || !art.Append || art.Parts[0].Text != "hi" || art.Parts[1].MediaType != "application/a2ui+json" {
		t.Fatalf("%+v", art)
	}
}
