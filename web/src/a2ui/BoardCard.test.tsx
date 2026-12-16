import { afterEach, describe, expect, it } from "vitest";
import { fireEvent, screen } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { setApiTransport } from "@/api/transport";
import { ComposerContext } from "@/conversation/composer";
import { BoardColumnSchema, BoardSchema, GoalSchema, GoalStatus, TaskStatus, WorkService, WorkTaskSchema, type WorkTask } from "@/gen/workbench/v1/work_pb";
import { checkCounts, goalLanes } from "@/work/logic";
import { renderWithRouter, useServices } from "@/test/render";
import { A2uiSurface } from "./Renderer";
import { SurfaceStore } from "./store";

afterEach(() => setApiTransport(undefined));

const task = (init: object) => create(WorkTaskSchema, { goalId: "g_1", ...init });
const plan = () => [
  task({ id: "plan", title: "Plan the app", position: 1, status: TaskStatus.DONE, assignee: "workbench/planner", verification: { checks: [{ passed: true }] } }),
  task({ id: "build", title: "Write the app", position: 2, status: TaskStatus.AWAITING_VERIFICATION, assignee: "implementer", verification: { checks: [{ passed: true }, { passed: false }] } }),
  task({ id: "verify", title: "Try the preview", position: 3, status: TaskStatus.PENDING, verifiesTaskId: "build" }),
  task({ id: "docs", title: "Write the help page", position: 4, status: TaskStatus.READY }),
  task({ id: "other", goalId: "g_2", title: "Someone else's goal", position: 1, status: TaskStatus.RUNNING }),
];

function boardOf(tasks: WorkTask[]) {
  const statuses = [...new Set(tasks.map((t) => t.status))];
  return create(BoardSchema, {
    goals: [create(GoalSchema, { id: "g_1", title: "Supplier issues", status: GoalStatus.OPEN })],
    columns: statuses.map((status) => create(BoardColumnSchema, { status, tasks: tasks.filter((t) => t.status === status) })),
  });
}

function card(ask?: (text: string) => void) {
  const store = new SurfaceStore();
  store.apply([
    { createSurface: { surfaceId: "s", catalogId: "https://workbench.dev/catalogs/workbench/v1/catalog.json" } },
    { updateComponents: { surfaceId: "s", components: [{ id: "root", component: "BoardCard", goalId: "g_1", title: "agent title" }] } },
  ]);
  const surface = <A2uiSurface store={store} surfaceId="s" />;
  return renderWithRouter(ask ? <ComposerContext.Provider value={ask}>{surface}</ComposerContext.Provider> : surface);
}

describe("BoardCard", () => {
  it("draws the goal's steps in lanes from WatchBoard, with check counts", async () => {
    let asked: unknown;
    useServices((r) =>
      r.service(WorkService, {
        async *watchBoard(req) {
          asked = req.goalId;
          yield { board: boardOf(plan()) };
        },
      }),
    );
    card();
    expect(await screen.findByRole("link", { name: "Supplier issues" })).toHaveAttribute("href", "/board?goal=g_1");
    expect(asked).toBe("g_1");
    expect(screen.queryByText("agent title")).toBeNull();
    const lanes = screen.getByRole("list", { name: "Lanes" });
    expect([...lanes.children].map((l) => l.getAttribute("aria-label"))).toEqual(["Waiting or ready: 1", "Running: 0", "Being checked: 1", "Done: 1"]);
    expect(screen.getByText("1 of 2 checks passed")).toBeInTheDocument();
    expect(screen.getByText("1 of 3 steps done")).toBeInTheDocument();
    // A check task is not a step, and other goals' tasks are not shown.
    expect(screen.queryByText("Try the preview")).toBeNull();
    expect(screen.queryByText("Someone else's goal")).toBeNull();
  });

  it("adds a Failed or cancelled lane with the error when a step fails", async () => {
    const failed = task({ id: "f", title: "Deploy the preview", position: 5, status: TaskStatus.FAILED, lastError: "The build failed twice." });
    useServices((r) => r.service(WorkService, { async *watchBoard() { yield { board: boardOf([...plan(), failed]) }; } }));
    const asked: string[] = [];
    card((text) => asked.push(text));
    expect(await screen.findByRole("listitem", { name: "Failed or cancelled: 1" })).toBeInTheDocument();
    expect(screen.getByText("This part stopped before it finished.")).toBeInTheDocument();
    // The raw error is for engineers (the default mode here).
    expect(screen.getByText("The build failed twice.")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Ask the builder what happened" }));
    expect(asked).toEqual(['What happened with "Deploy the preview"? It stopped before it finished.']);
  });

  it("links to the step's conversation instead of offering Ask where nothing can be asked", async () => {
    const failed = task({ id: "f", title: "Deploy the preview", position: 5, status: TaskStatus.FAILED, lastError: "The build failed twice.", sessionId: "sess_1" });
    useServices((r) => r.service(WorkService, { async *watchBoard() { yield { board: boardOf([...plan(), failed]) }; } }));
    card();
    expect(await screen.findByRole("listitem", { name: "Failed or cancelled: 1" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Ask the builder what happened" })).toBeNull();
    expect(screen.getByRole("link", { name: "Open its conversation" })).toHaveAttribute("href", expect.stringContaining("sess_1"));
  });

  it("says so when nothing is planned yet", async () => {
    useServices((r) => r.service(WorkService, { async *watchBoard() { yield { board: boardOf([]) }; } }));
    card();
    expect(await screen.findByText("No steps planned yet.")).toBeInTheDocument();
  });
});

describe("lane logic", () => {
  it("keeps plan order in each lane and shows Failed or cancelled only when used", () => {
    const lanes = goalLanes(plan(), "g_1");
    expect(lanes.map((l) => l.key)).toEqual(["todo", "doing", "checking", "done"]);
    const failed = task({ id: "f", position: 9, status: TaskStatus.CANCELLED });
    expect(goalLanes([...plan(), failed], "g_1")[0]?.key).toBe("attention");
    expect(lanes[0]?.tasks.map((t) => t.id)).toEqual(["docs"]);
  });

  it("counts passed checks", () => {
    expect(checkCounts(plan()[1] as WorkTask)).toEqual({ passed: 1, total: 2 });
    expect(checkCounts(task({}))).toEqual({ passed: 0, total: 0 });
  });
});
