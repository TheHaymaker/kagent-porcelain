// Package policy is the machine-readable always-ask classification of the
// Workbench tool servers' tools. The classification is one table,
// table.json, listing every registered tool with its class. Workbench's
// approval policy (server/internal/policy) embeds a byte-identical copy and
// builds its tool-server rules from it, so the two can never disagree. The
// tests here assert that every registered tool is in the table, that the
// copies match, and that names, classes and MCP annotations agree.
package policy

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
)

// Class is an always-ask category.
type Class string

const (
	// Ordinary is not always-ask.
	Ordinary Class = "ordinary"
	// DataDeletion: irreversibly deletes data or a running service.
	DataDeletion Class = "data_deletion"
	// IAMChange: changes who can access something.
	IAMChange Class = "iam_change"
	// NewSpend: creates a billable resource.
	NewSpend Class = "new_spend"
	// WorkflowChange: changes the state of work people track outside
	// Workbench (a Jira transition, or a reassignment), which other people
	// see and act on at once.
	WorkflowChange Class = "workflow_change"
)

// Valid reports whether c is a known class.
func (c Class) Valid() bool {
	return slices.Contains([]Class{Ordinary, DataDeletion, IAMChange, NewSpend, WorkflowChange}, c)
}

// Condition narrows an entry's class to calls whose argument has one of the
// given values or, with NotEmpty, any non-empty value. It has the shape of
// server/internal/policy's Condition.
type Condition struct {
	Arg      string   `json:"arg"`
	Equals   []string `json:"equals,omitempty"`
	NotEmpty bool     `json:"notEmpty,omitempty"`
}

// Entry is one tool in the table.
type Entry struct {
	Server string     `json:"server"`
	Tool   string     `json:"tool"`
	Class  Class      `json:"class"`
	When   *Condition `json:"when,omitempty"`
}

//go:embed table.json
var tableJSON []byte

// TableJSON is the table as embedded, for the copy check.
func TableJSON() []byte { return slices.Clone(tableJSON) }

// Table is every tool the tool servers register, with its class.
var Table = mustParse(tableJSON)

// Tools is the full catalog: server -> tool names, derived from Table.
var Tools = func() map[string][]string {
	out := map[string][]string{}
	for _, e := range Table {
		out[e.Server] = append(out[e.Server], e.Tool)
	}
	return out
}()

func mustParse(b []byte) []Entry {
	var t struct {
		Tools []Entry `json:"tools"`
	}
	if err := json.Unmarshal(b, &t); err != nil {
		panic(fmt.Sprintf("tools/policy: table.json: %v", err))
	}
	seen := map[string]bool{}
	for _, e := range t.Tools {
		switch {
		case e.Server == "" || e.Tool == "":
			panic(fmt.Sprintf("tools/policy: table.json: entry %+v has no server or tool", e))
		case seen[e.Tool]:
			panic(fmt.Sprintf("tools/policy: table.json: %s listed twice", e.Tool))
		case !e.Class.Valid():
			panic(fmt.Sprintf("tools/policy: table.json: %s has unknown class %q", e.Tool, e.Class))
		case e.When != nil && (e.Class == Ordinary || e.When.Arg == "" || (len(e.When.Equals) == 0 && !e.When.NotEmpty)):
			panic(fmt.Sprintf("tools/policy: table.json: %s has a condition that can never narrow an always-ask class", e.Tool))
		}
		seen[e.Tool] = true
	}
	return t.Tools
}

// Lookup returns a tool's table entry.
func Lookup(tool string) (Entry, bool) {
	i := slices.IndexFunc(Table, func(e Entry) bool { return e.Tool == tool })
	if i < 0 {
		return Entry{}, false
	}
	return Table[i], true
}

// Patterns are naming conventions (path.Match syntax) for always-ask tools.
// They classify a tool the table does not list, and a test checks that no
// listed tool's name implies a class its entry lacks.
var Patterns = []struct {
	Pattern string
	Class   Class
}{
	{"*_delete_*", DataDeletion},
	{"*_iam_*", IAMChange},
	{"*_share_*", IAMChange},
	{"*_create_dataset", NewSpend},
	{"*_transition_*", WorkflowChange},
}

// Classify returns the always-ask classes of a tool call. args may be nil;
// then a conditional class is included, which is the conservative answer
// for a policy that sees only tool names.
func Classify(tool string, args map[string]any) []Class {
	var out []Class
	if e, ok := Lookup(tool); ok && e.Class != Ordinary && (args == nil || e.When.holds(args)) {
		out = append(out, e.Class)
	}
	for _, p := range Patterns {
		if ok, _ := path.Match(p.Pattern, tool); ok && !slices.Contains(out, p.Class) {
			out = append(out, p.Class)
		}
	}
	return out
}

// AlwaysAsk reports whether a call needs human approval.
func AlwaysAsk(tool string, args map[string]any) bool { return len(Classify(tool, args)) > 0 }

func (c *Condition) holds(args map[string]any) bool {
	if c == nil {
		return true
	}
	v, ok := args[c.Arg]
	if !ok || v == nil {
		return false
	}
	s := strings.ToLower(fmt.Sprint(v))
	if c.NotEmpty && s == "" {
		return false
	}
	return len(c.Equals) == 0 || slices.ContainsFunc(c.Equals, func(e string) bool { return strings.ToLower(e) == s })
}
