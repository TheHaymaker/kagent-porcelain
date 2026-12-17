/**
 * The workflow graph (P6.1) as the web app holds it: a Library workflow
 * manifest in graph form is nodes joined by control-flow edges. The shapes
 * and the checks mirror server/internal/library/workflow.go; the server's
 * CheckLibraryWorkflow is the authority, and these checks exist so mock
 * mode refuses what the server would, in its words.
 */
import type { JsonObject, JsonValue } from "@bufbuild/protobuf";

export const NODE_KINDS = ["source", "bot", "connector_tool", "data_query", "condition", "person_approval", "output"] as const;
export type WorkflowNodeKind = (typeof NODE_KINDS)[number];

export const TRIGGER_SOURCES = ["gitlab", "jira", "alert", "teams", "schedule", "manual"] as const;
export const OUTPUT_TARGETS = ["merge_request_note", "jira_comment", "teams_reply", "draft_merge_request", "report_card", "none"] as const;
export const AUTONOMY_LEVELS = ["suggest", "draft", "ready"] as const;
export const MATCH_KEYS = ["label", "component", "pipeline", "alert", "project", "channel"] as const;
export const DEFAULT_DATA_SERVER = "bigquery-mcp";
export const MAX_WORKFLOW_NODES = 40;
export const MAX_WORKFLOW_EDGES = 80;
export const MAX_RETRY = 5;

export interface WorkflowTrigger {
  source: string;
  events?: string[];
  schedule?: string;
}

export interface WorkflowNode {
  id: string;
  kind: WorkflowNodeKind | string;
  label?: string;
  trigger?: WorkflowTrigger;
  match?: Record<string, string>;
  bot?: string;
  instruction?: string;
  autonomy?: string;
  server?: string;
  tool?: string;
  dataset?: string;
  query?: string;
  question?: string;
  approver?: string;
  target?: string;
  position?: { x: number; y: number };
}

export interface WorkflowEdge {
  from: string;
  to: string;
  label?: string;
  when?: string;
  retry?: number;
  onRequest?: boolean;
}

export interface WorkflowGraph {
  nodes: WorkflowNode[];
  edges: WorkflowEdge[];
}

export interface GraphIssue {
  severity: "error" | "warning";
  code: string;
  nodeId?: string;
  from?: string;
  to?: string;
  message: string;
}

const NAME = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;
const TOOL = /^[A-Za-z0-9_.-]{1,128}$/;
const str = (v: JsonValue | undefined): string => (typeof v === "string" ? v : "");
const obj = (v: JsonValue | undefined): JsonObject | undefined => (v && typeof v === "object" && !Array.isArray(v) ? (v as JsonObject) : undefined);

/** Reads nodes and edges out of a manifest (or a CheckLibraryWorkflow graph). */
export function graphOf(manifest: JsonObject | undefined): WorkflowGraph {
  const nodes = Array.isArray(manifest?.nodes) ? manifest.nodes : [];
  const edges = Array.isArray(manifest?.edges) ? manifest.edges : [];
  return {
    nodes: nodes.map((raw) => {
      const n = obj(raw) ?? {};
      const node: WorkflowNode = { id: str(n.id), kind: str(n.kind) };
      for (const k of ["label", "bot", "instruction", "autonomy", "server", "tool", "dataset", "query", "question", "approver", "target"] as const) {
        if (str(n[k])) node[k] = str(n[k]);
      }
      const t = obj(n.trigger);
      if (t) {
        node.trigger = { source: str(t.source) };
        if (Array.isArray(t.events) && t.events.length) node.trigger.events = t.events.map(str);
        if (str(t.schedule)) node.trigger.schedule = str(t.schedule);
      }
      const m = obj(n.match);
      if (m && Object.keys(m).length) node.match = Object.fromEntries(Object.entries(m).map(([k, v]) => [k, str(v)]));
      const p = obj(n.position);
      if (p) node.position = { x: Number(p.x) || 0, y: Number(p.y) || 0 };
      return node;
    }),
    edges: edges.map((raw) => {
      const e = obj(raw) ?? {};
      const edge: WorkflowEdge = { from: str(e.from), to: str(e.to) };
      if (str(e.label)) edge.label = str(e.label);
      if (str(e.when)) edge.when = str(e.when);
      if (typeof e.retry === "number" && e.retry !== 0) edge.retry = e.retry;
      if (e.onRequest === true) edge.onRequest = true;
      return edge;
    }),
  };
}

/** A graph-form workflow manifest, ready to send. */
export function manifestOf(description: string, g: WorkflowGraph): JsonObject {
  return JSON.parse(JSON.stringify({ description, nodes: g.nodes, edges: g.edges })) as JsonObject;
}

export const nodeName = (n: WorkflowNode): string => n.label?.trim() || n.id;
const kindWords = (k: string) => k.replaceAll("_", " ");

function forward(g: WorkflowGraph): Map<string, string[]> {
  const out = new Map<string, string[]>();
  for (const e of g.edges) if (!e.retry) out.set(e.from, [...(out.get(e.from) ?? []), e.to]);
  return out;
}

/** Every node the forward flow reaches from start, start included. */
export function reachable(start: string, next: Map<string, string[]>): Set<string> {
  const seen = new Set([start]);
  const queue = [start];
  while (queue.length) {
    for (const to of next.get(queue.shift()!) ?? []) {
      if (!seen.has(to)) {
        seen.add(to);
        queue.push(to);
      }
    }
  }
  return seen;
}

function findCycle(g: WorkflowGraph, next: Map<string, string[]>): string[] | undefined {
  const colour = new Map<string, number>();
  const stack: string[] = [];
  const visit = (id: string): string[] | undefined => {
    colour.set(id, 1);
    stack.push(id);
    for (const to of next.get(id) ?? []) {
      if (colour.get(to) === 1) return stack.slice(stack.indexOf(to));
      if (!colour.get(to)) {
        const c = visit(to);
        if (c) return c;
      }
    }
    stack.pop();
    colour.set(id, 2);
    return undefined;
  };
  for (const n of g.nodes) {
    if (!colour.get(n.id)) {
      const c = visit(n.id);
      if (c) return c;
    }
  }
  return undefined;
}

function nodeProblems(n: WorkflowNode): GraphIssue[] {
  const out: GraphIssue[] = [];
  const bad = (message: string) => out.push({ severity: "error", code: "bad_node", nodeId: n.id, message });
  const name = nodeName(n);
  switch (n.kind) {
    case "source":
      if (!n.trigger) bad(`${name}: say what starts the workflow`);
      else if (!(TRIGGER_SOURCES as readonly string[]).includes(n.trigger.source)) bad(`${name}: trigger.source must be one of ${TRIGGER_SOURCES.join(", ")}`);
      else if ((n.trigger.source === "schedule") !== !!n.trigger.schedule) bad(`${name}: a schedule trigger needs trigger.schedule, and only a schedule trigger has one`);
      else if (n.trigger.schedule && n.trigger.schedule.trim().split(/\s+/).length !== 5) bad(`${name}: trigger.schedule must be a five-field cron expression`);
      for (const k of Object.keys(n.match ?? {})) {
        if (!(MATCH_KEYS as readonly string[]).includes(k)) bad(`${name}: routing rules match label, component, pipeline, alert, project or channel, not "${k}"`);
      }
      break;
    case "bot":
      if (!NAME.test(n.bot ?? "")) bad(`${name}: choose which of the crew's bots does this step`);
      if (n.autonomy && !(AUTONOMY_LEVELS as readonly string[]).includes(n.autonomy)) bad(`${name}: autonomy is suggest, draft or ready, not "${n.autonomy}"`);
      break;
    case "connector_tool":
      if (!NAME.test(n.server ?? "") || !TOOL.test(n.tool ?? "")) bad(`${name}: name the connector and which of its tools to call`);
      break;
    case "data_query":
      if (!n.dataset?.trim()) bad(`${name}: say which data it reads`);
      break;
    case "condition":
      if (!n.question?.trim()) bad(`${name}: write the question that decides which way the work goes`);
      break;
    case "person_approval":
      if (n.approver && n.approver !== "maintainers" && n.approver !== "requester") bad(`${name}: an approval is given by maintainers or the requester, not "${n.approver}"`);
      break;
    case "output":
      if (!(OUTPUT_TARGETS as readonly string[]).includes(n.target ?? "")) bad(`${name}: an output goes to one of ${OUTPUT_TARGETS.join(", ")}`);
      break;
    default:
      bad(`${n.id}: a node is one of ${NODE_KINDS.join(", ")}, not "${n.kind}"`);
  }
  return out;
}

/**
 * Checks a graph on its own, without a crew: nodes and edges are well
 * formed, there is one entry and it is a source, everything is reachable
 * from it, and nothing loops except through a bounded retry edge.
 */
export function graphProblems(g: WorkflowGraph): GraphIssue[] {
  const out: GraphIssue[] = [];
  const whole = (code: string, message: string, nodeId?: string) => out.push({ severity: "error", code, nodeId, message });
  const onEdge = (code: string, e: WorkflowEdge, message: string) => out.push({ severity: "error", code, from: e.from, to: e.to, message });
  if (g.nodes.length === 0) {
    whole("no_nodes", "the workflow has no nodes yet: add a source and a bot");
    return out;
  }
  if (g.nodes.length > MAX_WORKFLOW_NODES || g.edges.length > MAX_WORKFLOW_EDGES) {
    whole("too_large", `a workflow has at most ${MAX_WORKFLOW_NODES} nodes and ${MAX_WORKFLOW_EDGES} edges; split this one`);
    return out;
  }
  const byId = new Map<string, WorkflowNode>();
  for (const n of g.nodes) {
    if (!NAME.test(n.id)) {
      whole("bad_node", `node ID "${n.id}" must be lower-case letters, digits and hyphens`, n.id);
      continue;
    }
    if (byId.has(n.id)) {
      whole("bad_node", `two nodes are called "${n.id}"; give each its own ID`, n.id);
      continue;
    }
    byId.set(n.id, n);
    out.push(...nodeProblems(n));
  }
  const incoming = new Map<string, number>();
  const seen = new Set<string>();
  const kept: WorkflowEdge[] = [];
  for (const e of g.edges) {
    const from = byId.get(e.from);
    const to = byId.get(e.to);
    if (!from || !to) {
      onEdge("bad_edge", e, `an edge joins "${e.from}" to "${e.to}", but there is no such node`);
      continue;
    }
    if (e.from === e.to) {
      onEdge("bad_edge", e, `${nodeName(from)} is joined to itself`);
      continue;
    }
    if (seen.has(`${e.from}\n${e.to}`)) {
      onEdge("bad_edge", e, `${nodeName(from)} is joined to ${nodeName(to)} twice`);
      continue;
    }
    seen.add(`${e.from}\n${e.to}`);
    if (to.kind === "source") onEdge("bad_edge", e, `${nodeName(to)} is where work comes in, so nothing can lead into it`);
    else if (from.kind === "output") onEdge("bad_edge", e, `${nodeName(from)} is where the result goes, so nothing can follow it`);
    if (e.when && from.kind !== "condition") onEdge("bad_edge", e, `only an edge out of a condition has an answer ("${e.when}")`);
    if (from.kind === "condition" && !e.when?.trim()) onEdge("bad_edge", e, `say which answer to "${nodeName(from)}" leads to ${nodeName(to)}`);
    const retry = e.retry ?? 0;
    if (retry < 0 || retry > MAX_RETRY) onEdge("bad_retry", e, `a retry edge tries again between 1 and ${MAX_RETRY} times, not ${retry}`);
    kept.push(e);
    if (!retry) incoming.set(e.to, (incoming.get(e.to) ?? 0) + 1);
  }
  const next = forward({ nodes: g.nodes, edges: kept });
  for (const n of byId.values()) {
    if (n.kind === "condition" && (next.get(n.id)?.length ?? 0) < 2) whole("bad_node", `${nodeName(n)} needs at least two outgoing edges, one for each answer`, n.id);
  }

  const entries = [...byId.values()].filter((n) => !incoming.get(n.id)).sort((a, b) => a.id.localeCompare(b.id));
  const sources = entries.filter((n) => n.kind === "source");
  let entry = "";
  if (entries.length === 0) {
    whole("entry", "nothing starts this workflow: every node has something leading into it. Add a source with nothing before it");
  } else if (entries.length === 1 && sources.length === 0) {
    const n = entries[0]!;
    whole("entry", `a workflow starts at a source, but it starts at ${nodeName(n)}. Add a source and join it to ${nodeName(n)}`, n.id);
  } else {
    for (const n of entries) {
      if (n.kind !== "source") whole("entry", `nothing leads into ${nodeName(n)}. A workflow starts at one source; join ${nodeName(n)} to the step before it`, n.id);
    }
    for (const n of sources.slice(1)) {
      whole("entry", `a workflow starts at one source, and this one has ${nodeName(sources[0]!)} too. Make a second workflow for ${nodeName(n)}`, n.id);
    }
    entry = sources[0]?.id ?? "";
  }

  const cycle = findCycle(g, next);
  if (cycle) {
    const names = cycle.map((id) => nodeName(byId.get(id)!));
    whole(
      "cycle",
      `These steps go round in a loop: ${names.join(", then ")}, then back to ${names[0]}. The work would never finish. To send work back for another try, make the returning edge a retry with a limit`,
      cycle[0],
    );
    return out;
  }
  if (entry) {
    const reach = reachable(entry, next);
    for (const n of byId.values()) {
      if (!reach.has(n.id) && incoming.get(n.id)) whole("unreachable", `work never reaches ${nodeName(n)}: nothing on the way from ${nodeName(byId.get(entry)!)} leads to it`, n.id);
    }
  }
  for (const e of kept) {
    const retry = e.retry ?? 0;
    if (retry <= 0 || retry > MAX_RETRY) continue;
    const from = byId.get(e.from)!;
    const to = byId.get(e.to)!;
    if (to.kind !== "bot") onEdge("bad_retry", e, `a retry sends work back to a bot to try again, and ${nodeName(to)} is not a bot`);
    else if (from.kind !== "bot" && from.kind !== "person_approval") onEdge("bad_retry", e, `only a bot or a person's approval can send work back for another try, and ${nodeName(from)} is neither`);
    else if (!reachable(e.to, next).has(e.from)) onEdge("bad_retry", e, `a retry goes back to an earlier step, but ${nodeName(to)} does not come before ${nodeName(from)}`);
  }
  if (![...byId.values()].some((n) => n.kind === "bot")) whole("no_bot", "a workflow needs at least one bot to do the work");
  return out;
}

/** The bot node that carries out a connector tool or data query: the nearest after it, else the nearest before it. */
export function stepBot(g: WorkflowGraph, id: string): WorkflowNode | undefined {
  const byId = new Map(g.nodes.map((n) => [n.id, n]));
  const next = forward(g);
  const prev = new Map<string, string[]>();
  for (const e of g.edges) if (!e.retry) prev.set(e.to, [...(prev.get(e.to) ?? []), e.from]);
  for (const adj of [next, prev]) {
    const seen = new Set([id]);
    let level = [id];
    while (level.length) {
      const found: string[] = [];
      const following: string[] = [];
      for (const cur of level) {
        for (const to of adj.get(cur) ?? []) {
          if (seen.has(to)) continue;
          seen.add(to);
          if (byId.get(to)?.kind === "bot") found.push(to);
          following.push(to);
        }
      }
      if (found.length) return byId.get(found.sort()[0]!);
      level = following;
    }
  }
  return undefined;
}

export { kindWords };
