/** The workflow editor's logic (P6.3), without a canvas. */
import { describe, expect, it } from "vitest";
import { graphProblems, type WorkflowGraph } from "@/library/workflow";
import {
  addNode,
  autoLayout,
  badgeOf,
  connect,
  connectionsText,
  dialLevels,
  edgeText,
  estimateText,
  findBlock,
  issuesByPlace,
  moveNode,
  newNodeId,
  paletteOf,
  placeNew,
  removeEdge,
  removeNode,
  toYaml,
  traceRun,
  updateEdge,
  updateNode,
  withPositions,
} from "./workflowEdit";

const palette = paletteOf({
  bots: [
    { name: "triage", displayName: "Triage", autonomy: "suggest", active: true },
    { name: "implementer", displayName: "Implementer", autonomy: "draft", active: false },
  ],
  integrations: [{ id: "ig1", name: "finance/reminders", kind: "gitlab", target: "acme/reminders" }],
  grants: [
    { server: "jira-mcp", tool: "jira_get_issue" },
    { server: "jira-mcp", tool: "jira_add_comment" },
    { server: "gitlab-mcp", tool: "*" },
  ],
});

function flow(): WorkflowGraph {
  return {
    nodes: [
      { id: "in", kind: "source", label: "Issues", trigger: { source: "gitlab" }, match: { label: "bug" }, position: { x: 0, y: 0 } },
      { id: "triage", kind: "bot", label: "Triage", bot: "triage", position: { x: 300, y: 0 } },
      { id: "impl", kind: "bot", label: "Implementer", bot: "implementer", position: { x: 600, y: 0 } },
      { id: "ok", kind: "person_approval", label: "Sign-off", position: { x: 900, y: 0 } },
      { id: "out", kind: "output", label: "Draft MR", target: "draft_merge_request", position: { x: 1200, y: 0 } },
    ],
    edges: [
      { from: "in", to: "triage" },
      { from: "triage", to: "impl" },
      { from: "impl", to: "ok" },
      { from: "ok", to: "out" },
    ],
  };
}

describe("the palette", () => {
  it("offers the crew's integrations, a schedule and a start by hand as sources", () => {
    const sources = palette.find((g) => g.id === "sources")!;
    expect(sources.title).toBe("Ingestion sources");
    expect(sources.blocks.map((b) => b.title)).toEqual(["finance/reminders", "Schedule", "Started by hand"]);
    expect(sources.blocks[0]!.node).toMatchObject({ kind: "source", trigger: { source: "gitlab" }, match: { project: "acme/reminders" } });
    expect(sources.blocks[0]!.sub).toBe("GitLab · acme/reminders");
  });

  it("offers the crew's bots, its connectors, and data, decision, approval and results", () => {
    const bots = palette.find((g) => g.id === "bots")!;
    expect(bots.blocks.map((b) => [b.title, b.sub])).toEqual([
      ["Triage", "Suggest"],
      ["Implementer", "Draft · not turned on"],
    ]);
    const rest = palette.find((g) => g.id === "connectors")!;
    expect(rest.title).toBe("Connectors & Data");
    expect(rest.blocks.map((b) => b.title)).toEqual([
      "gitlab-mcp",
      "jira-mcp",
      "Data query",
      "Decision",
      "Human Approval",
      "Report card",
      "Draft merge request",
      "Merge request note",
      "Jira comment",
      "Teams reply",
    ]);
    expect(findBlock(palette, "connector:jira-mcp")!.sub).toBe("Connector · 2 tools");
    expect(findBlock(palette, "connector:jira-mcp")!.node).toMatchObject({ server: "jira-mcp", tool: "jira_get_issue" });
    expect(findBlock(palette, "connector:gitlab-mcp")!.sub).toBe("Connector · all tools");
    expect(findBlock(palette, "nope")).toBeUndefined();
  });

  it("says where bots come from when the crew has none", () => {
    expect(paletteOf({ bots: [], integrations: [], grants: [] }).find((g) => g.id === "bots")!.empty).toMatch(/no bots yet/);
  });
});

describe("editing the graph", () => {
  it("adds a block with its own ID, clear of the other nodes", () => {
    const first = addNode({ nodes: [], edges: [] }, findBlock(palette, "bot:triage")!);
    expect(first.id).toBe("triage");
    expect(first.graph.nodes[0]).toMatchObject({ id: "triage", kind: "bot", bot: "triage", label: "Triage", position: { x: 40, y: 40 } });
    const second = addNode(first.graph, findBlock(palette, "bot:triage")!);
    expect(second.id).toBe("triage-2");
    const [a, b] = second.graph.nodes;
    expect(b!.position!.x).toBeGreaterThan(a!.position!.x + 200);
    const dropped = addNode(second.graph, findBlock(palette, "approval")!, { x: 10.4, y: 20.6 });
    expect(dropped.graph.nodes[2]!.position).toEqual({ x: 10, y: 21 });
    expect(newNodeId(dropped.graph, "!!!")).toBe("node");
    // The node it follows decides where it lands; a taken spot moves it down.
    const g = flow();
    expect(placeNew(g, "triage")).toEqual({ x: 572, y: 88 });
  });

  it("moves, changes and removes a node, taking its edges with it", () => {
    const g = flow();
    expect(moveNode(g, "impl", { x: 600, y: 0 })).toBe(g);
    expect(moveNode(g, "impl", { x: 610.2, y: 5 }).nodes[2]!.position).toEqual({ x: 610, y: 5 });
    const changed = updateNode(g, "in", { label: "", match: {} });
    expect(changed.nodes[0]).toEqual({ id: "in", kind: "source", trigger: { source: "gitlab" }, position: { x: 0, y: 0 } });
    const gone = removeNode(g, "impl");
    expect(gone.nodes.map((n) => n.id)).toEqual(["in", "triage", "ok", "out"]);
    expect(gone.edges).toEqual([
      { from: "in", to: "triage" },
      { from: "ok", to: "out" },
    ]);
    expect(removeEdge(g, "ok", "out").edges).toHaveLength(3);
    expect(connectionsText(g, "triage")).toBe("1 incoming · 1 outgoing");
    expect(connectionsText(g, "in")).toBe("0 incoming · 1 outgoing");
  });

  it("connects two nodes, answering a decision's edges yes then no", () => {
    let g = flow();
    g = addNode(g, findBlock(palette, "condition")!).graph;
    const yes = connect(g, "decision", "impl");
    expect(yes).toMatchObject({ ok: true });
    if (!yes.ok) return;
    expect(yes.graph.edges.at(-1)).toEqual({ from: "decision", to: "impl", when: "yes" });
    const no = connect(yes.graph, "decision", "out");
    expect(no.ok && no.graph.edges.at(-1)).toEqual({ from: "decision", to: "out", when: "no" });
    const third = no.ok && connect(no.graph, "decision", "ok");
    expect(third && third.ok && third.graph.edges.at(-1)!.when).toBe("answer 3");
  });
});

describe("a refused edge says why, in the checks' words", () => {
  const refused = (r: ReturnType<typeof connect>) => (r.ok ? "" : r.reason);

  it("refuses an edge into a source, out of an output, onto itself and twice", () => {
    const g = flow();
    expect(refused(connect(g, "triage", "in"))).toBe("Issues is where work comes in, so nothing can lead into it.");
    expect(refused(connect(g, "out", "triage"))).toMatch(/^Draft MR is where the result goes, so nothing can follow it\.$/);
    expect(refused(connect(g, "triage", "triage"))).toBe("Triage is joined to itself.");
    expect(refused(connect(g, "in", "triage"))).toBe("Issues is joined to Triage twice.");
    expect(refused(connect(g, "triage", "gone"))).toBe("Choose the two nodes to join.");
  });

  it("refuses a backward edge, explains the retry and offers one where a retry is allowed", () => {
    const g = flow();
    const back = connect(g, "ok", "impl");
    expect(back.ok).toBe(false);
    if (back.ok) return;
    expect(back.reason).toBe(
      "These steps go round in a loop: Implementer, then Sign-off, then back to Implementer. The work would never finish. To send work back for another try, make the returning edge a retry with a limit.",
    );
    expect(back.retryOffer).toEqual({ from: "ok", to: "impl" });
    const retry = connect(g, "ok", "impl", { retry: 2 });
    expect(retry.ok && retry.graph.edges.at(-1)).toEqual({ from: "ok", to: "impl", retry: 2 });
    // The refused graph is what the checks refuse, and the accepted one passes them.
    expect(retry.ok && graphProblems(retry.graph)).toEqual([]);
  });

  it("offers no retry where one would be refused too", () => {
    const g = flow();
    // Back to a node that is not a bot.
    const toApproval = connect({ ...g, edges: [...g.edges] }, "out", "ok");
    expect(toApproval.ok).toBe(false);
    const back = connect(g, "impl", "in");
    expect(!back.ok && back.retryOffer).toBeUndefined();
    const forward = connect(g, "triage", "ok", { retry: 2 });
    expect(refused(forward)).toBe("A retry sends work back to a bot to try again, and Sign-off is not a bot.");
    const notEarlier = connect(g, "triage", "impl", { retry: 2 });
    expect(refused(notEarlier)).toBe("Triage is joined to Implementer twice.");
  });

  it("refuses turning a retry edge into an ordinary one, and a retry that is not one", () => {
    const made = connect(flow(), "ok", "impl", { retry: 2 });
    if (!made.ok) throw new Error("expected the retry edge");
    const plain = updateEdge(made.graph, "ok", "impl", { retry: undefined });
    expect(!plain.ok && plain.reason).toMatch(/go round in a loop/);
    const forward = updateEdge(made.graph, "triage", "impl", { retry: 2 });
    expect(!forward.ok && forward.reason).toBe("A retry goes back to an earlier step, but Implementer does not come before Triage.");
    const more = updateEdge(made.graph, "ok", "impl", { retry: 4, label: "changes asked for" });
    expect(more.ok && more.graph.edges.at(-1)).toEqual({ from: "ok", to: "impl", retry: 4, label: "changes asked for" });
    expect(more.ok && edgeText(more.graph.edges.at(-1)!)).toBe("retry ×4 · changes asked for");
    const marked = updateEdge(made.graph, "ok", "out", { onRequest: true });
    expect(marked.ok && marked.graph.edges.find((e) => e.to === "out")).toEqual({ from: "ok", to: "out", onRequest: true });
    expect(updateEdge(made.graph, "in", "out", { label: "x" })).toMatchObject({ ok: false });
  });
});

describe("layout, badge and dial", () => {
  it("lays the graph out left to right, ignoring retry edges", () => {
    const made = connect(flow(), "ok", "impl", { retry: 2 });
    if (!made.ok) throw new Error("expected the retry edge");
    const laid = autoLayout({ nodes: made.graph.nodes.map((n) => ({ ...n, position: { x: 0, y: 0 } })), edges: made.graph.edges });
    const x = (id: string) => laid.nodes.find((n) => n.id === id)!.position!.x;
    expect(x("in")).toBeLessThan(x("triage"));
    expect(x("triage")).toBeLessThan(x("impl"));
    expect(x("impl")).toBeLessThan(x("ok"));
    expect(x("ok")).toBeLessThan(x("out"));
  });

  it("lays out a drawing saved without positions, and places the odd node that has none", () => {
    const bare = { nodes: flow().nodes.map((n) => ({ ...n, position: undefined })), edges: flow().edges };
    const laid = withPositions(bare);
    expect(new Set(laid.nodes.map((n) => n.position!.x)).size).toBe(5);
    const one = flow();
    one.nodes[4] = { ...one.nodes[4]!, position: undefined };
    expect(withPositions(one).nodes[4]!.position).toBeDefined();
  });

  it("says valid with the bot steps, or the first problem and how many more", () => {
    const g = flow();
    expect(badgeOf(g, [])).toMatchObject({ tone: "success", text: "Valid · 2 bot steps" });
    expect(badgeOf(g, [], true)).toMatchObject({ tone: "neutral", text: "Checking…" });
    expect(badgeOf({ nodes: [], edges: [] }, [])).toMatchObject({ tone: "neutral", text: "Nothing drawn yet" });
    expect(badgeOf(g, [{ severity: "warning", code: "no_history", nodeId: "impl", message: "no runs" }])).toMatchObject({ tone: "warning", text: "Valid · 2 bot steps · 1 note" });
    const bad = badgeOf(g, [
      { severity: "error", code: "bot_missing", nodeId: "impl", message: "Implementer: the crew has no bot called x" },
      { severity: "error", code: "bad_edge", from: "in", to: "triage", message: "second" },
      { severity: "warning", code: "no_history", nodeId: "impl", message: "third" },
    ]);
    expect(bad.tone).toBe("danger");
    expect(bad.text).toBe("Implementer: the crew has no bot called x. And 1 more.");
    expect(bad.problems).toHaveLength(3);
    const placed = issuesByPlace([
      { severity: "error", code: "bad_edge", from: "in", to: "triage", message: "edge" },
      { severity: "error", code: "bad_node", nodeId: "impl", message: "node" },
      { severity: "error", code: "no_bot", message: "whole" },
    ]);
    expect(placed.edges.get("in\ntriage")).toHaveLength(1);
    expect(placed.nodes.get("impl")).toHaveLength(1);
    expect(placed.whole).toHaveLength(1);
  });

  it("gives the estimate per run, and says when there is none to give", () => {
    expect(estimateText(undefined)).toBe("");
    expect(estimateText({ typicalMicros: 420_000n, maxMicros: 1_260_000n, complete: true, steps: [{}] })).toBe("About $0.42 a run · at most $1.26");
    expect(estimateText({ typicalMicros: 4_000n, maxMicros: 4_000n, complete: false, steps: [{}, {}] })).toBe(
      "About under $0.01 a run · at most under $0.01, leaving out bots with no finished runs",
    );
    expect(estimateText({ typicalMicros: 0n, maxMicros: 0n, complete: false, steps: [{}] })).toMatch(/No estimate yet/);
  });

  it("never lets a step raise a bot's level", () => {
    expect(dialLevels("draft").map((d) => [d.level, d.allowed])).toEqual([
      ["suggest", true],
      ["draft", true],
      ["ready", false],
    ]);
    expect(dialLevels("draft")[2]!.why).toBe("The bot is set to Draft, and a step cannot raise that. Change the bot on its page first.");
    expect(dialLevels("ready", "draft")[2]!.why).toMatch(/most this crew lets a bot do is Draft/);
    expect(dialLevels("").filter((d) => d.allowed).map((d) => d.level)).toEqual(["suggest"]);
  });
});

describe("a dry run", () => {
  it("takes an item its source matches and traces the steps it would pass", () => {
    const trace = traceRun(flow(), { source: "gitlab", title: "#14 Login fails", labels: ["Bug", "p2"] });
    expect(trace.takes).toBe(true);
    expect(trace.why).toBe("It comes from GitLab and matches label bug.");
    expect(trace.path).toEqual(["in", "triage", "impl", "ok", "out"]);
    expect(trace.notes).toEqual(["It would wait at each human approval until a person signs off."]);
  });

  it("says why an item is not taken", () => {
    expect(traceRun(flow(), { source: "gitlab", title: "x", labels: ["docs"] })).toMatchObject({
      takes: false,
      why: "Issues only takes work whose label is bug, and this item's is docs.",
      path: [],
    });
    expect(traceRun(flow(), { source: "jira", title: "x" }).why).toBe("Issues takes work from GitLab, and this item came from Jira.");
    expect(traceRun(flow()).why).toMatch(/^Choose an item to try/);
    expect(traceRun({ nodes: [], edges: [] }).why).toMatch(/no source yet/);
  });

  it("traces a run started by hand, leaving out steps that only run on request", () => {
    const g = flow();
    g.nodes[0] = { id: "in", kind: "source", label: "By hand", trigger: { source: "manual" } };
    g.edges[3] = { from: "ok", to: "out", onRequest: true };
    const trace = traceRun(g);
    expect(trace.takes).toBe(true);
    expect(trace.path).toEqual(["in", "triage", "impl", "ok"]);
    expect(trace.notes).toContain("Steps marked on request only run when a bot asks for them.");
    expect(traceRun(g, { source: "gitlab", title: "x" }).takes).toBe(false);
  });
});

describe("the manifest as YAML", () => {
  it("writes nested lists and maps, quoting what YAML would misread", () => {
    expect(
      toYaml({
        description: "Triage: then fix",
        nodes: [
          { id: "in", kind: "source", trigger: { source: "gitlab", events: ["issue"] }, position: { x: 0, y: 16 } },
          { id: "small", kind: "condition", question: "Is it small?" },
        ],
        edges: [{ from: "small", to: "impl", when: "yes", retry: 2, onRequest: true }],
        empty: [],
      }),
    ).toBe(
      [
        'description: "Triage: then fix"',
        "nodes:",
        "  - id: in",
        "    kind: source",
        "    trigger:",
        "      source: gitlab",
        "      events:",
        "        - issue",
        "    position:",
        "      x: 0",
        "      y: 16",
        "  - id: small",
        "    kind: condition",
        '    question: "Is it small?"',
        "edges:",
        "  - from: small",
        "    to: impl",
        '    when: "yes"',
        "    retry: 2",
        "    onRequest: true",
        "empty: []",
        "",
      ].join("\n"),
    );
  });
});
