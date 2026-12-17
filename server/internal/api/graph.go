package api

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Kinds of output node.
const (
	outputComments      = "comments"
	outputMergeRequests = "merge_requests"
)

// fleetGraph builds a FleetGraph, keeping node and edge IDs unique.
type fleetGraph struct {
	out   *wb.GetFleetGraphResponse
	nodes map[string]*wb.FleetNode
	edges map[string]*wb.FleetEdge
}

func (g *fleetGraph) node(n *wb.FleetNode) *wb.FleetNode {
	if have := g.nodes[n.Id]; have != nil {
		return have
	}
	g.nodes[n.Id] = n
	g.out.Nodes = append(g.out.Nodes, n)
	return n
}

// edge adds an edge between two nodes the graph has, or returns the one it
// has; nil when either end is not in the graph (not the caller's to see).
func (g *fleetGraph) edge(kind wb.FleetEdgeKind, from, to, label string) *wb.FleetEdge {
	if g.nodes[from] == nil || g.nodes[to] == nil {
		return nil
	}
	id := strings.ToLower(strings.TrimPrefix(kind.String(), "FLEET_EDGE_KIND_")) + ":" + from + "->" + to
	if e := g.edges[id]; e != nil {
		return e
	}
	e := &wb.FleetEdge{Id: id, Kind: kind, From: from, To: to, Label: label, Counts: &wb.FleetCounts{}}
	g.edges[id] = e
	g.out.Edges = append(g.out.Edges, e)
	return e
}

func crewNodeID(crewID string) string         { return "crew:" + crewID }
func botNodeID(crewID, name string) string    { return "bot:" + crewID + "/" + name }
func ruleNodeID(name string) string           { return "rule:" + name }
func toolNodeID(server string) string         { return "tool:" + server }
func outputNodeID(crewID, kind string) string { return "output:" + crewID + "/" + kind }
func integrationNodeID(id string) string      { return "source:" + id }
func bareSourceNodeID(source string) string   { return "source:" + source + ":direct" }
func addCounts(c *wb.FleetCounts, r, w, f int) {
	c.Routed += int32(r)
	c.Waiting += int32(w)
	c.Failed += int32(f)
}
func fleetWindow(days int32) (int32, time.Duration) {
	if days <= 0 {
		days = 7
	}
	if days > 90 {
		days = 90
	}
	return days, time.Duration(days) * 24 * time.Hour
}

// GetFleetGraph implements FleetGraphService (P5.10): integrations, routing
// rules, bots, tool servers and outputs, and the routes, handoffs, grants,
// task dependencies and write-back between them, with live counts. It is
// computed from records kept for other screens and stores nothing. A
// person sees their crews (as in the Inbox); platform engineers and
// auditors see every crew.
func (s *Server) GetFleetGraph(ctx context.Context, req *wb.GetFleetGraphRequest) (*wb.GetFleetGraphResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	scope, err := s.workScope(ctx, c)
	if err != nil {
		return nil, err
	}
	if id := req.GetCrewId(); id != "" {
		if scope != nil && !slices.Contains(scope, id) {
			return nil, status.Error(codes.PermissionDenied, "you are not a member of that crew")
		}
		scope = []string{id}
	}
	days, window := fleetWindow(req.GetWindowDays())
	g := &fleetGraph{out: &wb.GetFleetGraphResponse{WindowDays: days}, nodes: map[string]*wb.FleetNode{}, edges: map[string]*wb.FleetEdge{}}

	crews, err := s.fleetCrews(ctx, scope)
	if err != nil {
		return nil, toStatus(err)
	}
	if len(crews) == 0 {
		return g.out, nil
	}
	var crewIDs []string
	bySlug := map[string]string{}
	for _, cr := range crews {
		crewIDs = append(crewIDs, cr.ID)
		bySlug[cr.Slug] = cr.ID
		g.node(&wb.FleetNode{Id: crewNodeID(cr.ID), Kind: wb.FleetNodeKind_FLEET_NODE_KIND_CREW, Label: cr.Name, CrewId: cr.ID, RefId: cr.ID, Detail: cr.Description})
	}
	// crewOf resolves a routing rule's crew, named by ID or slug, to a
	// crew in the graph.
	crewOf := func(ref string) string {
		if slices.Contains(crewIDs, ref) {
			return ref
		}
		return bySlug[ref]
	}

	if err := s.fleetBots(ctx, g, crews); err != nil {
		return nil, toStatus(err)
	}

	// Sources: the integrations of the crews shown, and for a platform
	// engineer's whole-fleet view, those of no crew too.
	igScope := crewIDs
	if scope == nil {
		igScope = nil
	}
	var integrations []store.Integration
	for p := (store.Page{Size: 200}); ; p.Offset += p.Size {
		igs, err := s.Store.ListIntegrations(ctx, store.IntegrationFilter{CrewIDs: igScope}, p)
		if err != nil {
			return nil, toStatus(err)
		}
		integrations = append(integrations, igs...)
		if len(igs) < p.Size {
			break
		}
	}
	for _, ig := range integrations {
		id := integrationNodeID(ig.ID)
		g.node(&wb.FleetNode{Id: id, Kind: wb.FleetNodeKind_FLEET_NODE_KIND_SOURCE, Label: ig.Name, CrewId: ig.CrewID, RefId: ig.ID,
			Detail: strings.TrimSpace(ig.Kind + " " + ig.Target), Status: ig.Status, Counts: &wb.FleetCounts{}})
		if ig.CrewID != "" && ig.DefaultBot != "" {
			g.edge(wb.FleetEdgeKind_FLEET_EDGE_KIND_ROUTE, id, botNodeID(ig.CrewID, ig.DefaultBot), "default bot")
		}
	}

	// Routing rules that route to a bot shown, and the sources they may
	// take work from.
	var rules *ingest.Rules
	if s.Bots != nil && s.Bots.Rules != nil {
		rules = s.Bots.Rules()
	}
	if rules != nil {
		addRule := func(name, detail, bot, crewRef string, m *ingest.Match) {
			crewID := crewOf(crewRef)
			to := botNodeID(crewID, bot)
			if crewID == "" || g.nodes[to] == nil {
				return
			}
			id := ruleNodeID(name)
			g.node(&wb.FleetNode{Id: id, Kind: wb.FleetNodeKind_FLEET_NODE_KIND_RULE, Label: name, RefId: name, Detail: detail})
			g.edge(wb.FleetEdgeKind_FLEET_EDGE_KIND_ROUTE, id, to, "")
			for _, ig := range integrations {
				if m == nil || ruleMayMatch(*m, ig) {
					g.edge(wb.FleetEdgeKind_FLEET_EDGE_KIND_ROUTE, integrationNodeID(ig.ID), id, "")
				}
			}
		}
		for _, r := range rules.Rules {
			if r.Action == "" || r.Action == ingest.ActionRoute {
				m := r.Match
				addRule(r.Name, matchDetail(r.Match), r.Bot, r.Crew, &m)
			}
		}
		if d := rules.Default; d != nil && d.Action == ingest.ActionRoute {
			addRule("default", "everything no rule matches", d.Bot, d.Crew, nil)
		}
	}

	counts, err := s.Store.FleetCounts(ctx, time.Now().Add(-window), crewIDs)
	if err != nil {
		return nil, toStatus(err)
	}
	for _, rc := range counts.Routes {
		from := integrationNodeID(rc.IntegrationID)
		if rc.IntegrationID == "" {
			from = bareSourceNodeID(rc.Source)
			g.node(&wb.FleetNode{Id: from, Kind: wb.FleetNodeKind_FLEET_NODE_KIND_SOURCE, Label: rc.Source, RefId: rc.Source,
				Detail: "without an integration", Counts: &wb.FleetCounts{}})
		}
		n := g.nodes[from]
		if n == nil {
			// An integration since deleted, or of no crew the caller sees.
			continue
		}
		addCounts(n.Counts, rc.Routed, rc.Waiting, rc.Failed)
		if rc.Bot == "" {
			continue
		}
		to := botNodeID(rc.CrewID, rc.Bot)
		if rc.Rule == "" {
			if e := g.edge(wb.FleetEdgeKind_FLEET_EDGE_KIND_ROUTE, from, to, ""); e != nil {
				addCounts(e.Counts, rc.Routed, rc.Waiting, rc.Failed)
			}
			continue
		}
		rule := ruleNodeID(rc.Rule)
		if g.nodes[rule] == nil {
			// A rule since changed: show it as it routed.
			if g.nodes[to] == nil {
				continue
			}
			g.node(&wb.FleetNode{Id: rule, Kind: wb.FleetNodeKind_FLEET_NODE_KIND_RULE, Label: rc.Rule, RefId: rc.Rule, Detail: "no longer in the rules"})
		}
		for _, e := range []*wb.FleetEdge{g.edge(wb.FleetEdgeKind_FLEET_EDGE_KIND_ROUTE, from, rule, ""), g.edge(wb.FleetEdgeKind_FLEET_EDGE_KIND_ROUTE, rule, to, "")} {
			if e != nil {
				addCounts(e.Counts, rc.Routed, rc.Waiting, rc.Failed)
			}
		}
	}
	for _, h := range counts.Handoffs {
		if e := g.edge(wb.FleetEdgeKind_FLEET_EDGE_KIND_HANDOFF, botNodeID(h.CrewID, h.FromBot), botNodeID(h.CrewID, h.ToBot), "handed on"); e != nil {
			e.Counts.Routed += int32(h.Count)
		}
	}
	for _, d := range counts.DependsOn {
		if d.FromBot == d.ToBot {
			continue
		}
		if e := g.edge(wb.FleetEdgeKind_FLEET_EDGE_KIND_DEPENDS_ON, botNodeID(d.CrewID, d.FromBot), botNodeID(d.CrewID, d.ToBot), "goal tasks"); e != nil {
			e.Counts.Routed += int32(d.Count)
		}
	}
	return g.out, nil
}

// fleetCrews lists the crews in scope (nil is every crew), unarchived.
func (s *Server) fleetCrews(ctx context.Context, scope []string) ([]store.Crew, error) {
	var out []store.Crew
	for p := (store.Page{Size: 200}); ; p.Offset += p.Size {
		crews, err := s.Store.ListCrews(ctx, store.CrewFilter{IDs: scope}, p)
		if err != nil {
			return nil, err
		}
		out = append(out, crews...)
		if len(crews) < p.Size {
			return out, nil
		}
	}
}

// fleetBots adds each crew's bots that are not retired, the tool servers
// they and their crew were granted, and what they write back.
func (s *Server) fleetBots(ctx context.Context, g *fleetGraph, crews []store.Crew) error {
	for _, cr := range crews {
		grants, err := s.Store.CrewToolGrants(ctx, cr.ID)
		if err != nil {
			return err
		}
		crewTools := map[string][]string{}
		for _, t := range grants {
			crewTools[t.Server] = append(crewTools[t.Server], t.Tool)
		}
		for _, server := range sortedKeys(crewTools) {
			g.node(&wb.FleetNode{Id: toolNodeID(server), Kind: wb.FleetNodeKind_FLEET_NODE_KIND_TOOL_SERVER, Label: server, RefId: server})
			g.edge(wb.FleetEdgeKind_FLEET_EDGE_KIND_TOOL_GRANT, crewNodeID(cr.ID), toolNodeID(server), toolsLabel(crewTools[server]))
		}
		for p := (store.Page{Size: 200}); ; p.Offset += p.Size {
			bots, err := s.Store.ListBots(ctx, store.BotFilter{CrewID: cr.ID}, p)
			if err != nil {
				return err
			}
			for _, b := range bots {
				if b.Status == store.BotRetired {
					continue
				}
				s.fleetBot(g, cr.ID, b)
			}
			if len(bots) < p.Size {
				break
			}
		}
	}
	return nil
}

func (s *Server) fleetBot(g *fleetGraph, crewID string, b store.Bot) {
	label := b.DisplayName
	if label == "" {
		label = b.Name
	}
	model := b.Model
	if model == "" {
		model = s.DefaultBotModel
	}
	autonomy := b.Autonomy
	if autonomy == "" {
		autonomy = "suggest"
	}
	id := botNodeID(crewID, b.Name)
	g.node(&wb.FleetNode{Id: id, Kind: wb.FleetNodeKind_FLEET_NODE_KIND_BOT, Label: label, CrewId: crewID, RefId: b.ID,
		Detail: b.Goal, Autonomy: autonomy, Model: model, Status: b.Status})
	for _, t := range b.ToolGrants {
		g.node(&wb.FleetNode{Id: toolNodeID(t.Server), Kind: wb.FleetNodeKind_FLEET_NODE_KIND_TOOL_SERVER, Label: t.Server, RefId: t.Server})
		g.edge(wb.FleetEdgeKind_FLEET_EDGE_KIND_TOOL_GRANT, id, toolNodeID(t.Server), toolsLabel(t.Tools))
	}
	// Every level comments; draft and ready also open draft merge
	// requests (BotSpec.autonomy).
	outs := []string{outputComments}
	if autonomy == "draft" || autonomy == "ready" {
		outs = append(outs, outputMergeRequests)
	}
	for _, kind := range outs {
		label := "Comments"
		if kind == outputMergeRequests {
			label = "Draft merge requests"
		}
		g.node(&wb.FleetNode{Id: outputNodeID(crewID, kind), Kind: wb.FleetNodeKind_FLEET_NODE_KIND_OUTPUT, Label: label, CrewId: crewID, RefId: kind})
		g.edge(wb.FleetEdgeKind_FLEET_EDGE_KIND_WRITE_BACK, id, outputNodeID(crewID, kind), "")
	}
}

// ruleMayMatch says whether a rule could match work from an integration:
// its source and project match, when the rule sets them. Other fields
// (kind, labels, state) depend on the item, so they do not rule it out.
func ruleMayMatch(m ingest.Match, ig store.Integration) bool {
	glob := func(vals ingest.Values, v string) bool {
		if len(vals) == 0 {
			return true
		}
		for _, p := range vals {
			if ok, _ := path.Match(p, v); ok {
				return true
			}
		}
		return false
	}
	if !glob(m.Source, ig.Kind) {
		return false
	}
	return ig.Target == "" || glob(m.Project, ig.Target)
}

// matchDetail says in one line what a rule matches.
func matchDetail(m ingest.Match) string {
	var parts []string
	for _, f := range []struct {
		name string
		vals ingest.Values
	}{{"source", m.Source}, {"kind", m.Kind}, {"state", m.State}, {"label", m.Label}, {"component", m.Component},
		{"pipeline", m.Pipeline}, {"alert", m.AlertName}, {"project", m.Project}} {
		if len(f.vals) > 0 {
			parts = append(parts, f.name+" "+strings.Join(f.vals, ", "))
		}
	}
	if len(parts) == 0 {
		return "everything"
	}
	return strings.Join(parts, "; ")
}

func toolsLabel(tools []string) string {
	if len(tools) == 0 || slices.Contains(tools, "*") {
		return "all tools"
	}
	return strings.Join(tools, ", ")
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
