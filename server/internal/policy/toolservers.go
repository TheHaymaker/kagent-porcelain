package policy

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
)

// toolservers.json is a byte-identical copy of tools/policy/table.json: the
// one always-ask table for every tool the Workbench tool servers register.
// Default builds its tool-server rules from it, so a tool the tool servers
// treat as always-ask can never be ordinary here (review H8, A7). Tests on
// both sides check the copies against each other.
//
//go:embed toolservers.json
var toolServersJSON []byte

// ToolServerTool is one tool in the tool-server table.
type ToolServerTool struct {
	Server string     `json:"server"`
	Tool   string     `json:"tool"`
	Kind   Kind       `json:"class"`
	When   *Condition `json:"when,omitempty"`
}

// ToolServerTools is every tool the tool servers register, with its kind.
var ToolServerTools = mustParseToolServers(toolServersJSON)

func mustParseToolServers(b []byte) []ToolServerTool {
	var t struct {
		Tools []ToolServerTool `json:"tools"`
	}
	if err := json.Unmarshal(b, &t); err != nil {
		panic(fmt.Sprintf("policy: toolservers.json: %v", err))
	}
	seen := map[string]bool{}
	for _, e := range t.Tools {
		switch {
		case e.Tool == "" || seen[e.Tool]:
			panic(fmt.Sprintf("policy: toolservers.json: tool %q missing or listed twice", e.Tool))
		case !e.Kind.Valid() || e.Kind.Direct():
			panic(fmt.Sprintf("policy: toolservers.json: %s has kind %q, which tool calls cannot have", e.Tool, e.Kind))
		case e.When != nil && e.Kind == Ordinary:
			panic(fmt.Sprintf("policy: toolservers.json: %s is ordinary but has a condition", e.Tool))
		}
		seen[e.Tool] = true
	}
	return t.Tools
}

// toolServerRules returns the rules the table gives a kind: one rule naming
// every unconditional tool, and one rule per conditional tool.
func toolServerRules(kind Kind) []Rule {
	var names []string
	var out []Rule
	for _, e := range ToolServerTools {
		switch {
		case e.Kind != kind:
		case e.When == nil:
			names = append(names, e.Tool)
		default:
			out = append(out, Rule{Tools: []string{e.Tool}, When: []Condition{*e.When}})
		}
	}
	if len(names) > 0 {
		out = append([]Rule{{Tools: names}}, out...)
	}
	return out
}

// withToolServers puts the table's rules for a kind ahead of its own.
func withToolServers(kind Kind, own ...Rule) []Rule {
	return slices.Concat(toolServerRules(kind), own)
}
