package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// defaultMaxAutonomy is a crew's autonomy ceiling until it sets one (the
// crew package's DefaultMaxAutonomy; ADR 0021, decision 5).
const defaultMaxAutonomy = store.AutonomyDraft

// estimateWindow is how far back a bot's runs are averaged for the budget
// estimate.
const estimateWindow = 30 * 24 * time.Hour

// WorkflowCheck is what the server makes of a workflow for one crew.
type WorkflowCheck struct {
	// Manifest is the manifest in canonical form, when it could be read.
	Manifest json.RawMessage
	// Graph is the workflow as nodes and edges, whichever form it is in.
	Graph WorkflowGraph
	// Issues are everything wrong with it. Any error refuses it.
	Issues []WorkflowIssue
	// Estimate is what one run is expected to cost.
	Estimate WorkflowEstimate
}

// Valid reports whether no issue is an error.
func (c WorkflowCheck) Valid() bool {
	return !slices.ContainsFunc(c.Issues, func(i WorkflowIssue) bool { return i.Severity == SeverityError })
}

// FirstError is the first refusing issue's message, or empty.
func (c WorkflowCheck) FirstError() string {
	for _, i := range c.Issues {
		if i.Severity == SeverityError {
			return i.Message
		}
	}
	return ""
}

// WorkflowEstimate is the budget estimate for one run: what each bot step
// has cost on average over the last 30 days, added up.
type WorkflowEstimate struct {
	// TypicalMicros is every bot step once, in millionths of a dollar.
	TypicalMicros int64
	// MaxMicros also counts every retry being used.
	MaxMicros int64
	// Steps are the bot steps the estimate is made of.
	Steps []StepEstimate
	// Complete is false when some bot has no finished runs to go by: the
	// figures then leave those steps out.
	Complete bool
}

// StepEstimate is one bot step's share.
type StepEstimate struct {
	NodeID string
	Bot    string
	// AverageMicros is the bot's average cost per finished run; 0 with no
	// Runs.
	AverageMicros int64
	// Runs is how many finished runs the average is over.
	Runs int
	// Attempts is how many times the step may run in one run of the
	// workflow: 1, plus the retries of a retry edge that returns to it or
	// to a step before it.
	Attempts int
}

// CheckWorkflow validates a workflow manifest for a crew and estimates what
// a run costs. Beyond the manifest's own shape it checks, for the graph
// form, that every bot is active in the crew, every tool is granted to the
// crew, and no step asks for more autonomy than the bot or the crew's
// ceiling allows. Problems come back as issues, not as an error, so a
// canvas can show each on its node; the error is for a caller who may not
// ask, or a server fault.
func (s *Service) CheckWorkflow(ctx context.Context, c identity.Caller, crewID string, raw []byte) (WorkflowCheck, error) {
	if crewID == "" {
		return WorkflowCheck{}, fmt.Errorf("%w: name the crew the workflow is for", ErrInvalid)
	}
	crew, err := s.Crews.Crew(ctx, crewID)
	if err != nil {
		return WorkflowCheck{}, err
	}
	if !s.platform(c) && !s.Crews.IsMember(ctx, crew.ID, c.ID) {
		return WorkflowCheck{}, ErrNotFound
	}
	return s.checkWorkflow(ctx, crew.ID, raw)
}

func (s *Service) checkWorkflow(ctx context.Context, crewID string, raw []byte) (WorkflowCheck, error) {
	var out WorkflowCheck
	var m WorkflowManifest
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = []byte(`{}`)
	}
	if err := decodeStrict(raw, &m); err != nil {
		out.Issues = []WorkflowIssue{{Severity: SeverityError, Code: IssueNode, Message: strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")}}
		return out, nil
	}
	if strings.TrimSpace(m.Description) == "" {
		out.Issues = append(out.Issues, WorkflowIssue{Severity: SeverityError, Code: IssueNode, Message: "say what the workflow does: description is required"})
	}
	if m.IsGraph() {
		out.Issues = append(out.Issues, m.graphProblems()...)
	} else if err := m.validate(); err != nil && strings.TrimSpace(m.Description) != "" {
		out.Issues = append(out.Issues, WorkflowIssue{Severity: SeverityError, Code: IssueNode, Message: strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")})
	}
	out.Graph = m.Graph()
	if canonical, err := json.Marshal(m); err == nil {
		out.Manifest = canonical
	}
	if out.Graph.Linear {
		// The linear form installs its own bot; there is nothing of the
		// crew's to check it against, and no runs to estimate from.
		return out, nil
	}
	crewIssues, bots, err := s.crewProblems(ctx, crewID, out.Graph)
	if err != nil {
		return out, err
	}
	out.Issues = append(out.Issues, crewIssues...)
	est, estIssues, err := s.estimate(ctx, out.Graph, bots)
	if err != nil {
		return out, err
	}
	out.Estimate = est
	out.Issues = append(out.Issues, estIssues...)
	return out, nil
}

// crewProblems checks a graph against the crew's bots, grants and ceiling.
// It returns the crew's bots by name for the estimate.
func (s *Service) crewProblems(ctx context.Context, crewID string, g WorkflowGraph) ([]WorkflowIssue, map[string]store.Bot, error) {
	list, err := s.Store.ListBots(ctx, store.BotFilter{CrewID: crewID}, store.Page{Size: 200})
	if err != nil {
		return nil, nil, err
	}
	bots := map[string]store.Bot{}
	for _, b := range list {
		bots[b.Name] = b
	}
	grants, err := s.Store.CrewToolGrants(ctx, crewID)
	if err != nil {
		return nil, nil, err
	}
	ceiling := defaultMaxAutonomy
	stored, err := s.Store.CrewPolicyCeiling(ctx, crewID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, nil, err
	}
	if len(stored.Ceiling) > 0 {
		var c struct {
			MaxAutonomy string `json:"maxAutonomy"`
		}
		if json.Unmarshal(stored.Ceiling, &c) == nil && store.AutonomyRank(c.MaxAutonomy) > 0 {
			ceiling = c.MaxAutonomy
		}
	}
	crewHas := func(server, tool string) bool {
		return slices.ContainsFunc(grants, func(gr store.CrewToolGrant) bool {
			return gr.Server == server && (gr.Tool == "*" || tool == "" || gr.Tool == tool)
		})
	}
	botHas := func(b store.Bot, server, tool string) bool {
		return slices.ContainsFunc(b.ToolGrants, func(gr store.ToolGrant) bool {
			return gr.Server == server && (tool == "" || len(gr.Tools) == 0 || slices.Contains(gr.Tools, tool) || slices.Contains(gr.Tools, "*"))
		})
	}

	var out []WorkflowIssue
	for _, n := range g.Nodes {
		switch n.Kind {
		case NodeBot:
			b, ok := bots[n.Bot]
			switch {
			case n.Bot == "":
				// Already an issue of the node's own.
			case !ok:
				out = append(out, nodeIssue(IssueBotMissing, n.ID, "%s: the crew has no bot called %q. Add it to the crew, or choose another bot", n.name(), n.Bot))
			case b.Status != store.BotActive:
				out = append(out, nodeIssue(IssueBotInactive, n.ID, "%s: %s is %s, so it would not take the work. Start it on its page first", n.name(), botName(b), b.Status))
			}
			if !ok {
				continue
			}
			own := b.Autonomy
			if own == "" {
				own = store.AutonomySuggest
			}
			want := n.Autonomy
			if want == "" {
				want = own
			}
			switch {
			case store.AutonomyRank(want) == 0:
				// Already an issue of the node's own.
			case store.AutonomyRank(want) > store.AutonomyRank(ceiling):
				out = append(out, nodeIssue(IssueAutonomy, n.ID, "%s: %s is above the crew's ceiling, %s. A crew maintainer raises the ceiling first", n.name(), want, ceiling))
			case store.AutonomyRank(want) > store.AutonomyRank(own):
				out = append(out, nodeIssue(IssueAutonomy, n.ID, "%s: %s is set to %s, and a workflow step cannot raise that to %s. Change the bot on its page first", n.name(), botName(b), own, want))
			}
		case NodeConnectorTool, NodeDataQuery:
			server, tool := n.Server, n.Tool
			if n.Kind == NodeDataQuery && server == "" {
				server = DefaultDataServer
			}
			if server == "" || (n.Kind == NodeConnectorTool && tool == "") {
				continue
			}
			if tool != "" && s.ForbiddenTool != nil && s.ForbiddenTool(tool) {
				out = append(out, nodeIssue(IssueToolForbidden, n.ID, "%s: no bot may call %s; it merges, deploys or deletes, which stay with people", n.name(), tool))
				continue
			}
			if !crewHas(server, tool) {
				what := server
				if tool != "" {
					what = tool + " on " + server
				}
				out = append(out, nodeIssue(IssueToolNotGranted, n.ID, "%s: the crew has not been granted %s. A platform engineer grants it on the crew's page", n.name(), what))
				continue
			}
			user, ok := stepBot(g, n.ID)
			if !ok {
				out = append(out, nodeIssue(IssueNoBot, n.ID, "%s: no bot comes after or before it to carry it out. Join it to the bot that uses it", n.name()))
				continue
			}
			if b, known := bots[user.Bot]; known && !botHas(b, server, tool) {
				out = append(out, WorkflowIssue{Severity: SeverityWarning, Code: IssueBotGrant, NodeID: n.ID,
					Message: fmt.Sprintf("%s: %s does not use %s yet. Publishing the workflow asks for it to be granted", n.name(), botName(b), server)})
			}
		}
	}
	return out, bots, nil
}

func botName(b store.Bot) string {
	if b.DisplayName != "" {
		return b.DisplayName
	}
	return b.Name
}

// stepBot finds the bot node that carries out a connector tool or data
// query: the nearest bot after it in the forward flow, or else the nearest
// before it. Ties go to the smaller node ID, so the answer is stable.
func stepBot(g WorkflowGraph, id string) (WorkflowNode, bool) {
	byID := map[string]WorkflowNode{}
	for _, n := range g.Nodes {
		byID[n.ID] = n
	}
	next, prev := map[string][]string{}, map[string][]string{}
	for _, e := range g.Edges {
		if e.Retry == 0 {
			next[e.From] = append(next[e.From], e.To)
			prev[e.To] = append(prev[e.To], e.From)
		}
	}
	for _, adj := range []map[string][]string{next, prev} {
		seen := map[string]bool{id: true}
		level := []string{id}
		for len(level) > 0 {
			var found, following []string
			for _, cur := range level {
				for _, to := range adj[cur] {
					if seen[to] {
						continue
					}
					seen[to] = true
					if byID[to].Kind == NodeBot {
						found = append(found, to)
					}
					following = append(following, to)
				}
			}
			if len(found) > 0 {
				slices.Sort(found)
				return byID[found[0]], true
			}
			level = following
		}
	}
	return WorkflowNode{}, false
}

// estimate adds up what each bot step has cost per run lately.
func (s *Service) estimate(ctx context.Context, g WorkflowGraph, bots map[string]store.Bot) (WorkflowEstimate, []WorkflowIssue, error) {
	est := WorkflowEstimate{Complete: true}
	var ids []string
	for _, n := range g.Nodes {
		if b, ok := bots[n.Bot]; ok && n.Kind == NodeBot && !slices.Contains(ids, b.ID) {
			ids = append(ids, b.ID)
		}
	}
	since := time.Now().Add(-estimateWindow)
	if s.now != nil {
		since = s.now().Add(-estimateWindow)
	}
	costs, err := s.Store.BotRunAverages(ctx, ids, since)
	if err != nil {
		return est, nil, err
	}
	// A retry edge may run again every step from the one it returns to up
	// to the one it leaves.
	forward := map[string][]WorkflowEdge{}
	for _, e := range g.Edges {
		if e.Retry == 0 {
			forward[e.From] = append(forward[e.From], e)
		}
	}
	attempts := map[string]int{}
	for _, e := range g.Edges {
		if e.Retry <= 0 {
			continue
		}
		after := reachable(e.To, forward)
		for _, n := range g.Nodes {
			if after[n.ID] && reachable(n.ID, forward)[e.From] {
				attempts[n.ID] += e.Retry
			}
		}
	}
	var issues []WorkflowIssue
	for _, n := range g.Nodes {
		b, ok := bots[n.Bot]
		if n.Kind != NodeBot || !ok {
			continue
		}
		avg := costs[b.ID]
		step := StepEstimate{NodeID: n.ID, Bot: b.Name, AverageMicros: avg.AverageMicros, Runs: avg.Runs, Attempts: 1 + attempts[n.ID]}
		est.Steps = append(est.Steps, step)
		if avg.Runs == 0 {
			est.Complete = false
			issues = append(issues, WorkflowIssue{Severity: SeverityWarning, Code: IssueNoHistory, NodeID: n.ID,
				Message: fmt.Sprintf("%s: %s has finished no runs in the last 30 days, so the estimate leaves this step out", n.name(), botName(b))})
			continue
		}
		est.TypicalMicros += avg.AverageMicros
		est.MaxMicros += avg.AverageMicros * int64(step.Attempts)
	}
	return est, issues, nil
}

// CheckWorkflowForCrew is CheckWorkflow for Workbench's own use (publishing
// an approved workflow), with no caller to check.
func (s *Service) CheckWorkflowForCrew(ctx context.Context, crewID string, raw []byte) (WorkflowCheck, error) {
	return s.checkWorkflow(ctx, crewID, raw)
}
