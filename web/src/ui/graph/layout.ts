/**
 * Lays the fleet graph (P5.10) out left to right for the read-only control
 * flow (P5.11): where work comes in, the rules that send it on, the bots
 * that take it, and what they use and write back. Pure, so it is tested
 * without a canvas; the phase 6 editor is meant to reuse it.
 */
import dagre from "@dagrejs/dagre";
import { FleetEdgeKind, FleetNodeKind, type FleetCounts, type FleetEdge, type FleetNode, type GetFleetGraphResponse } from "@/gen/workbench/v1/graph_pb";

export const NODE_WIDTH = 200;
export const NODE_HEIGHT = 64;

export interface FlowNodeData extends Record<string, unknown> {
  node: FleetNode;
  /** The crew's name, when the graph shows more than one crew. */
  crewName?: string;
  /** Where clicking it goes; undefined when it has no page. */
  href?: string;
  /** On the path being traced (the dry run of P5.5). */
  highlighted: boolean;
}

export interface FlowNode {
  id: string;
  type: "fleet";
  position: { x: number; y: number };
  data: FlowNodeData;
}

export interface FlowEdge {
  id: string;
  source: string;
  target: string;
  label?: string;
  kind: FleetEdgeKind;
  animated: boolean;
  highlighted: boolean;
}

export interface FlowLayout {
  nodes: FlowNode[];
  edges: FlowEdge[];
  /** How many crews the graph spans. */
  crews: number;
}

/** Where a node's page is. Rules, tool servers and outputs have none yet. */
export function nodeHref(n: FleetNode): string | undefined {
  switch (n.kind) {
    case FleetNodeKind.CREW:
      return `/crews/${n.refId}`;
    case FleetNodeKind.BOT:
      return `/bots/${n.refId}`;
    case FleetNodeKind.SOURCE:
      // A source without an integration has no page of its own: its work
      // is in the Inbox.
      return n.id.endsWith(":direct") ? `/inbox?source=${encodeURIComponent(n.refId)}` : `/integrations/${n.refId}`;
    default:
      return undefined;
  }
}

/** Live counts in a few words: "3 routed · 1 waiting · 1 failed". Empty when all are zero. */
export function countsLabel(c: FleetCounts | undefined, kind: FleetEdgeKind = FleetEdgeKind.ROUTE): string {
  if (!c) return "";
  if (kind === FleetEdgeKind.HANDOFF) return c.routed ? `${c.routed} handed on` : "";
  if (kind === FleetEdgeKind.DEPENDS_ON) return c.routed ? `${c.routed} ${c.routed === 1 ? "task" : "tasks"}` : "";
  const parts: string[] = [];
  if (c.routed) parts.push(`${c.routed} routed`);
  if (c.waiting) parts.push(`${c.waiting} waiting`);
  if (c.failed) parts.push(`${c.failed} failed`);
  return parts.join(" · ");
}

function edgeLabel(e: FleetEdge): string | undefined {
  const counts = countsLabel(e.counts, e.kind);
  const parts = [e.kind === FleetEdgeKind.ROUTE ? e.label : "", counts].filter(Boolean);
  if (e.kind === FleetEdgeKind.TOOL_GRANT) parts.push(toolsLabel(e.label));
  return parts.length ? parts.join(" · ") : undefined;
}

/** A grant's tools, short enough for an edge: "all tools" or "3 tools". */
export function toolsLabel(tools: string): string {
  if (!tools || tools === "all tools") return tools;
  const n = tools.split(",").filter((t) => t.trim()).length;
  return n === 1 ? tools : `${n} tools`;
}

/**
 * Lays out the graph. A crew is drawn only when something hangs off it (its
 * tool grants); otherwise it only names its bots when several crews show.
 * `highlight` is the node IDs of one item's path, which are emphasised.
 */
export function layoutFleet(graph: GetFleetGraphResponse | undefined, highlight: ReadonlySet<string> = new Set()): FlowLayout {
  const all = graph?.nodes ?? [];
  const edges = graph?.edges ?? [];
  const crewNames = new Map(all.filter((n) => n.kind === FleetNodeKind.CREW).map((n) => [n.crewId, n.label]));
  const linked = new Set(edges.flatMap((e) => [e.from, e.to]));
  const shown = all.filter((n) => n.kind !== FleetNodeKind.CREW || linked.has(n.id));
  const several = crewNames.size > 1;

  const g = new dagre.graphlib.Graph();
  g.setGraph({ rankdir: "LR", nodesep: 24, ranksep: 72, marginx: 16, marginy: 16 });
  g.setDefaultEdgeLabel(() => ({}));
  for (const n of shown) g.setNode(n.id, { width: NODE_WIDTH, height: NODE_HEIGHT });
  const ids = new Set(shown.map((n) => n.id));
  const kept = edges.filter((e) => ids.has(e.from) && ids.has(e.to));
  for (const e of kept) g.setEdge(e.from, e.to);
  dagre.layout(g);

  const nodes: FlowNode[] = shown.map((n) => {
    const at = g.node(n.id);
    return {
      id: n.id,
      type: "fleet",
      position: { x: (at?.x ?? 0) - NODE_WIDTH / 2, y: (at?.y ?? 0) - NODE_HEIGHT / 2 },
      data: {
        node: n,
        crewName: several && n.crewId && n.kind !== FleetNodeKind.CREW ? crewNames.get(n.crewId) : undefined,
        href: nodeHref(n),
        highlighted: highlight.has(n.id),
      },
    };
  });
  const flowEdges: FlowEdge[] = kept.map((e) => {
    const c = e.counts;
    return {
      id: e.id,
      source: e.from,
      target: e.to,
      label: edgeLabel(e),
      kind: e.kind,
      // Work is moving along it: something routed or waiting in the window.
      animated: e.kind === FleetEdgeKind.ROUTE && !!c && c.routed + c.waiting > 0,
      highlighted: highlight.has(e.from) && highlight.has(e.to),
    };
  });
  return { nodes, edges: flowEdges, crews: crewNames.size };
}

/** What people read for a node's kind. */
export function kindLabel(k: FleetNodeKind): string {
  switch (k) {
    case FleetNodeKind.CREW:
      return "Crew";
    case FleetNodeKind.SOURCE:
      return "Comes in from";
    case FleetNodeKind.RULE:
      return "Routing rule";
    case FleetNodeKind.BOT:
      return "Bot";
    case FleetNodeKind.TOOL_SERVER:
      return "Tools";
    case FleetNodeKind.OUTPUT:
      return "Writes back";
    default:
      return "";
  }
}
