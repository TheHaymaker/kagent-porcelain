package policy

import (
	"bytes"
	"os"
	"testing"
)

// TestToolServerTableIsTheToolsCopy: toolservers.json must be byte-identical
// to tools/policy/table.json, which the tool servers' tests check against
// every registered tool (review A7).
func TestToolServerTableIsTheToolsCopy(t *testing.T) {
	b, err := os.ReadFile("../../../tools/policy/table.json")
	if err != nil {
		t.Fatalf("read tools/policy/table.json: %v", err)
	}
	if !bytes.Equal(b, toolServersJSON) {
		t.Fatal("toolservers.json differs from tools/policy/table.json; copy the table across")
	}
	if len(ToolServerTools) == 0 {
		t.Fatal("the tool-server table is empty")
	}
}

// TestDefaultClassifiesEveryToolServerTool checks the default policy against
// every tool in the table, with and without a server prefix: an always-ask
// tool takes exactly its table kind, so a remembered answer can never cover
// it, and an ordinary tool stays ordinary (review H8: cloudrun_share_preview
// was ordinary here while the tool servers called it an IAM change).
func TestDefaultClassifiesEveryToolServerTool(t *testing.T) {
	p := Default("approvers")
	for _, e := range ToolServerTools {
		if e.Kind != Ordinary && p.For(e.Kind).Kind != e.Kind {
			t.Errorf("%s: kind %s has no policy in Default", e.Tool, e.Kind)
		}
		for _, name := range []string{e.Tool, e.Server + "__" + e.Tool} {
			if e.When == nil {
				if got := p.Classify(name, nil); got != e.Kind {
					t.Errorf("%s: classified %s, table says %s", name, got, e.Kind)
				}
				continue
			}
			met := map[string]any{e.When.Arg: "x"}
			if len(e.When.Equals) > 0 {
				met[e.When.Arg] = e.When.Equals[0]
			}
			if got := p.Classify(name, met); got != e.Kind {
				t.Errorf("%s %v: classified %s, table says %s", name, met, got, e.Kind)
			}
			if got := p.Classify(name, map[string]any{}); got != Ordinary {
				t.Errorf("%s without %s: classified %s, want ordinary", name, e.When.Arg, got)
			}
		}
		if e.Kind != Ordinary && !e.Kind.AlwaysAsk() {
			t.Errorf("%s: kind %s does not always ask", e.Tool, e.Kind)
		}
	}
}

func TestShareIsAnIAMChange(t *testing.T) {
	p := Default("approvers")
	for _, tool := range []string{"cloudrun_share_preview", "cloudrun-mcp__cloudrun_share_preview", "other_share_thing"} {
		if got := p.Classify(tool, map[string]any{"member": "user:a@example.com"}); got != IAMChange {
			t.Errorf("%s: %s, want iam_change", tool, got)
		}
	}
	if r := p.Route(IAMChange, "alice"); r.MayDecide(Decider{ID: "alice", Groups: []string{"approvers"}}) {
		t.Fatal("the requester decided their own share")
	}
}

func TestToolServerTableRejectsBadEntries(t *testing.T) {
	for _, b := range []string{
		`{"tools":[{"server":"a","tool":"x","class":"ordinary"},{"server":"a","tool":"x","class":"ordinary"}]}`,
		`{"tools":[{"server":"a","tool":"x","class":"library_publish"}]}`,
		`{"tools":[{"server":"a","tool":"x","class":"nonsense"}]}`,
		`{"tools":[{"server":"a","tool":"x","class":"ordinary","when":{"arg":"y","notEmpty":true}}]}`,
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("accepted %s", b)
				}
			}()
			mustParseToolServers([]byte(b))
		}()
	}
}
