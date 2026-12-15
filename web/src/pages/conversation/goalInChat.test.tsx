import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, screen, waitFor, within } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { api } from "@/api/clients";
import { ApprovalState } from "@/gen/workbench/v1/approvals_pb";
import { DeliverableKind, GoalSchema, GoalStatus, TaskStatus, WorkTaskSchema } from "@/gen/workbench/v1/work_pb";
import type { World } from "@/mock/world";
import { renderMockPage, useMockWorld } from "@/test/render";
import { ConversationPage } from "./ConversationPage";

// The chat itself is quiet here: the page is drawn from the stored surfaces and the board.
vi.mock("@/api/chat/a2aChatClient", async (original) => ({
  ...(await original<typeof import("@/api/chat/a2aChatClient")>()),
  chatClient: () => ({
    history: async () => ({ messages: [], turns: [] }),
    send: async function* () {},
    follow: async function* () {},
    cancel: async () => {},
  }),
}));

// Not a React hook, whatever its name says.
const mockWorld = useMockWorld;
const CATALOG = "https://workbench.dev/catalogs/workbench/v1/catalog.json";
const GOAL = "goal_gaps";

/** The design's goal: a connector done, a page being checked, a report waiting on a person. */
function plan(world: World) {
  world.ops.goals.push(create(GoalSchema, { id: GOAL, title: "Fill tomorrow's schedule gaps", status: GoalStatus.OPEN, crewId: "crew_finance" }));
  const task = (init: object) => create(WorkTaskSchema, { goalId: GOAL, status: TaskStatus.PENDING, ...init });
  world.ops.tasks.push(
    task({ id: "con", title: "Booking system, read-only", position: 1, deliverable: DeliverableKind.CONNECTOR, status: TaskStatus.DONE, sessionId: "s-con", verification: { checks: [{ passed: true }, { passed: true }] } }),
    task({ id: "app", title: "Tomorrow's gaps page", position: 2, deliverable: DeliverableKind.APP, status: TaskStatus.AWAITING_VERIFICATION, sessionId: "s-app", dependsOn: ["con"] }),
    task({ id: "try", title: "Try the page", position: 3, verifiesTaskId: "app", status: TaskStatus.RUNNING, sessionId: "s-try", assignee: "workbench/workbench-verifier" }),
    task({ id: "rep", title: "No-shows by office", position: 4, deliverable: DeliverableKind.REPORT, status: TaskStatus.RUNNING, sessionId: "s-rep", dependsOn: ["con"], assignee: "workbench/analyst" }),
  );
  // The report's session waits on a person.
  const like = [...world.approvals.values()][0]!;
  world.approvals.set("apr_report", { ...like, id: "apr_report", sessionId: "s-rep", state: ApprovalState.PENDING });
}

async function open(component: object | undefined, prepare: (world: World) => void = plan) {
  const world = mockWorld();
  prepare(world);
  const { session } = await api.sessions.createSession({ agent: { namespace: "workbench", name: "builder" }, requestId: "r1", name: "A page for tomorrow's gaps" });
  if (component) {
    world.storeSurface(session!.id, "task-1", [
      { createSurface: { surfaceId: "goal-surface", catalogId: CATALOG } },
      { updateComponents: { surfaceId: "goal-surface", components: [{ id: "root", ...component }] } },
    ]);
  }
  renderMockPage(<ConversationPage />, `/c/${session!.id}`, "/c/:sessionId");
}

beforeEach(() => {
  window.matchMedia = ((query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
});
afterEach(cleanup);

describe("a goal in chat", () => {
  it("heads the conversation with the goal, its progress and the way to the Board", async () => {
    await open({ component: "BoardCard", goalId: GOAL, title: "agent title" });
    expect(await screen.findByRole("heading", { level: 1, name: "Fill tomorrow's schedule gaps" })).toBeInTheDocument();
    const crumbs = screen.getByRole("navigation", { name: "Breadcrumb" });
    expect(within(crumbs).getByRole("link", { name: "Board" })).toHaveAttribute("href", "/board");
    expect(within(crumbs).getByText("Fill tomorrow's schedule gaps")).toHaveAttribute("aria-current", "page");
    expect(screen.getByText("In progress · 1 of 3 done")).toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: "Open on the Board" })[0]).toHaveAttribute("href", `/board?goal=${GOAL}`);
  });

  it("shows this goal's board above the chat: a lane per deliverable with its state, checks and what it waits for", async () => {
    await open({ component: "GoalCard", goalId: GOAL, title: "agent title" });
    const board = await screen.findByRole("region", { name: "This goal's board" });
    expect(within(board).getByText("What this goal makes. A part counts as done only after a separate check passes, such as tests or a reviewer.")).toBeInTheDocument();
    expect(within(board).getByRole("link", { name: "See all goals" })).toHaveAttribute("href", "/board?crew=crew_finance");
    const lanes = within(within(board).getByRole("list", { name: "Deliverables" })).getAllByRole("listitem");
    // What a lane waits for arrives a moment after the board does.
    await waitFor(() => expect(lanes[2]).toHaveTextContent(/Waiting for .+ to approve a step\./));
    expect(lanes.map((l) => l.getAttribute("aria-label"))).toEqual([
      "Connector: Booking system, read-only, Done",
      "App: Tomorrow's gaps page, Checking",
      "Report: No-shows by office, Waiting",
    ]);
    expect(within(lanes[0]!).getByText("2/2 checks passed")).toBeInTheDocument();
    expect(within(lanes[1]!).getByText("workbench-verifier is checking it.")).toBeInTheDocument();
    expect(within(lanes[1]!).getByText("No checks yet")).toBeInTheDocument();
    expect(within(lanes[2]!).getByRole("link", { name: "See the approval" })).toHaveAttribute("href", "/approvals/apr_report");
    // A check task is part of its deliverable's lane, not a lane of its own.
    expect(within(board).queryByText("Try the page")).toBeNull();
  });

  it("follows the board as it changes", async () => {
    let world!: World;
    await open({ component: "BoardCard", goalId: GOAL, title: "x" }, (w) => {
      world = w;
      plan(w);
    });
    expect(await screen.findByText("In progress · 1 of 3 done")).toBeInTheDocument();
    world.ops.tasks.filter((t) => t.id === "app" || t.id === "try").forEach((t) => (t.status = TaskStatus.DONE));
    world.ops.changed();
    expect(await screen.findByText("In progress · 2 of 3 done")).toBeInTheDocument();
    expect(screen.getByRole("listitem", { name: "App: Tomorrow's gaps page, Done" })).toBeInTheDocument();
  });

  it("says how many steps are done for a goal with no deliverables", async () => {
    await open({ component: "BoardCard", goalId: "goal_invoice_summary", title: "x" }, () => {});
    const board = await screen.findByRole("region", { name: "This goal's board" });
    await waitFor(() => expect(board).toHaveTextContent(/\d+ of \d+ steps done\./));
    expect(within(board).queryByRole("list", { name: "Deliverables" })).toBeNull();
  });

  it("leaves a conversation with no goal as it was", async () => {
    await open(undefined);
    expect(await screen.findByRole("heading", { level: 1, name: "A page for tomorrow's gaps" })).toBeInTheDocument();
    expect(within(screen.getByRole("navigation", { name: "Breadcrumb" })).getByRole("link", { name: "Home" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "This goal's board" })).toBeNull();
    expect(screen.queryByRole("link", { name: "Open on the Board" })).toBeNull();
  });
});
