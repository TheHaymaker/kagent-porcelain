import { afterEach, describe, expect, it } from "vitest";
import { api } from "@/api/clients";
import { setApiTransport } from "@/api/transport";
import { WorkflowIssueSeverity } from "@/gen/workbench/v1/library_pb";
import { createMockTransport } from "@/mock/transport";
import { resetMockWorld } from "@/mock/world";
import { graphOf, graphProblems, manifestOf, stepBot, type WorkflowGraph } from "./workflow";

const source = { id: "issues", kind: "source", label: "GitLab issues", trigger: { source: "gitlab" }, match: { label: "bug" } };
const triage = { id: "triage", kind: "bot", label: "Triage", bot: "triage" };
const implement = { id: "implement", kind: "bot", label: "Implementer", bot: "implementer" };
const output = { id: "mr", kind: "output", label: "Draft MR", target: "draft_merge_request" };

const bug: WorkflowGraph = {
  nodes: [source, triage, implement, output],
  edges: [
    { from: "issues", to: "triage" },
    { from: "triage", to: "implement" },
    { from: "implement", to: "mr" },
  ],
};

const messages = (g: WorkflowGraph) => graphProblems(g).map((i) => `${i.code}: ${i.message}`);

describe("workflow graph checks", () => {
  it("accepts the bug workflow, with a bounded retry back to a bot", () => {
    expect(graphProblems(bug)).toEqual([]);
    const review = { id: "review", kind: "bot", label: "MR reviewer", bot: "mr-reviewer" };
    const withRetry: WorkflowGraph = {
      nodes: [source, triage, implement, review, output],
      edges: [...bug.edges.slice(0, 2), { from: "implement", to: "review" }, { from: "review", to: "implement", retry: 2 }, { from: "review", to: "mr" }],
    };
    expect(graphProblems(withRetry)).toEqual([]);
  });

  it("refuses a loop, and says how to send work back instead", () => {
    const looped = { ...bug, edges: [...bug.edges, { from: "implement", to: "triage" }] };
    expect(messages(looped)).toEqual([
      "cycle: These steps go round in a loop: Triage, then Implementer, then back to Triage. The work would never finish. To send work back for another try, make the returning edge a retry with a limit",
    ]);
  });

  it("refuses a second entry, an edge into the source and a workflow with no bot", () => {
    expect(messages({ nodes: [source, triage, implement], edges: [{ from: "issues", to: "triage" }] })).toEqual([
      "entry: nothing leads into Implementer. A workflow starts at one source; join Implementer to the step before it",
    ]);
    expect(messages({ ...bug, edges: [...bug.edges, { from: "triage", to: "issues", retry: 1 }] })[0]).toContain("is where work comes in, so nothing can lead into it");
    expect(messages({ nodes: [source, output], edges: [{ from: "issues", to: "mr" }] })).toEqual(["no_bot: a workflow needs at least one bot to do the work"]);
  });

  it("asks a condition's edges for their answers", () => {
    const condition = { id: "big", kind: "condition", label: "Big change?", question: "More than one service?" };
    const g: WorkflowGraph = {
      nodes: [source, triage, condition, implement, output],
      edges: [
        { from: "issues", to: "triage" },
        { from: "triage", to: "big" },
        { from: "big", to: "implement", when: "no" },
        { from: "big", to: "mr" },
        { from: "implement", to: "mr" },
      ],
    };
    expect(messages(g)).toEqual(['bad_edge: say which answer to "Big change?" leads to Draft MR']);
  });

  it("finds the bot that carries out a data query: the next one, or else the one before", () => {
    const data = { id: "bookings", kind: "data_query", label: "Bookings", dataset: "clinic.bookings" };
    const analyst = { id: "analyse", kind: "bot", label: "Analyst", bot: "analyst" };
    const before: WorkflowGraph = { nodes: [source, data, analyst], edges: [{ from: "issues", to: "bookings" }, { from: "bookings", to: "analyse" }] };
    expect(stepBot(before, "bookings")?.id).toBe("analyse");
    const after: WorkflowGraph = { nodes: [source, analyst, data], edges: [{ from: "issues", to: "analyse" }, { from: "analyse", to: "bookings" }] };
    expect(stepBot(after, "bookings")?.id).toBe("analyse");
  });

  it("round-trips a manifest", () => {
    const g: WorkflowGraph = { nodes: [{ ...source, position: { x: 10, y: 20 } }, triage], edges: [{ from: "issues", to: "triage", label: "new bugs" }] };
    expect(graphOf(manifestOf("Sort bugs", g))).toEqual(g);
  });
});

describe("CheckLibraryWorkflow in mock mode", () => {
  afterEach(() => setApiTransport(undefined));

  it("checks a graph against the crew's bots and names the node at fault", async () => {
    setApiTransport(createMockTransport(resetMockWorld(0)));
    const g: WorkflowGraph = {
      nodes: [
        { id: "mrs", kind: "source", label: "Merge requests", trigger: { source: "gitlab" } },
        { id: "review", kind: "bot", label: "Review", bot: "dependency-maintainer" },
        { id: "docs", kind: "bot", label: "Docs", bot: "nobody" },
      ],
      edges: [
        { from: "mrs", to: "review" },
        { from: "review", to: "docs" },
      ],
    };
    const res = await api.library.checkLibraryWorkflow({ crewId: "crew_finance", manifest: manifestOf("Review merge requests", g) });
    expect(res.valid).toBe(false);
    const errors = res.issues.filter((i) => i.severity === WorkflowIssueSeverity.ERROR);
    expect(errors.map((i) => `${i.nodeId}: ${i.code}`)).toEqual(["docs: bot_missing"]);
    expect(errors[0]!.message).toContain('the crew has no bot called "nobody"');
    expect(graphOf(res.graph).nodes.map((n) => n.id)).toEqual(["mrs", "review", "docs"]);

    g.nodes.pop();
    g.edges.pop();
    const ok = await api.library.checkLibraryWorkflow({ crewId: "crew_finance", manifest: manifestOf("Review merge requests", g) });
    expect(ok.valid).toBe(true);
    expect(ok.estimate?.steps.map((s) => s.bot)).toEqual(["dependency-maintainer"]);
  });

  it("reads the linear form as a chain", async () => {
    setApiTransport(createMockTransport(resetMockWorld(0)));
    const res = await api.library.checkLibraryWorkflow({
      crewId: "crew_finance",
      manifest: {
        description: "Classify failed pipelines",
        bot: "ci-watcher",
        agent: "crew-payments/ci-watcher",
        trigger: { source: "gitlab" },
        steps: [{ name: "read", instruction: "Read the log" }],
        verification: { kind: "none" },
        writeBack: { target: "merge_request_note" },
      },
    });
    expect(res.linear).toBe(true);
    expect(graphOf(res.graph).nodes.map((n) => `${n.id}:${n.kind}`)).toEqual(["trigger:source", "step-1:bot", "write-back:output"]);
  });
});
