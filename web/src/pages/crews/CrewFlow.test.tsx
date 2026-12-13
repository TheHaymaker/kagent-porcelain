/** Routing and control flow (P5.11): an empty, a one-crew and a many-crew graph. */
import { afterEach, describe, expect, it } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { createRouterTransport } from "@connectrpc/connect";
import { MemoryRouter, Route, Routes } from "react-router";
import { setApiTransport } from "@/api/transport";
import {
  FleetEdgeKind,
  FleetGraphService,
  FleetNodeKind,
  GetFleetGraphResponseSchema,
  type GetFleetGraphResponse,
} from "@/gen/workbench/v1/graph_pb";
import { countsLabel, layoutFleet, nodeHref, toolsLabel } from "@/ui/graph/layout";
import { CrewFlow } from "./CrewFlow";

afterEach(() => setApiTransport(undefined));

const counts = (routed: number, waiting: number, failed: number) => ({ routed, waiting, failed });

function oneCrew(): MessageInitShape<typeof GetFleetGraphResponseSchema> {
  return {
    windowDays: 7,
    nodes: [
      { id: "crew:c1", kind: FleetNodeKind.CREW, label: "Apps", crewId: "c1", refId: "c1" },
      { id: "source:ig1", kind: FleetNodeKind.SOURCE, label: "workbench-sample", crewId: "c1", refId: "ig1", detail: "gitlab g/s", counts: counts(3, 1, 1) },
      { id: "bot:c1/triage", kind: FleetNodeKind.BOT, label: "Triage", crewId: "c1", refId: "b-triage", autonomy: "suggest", model: "gemini", status: "active" },
      { id: "bot:c1/implementer", kind: FleetNodeKind.BOT, label: "Implementer", crewId: "c1", refId: "b-impl", autonomy: "draft", model: "claude", status: "active" },
      { id: "output:c1/merge_requests", kind: FleetNodeKind.OUTPUT, label: "Draft merge requests", crewId: "c1", refId: "merge_requests" },
    ],
    edges: [
      { id: "r1", kind: FleetEdgeKind.ROUTE, from: "source:ig1", to: "bot:c1/triage", label: "default bot", counts: counts(3, 1, 1) },
      { id: "h1", kind: FleetEdgeKind.HANDOFF, from: "bot:c1/triage", to: "bot:c1/implementer", label: "handed on", counts: counts(2, 0, 0) },
      { id: "w1", kind: FleetEdgeKind.WRITE_BACK, from: "bot:c1/implementer", to: "output:c1/merge_requests", counts: counts(0, 0, 0) },
    ],
  };
}

function manyCrews(): GetFleetGraphResponse {
  const g = create(GetFleetGraphResponseSchema, oneCrew());
  const more = create(GetFleetGraphResponseSchema, {
    nodes: [
      { id: "crew:c2", kind: FleetNodeKind.CREW, label: "HR", crewId: "c2", refId: "c2" },
      { id: "bot:c2/helper", kind: FleetNodeKind.BOT, label: "Helper", crewId: "c2", refId: "b-help", autonomy: "suggest" },
      { id: "tool:bigquery", kind: FleetNodeKind.TOOL_SERVER, label: "bigquery", refId: "bigquery" },
    ],
    edges: [{ id: "t1", kind: FleetEdgeKind.TOOL_GRANT, from: "crew:c2", to: "tool:bigquery", label: "all tools" }],
  });
  g.nodes.push(...more.nodes);
  g.edges.push(...more.edges);
  return g;
}

function renderFlow(graph: MessageInitShape<typeof GetFleetGraphResponseSchema>) {
  const asked: string[] = [];
  setApiTransport(
    createRouterTransport((router) =>
      router.service(FleetGraphService, {
        async getFleetGraph(request) {
          asked.push(request.crewId);
          return graph;
        },
      }),
    ),
  );
  render(
    <MemoryRouter initialEntries={["/crews/c1"]}>
      <Routes>
        <Route path="/crews/:crewId" element={<CrewFlow crewId="c1" />} />
        <Route path="/bots/:botId" element={<p>Bot page</p>} />
        <Route path="/integrations/:id" element={<p>Integration page</p>} />
      </Routes>
    </MemoryRouter>,
  );
  return asked;
}

describe("layoutFleet", () => {
  it("lays out nothing for an empty graph", () => {
    expect(layoutFleet(undefined)).toEqual({ nodes: [], edges: [], crews: 0 });
    expect(layoutFleet(create(GetFleetGraphResponseSchema, {})).nodes).toHaveLength(0);
  });

  it("lays one crew out left to right, without its crew box or crew names", () => {
    const laid = layoutFleet(create(GetFleetGraphResponseSchema, oneCrew()));
    expect(laid.crews).toBe(1);
    expect(laid.nodes.map((n) => n.id)).not.toContain("crew:c1");
    const x = (id: string) => laid.nodes.find((n) => n.id === id)!.position.x;
    expect(x("source:ig1")).toBeLessThan(x("bot:c1/triage"));
    expect(x("bot:c1/triage")).toBeLessThan(x("bot:c1/implementer"));
    expect(x("bot:c1/implementer")).toBeLessThan(x("output:c1/merge_requests"));
    expect(laid.nodes.every((n) => n.data.crewName === undefined)).toBe(true);
    const route = laid.edges.find((e) => e.id === "r1")!;
    expect(route.label).toBe("default bot · 3 routed · 1 waiting · 1 failed");
    expect(route.animated).toBe(true);
    expect(laid.edges.find((e) => e.id === "h1")!.label).toBe("2 handed on");
    expect(laid.edges.find((e) => e.id === "w1")!.label).toBeUndefined();
  });

  it("names each node's crew when several crews show, and keeps a crew with grants", () => {
    const laid = layoutFleet(manyCrews(), new Set(["source:ig1", "bot:c1/triage"]));
    expect(laid.crews).toBe(2);
    expect(laid.nodes.find((n) => n.id === "bot:c2/helper")!.data.crewName).toBe("HR");
    expect(laid.nodes.find((n) => n.id === "crew:c2")).toBeDefined();
    expect(laid.nodes.find((n) => n.id === "crew:c1")).toBeUndefined();
    expect(laid.nodes.find((n) => n.id === "source:ig1")!.data.highlighted).toBe(true);
    expect(laid.edges.find((e) => e.id === "r1")!.highlighted).toBe(true);
    expect(laid.edges.find((e) => e.id === "h1")!.highlighted).toBe(false);
  });

  it("links sources, bots and crews to their pages", () => {
    const g = manyCrews();
    const href = (id: string) => nodeHref(g.nodes.find((n) => n.id === id)!);
    expect(href("bot:c1/triage")).toBe("/bots/b-triage");
    expect(href("source:ig1")).toBe("/integrations/ig1");
    expect(href("crew:c2")).toBe("/crews/c2");
    expect(href("tool:bigquery")).toBeUndefined();
    expect(countsLabel(undefined)).toBe("");
    expect(toolsLabel("gitlab_get_file, gitlab_create_branch, gitlab_comment")).toBe("3 tools");
    expect(toolsLabel("gitlab_get_file")).toBe("gitlab_get_file");
  });
});

describe("crew control flow", () => {
  it("says what makes work flow when the crew has none", async () => {
    const asked = renderFlow({ windowDays: 7, nodes: [{ id: "crew:c1", kind: FleetNodeKind.CREW, label: "Apps", crewId: "c1", refId: "c1" }] });
    expect(await screen.findByText("No work flows to this crew yet")).toBeInTheDocument();
    expect(asked).toEqual(["c1"]);
  });

  it("draws the crew's flow with counts, and a bot opens its page", async () => {
    renderFlow(oneCrew());
    expect(await screen.findByRole("figure", { name: "The crew's routing and control flow" })).toBeInTheDocument();
    expect(await screen.findByText("workbench-sample")).toBeInTheDocument();
    expect(screen.getAllByText("3 routed · 1 waiting · 1 failed").length).toBeGreaterThan(0);
    expect(screen.getByText("draft · claude")).toBeInTheDocument();
    fireEvent.click(screen.getByText("Implementer"));
    expect(await screen.findByText("Bot page")).toBeInTheDocument();
  });

  it("draws many crews' bots with their crew's name", async () => {
    renderFlow(manyCrews());
    expect(await screen.findByText("Bot · HR")).toBeInTheDocument();
    expect(screen.getAllByText("Bot · Apps")).toHaveLength(2);
  });
});
