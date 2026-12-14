package library

import (
	"fmt"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The workflow graph (P6.1). A workflow manifest in graph form is nodes
// joined by control-flow edges. Work enters at the one source node and
// follows the edges. A connector tool or a data query on the way is carried
// out by the next bot after it (or, with none after it, the bot before it).
// Nothing here runs a workflow: a published one is compiled to routing
// rules, grants and a goal's dependent tasks, which already run.

// Node kinds.
const (
	// NodeSource is where work comes in: an integration's events, a
	// schedule, or a person starting it.
	NodeSource = "source"
	// NodeBot is one of the crew's bots doing a step.
	NodeBot = "bot"
	// NodeConnectorTool is one tool of a connector (an MCP server).
	NodeConnectorTool = "connector_tool"
	// NodeDataQuery reads a data source.
	NodeDataQuery = "data_query"
	// NodeCondition sends work down one of its outgoing edges.
	NodeCondition = "condition"
	// NodePersonApproval waits for a person.
	NodePersonApproval = "person_approval"
	// NodeOutput is where the result goes.
	NodeOutput = "output"
)

// NodeKinds lists every node kind.
var NodeKinds = []string{NodeSource, NodeBot, NodeConnectorTool, NodeDataQuery, NodeCondition, NodePersonApproval, NodeOutput}

// Limits on a graph, so it stays something a person can read and a goal
// can run.
const (
	MaxWorkflowNodes = 40
	MaxWorkflowEdges = 80
	// MaxRetry bounds a retry edge.
	MaxRetry = 5
)

// DefaultDataServer is the connector a data query goes through when the
// node names none.
const DefaultDataServer = "bigquery-mcp"

// Who may give a person approval.
const (
	ApproverMaintainers = "maintainers"
	ApproverRequester   = "requester"
)

// Output targets: the linear form's write-back targets, and the two things
// a maker's workflow makes.
var outputTargets = []string{"merge_request_note", "jira_comment", "teams_reply", "draft_merge_request", "report_card", "none"}

// WorkflowNode is one node. Which fields apply depends on Kind.
type WorkflowNode struct {
	// ID names the node within the workflow.
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// Label is what people read on the canvas.
	Label string `json:"label,omitempty"`

	// Source: what starts the workflow, and which of the source's work it
	// takes (label, component, pipeline, alert, project or channel).
	Trigger *Trigger          `json:"trigger,omitempty"`
	Match   map[string]string `json:"match,omitempty"`

	// Bot: the crew's bot by name, what it is asked to do at this step,
	// and optionally a lower autonomy level for this step than the bot's
	// own (suggest, draft or ready). A step never raises a bot's level.
	Bot         string `json:"bot,omitempty"`
	Instruction string `json:"instruction,omitempty"`
	Autonomy    string `json:"autonomy,omitempty"`

	// Connector tool: the server and its tool. A data query may name a
	// server too; it defaults to DefaultDataServer.
	Server string `json:"server,omitempty"`
	Tool   string `json:"tool,omitempty"`

	// Data query: the data source (a BigQuery dataset or table) and,
	// optionally, the query to run.
	Dataset string `json:"dataset,omitempty"`
	Query   string `json:"query,omitempty"`

	// Condition: the question that picks the branch, in plain words. Each
	// outgoing edge says which answer it is for (When).
	Question string `json:"question,omitempty"`

	// Person approval: maintainers (the default) or requester.
	Approver string `json:"approver,omitempty"`

	// Output: where the result goes.
	Target string `json:"target,omitempty"`

	// Position is where the canvas drew it. It means nothing to the server.
	Position *Position `json:"position,omitempty"`
}

// Position is canvas coordinates.
type Position struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// WorkflowEdge is control flow from one node to another.
type WorkflowEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Label is what people read on the edge.
	Label string `json:"label,omitempty"`
	// When, on an edge out of a condition, is the answer it is for.
	When string `json:"when,omitempty"`
	// Retry marks the one kind of edge that may point backwards: the node
	// it leaves checks the work of the bot it returns to, which tries
	// again at most this many times.
	Retry int `json:"retry,omitempty"`
	// OnRequest marks a step that runs only when someone asks for it.
	OnRequest bool `json:"onRequest,omitempty"`
}

// WorkflowGraph is a workflow as nodes and edges.
type WorkflowGraph struct {
	Nodes []WorkflowNode
	Edges []WorkflowEdge
	// Linear says the graph was read from the linear form: its bot nodes
	// name the one bot the workflow installs, not bots a crew already has.
	Linear bool
}

// IsGraph reports whether the manifest is in graph form.
func (m *WorkflowManifest) IsGraph() bool { return len(m.Nodes) > 0 || len(m.Edges) > 0 }

// Graph reads the manifest as a graph. The linear form becomes a chain:
// its trigger, each step in order, then its write-back.
func (m *WorkflowManifest) Graph() WorkflowGraph {
	if m.IsGraph() {
		return WorkflowGraph{Nodes: m.Nodes, Edges: m.Edges}
	}
	g := WorkflowGraph{Linear: true}
	trigger := Trigger{}
	if m.Trigger != nil {
		trigger = *m.Trigger
	}
	src := WorkflowNode{ID: "trigger", Kind: NodeSource, Label: sourceLabel(trigger), Trigger: &trigger}
	if len(m.Routing) > 0 {
		// The linear form may hold several rules; the chain shows the first.
		src.Match = m.Routing[0].Match
	}
	g.Nodes = append(g.Nodes, src)
	prev := src.ID
	for i, s := range m.Steps {
		n := WorkflowNode{ID: fmt.Sprintf("step-%d", i+1), Kind: NodeBot, Label: s.Name, Bot: m.Bot, Instruction: s.Instruction}
		g.Nodes = append(g.Nodes, n)
		g.Edges = append(g.Edges, WorkflowEdge{From: prev, To: n.ID})
		prev = n.ID
	}
	if m.WriteBack != nil && m.WriteBack.Target != "" && m.WriteBack.Target != "none" {
		out := WorkflowNode{ID: "write-back", Kind: NodeOutput, Label: strings.ReplaceAll(m.WriteBack.Target, "_", " "), Target: m.WriteBack.Target}
		g.Nodes = append(g.Nodes, out)
		g.Edges = append(g.Edges, WorkflowEdge{From: prev, To: out.ID})
	}
	return g
}

func sourceLabel(t Trigger) string {
	switch {
	case t.Source == "schedule":
		return "Schedule " + t.Schedule
	case len(t.Events) > 0:
		return t.Source + ": " + strings.Join(t.Events, ", ")
	default:
		return t.Source
	}
}

// Issue severities.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

// WorkflowIssue is one thing wrong with a workflow, in words a person can
// act on, pinned to the node or edge it is about so a canvas can show it
// there. An error refuses the workflow; a warning does not.
type WorkflowIssue struct {
	Severity string `json:"severity"`
	// Code names the rule, for clients and tests.
	Code string `json:"code"`
	// NodeID is the node it is about; empty for the whole graph or an edge.
	NodeID string `json:"nodeId,omitempty"`
	// From and To name the edge it is about.
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Message string `json:"message"`
}

// Issue codes.
const (
	IssueNoNodes        = "no_nodes"
	IssueTooLarge       = "too_large"
	IssueNode           = "bad_node"
	IssueEdge           = "bad_edge"
	IssueEntry          = "entry"
	IssueUnreachable    = "unreachable"
	IssueCycle          = "cycle"
	IssueRetry          = "bad_retry"
	IssueNoBot          = "no_bot"
	IssueBotMissing     = "bot_missing"
	IssueBotInactive    = "bot_inactive"
	IssueAutonomy       = "autonomy"
	IssueToolNotGranted = "tool_not_granted"
	IssueToolForbidden  = "tool_forbidden"
	IssueBotGrant       = "bot_grant"
	IssueNoHistory      = "no_history"
)

func nodeIssue(code, id, f string, a ...any) WorkflowIssue {
	return WorkflowIssue{Severity: SeverityError, Code: code, NodeID: id, Message: fmt.Sprintf(f, a...)}
}

func edgeIssue(code string, e WorkflowEdge, f string, a ...any) WorkflowIssue {
	return WorkflowIssue{Severity: SeverityError, Code: code, From: e.From, To: e.To, Message: fmt.Sprintf(f, a...)}
}

// name is what a message calls a node: its label, or its ID.
func (n WorkflowNode) name() string {
	if l := strings.TrimSpace(n.Label); l != "" {
		return l
	}
	return n.ID
}

// graphProblems checks a graph-form manifest on its own, without a crew:
// every node and edge is well formed, there is one entry and it is a
// source, everything is reachable from it, and nothing loops except
// through a bounded retry edge. Every problem is listed.
func (m *WorkflowManifest) graphProblems() []WorkflowIssue {
	var out []WorkflowIssue
	if m.Bot != "" || m.Agent != "" || m.Trigger != nil || len(m.Steps) > 0 || m.Verification != nil || m.WriteBack != nil ||
		m.Heartbeat != nil || len(m.Routing) > 0 {
		out = append(out, WorkflowIssue{Severity: SeverityError, Code: IssueNode,
			Message: "a workflow with nodes describes everything as nodes and edges: remove bot, agent, trigger, steps, verification, writeBack, heartbeat and routing"})
	}
	if len(m.Nodes) == 0 {
		return append(out, WorkflowIssue{Severity: SeverityError, Code: IssueNoNodes, Message: "the workflow has edges but no nodes"})
	}
	if len(m.Nodes) > MaxWorkflowNodes || len(m.Edges) > MaxWorkflowEdges {
		return append(out, WorkflowIssue{Severity: SeverityError, Code: IssueTooLarge,
			Message: fmt.Sprintf("a workflow has at most %d nodes and %d edges; split this one", MaxWorkflowNodes, MaxWorkflowEdges)})
	}
	byID := map[string]WorkflowNode{}
	for _, n := range m.Nodes {
		if !isDNSName(n.ID) {
			out = append(out, nodeIssue(IssueNode, n.ID, "node ID %q must be lower-case letters, digits and hyphens", n.ID))
			continue
		}
		if _, dup := byID[n.ID]; dup {
			out = append(out, nodeIssue(IssueNode, n.ID, "two nodes are called %q; give each its own ID", n.ID))
			continue
		}
		byID[n.ID] = n
		out = append(out, n.problems()...)
	}
	in, outgoing := map[string][]WorkflowEdge{}, map[string][]WorkflowEdge{}
	seen := map[[2]string]bool{}
	var edges []WorkflowEdge
	for _, e := range m.Edges {
		from, okFrom := byID[e.From]
		to, okTo := byID[e.To]
		switch {
		case !okFrom || !okTo:
			out = append(out, edgeIssue(IssueEdge, e, "an edge joins %q to %q, but there is no such node", e.From, e.To))
			continue
		case e.From == e.To:
			out = append(out, edgeIssue(IssueEdge, e, "%s is joined to itself", from.name()))
			continue
		case seen[[2]string{e.From, e.To}]:
			out = append(out, edgeIssue(IssueEdge, e, "%s is joined to %s twice", from.name(), to.name()))
			continue
		}
		seen[[2]string{e.From, e.To}] = true
		switch {
		case to.Kind == NodeSource:
			out = append(out, edgeIssue(IssueEdge, e, "%s is where work comes in, so nothing can lead into it", to.name()))
		case from.Kind == NodeOutput:
			out = append(out, edgeIssue(IssueEdge, e, "%s is where the result goes, so nothing can follow it", from.name()))
		}
		if e.When != "" && from.Kind != NodeCondition {
			out = append(out, edgeIssue(IssueEdge, e, "only an edge out of a condition has an answer (%q)", e.When))
		}
		if from.Kind == NodeCondition && strings.TrimSpace(e.When) == "" {
			out = append(out, edgeIssue(IssueEdge, e, "say which answer to %q leads to %s", from.name(), to.name()))
		}
		if e.Retry < 0 || e.Retry > MaxRetry {
			out = append(out, edgeIssue(IssueRetry, e, "a retry edge tries again between 1 and %d times, not %d", MaxRetry, e.Retry))
		}
		if e.Retry > 0 && e.OnRequest {
			out = append(out, edgeIssue(IssueRetry, e, "a retry edge cannot also be on request"))
		}
		edges = append(edges, e)
		// A retry edge points backwards; it is not part of the forward flow.
		if e.Retry == 0 {
			in[e.To] = append(in[e.To], e)
			outgoing[e.From] = append(outgoing[e.From], e)
		}
	}
	for _, n := range m.Nodes {
		if n.Kind != NodeCondition || byID[n.ID].ID == "" {
			continue
		}
		answers := map[string]bool{}
		for _, e := range outgoing[n.ID] {
			w := strings.ToLower(strings.TrimSpace(e.When))
			if w != "" && answers[w] {
				out = append(out, edgeIssue(IssueEdge, e, "two edges out of %s are for the answer %q", n.name(), e.When))
			}
			answers[w] = true
		}
		if len(outgoing[n.ID]) < 2 {
			out = append(out, nodeIssue(IssueNode, n.ID, "%s needs at least two outgoing edges, one for each answer", n.name()))
		}
	}

	// One entry, and it is a source.
	var entries []WorkflowNode
	for _, n := range m.Nodes {
		if _, ok := byID[n.ID]; ok && len(in[n.ID]) == 0 {
			entries = append(entries, n)
		}
	}
	slices.SortFunc(entries, func(a, b WorkflowNode) int { return strings.Compare(a.ID, b.ID) })
	var entry string
	switch {
	case len(entries) == 0:
		out = append(out, WorkflowIssue{Severity: SeverityError, Code: IssueEntry,
			Message: "nothing starts this workflow: every node has something leading into it. Add a source with nothing before it"})
	case len(entries) > 1:
		for _, n := range entries {
			if n.Kind != NodeSource {
				out = append(out, nodeIssue(IssueEntry, n.ID, "nothing leads into %s. A workflow starts at one source; join %s to the step before it", n.name(), n.name()))
			}
		}
		sources := slices.DeleteFunc(slices.Clone(entries), func(n WorkflowNode) bool { return n.Kind != NodeSource })
		if len(sources) > 1 {
			for _, n := range sources[1:] {
				out = append(out, nodeIssue(IssueEntry, n.ID, "a workflow starts at one source, and this one has %s too. Make a second workflow for %s", sources[0].name(), n.name()))
			}
		}
		if len(sources) > 0 {
			entry = sources[0].ID
		}
	case entries[0].Kind != NodeSource:
		out = append(out, nodeIssue(IssueEntry, entries[0].ID, "a workflow starts at a source, but it starts at %s. Add a source and join it to %s", entries[0].name(), entries[0].name()))
	default:
		entry = entries[0].ID
	}

	// No loops in the forward flow.
	if cyc := findCycle(m.Nodes, outgoing); len(cyc) > 0 {
		names := make([]string, len(cyc))
		for i, id := range cyc {
			names[i] = byID[id].name()
		}
		out = append(out, WorkflowIssue{Severity: SeverityError, Code: IssueCycle, NodeID: cyc[0],
			Message: fmt.Sprintf("%s lead back round to %s, so the work would never finish. To send work back for another try, make the returning edge a retry with a limit",
				strings.Join(names, " → "), names[0])})
		return out
	}

	// Everything hangs off the entry.
	if entry != "" {
		reach := reachable(entry, outgoing)
		for _, n := range m.Nodes {
			if _, ok := byID[n.ID]; ok && !reach[n.ID] && len(in[n.ID]) > 0 {
				out = append(out, nodeIssue(IssueUnreachable, n.ID, "work never reaches %s: nothing on the way from %s leads to it", n.name(), byID[entry].name()))
			}
		}
	}

	// A retry edge goes back to a bot earlier on the same path.
	for _, e := range edges {
		if e.Retry <= 0 || e.Retry > MaxRetry {
			continue
		}
		from, to := byID[e.From], byID[e.To]
		switch {
		case to.Kind != NodeBot:
			out = append(out, edgeIssue(IssueRetry, e, "a retry sends work back to a bot to try again, and %s is not a bot", to.name()))
		case from.Kind != NodeBot && from.Kind != NodePersonApproval:
			out = append(out, edgeIssue(IssueRetry, e, "only a bot or a person's approval can send work back for another try, and %s is neither", from.name()))
		case !reachable(e.To, outgoing)[e.From]:
			out = append(out, edgeIssue(IssueRetry, e, "a retry goes back to an earlier step, but %s does not come before %s", to.name(), from.name()))
		}
	}

	if !slices.ContainsFunc(m.Nodes, func(n WorkflowNode) bool { return n.Kind == NodeBot }) {
		out = append(out, WorkflowIssue{Severity: SeverityError, Code: IssueNoBot, Message: "a workflow needs at least one bot to do the work"})
	}
	return out
}

// problems checks one node's own fields.
func (n WorkflowNode) problems() []WorkflowIssue {
	var out []WorkflowIssue
	bad := func(f string, a ...any) { out = append(out, nodeIssue(IssueNode, n.ID, f, a...)) }
	if len(n.Label) > 80 {
		bad("%s: a label is at most 80 characters", n.ID)
	}
	// Fields that belong to another kind are a mistake, not noise.
	type field struct {
		name string
		set  bool
		on   []string
	}
	for _, f := range []field{
		{"trigger", n.Trigger != nil, []string{NodeSource}},
		{"match", len(n.Match) > 0, []string{NodeSource}},
		{"bot", n.Bot != "", []string{NodeBot}},
		{"instruction", n.Instruction != "", []string{NodeBot, NodePersonApproval}},
		{"autonomy", n.Autonomy != "", []string{NodeBot}},
		{"server", n.Server != "", []string{NodeConnectorTool, NodeDataQuery}},
		{"tool", n.Tool != "", []string{NodeConnectorTool}},
		{"dataset", n.Dataset != "", []string{NodeDataQuery}},
		{"query", n.Query != "", []string{NodeDataQuery}},
		{"question", n.Question != "", []string{NodeCondition}},
		{"approver", n.Approver != "", []string{NodePersonApproval}},
		{"target", n.Target != "", []string{NodeOutput}},
	} {
		if f.set && slices.Contains(NodeKinds, n.Kind) && !slices.Contains(f.on, n.Kind) {
			bad("%s: a %s node has no %s", n.name(), kindWords(n.Kind), f.name)
		}
	}
	switch n.Kind {
	case NodeSource:
		if n.Trigger == nil {
			bad("%s: say what starts the workflow", n.name())
			break
		}
		if err := n.Trigger.validate(); err != nil {
			bad("%s: %v", n.name(), err)
		}
		if len(n.Match) > 0 {
			if err := validateMatch(n.Match); err != nil {
				bad("%s: %v", n.name(), err)
			}
		}
	case NodeBot:
		if !isDNSName(n.Bot) {
			bad("%s: choose which of the crew's bots does this step", n.name())
		}
		if len(n.Instruction) > 4000 {
			bad("%s: the instruction is at most 4000 characters", n.name())
		}
		if n.Autonomy != "" && store.AutonomyRank(n.Autonomy) == 0 {
			bad("%s: autonomy is suggest, draft or ready, not %q", n.name(), n.Autonomy)
		}
	case NodeConnectorTool:
		if !isDNSName(n.Server) || !toolNameRE.MatchString(n.Tool) {
			bad("%s: name the connector and which of its tools to call", n.name())
		}
	case NodeDataQuery:
		if strings.TrimSpace(n.Dataset) == "" {
			bad("%s: say which data it reads", n.name())
		}
		if n.Server != "" && !isDNSName(n.Server) {
			bad("%s: %q is not a connector's name", n.name(), n.Server)
		}
		if len(n.Query) > 8000 {
			bad("%s: the query is at most 8000 characters", n.name())
		}
	case NodeCondition:
		if strings.TrimSpace(n.Question) == "" {
			bad("%s: write the question that decides which way the work goes", n.name())
		}
	case NodePersonApproval:
		if n.Approver != "" && n.Approver != ApproverMaintainers && n.Approver != ApproverRequester {
			bad("%s: an approval is given by maintainers or the requester, not %q", n.name(), n.Approver)
		}
	case NodeOutput:
		if !slices.Contains(outputTargets, n.Target) {
			bad("%s: an output goes to one of %s", n.name(), strings.Join(outputTargets, ", "))
		}
	default:
		bad("%s: a node is one of %s, not %q", n.ID, strings.Join(NodeKinds, ", "), n.Kind)
	}
	return out
}

func kindWords(kind string) string { return strings.ReplaceAll(kind, "_", " ") }

// findCycle returns the nodes of one loop in the forward flow, in order,
// or nil when there is none.
func findCycle(nodes []WorkflowNode, outgoing map[string][]WorkflowEdge) []string {
	const (
		white = iota
		grey
		black
	)
	colour := map[string]int{}
	var stack []string
	var visit func(id string) []string
	visit = func(id string) []string {
		colour[id] = grey
		stack = append(stack, id)
		for _, e := range outgoing[id] {
			switch colour[e.To] {
			case grey:
				return slices.Clone(stack[slices.Index(stack, e.To):])
			case white:
				if c := visit(e.To); c != nil {
					return c
				}
			}
		}
		stack = stack[:len(stack)-1]
		colour[id] = black
		return nil
	}
	for _, n := range nodes {
		if colour[n.ID] == white {
			if c := visit(n.ID); c != nil {
				return c
			}
		}
	}
	return nil
}

// reachable is every node the forward flow reaches from start, start
// included.
func reachable(start string, outgoing map[string][]WorkflowEdge) map[string]bool {
	seen := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, e := range outgoing[id] {
			if !seen[e.To] {
				seen[e.To] = true
				queue = append(queue, e.To)
			}
		}
	}
	return seen
}

// entryRoute finds the graph's source and the bots work reaches first from
// it: each bot with no other bot between it and the source. They are the
// bots a routing rule for the source sends work to. Bots are in name order.
func entryRoute(g WorkflowGraph) (WorkflowNode, []string) {
	byID := map[string]WorkflowNode{}
	next := map[string][]string{}
	hasIn := map[string]bool{}
	for _, n := range g.Nodes {
		byID[n.ID] = n
	}
	for _, e := range g.Edges {
		if e.Retry == 0 {
			next[e.From] = append(next[e.From], e.To)
			hasIn[e.To] = true
		}
	}
	var source WorkflowNode
	for _, n := range g.Nodes {
		if n.Kind == NodeSource && !hasIn[n.ID] {
			source = n
			break
		}
	}
	if source.ID == "" {
		return source, nil
	}
	var bots []string
	seen := map[string]bool{source.ID: true}
	queue := []string{source.ID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, to := range next[id] {
			if seen[to] {
				continue
			}
			seen[to] = true
			if n := byID[to]; n.Kind == NodeBot {
				if !slices.Contains(bots, n.Bot) {
					bots = append(bots, n.Bot)
				}
				continue
			}
			queue = append(queue, to)
		}
	}
	slices.Sort(bots)
	return source, bots
}
