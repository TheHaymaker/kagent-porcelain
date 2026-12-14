/**
 * A goal's dependency graph (P6.6): which column each step sits in, what a
 * step needs and unblocks, and the words a screen reader hears for it.
 * Pure, so it is tested without rendering.
 */
import { GoalNodeKind, GoalNodeState, type GoalEdge, type GoalNode } from "@/gen/workbench/v1/graph_pb";
import { DeliverableKind } from "@/gen/workbench/v1/work_pb";
import { safeHttpsUrl } from "@/lib/format";
import { DELIVERABLE_LABEL } from "./deliverables";

/** The four columns, left to right, with what an empty one says. */
export const TIERS = [
  { title: "1 · Sources & packages", empty: "No data source or package is recorded for this goal." },
  { title: "2 · Shared connector", empty: "No connector is recorded for this goal." },
  { title: "3 · Deliverables", empty: "No deliverables." },
  { title: "4 · Launch gates", empty: "Nobody has to sign off or approve anything yet." },
] as const;

const KIND_LABEL: Record<GoalNodeKind, string> = {
  [GoalNodeKind.UNSPECIFIED]: "Step",
  [GoalNodeKind.DATA_SOURCE]: "Data source",
  [GoalNodeKind.PACKAGE]: "Package",
  [GoalNodeKind.CONNECTOR]: "Connector",
  [GoalNodeKind.DELIVERABLE]: "Deliverable",
  [GoalNodeKind.GATE]: "Human gate",
};

/** What kind of step a node is, in words: a deliverable says which kind. */
export function kindLabel(n: GoalNode): string {
  if (n.kind === GoalNodeKind.DELIVERABLE && n.deliverable !== DeliverableKind.UNSPECIFIED) return DELIVERABLE_LABEL[n.deliverable];
  return KIND_LABEL[n.kind] ?? KIND_LABEL[GoalNodeKind.UNSPECIFIED];
}

/**
 * The nodes of each column. A connector the goal itself delivers sits with
 * the connectors once another deliverable waits for it; until then it is a
 * deliverable like any other.
 */
export function tiers(nodes: readonly GoalNode[], edges: readonly GoalEdge[]): GoalNode[][] {
  const out: GoalNode[][] = [[], [], [], []];
  const deliverables = new Set(nodes.filter((n) => n.kind === GoalNodeKind.DELIVERABLE).map((n) => n.id));
  for (const n of nodes) {
    let tier = 2;
    if (n.kind === GoalNodeKind.DATA_SOURCE || n.kind === GoalNodeKind.PACKAGE) tier = 0;
    else if (n.kind === GoalNodeKind.CONNECTOR) tier = 1;
    else if (n.kind === GoalNodeKind.GATE) tier = 3;
    else if (n.deliverable === DeliverableKind.CONNECTOR && edges.some((e) => e.from === n.id && deliverables.has(e.to))) tier = 1;
    out[tier]?.push(n);
  }
  return out;
}

/** Every step reachable from one, against the arrows (up) or along them (down). */
export function walk(start: string, dir: "up" | "down", edges: readonly GoalEdge[]): Set<string> {
  const seen = new Set<string>();
  const stack = [start];
  while (stack.length > 0) {
    const cur = stack.pop()!;
    for (const e of edges) {
      const next = dir === "up" ? (e.to === cur ? e.from : undefined) : e.from === cur ? e.to : undefined;
      if (next && next !== start && !seen.has(next)) {
        seen.add(next);
        stack.push(next);
      }
    }
  }
  return seen;
}

export interface Trace {
  /** The step being traced. */
  id: string;
  up: Set<string>;
  down: Set<string>;
}

export function trace(id: string, edges: readonly GoalEdge[]): Trace {
  return { id, up: walk(id, "up", edges), down: walk(id, "down", edges) };
}

/** Whether a step is the one traced, or needed by it, or unblocked by it. */
export function onTrace(t: Trace | undefined, nodeId: string): boolean {
  return !t || t.id === nodeId || t.up.has(nodeId) || t.down.has(nodeId);
}

/** Whether an edge lies on the path into or out of the traced step. */
export function edgeOnTrace(t: Trace | undefined, e: GoalEdge): boolean {
  if (!t) return false;
  return (t.up.has(e.from) && (e.to === t.id || t.up.has(e.to))) || ((e.from === t.id || t.down.has(e.from)) && t.down.has(e.to));
}

export function listNames(names: readonly string[]): string {
  if (names.length === 0) return "nothing";
  if (names.length === 1) return names[0] ?? "";
  return `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`;
}

/**
 * What a screen reader hears for a step: its kind, name and status, then
 * what it needs and what it unblocks, so the arrows are not the only way
 * to learn them.
 */
export function nodeAriaLabel(n: GoalNode, nodes: readonly GoalNode[], edges: readonly GoalEdge[]): string {
  const name = (id: string) => nodes.find((x) => x.id === id)?.label ?? id;
  const tag = (e: GoalEdge) => (e.optional ? " (optional)" : "") + (e.blocked ? " (holding it up)" : "");
  const needs = edges.filter((e) => e.to === n.id).map((e) => name(e.from) + tag(e));
  const unblocks = edges.filter((e) => e.from === n.id).map((e) => name(e.to) + (e.optional ? " (optional)" : ""));
  const status = [n.status, n.blocked && !/blocked/i.test(n.status) ? "Blocked" : ""].filter(Boolean).join(", ");
  return `${kindLabel(n)}: ${n.label}. ${status ? `${status}. ` : ""}Needs ${listNames(needs)}. Unblocks ${listNames(unblocks)}.`;
}

export const TRACE_HINT = "Hover or focus a step to trace what it needs and what it unblocks. Select it to keep the path shown.";

/** The line under the graph's title: the hint, or what is being traced. */
export function traceStatus(t: Trace | undefined, nodes: readonly GoalNode[], pinned: boolean): string {
  if (!t) return TRACE_HINT;
  const steps = (n: number) => `${n} ${n === 1 ? "step" : "steps"}`;
  const name = nodes.find((n) => n.id === t.id)?.label ?? t.id;
  return `Tracing ${name}: needs ${steps(t.up.size)}, unblocks ${steps(t.down.size)}${pinned ? ". Press Escape to clear." : "."}`;
}

export type NodeTone = "neutral" | "info" | "success" | "warning" | "danger";

/** The colour of a step's status, which always comes with its words. */
export function nodeTone(n: GoalNode): NodeTone {
  if (n.state === GoalNodeState.FAILED || n.state === GoalNodeState.REJECTED) return "danger";
  if (n.blocked || n.state === GoalNodeState.WAITING_FOR_PERSON) return "warning";
  if (n.state === GoalNodeState.DONE) return "success";
  if (n.state === GoalNodeState.RUNNING || n.state === GoalNodeState.CHECKING) return "info";
  return "neutral";
}

export interface NodeLink {
  label: string;
  /** A route in the app, or an https address when `external`. */
  to: string;
  external?: boolean;
}

/** Where a step can be opened, if anywhere: its approval, its session or its merge request. */
export function nodeLink(n: GoalNode): NodeLink | undefined {
  if (n.kind === GoalNodeKind.PACKAGE) {
    const url = safeHttpsUrl(n.url);
    return url ? { label: "Open the merge request", to: url, external: true } : undefined;
  }
  if (n.kind === GoalNodeKind.GATE && n.id.startsWith("gate:approval:") && n.refId) return { label: "Open the approval", to: `/approvals/${n.refId}` };
  if ((n.kind === GoalNodeKind.DELIVERABLE || n.kind === GoalNodeKind.GATE) && n.sessionId) return { label: "Open its session", to: `/c/${n.sessionId}` };
  return undefined;
}
