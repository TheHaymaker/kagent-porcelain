package main

import (
	"reflect"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestParseBotTools(t *testing.T) {
	got, err := parseBotTools("bot_a:workbench-api:workbench_reply_to_work_item,work_item_handoff; bot_a:+handoff;" +
		"bot_b:workbench-api:workbench_reply_to_work_item;bot_a:docs-mcp:docs_search;")
	if err != nil {
		t.Fatal(err)
	}
	want := []botToolsChange{
		{BotID: "bot_a", Handoff: true, Adds: []store.ToolGrant{
			{Server: "workbench-api", Tools: []string{"workbench_reply_to_work_item", "work_item_handoff"}},
			{Server: "docs-mcp", Tools: []string{"docs_search"}},
		}},
		{BotID: "bot_b", Adds: []store.ToolGrant{{Server: "workbench-api", Tools: []string{"workbench_reply_to_work_item"}}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	only, err := parseBotTools("bot_c:+handoff")
	if err != nil || !reflect.DeepEqual(only, []botToolsChange{{BotID: "bot_c", Handoff: true}}) {
		t.Fatalf("%+v %v", only, err)
	}
	for _, bad := range []string{"", ";", "bot_a", "bot_a:", ":srv:tool", "bot_a:srv", "bot_a:srv:", "bot_a::tool",
		"bot_a:srv: , ", "bot_a:srv:tool:extra", "bot_a:+handof"} {
		if _, err := parseBotTools(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
