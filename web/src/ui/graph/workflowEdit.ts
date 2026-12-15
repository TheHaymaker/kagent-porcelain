/**
 * The workflow canvas editor's logic (P6.3), kept apart from the canvas so
 * it is tested without one: the palette's blocks, the edits a person makes
 * to the graph, why an edge is refused (in the words of P6.1's checks, so
 * the editor refuses what the server would), the layout, the badge, the
 * dry run's path and the manifest as YAML.
 */
import dagre from "@dagrejs/dagre";
import type { JsonObject, JsonValue } from "@bufbuild/protobuf";
import {
  AUTONOMY_LEVELS,
  DEFAULT_DATA_SERVER,
  graphProblems,
  MAX_RETRY,
  nodeName,
  reachable,
  type GraphIssue,
  type WorkflowEdge,
  type WorkflowGraph,
  type WorkflowNode,
  type WorkflowNodeKind,
} from "@/library/workflow";
import { NODE_HEIGHT, NODE_WIDTH } from "./layout";

/** The palette puts a block's key under this type when it is dragged; the canvas reads it on drop. */
export const BLOCK_MIME = "application/x-workbench-block";

/** What people read for a node's kind. Makers and engineers read the same words. */
export const KIND_LABEL: Record<WorkflowNodeKind, string> = {
  source: "Comes in from",
  bot: "Bot",
  connector_tool: "Connector",
  data_query: "Data",
  condition: "Decision",
  person_approval: "Human approval",
  output: "Result goes to",
};

export const kindLabel = (kind: string): string => KIND_LABEL[kind as WorkflowNodeKind] ?? kind.replaceAll("_", " ");

export const TRIGGER_LABEL: Record<string, string> = {
  gitlab: "GitLab",
  jira: "Jira",
  alert: "Alerts",
  teams: "Teams",
  schedule: "Schedule",
  manual: "Started by hand",
};

export const OUTPUT_LABEL: Record<string, string> = {
  report_card: "Report card",
  draft_merge_request: "Draft merge request",
  merge_request_note: "Merge request note",
  jira_comment: "Jira comment",
  teams_reply: "Teams reply",
  none: "Nothing written back",
};

export const AUTONOMY_LABEL: Record<string, string> = { suggest: "Suggest", draft: "Draft", ready: "Ready" };

export const MATCH_LABEL: Record<string, string> = {
  label: "Label",
  component: "Component",
  pipeline: "Pipeline",
  alert: "Alert",
  project: "Project",
  channel: "Channel",
};

export type BlockGroup = "sources" | "bots" | "connectors";

/** One thing in the palette: what it is called and the node it adds. */
export interface Block {
  key: string;
  group: BlockGroup;
  title: string;
  sub: string;
  node: Omit<WorkflowNode, "id" | "position">;
}

export interface PaletteGroup {
  id: BlockGroup;
  title: string;
  blocks: Block[];
  /** What to say when the crew has nothing of this kind yet. */
  empty?: string;
}

/** What the palette is built from: the crew's own bots, integrations and tool grants. */
export interface PaletteSources {
  bots: { name: string; displayName: string; autonomy: string; active: boolean }[];
  /** kind is the trigger source it feeds: gitlab, jira, alert or teams. */
  integrations: { id: string; name: string; kind: string; target: string }[];
  grants: { server: string; tool: string }[];
}

/** The palette: ingestion sources, the crew's bots, and connectors, data, decisions, people and results. */
export function paletteOf(src: PaletteSources): PaletteGroup[] {
  const sources: Block[] = src.integrations
    .filter((i) => i.kind)
    .map((i) => ({
      key: `source:${i.id}`,
      group: "sources",
      title: i.name,
      sub: [TRIGGER_LABEL[i.kind], i.target].filter(Boolean).join(" · "),
      node: {
        kind: "source",
        label: i.name,
        trigger: { source: i.kind },
        ...(i.target && (i.kind === "gitlab" || i.kind === "jira") ? { match: { project: i.target } } : {}),
      },
    }));
  sources.push(
    { key: "source:schedule", group: "sources", title: "Schedule", sub: "Runs at set times", node: { kind: "source", label: "Schedule", trigger: { source: "schedule", schedule: "0 9 * * 1" } } },
    { key: "source:manual", group: "sources", title: "Started by hand", sub: "Someone starts each run", node: { kind: "source", label: "Started by hand", trigger: { source: "manual" } } },
  );
  const bots: Block[] = src.bots.map((b) => ({
    key: `bot:${b.name}`,
    group: "bots",
    title: b.displayName || b.name,
    sub: [AUTONOMY_LABEL[b.autonomy] ?? "Suggest", b.active ? "" : "not turned on"].filter(Boolean).join(" · "),
    node: { kind: "bot", label: b.displayName || b.name, bot: b.name },
  }));
  const servers = new Map<string, string[]>();
  for (const g of src.grants) servers.set(g.server, [...(servers.get(g.server) ?? []), g.tool]);
  const connectors: Block[] = [...servers.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([server, tools]) => {
      const named = tools.filter((t) => t !== "*");
      const every = tools.includes("*");
      return {
        key: `connector:${server}`,
        group: "connectors" as const,
        title: server,
        sub: `Connector · ${every ? "all tools" : named.length === 1 ? "1 tool" : `${named.length} tools`}`,
        node: { kind: "connector_tool", label: server, server, tool: every ? "" : (named[0] ?? "") },
      };
    });
  connectors.push(
    { key: "data", group: "connectors", title: "Data query", sub: "Data source · read-only", node: { kind: "data_query", label: "Data query" } },
    { key: "condition", group: "connectors", title: "Decision", sub: "Sends work one way or another", node: { kind: "condition", label: "Decision" } },
    { key: "approval", group: "connectors", title: "Human Approval", sub: "Gate · a person signs off", node: { kind: "person_approval", label: "Human approval", approver: "maintainers" } },
  );
  for (const target of ["report_card", "draft_merge_request", "merge_request_note", "jira_comment", "teams_reply"]) {
    connectors.push({ key: `output:${target}`, group: "connectors", title: OUTPUT_LABEL[target]!, sub: "Result", node: { kind: "output", label: OUTPUT_LABEL[target]!, target } });
  }
  return [
    { id: "sources", title: "Ingestion sources", blocks: sources },
    { id: "bots", title: "Bots", blocks: bots, empty: "The crew has no bots yet. Add one on the Bots page." },
    { id: "connectors", title: "Connectors & Data", blocks: connectors },
  ];
}

export const findBlock = (groups: PaletteGroup[], key: string): Block | undefined => groups.flatMap((g) => g.blocks).find((b) => b.key === key);

const slug = (s: string): string =>
  s
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 40)
    .replace(/-+$/, "");

/** An ID no other node has, made from what the node is called. */
export function newNodeId(g: WorkflowGraph, base: string): string {
  const root = slug(base) || "node";
  const taken = new Set(g.nodes.map((n) => n.id));
  if (!taken.has(root)) return root;
  for (let i = 2; ; i++) if (!taken.has(`${root}-${i}`)) return `${root}-${i}`;
}

/** Where a block added without dragging goes: right of the node it follows, clear of the others. */
export function placeNew(g: WorkflowGraph, after?: string): { x: number; y: number } {
  if (g.nodes.length === 0) return { x: 40, y: 40 };
  const at = (n: WorkflowNode) => n.position ?? { x: 0, y: 0 };
  const anchor = g.nodes.find((n) => n.id === after);
  const x = anchor ? at(anchor).x + NODE_WIDTH + 72 : Math.max(...g.nodes.map((n) => at(n).x)) + NODE_WIDTH + 72;
  let y = anchor ? at(anchor).y : Math.min(...g.nodes.map((n) => at(n).y));
  const clash = () => g.nodes.some((n) => Math.abs(at(n).x - x) < NODE_WIDTH && Math.abs(at(n).y - y) < NODE_HEIGHT + 8);
  while (clash()) y += NODE_HEIGHT + 24;
  return { x, y };
}

/** Adds a palette block as a node. Returns the new graph and the node's ID. */
export function addNode(g: WorkflowGraph, block: Block, position?: { x: number; y: number }, after?: string): { graph: WorkflowGraph; id: string } {
  const id = newNodeId(g, block.node.label ?? block.title);
  const at = position ?? placeNew(g, after);
  const node: WorkflowNode = { ...structuredClone(block.node), id, position: { x: Math.round(at.x), y: Math.round(at.y) } };
  return { graph: { nodes: [...g.nodes, node], edges: g.edges }, id };
}

export function moveNode(g: WorkflowGraph, id: string, position: { x: number; y: number }): WorkflowGraph {
  const at = { x: Math.round(position.x), y: Math.round(position.y) };
  if (!g.nodes.some((n) => n.id === id && (n.position?.x !== at.x || n.position?.y !== at.y))) return g;
  return { nodes: g.nodes.map((n) => (n.id === id ? { ...n, position: at } : n)), edges: g.edges };
}

/** Changes a node's fields. An empty string or undefined takes the field off the manifest. */
export function updateNode(g: WorkflowGraph, id: string, patch: Partial<Omit<WorkflowNode, "id" | "kind">>): WorkflowGraph {
  return {
    nodes: g.nodes.map((n) => {
      if (n.id !== id) return n;
      const next: Record<string, unknown> = { ...n };
      for (const [k, v] of Object.entries(patch)) {
        if (v === undefined || v === "" || (k === "match" && Object.keys(v as object).length === 0)) delete next[k];
        else next[k] = v;
      }
      return next as unknown as WorkflowNode;
    }),
    edges: g.edges,
  };
}

/** Removes a node and every edge that touched it. */
export function removeNode(g: WorkflowGraph, id: string): WorkflowGraph {
  return { nodes: g.nodes.filter((n) => n.id !== id), edges: g.edges.filter((e) => e.from !== id && e.to !== id) };
}

export function removeEdge(g: WorkflowGraph, from: string, to: string): WorkflowGraph {
  return { nodes: g.nodes, edges: g.edges.filter((e) => !(e.from === from && e.to === to)) };
}

export const findEdge = (g: WorkflowGraph, from: string, to: string): WorkflowEdge | undefined => g.edges.find((e) => e.from === from && e.to === to);

/** The result of trying an edit that the checks may refuse. */
export type EdgeEdit =
  | { ok: true; graph: WorkflowGraph }
  | {
      ok: false;
      /** Why, in a sentence, as the server's check would say it. */
      reason: string;
      /** The edge would be allowed as a retry (a bot or an approval sending work back to an earlier bot). */
      retryOffer?: { from: string; to: string };
    };

const sentence = (s: string): string => {
  const t = s.trim();
  const up = t.charAt(0).toUpperCase() + t.slice(1);
  return /[.!?]$/.test(up) ? up : `${up}.`;
};

/**
 * What a candidate edge breaks, from P6.1's checks: a problem on the edge
 * itself (into a source, out of an output, onto itself, twice, a retry
 * that is not one) or a loop it closes. Problems the graph had already, and
 * ones about the rest of an unfinished drawing, do not refuse an edge.
 */
function edgeRefusal(before: WorkflowGraph, after: WorkflowGraph, from: string, to: string): string | undefined {
  const had = new Set(graphProblems(before).map((i) => i.message));
  for (const i of graphProblems(after)) {
    if (had.has(i.message)) continue;
    const onIt = i.from === from && i.to === to;
    if ((onIt && (i.code === "bad_edge" || i.code === "bad_retry")) || i.code === "cycle" || i.code === "too_large") return sentence(i.message);
  }
  return undefined;
}

/** The answer a new edge out of a condition starts with: yes, then no, then "answer 3"… */
function nextAnswer(g: WorkflowGraph, from: string): string {
  const used = new Set(g.edges.filter((e) => e.from === from).map((e) => e.when?.trim().toLowerCase()));
  if (!used.has("yes")) return "yes";
  if (!used.has("no")) return "no";
  for (let i = 3; ; i++) if (!used.has(`answer ${i}`)) return `answer ${i}`;
}

/**
 * Joins two nodes, or says why not. `retry` makes it an edge that sends
 * work back for another try, at most that many times.
 */
export function connect(g: WorkflowGraph, from: string, to: string, options: { retry?: number } = {}): EdgeEdit {
  const a = g.nodes.find((n) => n.id === from);
  const b = g.nodes.find((n) => n.id === to);
  if (!a || !b) return { ok: false, reason: "Choose the two nodes to join." };
  const edge: WorkflowEdge = { from, to };
  if (a.kind === "condition") edge.when = nextAnswer(g, from);
  if (options.retry) edge.retry = options.retry;
  const after = { nodes: g.nodes, edges: [...g.edges, edge] };
  const reason = edgeRefusal(g, after, from, to);
  if (!reason) return { ok: true, graph: after };
  if (!options.retry && a.kind !== "condition" && connect(g, from, to, { retry: 2 }).ok) return { ok: false, reason, retryOffer: { from, to } };
  return { ok: false, reason };
}

/** Changes an edge's label, answer, retry limit or on-request mark, or says why not. */
export function updateEdge(g: WorkflowGraph, from: string, to: string, patch: Partial<Omit<WorkflowEdge, "from" | "to">>): EdgeEdit {
  if (!findEdge(g, from, to)) return { ok: false, reason: "That connection is no longer there." };
  const after: WorkflowGraph = {
    nodes: g.nodes,
    edges: g.edges.map((e) => {
      if (e.from !== from || e.to !== to) return e;
      const next: WorkflowEdge = { ...e, ...patch };
      if (!next.label) delete next.label;
      if (!next.when) delete next.when;
      if (!next.retry) delete next.retry;
      if (!next.onRequest) delete next.onRequest;
      return next;
    }),
  };
  // Only a change to what kind of edge it is can be refused; words are checked inline as they are typed.
  if (!("retry" in patch)) return { ok: true, graph: after };
  const reason = edgeRefusal(g, after, from, to);
  return reason ? { ok: false, reason } : { ok: true, graph: after };
}

/** "1 incoming · 2 outgoing", as the inspector says it. */
export function connectionsText(g: WorkflowGraph, id: string): string {
  const incoming = g.edges.filter((e) => e.to === id).length;
  const outgoing = g.edges.filter((e) => e.from === id).length;
  return `${incoming} incoming · ${outgoing} outgoing`;
}

/** What an edge says on the canvas: its answer, retry limit, on-request mark and label. */
export function edgeText(e: WorkflowEdge): string {
  return [e.when, e.retry ? `retry ×${e.retry}` : "", e.onRequest ? "on request" : "", e.label].filter(Boolean).join(" · ");
}

/** A node's second line on the canvas. */
export function nodeSub(n: WorkflowNode, botName: (name: string) => string = (x) => x): string {
  switch (n.kind) {
    case "source": {
      const rules = Object.entries(n.match ?? {}).map(([k, v]) => `${k} ${v}`);
      return [TRIGGER_LABEL[n.trigger?.source ?? ""] ?? "Choose what starts it", n.trigger?.schedule, ...rules].filter(Boolean).join(" · ");
    }
    case "bot":
      return [n.bot ? botName(n.bot) : "Choose a bot", n.autonomy ? AUTONOMY_LABEL[n.autonomy] : ""].filter(Boolean).join(" · ");
    case "connector_tool":
      return [n.server, n.tool].filter(Boolean).join(" · ") || "Choose a connector";
    case "data_query":
      return n.dataset || "Choose the data";
    case "condition":
      return n.question || "Write the question";
    case "person_approval":
      return n.approver === "requester" ? "The requester signs off" : "A maintainer signs off";
    case "output":
      return OUTPUT_LABEL[n.target ?? ""] ?? "Choose where it goes";
    default:
      return "";
  }
}

const RANK: Record<string, number> = { suggest: 1, draft: 2, ready: 3 };

/**
 * The autonomy dial for a bot step: each level and, when it cannot be
 * chosen, why. A step never raises a bot's level, and never passes the
 * crew's ceiling when one is known.
 */
export function dialLevels(own: string, ceiling = ""): { level: string; label: string; allowed: boolean; why: string }[] {
  const top = RANK[own] ?? 1;
  const cap = RANK[ceiling] ?? 3;
  return AUTONOMY_LEVELS.map((level) => {
    const rank = RANK[level]!;
    const why =
      rank > top
        ? `The bot is set to ${AUTONOMY_LABEL[own] ?? "Suggest"}, and a step cannot raise that. Change the bot on its page first.`
        : rank > cap
          ? `The most this crew lets a bot do is ${AUTONOMY_LABEL[ceiling]}. A crew maintainer can raise it.`
          : "";
    return { level, label: AUTONOMY_LABEL[level]!, allowed: !why, why };
  });
}

/** Lays the graph out left to right, as the fleet graph is. Retry edges go backwards, so they do not shape it. */
export function autoLayout(g: WorkflowGraph): WorkflowGraph {
  const d = new dagre.graphlib.Graph();
  d.setGraph({ rankdir: "LR", nodesep: 24, ranksep: 72, marginx: 16, marginy: 16 });
  d.setDefaultEdgeLabel(() => ({}));
  for (const n of g.nodes) d.setNode(n.id, { width: NODE_WIDTH, height: NODE_HEIGHT });
  const ids = new Set(g.nodes.map((n) => n.id));
  for (const e of g.edges) if (!e.retry && e.from !== e.to && ids.has(e.from) && ids.has(e.to)) d.setEdge(e.from, e.to);
  dagre.layout(d);
  return {
    nodes: g.nodes.map((n) => {
      const at = d.node(n.id);
      return { ...n, position: { x: Math.round((at?.x ?? 0) - NODE_WIDTH / 2), y: Math.round((at?.y ?? 0) - NODE_HEIGHT / 2) } };
    }),
    edges: g.edges,
  };
}

/** Gives every node a position: a drawing saved without any is laid out. */
export function withPositions(g: WorkflowGraph): WorkflowGraph {
  return g.nodes.length > 0 && g.nodes.every((n) => !n.position) ? autoLayout(g) : { nodes: g.nodes.map((n) => (n.position ? n : { ...n, position: placeNew(g) })), edges: g.edges };
}

export const edgeKey = (from: string, to: string): string => `${from}\n${to}`;

/** Issues by where they show: on a node, on an edge, or on the whole workflow. */
export function issuesByPlace(issues: readonly GraphIssue[]): { nodes: Map<string, GraphIssue[]>; edges: Map<string, GraphIssue[]>; whole: GraphIssue[] } {
  const nodes = new Map<string, GraphIssue[]>();
  const edges = new Map<string, GraphIssue[]>();
  const whole: GraphIssue[] = [];
  for (const i of issues) {
    if (i.from && i.to) edges.set(edgeKey(i.from, i.to), [...(edges.get(edgeKey(i.from, i.to)) ?? []), i]);
    else if (i.nodeId) nodes.set(i.nodeId, [...(nodes.get(i.nodeId) ?? []), i]);
    else whole.push(i);
  }
  return { nodes, edges, whole };
}

export interface ValidationBadge {
  tone: "success" | "warning" | "danger" | "neutral";
  text: string;
  /** Every problem, for the list under the badge. */
  problems: string[];
}

/** The validation badge: "Valid · 2 bot steps", or the first problem and how many more. */
export function badgeOf(g: WorkflowGraph, issues: readonly GraphIssue[], checking = false): ValidationBadge {
  if (g.nodes.length === 0) return { tone: "neutral", text: "Nothing drawn yet", problems: [] };
  const errors = issues.filter((i) => i.severity === "error");
  const warnings = issues.filter((i) => i.severity === "warning");
  const problems = [...errors, ...warnings].map((i) => sentence(i.message));
  if (errors.length > 0) {
    return { tone: "danger", text: errors.length === 1 ? sentence(errors[0]!.message) : `${sentence(errors[0]!.message)} And ${errors.length - 1} more.`, problems };
  }
  if (checking) return { tone: "neutral", text: "Checking…", problems };
  const bots = g.nodes.filter((n) => n.kind === "bot").length;
  const steps = `${bots} bot ${bots === 1 ? "step" : "steps"}`;
  if (warnings.length > 0) return { tone: "warning", text: `Valid · ${steps} · ${warnings.length} ${warnings.length === 1 ? "note" : "notes"}`, problems };
  return { tone: "success", text: `Valid · ${steps}`, problems };
}

/** Micro-dollars as money: "$0.42", or "under $0.01". */
export function microsText(micros: bigint | number): string {
  const dollars = Number(micros) / 1_000_000;
  if (dollars > 0 && dollars < 0.01) return "under $0.01";
  return dollars.toLocaleString("en-US", { style: "currency", currency: "USD" });
}

/** The budget estimate in a line: typical and at most, per run. */
export function estimateText(e: { typicalMicros: bigint; maxMicros: bigint; complete: boolean; steps: unknown[] } | undefined): string {
  if (!e || e.steps.length === 0) return "";
  if (e.typicalMicros === 0n && e.maxMicros === 0n) return "No estimate yet: its bots have no finished runs to go by";
  const more = e.complete ? "" : ", leaving out bots with no finished runs";
  return `About ${microsText(e.typicalMicros)} a run · at most ${microsText(e.maxMicros)}${more}`;
}

/** What a dry run needs to know about a work item. */
export interface SampleItem {
  /** gitlab, jira, cloudmonitoring, grafana or teams. */
  source: string;
  title: string;
  labels?: string[];
  component?: string;
  project?: string;
  pipeline?: string;
  alertName?: string;
}

export interface DryRunTrace {
  /** Whether the workflow would take the item. */
  takes: boolean;
  /** Why, or why not, in a sentence. */
  why: string;
  /** The nodes the work would pass, source first. Empty when it is not taken. */
  path: string[];
  /** What the trace cannot know before a real run. */
  notes: string[];
}

const SOURCE_OF_ITEM: Record<string, string> = { gitlab: "gitlab", jira: "jira", teams: "teams", cloudmonitoring: "alert", grafana: "alert", alert: "alert" };

/**
 * Traces one sample item through the drawing without running anything
 * (P5.5's dry run, for a workflow): whether its source would take the item,
 * and the nodes the work would then pass. Without an item, it traces a run
 * started by hand or by the schedule.
 */
export function traceRun(g: WorkflowGraph, item?: SampleItem): DryRunTrace {
  const source = g.nodes.find((n) => n.kind === "source");
  if (!source) return { takes: false, why: "The workflow has no source yet, so nothing starts it.", path: [], notes: [] };
  const trigger = source.trigger?.source ?? "";
  const name = nodeName(source);
  if (trigger === "schedule" || trigger === "manual") {
    if (item) {
      return { takes: false, why: `${name} is ${trigger === "schedule" ? "a schedule" : "started by hand"}, so no item from an integration starts this workflow.`, path: [], notes: [] };
    }
  } else if (!item) {
    return { takes: false, why: `Choose an item to try: ${name} takes work from ${TRIGGER_LABEL[trigger] ?? "an integration"}.`, path: [], notes: [] };
  }
  const notes: string[] = [];
  let why = trigger === "schedule" ? `It runs on its schedule (${source.trigger?.schedule ?? "not set"}).` : "Someone starts each run by hand.";
  if (item) {
    const from = SOURCE_OF_ITEM[item.source] ?? item.source;
    if (from !== trigger) {
      return { takes: false, why: `${name} takes work from ${TRIGGER_LABEL[trigger] ?? trigger}, and this item came from ${TRIGGER_LABEL[from] ?? from}.`, path: [], notes: [] };
    }
    const has: Record<string, string[] | undefined> = {
      label: item.labels ?? [],
      component: item.component ? [item.component] : [],
      project: item.project ? [item.project] : [],
      pipeline: item.pipeline ? [item.pipeline] : [],
      alert: item.alertName ? [item.alertName] : [],
    };
    const matched: string[] = [];
    for (const [k, want] of Object.entries(source.match ?? {})) {
      const got = has[k];
      if (!got) {
        notes.push(`Whether its ${k} is ${want} is only known when it arrives.`);
        continue;
      }
      if (!got.some((v) => v.toLowerCase() === want.toLowerCase())) {
        return { takes: false, why: `${name} only takes work whose ${k} is ${want}, and this item's is ${got.length ? got.join(", ") : "not set"}.`, path: [], notes: [] };
      }
      matched.push(`${k} ${want}`);
    }
    why = matched.length ? `It comes from ${TRIGGER_LABEL[trigger] ?? trigger} and matches ${matched.join(" and ")}.` : `It comes from ${TRIGGER_LABEL[trigger] ?? trigger}, and ${name} takes all of that work.`;
  }
  const next = new Map<string, string[]>();
  for (const e of g.edges) if (!e.retry && !e.onRequest) next.set(e.from, [...(next.get(e.from) ?? []), e.to]);
  const seen = reachable(source.id, next);
  const path = g.nodes.filter((n) => seen.has(n.id)).map((n) => n.id);
  path.sort((a, b) => (a === source.id ? -1 : b === source.id ? 1 : 0));
  if (g.nodes.some((n) => n.kind === "condition" && seen.has(n.id))) notes.push("Each decision is made when the work reaches it, so only one of its branches would run.");
  if (g.edges.some((e) => e.onRequest && seen.has(e.from))) notes.push("Steps marked on request only run when a bot asks for them.");
  if (g.nodes.some((n) => n.kind === "person_approval" && seen.has(n.id))) notes.push("It would wait at each human approval until a person signs off.");
  return { takes: true, why, path, notes };
}

const PLAIN = /^[A-Za-z0-9_./-][A-Za-z0-9_ ./-]*$/;
const RESERVED = /^(true|false|null|yes|no|on|off|~|-?\d+(\.\d+)?)$/i;

function scalar(v: string | number | boolean | null): string {
  if (typeof v !== "string") return String(v);
  return v !== "" && PLAIN.test(v) && !RESERVED.test(v) && v === v.trim() ? v : JSON.stringify(v);
}

function yamlLines(v: JsonValue, indent: string): string[] {
  if (Array.isArray(v)) {
    return v.flatMap((item) => {
      if (item !== null && typeof item === "object" && (Array.isArray(item) ? item.length : Object.keys(item).length) > 0) {
        const inner = yamlLines(item, `${indent}  `);
        return [`${indent}- ${inner[0]!.trimStart()}`, ...inner.slice(1)];
      }
      return [`${indent}- ${item !== null && typeof item === "object" ? (Array.isArray(item) ? "[]" : "{}") : scalar(item)}`];
    });
  }
  if (v !== null && typeof v === "object") {
    return Object.entries(v as JsonObject).flatMap(([k, val]) => {
      const key = PLAIN.test(k) && !k.includes(" ") ? k : JSON.stringify(k);
      if (val !== null && typeof val === "object") {
        const empty = Array.isArray(val) ? val.length === 0 : Object.keys(val).length === 0;
        if (empty) return [`${indent}${key}: ${Array.isArray(val) ? "[]" : "{}"}`];
        return [`${indent}${key}:`, ...yamlLines(val, `${indent}  `)];
      }
      return [`${indent}${key}: ${scalar(val)}`];
    });
  }
  return [`${indent}${scalar(v)}`];
}

/** A manifest as YAML, for engineers to read. Strings that YAML would misread are quoted. */
export function toYaml(value: JsonValue): string {
  return `${yamlLines(value, "").join("\n")}\n`;
}

export { DEFAULT_DATA_SERVER, MAX_RETRY };
