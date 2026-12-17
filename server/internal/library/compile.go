package library

import (
	"fmt"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Compiling a workflow (P6.2). A published workflow is not run by anything
// of its own: it is compiled to what Workbench already runs. Its source
// becomes a routing rule (or a schedule), the tools its steps use become
// grants on the bots that carry them out, and its bot steps become a goal
// template: one task for each bot node, depending on the bot steps before
// it, so the work ledger runs them in the order the edges give.
//
// The other node kinds have no task of their own. A connector tool, a data
// query and an output are part of the instructions of the bot that carries
// them out; a condition is part of the instructions of the steps on each of
// its branches; a person approval makes the step before it wait for that
// person's sign-off. A retry edge makes the node it leaves the check of
// the bot it returns to.

// RuleNamePrefix starts the name of every routing rule a workflow adds.
const RuleNamePrefix = "workflow-"

// WorkflowRuleName is the name of the routing rule of the workflow "name".
func WorkflowRuleName(name string) string { return RuleNamePrefix + name }

// CompiledWorkflow is what a graph-form workflow compiles to.
type CompiledWorkflow struct {
	// Source is the graph's source node.
	Source WorkflowNode
	// Route is the routing rule that sends the source's work here; nil
	// for a schedule or a workflow a person starts.
	Route *CompiledRoute
	// Schedule is the cron expression of a schedule source.
	Schedule string
	// Grants are the tools the steps use, by the bot that carries each
	// out, in bot then server order.
	Grants []CompiledGrant
	// Tasks are the goal template, in an order where every task comes
	// after the tasks it depends on.
	Tasks []CompiledTask
	// Carrier maps every node that is part of a run to the node whose task
	// stands for it: a bot node to itself, any other node to the bot that
	// carries it out. Sources and nodes with no bot have no entry.
	Carrier map[string]string
	// OnRequest are the nodes reached only through an on-request edge.
	// They are not part of a run until someone asks.
	OnRequest []string
	// DataSources are what the workflow's data queries read.
	DataSources []string
}

// CompiledRoute is a routing rule: work matching Match goes to Bot.
type CompiledRoute struct {
	Name string
	// Match is by ingest's match fields (source, kind, label, component,
	// pipeline, alertName, project).
	Match map[string][]string
	// Bot is the first bot of the workflow, which the rule names. The
	// workflow's goal, not that bot alone, takes the work.
	Bot string
}

// CompiledGrant is tools of one server a bot needs.
type CompiledGrant struct {
	Bot    string
	Server string
	Tools  []string
}

// CompiledTask is one task of the goal template.
type CompiledTask struct {
	// NodeID is the bot node; it is also the task's key.
	NodeID       string
	Title        string
	Instructions string
	Bot          string
	// DependsOn are the keys of the tasks that must be done first.
	DependsOn []string
	// Verification is the ledger's verification kind: reviewer when
	// another step checks this one, otherwise none.
	Verification string
	// Verifies is the key of the task this one checks, for a step with a
	// retry edge.
	Verifies    string
	MaxAttempts int
	// Deliverable is report or change when the step's result is one.
	Deliverable string
	// Approver is maintainers or requester when a person approval follows
	// the step: its task then waits for that person. Empty means the step
	// is done when its bot (and its check, if any) says so.
	Approver string
	// ApprovalNode is the person approval node, when Approver is set.
	ApprovalNode string
}

// eventKinds maps the start of a trigger event to the work item kind it is
// about.
var eventKinds = []string{"merge_request", "pipeline", "issue", "alert", "message", "comment"}

// CompileWorkflow compiles a valid graph-form workflow. name is the
// workflow's name in its crew. An error means the graph is valid as a
// drawing but cannot run as drawn; the message says what to change.
func CompileWorkflow(name string, m WorkflowManifest) (CompiledWorkflow, error) {
	var out CompiledWorkflow
	if !m.IsGraph() {
		return out, invalid("only a workflow drawn as a graph is published this way; the linear form is installed from the Library")
	}
	if issues := m.graphProblems(); len(issues) > 0 {
		return out, invalid("%s", issues[0].Message)
	}
	g := m.Graph()
	byID := map[string]WorkflowNode{}
	for _, n := range g.Nodes {
		byID[n.ID] = n
	}
	// Forward edges only; retry edges are read separately.
	next, prev := map[string][]WorkflowEdge{}, map[string][]WorkflowEdge{}
	var retries []WorkflowEdge
	for _, e := range g.Edges {
		if e.Retry > 0 {
			retries = append(retries, e)
			continue
		}
		next[e.From] = append(next[e.From], e)
		prev[e.To] = append(prev[e.To], e)
	}
	source, firstBots := entryRoute(g)
	out.Source = source

	// What a run includes: everything reachable from the source without
	// crossing an on-request edge.
	included := map[string]bool{source.ID: true}
	queue := []string{source.ID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, e := range next[id] {
			if !e.OnRequest && !included[e.To] {
				included[e.To] = true
				queue = append(queue, e.To)
			}
		}
	}
	for _, n := range g.Nodes {
		if !included[n.ID] {
			out.OnRequest = append(out.OnRequest, n.ID)
		}
	}
	live := WorkflowGraph{}
	for _, n := range g.Nodes {
		if included[n.ID] {
			live.Nodes = append(live.Nodes, n)
		}
	}
	for _, e := range g.Edges {
		if included[e.From] && included[e.To] && !e.OnRequest {
			live.Edges = append(live.Edges, e)
		}
	}

	// Each bot node is a task; every other node is carried by a bot.
	out.Carrier = map[string]string{}
	tasks := map[string]*CompiledTask{}
	var order []string
	for _, n := range topological(live.Nodes, next, included) {
		if n.Kind != NodeBot {
			continue
		}
		title := n.name()
		if title == n.ID {
			title = n.Bot
		}
		tasks[n.ID] = &CompiledTask{NodeID: n.ID, Title: title, Bot: n.Bot, Verification: store.VerifyNone}
		out.Carrier[n.ID] = n.ID
		order = append(order, n.ID)
	}
	if len(order) == 0 {
		return out, invalid("the workflow has no bot step that runs when it starts; join a bot to the source")
	}

	// upstream finds the nearest bot tasks before a node, through nodes
	// that are not tasks, with the conditions passed on the way.
	type branch struct{ question, when string }
	var upstream func(id string, seen map[string]bool) ([]string, []branch)
	upstream = func(id string, seen map[string]bool) ([]string, []branch) {
		var bots []string
		var conds []branch
		for _, e := range prev[id] {
			if !included[e.From] || e.OnRequest || seen[e.From] {
				continue
			}
			seen[e.From] = true
			from := byID[e.From]
			if from.Kind == NodeCondition {
				conds = append(conds, branch{from.Question, e.When})
			}
			if from.Kind == NodeBot {
				bots = append(bots, from.ID)
				continue
			}
			b, c := upstream(from.ID, seen)
			bots, conds = append(bots, b...), append(conds, c...)
		}
		return bots, conds
	}

	grants := map[string]map[string][]string{}
	grant := func(bot, server, tool string) {
		if grants[bot] == nil {
			grants[bot] = map[string][]string{}
		}
		if tool == "" {
			if _, ok := grants[bot][server]; !ok {
				grants[bot][server] = nil
			}
			return
		}
		if !slices.Contains(grants[bot][server], tool) {
			grants[bot][server] = append(grants[bot][server], tool)
		}
	}
	extra := map[string][]string{}
	for _, n := range live.Nodes {
		switch n.Kind {
		case NodeConnectorTool, NodeDataQuery:
			user, ok := stepBot(live, n.ID)
			if !ok {
				return out, invalid("%s: no bot comes after or before it to carry it out. Join it to the bot that uses it", n.name())
			}
			out.Carrier[n.ID] = user.ID
			server := n.Server
			if n.Kind == NodeDataQuery {
				if server == "" {
					server = DefaultDataServer
				}
				if !slices.Contains(out.DataSources, n.Dataset) {
					out.DataSources = append(out.DataSources, n.Dataset)
				}
				line := fmt.Sprintf("Read %s through %s", n.Dataset, server)
				if n.Tool != "" {
					line += " (tool " + n.Tool + ")"
				}
				if q := strings.TrimSpace(n.Query); q != "" {
					line += " with this query:\n" + q
				} else {
					line += "."
				}
				extra[user.ID] = append(extra[user.ID], line)
			} else {
				extra[user.ID] = append(extra[user.ID], fmt.Sprintf("Use the tool %s of %s%s.", n.Tool, server, labelNote(n)))
			}
			grant(user.Bot, server, n.Tool)
		case NodeOutput:
			bots, _ := upstream(n.ID, map[string]bool{})
			slices.Sort(bots)
			for _, id := range slices.Compact(bots) {
				out.Carrier[n.ID] = id
				t := tasks[id]
				switch n.Target {
				case "report_card":
					t.Deliverable = store.DeliverableReport
				case "draft_merge_request":
					t.Deliverable = store.DeliverableChange
				}
				if n.Target != "" && n.Target != "none" {
					extra[id] = append(extra[id], fmt.Sprintf("Deliver the result as a %s%s.", kindWords(n.Target), labelNote(n)))
				}
			}
		case NodePersonApproval:
			bots, _ := upstream(n.ID, map[string]bool{})
			if len(bots) == 0 {
				return out, invalid("%s: a person approves a bot's work, so put a bot step before it", n.name())
			}
			slices.Sort(bots)
			approver := n.Approver
			if approver == "" {
				approver = ApproverMaintainers
			}
			for _, id := range slices.Compact(bots) {
				if t := tasks[id]; t.Approver == "" {
					t.Approver, t.ApprovalNode = approver, n.ID
				}
			}
			out.Carrier[n.ID] = slices.Compact(bots)[0]
		case NodeCondition:
			if bots, _ := upstream(n.ID, map[string]bool{}); len(bots) > 0 {
				slices.Sort(bots)
				out.Carrier[n.ID] = bots[0]
			}
		}
	}

	// A retry edge: the node it leaves checks the bot it returns to.
	for _, e := range retries {
		if !included[e.From] || !included[e.To] {
			continue
		}
		target := tasks[e.To]
		if target == nil {
			return out, invalid("a retry edge returns to a bot; %s is not one", byID[e.To].name())
		}
		target.MaxAttempts = max(target.MaxAttempts, e.Retry+1)
		switch from := byID[e.From]; from.Kind {
		case NodeBot:
			checker := tasks[from.ID]
			if checker.Verifies != "" && checker.Verifies != target.NodeID {
				return out, invalid("%s checks two steps; a step checks one. Remove one of its retry edges", from.name())
			}
			if target.Verification != store.VerifyNone {
				return out, invalid("%s is checked by two steps; one check is enough. Remove one of the retry edges into it", byID[e.To].name())
			}
			checker.Verifies, checker.Verification = target.NodeID, store.VerifyReviewer
			target.Verification = store.VerifyReviewer
			// A check is not a deliverable; the step it checks is.
			if checker.Deliverable != "" && target.Deliverable == "" {
				target.Deliverable = checker.Deliverable
			}
			checker.Deliverable = ""
		case NodePersonApproval:
			// The person's "no" sends the step back, up to the retries.
		}
	}
	for _, t := range tasks {
		// A step someone else checks is done on that check, not on a
		// person's sign-off as well.
		if t.Verification != store.VerifyNone || t.Verifies != "" {
			t.Approver, t.ApprovalNode = "", ""
		}
	}

	// Dependencies and instructions.
	for _, id := range order {
		t, n := tasks[id], byID[id]
		deps, conds := upstream(id, map[string]bool{})
		slices.Sort(deps)
		t.DependsOn = slices.Compact(deps)
		var b strings.Builder
		fmt.Fprintf(&b, "This is the step %q of the workflow %q.\n", t.Title, name)
		for _, c := range conds {
			fmt.Fprintf(&b, "This step is only for when the answer to %q is %q. If it is not, change nothing and report done, saying the step did not apply.\n", c.question, c.when)
		}
		if ins := strings.TrimSpace(n.Instruction); ins != "" {
			b.WriteString("\n" + ins + "\n")
		}
		for _, line := range extra[id] {
			b.WriteString("\n" + line + "\n")
		}
		if n.Autonomy != "" {
			fmt.Fprintf(&b, "\nWork at the %s level for this step: %s\n", n.Autonomy, autonomyWords(n.Autonomy))
		}
		if t.Verifies != "" {
			fmt.Fprintf(&b, "\nYou are checking the step %q. Report a verdict: pass it, or say what must be fixed.\n", tasks[t.Verifies].Title)
		}
		t.Instructions = strings.TrimSpace(b.String())
		out.Tasks = append(out.Tasks, *t)
	}

	bots := make([]string, 0, len(grants))
	for b := range grants {
		bots = append(bots, b)
	}
	slices.Sort(bots)
	for _, b := range bots {
		servers := make([]string, 0, len(grants[b]))
		for s := range grants[b] {
			servers = append(servers, s)
		}
		slices.Sort(servers)
		for _, s := range servers {
			tools := slices.Clone(grants[b][s])
			slices.Sort(tools)
			out.Grants = append(out.Grants, CompiledGrant{Bot: b, Server: s, Tools: tools})
		}
	}
	slices.Sort(out.DataSources)
	slices.Sort(out.OnRequest)

	trigger := Trigger{}
	if source.Trigger != nil {
		trigger = *source.Trigger
	}
	switch trigger.Source {
	case "schedule":
		out.Schedule = trigger.Schedule
	case "manual", "":
	default:
		match := map[string][]string{"source": {trigger.Source}}
		for _, ev := range trigger.Events {
			for _, k := range eventKinds {
				if (ev == k || strings.HasPrefix(ev, k+"_")) && !slices.Contains(match["kind"], k) {
					match["kind"] = append(match["kind"], k)
				}
			}
		}
		for k, v := range source.Match {
			switch k {
			case "alert":
				match["alertName"] = []string{v}
			case "channel":
				// Routing has no channel field; the source alone selects.
			default:
				match[k] = []string{v}
			}
		}
		if len(firstBots) == 0 {
			return out, invalid("the workflow has no bot step for its source's work to go to")
		}
		out.Route = &CompiledRoute{Name: WorkflowRuleName(name), Match: match, Bot: firstBots[0]}
	}
	return out, nil
}

func labelNote(n WorkflowNode) string {
	if l := strings.TrimSpace(n.Label); l != "" {
		return " (" + l + ")"
	}
	return ""
}

func autonomyWords(level string) string {
	switch level {
	case store.AutonomySuggest:
		return "say what you would do and change nothing."
	case store.AutonomyDraft:
		return "prepare the change as a draft for a person to finish."
	default:
		return "prepare the change ready for a person to approve."
	}
}

// topological orders the included nodes so each comes after the nodes
// with a forward edge into it; ties keep the manifest's order.
func topological(nodes []WorkflowNode, next map[string][]WorkflowEdge, included map[string]bool) []WorkflowNode {
	indeg := map[string]int{}
	for _, n := range nodes {
		for _, e := range next[n.ID] {
			if included[e.To] && !e.OnRequest {
				indeg[e.To]++
			}
		}
	}
	var out []WorkflowNode
	done := map[string]bool{}
	for len(out) < len(nodes) {
		progressed := false
		for _, n := range nodes {
			if done[n.ID] || indeg[n.ID] > 0 {
				continue
			}
			done[n.ID], progressed = true, true
			out = append(out, n)
			for _, e := range next[n.ID] {
				if included[e.To] && !e.OnRequest {
					indeg[e.To]--
				}
			}
		}
		if !progressed {
			break
		}
	}
	return out
}
