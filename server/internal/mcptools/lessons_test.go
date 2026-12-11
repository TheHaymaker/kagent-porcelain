package mcptools

import (
	"context"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/components"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/lesson"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

func TestLessonTools(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	if _, err := s.CreateApp(ctx, store.App{ID: "app_1", Name: "cats", OwnerID: "alice", Status: "preview"}); err != nil {
		t.Fatal(err)
	}
	v, _ := components.NewValidator()
	rec := &audit.Memory{}
	tools := &Tools{Store: s, Components: v, Audit: rec, Lessons: &lesson.Service{Store: s, Audit: rec, Embedder: lesson.HashEmbedder{}}}
	cs := connect(t, tools, identity.Caller{ID: "agent-runtime", RuntimeSessionID: "ctx1", CreatorID: "alice"})

	out, isErr := call(t, cs, ToolLessonPropose, map[string]any{"text": "Cat names are shown in bold", "scope": "app", "scopeId": "app_1"})
	if isErr || out["created"] != true {
		t.Fatalf("propose: %v", out)
	}
	l := out["lesson"].(map[string]any)
	if l["status"] != "active" || l["scope"] != "app" {
		t.Fatalf("lesson: %v", l)
	}
	out, _ = call(t, cs, ToolLessonPropose, map[string]any{"text": "Ask before adding a dependency", "scope": "organisation", "trigger": "failed_task"})
	if out["lesson"].(map[string]any)["status"] != "proposed" {
		t.Fatalf("organisation lessons wait for review: %v", out)
	}
	if _, isErr := call(t, cs, ToolLessonPropose, map[string]any{"text": "x", "trigger": "whim"}); !isErr {
		t.Fatal("unknown trigger accepted")
	}

	out, isErr = call(t, cs, ToolMemoryRecall, map[string]any{"query": "show the cat names", "appId": "app_1"})
	if isErr {
		t.Fatalf("recall: %v", out)
	}
	got := out["lessons"].([]any)
	if len(got) != 1 || got[0].(map[string]any)["text"] != "Cat names are shown in bold" {
		t.Fatalf("recall: %v", got)
	}
	ev := rec.Events[0]
	if ev.Type != lesson.EventProposed || ev.ActorID != "agent-runtime" || ev.OnBehalfOfID != "alice" || ev.SessionID != "ctx1" || ev.AppID != "app_1" {
		t.Fatalf("audit: %+v", ev)
	}
	if org, _ := s.GetLesson(ctx, rec.Events[1].Detail["lesson_id"].(string)); org.CorrectedBy != "" {
		t.Fatalf("a failed task names no corrector: %+v", org)
	}

	// Someone else's runtime cannot recall from Alice's app.
	bob := connect(t, tools, identity.Caller{ID: "agent-runtime", RuntimeSessionID: "ctx2", CreatorID: "bob"})
	if _, isErr := call(t, bob, ToolMemoryRecall, map[string]any{"query": "x", "appId": "app_1"}); !isErr {
		t.Fatal("bob recalled alice's app lessons")
	}
	// People cannot call the tools outside a conversation.
	person := connect(t, tools, identity.Caller{ID: "alice"})
	if _, isErr := call(t, person, ToolMemoryRecall, map[string]any{"query": "x"}); !isErr {
		t.Fatal("non-runtime caller allowed")
	}
}
