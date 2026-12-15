/** Goal dependency graph (P6.6): the pure logic, the drawing and the page. */
import { afterEach, describe, expect, it } from "vitest";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { MemoryRouter, Route, Routes } from "react-router";
import { setApiTransport } from "@/api/transport";
import { FleetGraphService, GetGoalGraphResponseSchema, GoalNodeKind, GoalNodeState } from "@/gen/workbench/v1/graph_pb";
import { DeliverableKind } from "@/gen/workbench/v1/work_pb";
import { GoalDependenciesPage } from "@/pages/GoalDependenciesPage";
import { WorkPage } from "@/pages/WorkPage";
import { renderMockPage, useMockWorld } from "@/test/render";
import { edgePaths } from "@/ui/graph/GoalDependencyGraph";
import { edgeOnTrace, kindLabel, nodeAriaLabel, nodeLink, onTrace, tiers, trace, TRACE_HINT, traceStatus, walk } from "./dependencies";

afterEach(() => setApiTransport(undefined));

// A goal with two deliverables and a gate: the report waits for the app
// and is signed off by a person. Behind them, a data source, a connector
// the Analyst may use and the package it runs from.
function goalGraph(): MessageInitShape<typeof GetGoalGraphResponseSchema> {
  return {
    goal: { id: "g1", title: "Fill tomorrow's gaps", crewId: "c1" },
    crewName: "Clinic",
    nodes: [
      { id: "deliverable:app", kind: GoalNodeKind.DELIVERABLE, deliverable: DeliverableKind.APP, label: "Tomorrow's gaps", status: "Checking", state: GoalNodeState.CHECKING, detail: "builder, checked by the Verifier", sessionId: "s-app", refId: "app" },
      { id: "deliverable:report", kind: GoalNodeKind.DELIVERABLE, deliverable: DeliverableKind.REPORT, label: "No-shows by office", status: "Waiting", state: GoalNodeState.WAITING, detail: "Analyst, signed off by Dana" },
      { id: "gate:signoff:report", kind: GoalNodeKind.GATE, label: "Sign-off: No-shows by office", status: "After the work is reported", state: GoalNodeState.WAITING },
      { id: "gate:approval:app:production_deploy", kind: GoalNodeKind.GATE, label: "Approval: production deploy", status: "Waiting for Dana", state: GoalNodeState.WAITING_FOR_PERSON, blocked: true, refId: "apr_1", sessionId: "s-app" },
      { id: "data:appointments_v2", kind: GoalNodeKind.DATA_SOURCE, label: "appointments_v2", status: "Approved" },
      { id: "tool:bigquery-mcp", kind: GoalNodeKind.CONNECTOR, label: "bigquery-mcp", detail: "May be used by No-shows by office" },
      { id: "package:lib1", kind: GoalNodeKind.PACKAGE, label: "bigquery-mcp package", detail: "1.2.0 → 1.4.0", status: "In a merge request", url: "https://gitlab.example/mr/24" },
    ],
    edges: [
      { id: "e-app-report", from: "deliverable:app", to: "deliverable:report" },
      { id: "e-report-gate", from: "deliverable:report", to: "gate:signoff:report" },
      { id: "e-app-deploy", from: "deliverable:app", to: "gate:approval:app:production_deploy", blocked: true },
      { id: "e-data-app", from: "data:appointments_v2", to: "deliverable:app" },
      { id: "e-tool-report", from: "tool:bigquery-mcp", to: "deliverable:report", optional: true, label: "Analyst" },
      { id: "e-pkg-tool", from: "package:lib1", to: "tool:bigquery-mcp" },
    ],
    maintainer: {
      botId: "bot_dm",
      name: "Dependency maintainer",
      schedule: "weekly",
      cron: "17 6 * * 1",
      timeZone: "Europe/London",
      nextRun: timestampFromDate(new Date(Date.now() + 3 * 24 * 3600 * 1000)),
      autonomy: "suggest",
      status: "active",
      goal: "Keep live apps on supported, patched dependencies.",
      lastRun: { startedAt: timestampFromDate(new Date(Date.now() - 3600 * 1000)), outcome: "succeeded", summary: "2 apps reported", sessionId: "s-weekly" },
    },
  };
}

function renderPage(graph: MessageInitShape<typeof GetGoalGraphResponseSchema> | ConnectError) {
  const asked: string[] = [];
  setApiTransport(
    createRouterTransport((router) =>
      router.service(FleetGraphService, {
        async getGoalGraph(request) {
          asked.push(request.goalId);
          if (graph instanceof ConnectError) throw graph;
          return graph;
        },
      }),
    ),
  );
  render(
    <MemoryRouter initialEntries={["/board/goals/g1/dependencies"]}>
      <Routes>
        <Route path="/board/goals/:goalId/dependencies" element={<GoalDependenciesPage />} />
        <Route path="/approvals/:approvalId" element={<p>Approval page</p>} />
        <Route path="/board" element={<p>Board page</p>} />
      </Routes>
    </MemoryRouter>,
  );
  return asked;
}

const step = (name: RegExp) => screen.findByRole("button", { name });
const classes = (id: string) => [...(document.querySelector(`[data-edge="${id}"]`)?.classList ?? [])];
const dimmed = () => [...document.querySelectorAll(".dep-node-dim")].map((el) => el.getAttribute("data-node"));

describe("goal dependency logic", () => {
  const g = create(GetGoalGraphResponseSchema, goalGraph());

  it("puts each step in its column", () => {
    expect(tiers(g.nodes, g.edges).map((col) => col.map((n) => n.label))).toEqual([
      ["appointments_v2", "bigquery-mcp package"],
      ["bigquery-mcp"],
      ["Tomorrow's gaps", "No-shows by office"],
      ["Sign-off: No-shows by office", "Approval: production deploy"],
    ]);
  });

  it("moves a connector the goal delivers beside the connectors once a deliverable waits for it", () => {
    const made = create(GetGoalGraphResponseSchema, {
      nodes: [
        { id: "d:c", kind: GoalNodeKind.DELIVERABLE, deliverable: DeliverableKind.CONNECTOR, label: "Booking system" },
        { id: "d:a", kind: GoalNodeKind.DELIVERABLE, deliverable: DeliverableKind.APP, label: "App" },
      ],
      edges: [{ id: "e", from: "d:c", to: "d:a" }],
    });
    expect(tiers(made.nodes, made.edges).map((col) => col.map((n) => n.label))).toEqual([[], ["Booking system"], ["App"], []]);
    expect(tiers(made.nodes, []).map((col) => col.length)).toEqual([0, 0, 2, 0]);
    expect(kindLabel(made.nodes[0]!)).toBe("Connector");
  });

  it("walks what a step needs and what it unblocks, and does not loop", () => {
    expect([...walk("deliverable:report", "up", g.edges)].sort()).toEqual(["data:appointments_v2", "deliverable:app", "package:lib1", "tool:bigquery-mcp"]);
    expect([...walk("deliverable:app", "down", g.edges)].sort()).toEqual(["deliverable:report", "gate:approval:app:production_deploy", "gate:signoff:report"]);
    const loop = create(GetGoalGraphResponseSchema, { edges: [{ id: "1", from: "a", to: "b" }, { id: "2", from: "b", to: "a" }] });
    expect([...walk("a", "down", loop.edges)]).toEqual(["b"]);
  });

  it("says which steps and edges are on a trace", () => {
    const t = trace("deliverable:report", g.edges);
    expect(onTrace(t, "gate:signoff:report")).toBe(true);
    expect(onTrace(t, "gate:approval:app:production_deploy")).toBe(false);
    expect(onTrace(undefined, "anything")).toBe(true);
    expect(g.edges.filter((e) => edgeOnTrace(t, e)).map((e) => e.id)).toEqual(["e-app-report", "e-report-gate", "e-data-app", "e-tool-report", "e-pkg-tool"]);
    expect(traceStatus(t, g.nodes, false)).toBe("Tracing No-shows by office: needs 4 steps, unblocks 1 step.");
    expect(traceStatus(t, g.nodes, true)).toMatch(/Press Escape to clear\.$/);
    expect(traceStatus(undefined, g.nodes, false)).toBe(TRACE_HINT);
  });

  it("names a step for a screen reader with what it needs and unblocks", () => {
    const label = (id: string) => nodeAriaLabel(g.nodes.find((n) => n.id === id)!, g.nodes, g.edges);
    expect(label("deliverable:report")).toBe(
      "Report: No-shows by office. Waiting. Needs Tomorrow's gaps and bigquery-mcp (optional). Unblocks Sign-off: No-shows by office.",
    );
    expect(label("gate:approval:app:production_deploy")).toBe(
      "Sign-off: Approval: production deploy. Waiting for Dana, Blocked. Needs Tomorrow's gaps (holding it up). Unblocks nothing.",
    );
    expect(label("tool:bigquery-mcp")).toBe("Connector: bigquery-mcp. Needs bigquery-mcp package. Unblocks No-shows by office (optional).");
  });

  it("links a step to where it opens, and only to https", () => {
    const link = (id: string) => nodeLink(g.nodes.find((n) => n.id === id)!);
    expect(link("gate:approval:app:production_deploy")).toEqual({ label: "Open the approval", to: "/approvals/apr_1" });
    expect(link("deliverable:app")).toEqual({ label: "Open its session", to: "/c/s-app" });
    expect(link("package:lib1")).toEqual({ label: "Open the merge request", to: "https://gitlab.example/mr/24", external: true });
    expect(link("tool:bigquery-mcp")).toBeUndefined();
    expect(nodeLink(create(GetGoalGraphResponseSchema, { nodes: [{ kind: GoalNodeKind.PACKAGE, url: "javascript:alert(1)" }] }).nodes[0]!)).toBeUndefined();
  });

  it("draws an edge left to right, round a step it skips, and down when stacked", () => {
    const box = (left: number, top: number) => ({ left, right: left + 100, top, bottom: top + 40, cx: left + 50, cy: top + 20 });
    const edges = create(GetGoalGraphResponseSchema, { edges: [{ id: "ab", from: "a", to: "b" }, { id: "ac", from: "a", to: "c" }] }).edges;
    const across = edgePaths(edges, { a: box(0, 0), b: box(200, 0), c: box(400, 0) });
    expect(across.ab).toBe("M100,20 C149.5,20 149.5,20 199,20");
    // b sits between a and c, so the edge bends under it.
    expect(across.ac).toContain("250,54");
    const stacked = edgePaths(edges, { a: box(0, 0), b: box(0, 100), c: box(0, 200) });
    expect(stacked.ab).toBe("M50,40 L50,99");
    expect(stacked.ac).toMatch(/^M100,20 C114,20 114,220 101,220$/);
  });
});

describe("GoalDependenciesPage", () => {
  it("draws a goal with two deliverables and a gate, with its trail, columns, legend and maintainer", async () => {
    const asked = renderPage(goalGraph());
    expect(await screen.findByRole("heading", { name: "What blocks what" })).toBeInTheDocument();
    expect(asked).toEqual(["g1"]);

    const trail = screen.getByRole("navigation", { name: "Breadcrumb" });
    expect(within(trail).getByRole("link", { name: "Board (Clinic)" })).toHaveAttribute("href", "/board?crew=c1");
    expect(within(trail).getByRole("link", { name: "Fill tomorrow's gaps" })).toHaveAttribute("href", "/board?goal=g1");
    expect(within(trail).getByText("What this goal needs")).toHaveAttribute("aria-current", "page");
    expect(screen.getByRole("heading", { level: 1, name: "What this goal needs" })).toBeInTheDocument();

    for (const title of ["Data and packages", "Connectors", "What you get", "Sign-offs"]) expect(screen.getByText(title)).toBeInTheDocument();
    const graph = screen.getByRole("group", { name: "What blocks what" });
    expect(within(graph).getAllByRole("button")).toHaveLength(7);
    expect(await step(/^App: Tomorrow's gaps\. Checking\./)).toHaveAttribute("aria-pressed", "false");
    expect(await step(/^Report: No-shows by office/)).toBeInTheDocument();
    // A blocked step says so in words, not only in colour.
    const gate = await step(/^Sign-off: Approval: production deploy\. Waiting for Dana, Blocked\./);
    expect(gate).toHaveClass("dep-node-blocked");
    expect(within(gate).getByText("Waiting for Dana")).toBeInTheDocument();

    // One arrow per edge: optional ones dashed, the one holding up a blocked step in the warning colour.
    expect(document.querySelectorAll("path[data-edge]")).toHaveLength(6);
    expect(classes("e-tool-report")).toContain("dep-edge-optional");
    expect(classes("e-app-deploy")).toContain("dep-edge-blocked");
    expect(classes("e-app-report")).toEqual(["dep-edge", "dep-edge-default"]);
    expect(document.querySelector('[data-edge="e-app-report"]')?.getAttribute("marker-end")).toMatch(/^url\(#.*arrow-default\)$/);

    const legend = screen.getByRole("list", { name: "Legend" });
    for (const text of ["Needed by (arrow points to what it unblocks)", "Optional (a bot may use it)", "Holding up a blocked step", "Path you are tracing"]) {
      expect(within(legend).getByText(text)).toBeInTheDocument();
    }
    expect(screen.getByText(TRACE_HINT)).toBeInTheDocument();

    expect(screen.getByRole("heading", { name: "Dependency maintainer · weekly run" })).toBeInTheDocument();
    expect(screen.getByText(/^Next run · /)).toBeInTheDocument();
    expect(screen.getByText("Keep live apps on supported, patched dependencies.")).toBeInTheDocument();
    expect(screen.getByText(/Report only: it opens no branch and no merge request\./)).toBeInTheDocument();
    expect(screen.getByText(/2 apps reported/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open the run" })).toHaveAttribute("href", "/c/s-weekly");
    expect(screen.getByRole("link", { name: "Open the bot" })).toHaveAttribute("href", "/bots/bot_dm");
    // The maintainer works for the crew, not this goal, and says so.
    expect(screen.getByText(/It keeps packages up to date for the whole crew, not only this goal\./)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "See Clinic" })).toHaveAttribute("href", "/crews/c1");
  });

  it("highlights a step's upstream and downstream on hover", async () => {
    renderPage(goalGraph());
    const report = await step(/^Report: No-shows by office/);
    fireEvent.mouseEnter(report);
    expect(screen.getByText("Tracing No-shows by office: needs 4 steps, unblocks 1 step.")).toBeInTheDocument();
    // Only the deploy approval is off the report's path.
    expect(dimmed()).toEqual(["gate:approval:app:production_deploy"]);
    expect(classes("e-app-report")).toEqual(expect.arrayContaining(["dep-edge-active", "dep-edge-traced"]));
    expect(classes("e-report-gate")).toContain("dep-edge-active");
    expect(classes("e-app-deploy")).toEqual(expect.arrayContaining(["dep-edge-blocked", "dep-edge-dim"]));
    fireEvent.mouseLeave(report);
    expect(dimmed()).toEqual([]);
    expect(screen.getByText(TRACE_HINT)).toBeInTheDocument();
    expect(classes("e-app-report")).toEqual(["dep-edge", "dep-edge-default"]);
  });

  it("traces on keyboard focus, keeps the path when selected and clears it with Escape", async () => {
    renderPage(goalGraph());
    const gate = await step(/^Sign-off: Approval: production deploy/);
    // Every step is a button, so Tab reaches it.
    expect(gate.tagName).toBe("BUTTON");
    act(() => gate.focus());
    expect(gate).toHaveFocus();
    expect(screen.getByText("Tracing Approval: production deploy: needs 2 steps, unblocks 0 steps.")).toBeInTheDocument();
    expect(dimmed().sort()).toEqual(["deliverable:report", "gate:signoff:report", "package:lib1", "tool:bigquery-mcp"]);
    // An edge that holds up a blocked step keeps the warning colour on the path, and is thicker.
    expect(classes("e-app-deploy")).toEqual(expect.arrayContaining(["dep-edge-blocked", "dep-edge-traced"]));
    expect(classes("e-data-app")).toContain("dep-edge-active");

    fireEvent.click(gate);
    expect(gate).toHaveAttribute("aria-pressed", "true");
    fireEvent.blur(gate);
    expect(screen.getByText(/^Tracing Approval: production deploy: .* Press Escape to clear\.$/)).toBeInTheDocument();
    expect(dimmed()).toHaveLength(4);
    const selected = screen.getByTestId("dep-selected");
    expect(selected).toHaveTextContent("Sign-off: Approval: production deploy · Waiting for Dana");
    expect(within(selected).getByRole("link", { name: "Open the approval" })).toHaveAttribute("href", "/approvals/apr_1");

    // Focusing another step traces that one; leaving it returns to the selected one.
    const app = await step(/^App: Tomorrow's gaps/);
    fireEvent.focus(app);
    expect(screen.getByText(/^Tracing Tomorrow's gaps: needs 1 step, unblocks 3 steps/)).toBeInTheDocument();
    fireEvent.blur(app);
    expect(screen.getByText(/^Tracing Approval: production deploy/)).toBeInTheDocument();

    fireEvent.keyDown(gate, { key: "Escape" });
    expect(gate).toHaveAttribute("aria-pressed", "false");
    expect(dimmed()).toEqual([]);
    expect(screen.queryByTestId("dep-selected")).not.toBeInTheDocument();
    expect(screen.getByText(TRACE_HINT)).toBeInTheDocument();
  });

  it("says so when the goal has no deliverables, and shows no maintainer when there is none", async () => {
    renderPage({ goal: { id: "g1", title: "Tidy up" } });
    expect(await screen.findByText("This goal has no deliverables yet")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open the goal's board" })).toHaveAttribute("href", "/board?goal=g1");
    expect(screen.queryByRole("group", { name: "What blocks what" })).not.toBeInTheDocument();
    expect(screen.queryByText(/Dependency maintainer/)).not.toBeInTheDocument();
    expect(within(screen.getByRole("navigation", { name: "Breadcrumb" })).getByRole("link", { name: "Board" })).toHaveAttribute("href", "/board");
  });

  it("says a column is empty rather than leaving a gap, and what a crew's goal lacks", async () => {
    const g = goalGraph();
    renderPage({ goal: g.goal, crewName: "Clinic", nodes: g.nodes?.slice(0, 2), edges: g.edges?.slice(0, 1) });
    expect(await screen.findByText("No data source or package is recorded for this goal.")).toBeInTheDocument();
    expect(screen.getByText("No connector is recorded for this goal.")).toBeInTheDocument();
    expect(screen.getByText("Nobody has to sign off or approve anything yet.")).toBeInTheDocument();
    expect(screen.queryByText(/Dependency maintainer/)).not.toBeInTheDocument();
  });

  it("shows why the graph did not load", async () => {
    renderPage(new ConnectError("not found", Code.NotFound));
    expect(await screen.findByText("The graph didn't load")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Try again" })).toBeInTheDocument();
  });

  it("answers in mock mode, where the sample goals name no deliverables", async () => {
    useMockWorld();
    renderMockPage(<GoalDependenciesPage />, "/board/goals/goal_invoice_summary/dependencies", "/board/goals/:goalId/dependencies");
    expect(await screen.findByText("This goal has no deliverables yet")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Weekly overdue summary for invoice-reminders" })).toBeInTheDocument();
  });

  it("is linked from the goal's own board", async () => {
    useMockWorld();
    renderMockPage(<WorkPage />, "/board?goal=goal_invoice_summary", "/board");
    expect(await screen.findByRole("link", { name: "What this goal needs" })).toHaveAttribute("href", "/board/goals/goal_invoice_summary/dependencies");
  });
});
