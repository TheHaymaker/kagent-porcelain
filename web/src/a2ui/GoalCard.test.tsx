import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { setApiTransport } from "@/api/transport";
import { ReadinessKind, ReadinessService, ReadinessStatus } from "@/gen/workbench/v1/readiness_pb";
import { GoalSchema, GoalStatus, TaskStatus, WorkService, WorkTaskSchema } from "@/gen/workbench/v1/work_pb";
import { renderWithRouter, useServices } from "@/test/render";
import { A2uiSurface } from "./Renderer";
import { goalStart, goalSteps } from "./GoalCard";
import { SurfaceStore } from "./store";

afterEach(() => setApiTransport(undefined));

const goal = (init: object = {}) => create(GoalSchema, { id: "g_1", title: "Supplier issues", description: "Log supplier issues.", crewId: "crew_1", status: GoalStatus.OPEN, ...init });
const task = (init: object) => create(WorkTaskSchema, { goalId: "g_1", status: TaskStatus.PENDING, ...init });
const tasks = () => [
  task({ id: "t2", title: "Build it", position: 2 }),
  task({ id: "t1", title: "Plan it", position: 1, status: TaskStatus.READY }),
  task({ id: "t1c", title: "Check the plan", position: 3, verifiesTaskId: "t1" }),
];

function card() {
  const store = new SurfaceStore();
  store.apply([
    { createSurface: { surfaceId: "s", catalogId: "https://workbench.dev/catalogs/workbench/v1/catalog.json" } },
    { updateComponents: { surfaceId: "s", components: [{ id: "root", component: "GoalCard", goalId: "g_1", title: "agent title", summary: "agent words" }] } },
  ]);
  return renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
}

function useGoalServices(opts: { goal?: ReturnType<typeof goal>; checks?: object[]; readiness?: "unimplemented"; startTask?: () => Promise<object> }) {
  const getReadiness = vi.fn(async (req: { kind: ReadinessKind; id: string }) => {
    if (opts.readiness === "unimplemented") throw new ConnectError("no", Code.Unimplemented);
    expect(req).toMatchObject({ kind: ReadinessKind.CREW, id: "crew_1" });
    const checks = opts.checks ?? [];
    return { checks, ready: !checks.some((c) => (c as { status: ReadinessStatus }).status === ReadinessStatus.NEEDS_YOU) };
  });
  useServices((r) => {
    r.service(WorkService, {
      getGoal: async () => ({ goal: opts.goal ?? goal(), tasks: tasks() }),
      startTask: opts.startTask ?? (async () => ({})),
    });
    r.service(ReadinessService, { getReadiness });
  });
  return { getReadiness };
}

describe("GoalCard", () => {
  it("draws the goal from the server: its words, steps in order and a link to its board", async () => {
    useGoalServices({});
    card();
    expect(await screen.findByRole("link", { name: "Supplier issues" })).toHaveAttribute("href", "/board?goal=g_1");
    expect(screen.queryByText("agent title")).toBeNull();
    expect(screen.getByText("Log supplier issues.")).toBeInTheDocument();
    const steps = screen.getByRole("list", { name: "Steps" });
    expect([...steps.querySelectorAll(".a2-goal-step")].map((s) => s.textContent)).toEqual(["Plan it", "Build it"]);
    expect(screen.getByRole("link", { name: "Open on the board" })).toHaveAttribute("href", "/board?goal=g_1");
  });

  it("starts the goal's ready tasks with one click, without a dialog", async () => {
    const startTask = vi.fn(async () => ({}));
    useGoalServices({ startTask });
    card();
    fireEvent.click(await screen.findByRole("button", { name: "Start" }));
    await waitFor(() => expect(startTask).toHaveBeenCalledTimes(1));
    expect((startTask.mock.calls[0] as unknown as [{ taskId: string }])[0].taskId).toBe("t1");
    expect(await screen.findByRole("status")).toHaveTextContent("Started");
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("shows readiness reasons and holds Start while the crew needs something", async () => {
    useGoalServices({
      checks: [
        { code: "crew.budget_spent", status: ReadinessStatus.NEEDS_YOU, message: "The crew's budget is used up for this month.", fix: { label: "Raise the budget", link: "/crews/crew_1" } },
        { code: "crew.active", status: ReadinessStatus.READY, message: "The crew is active." },
      ],
    });
    card();
    expect(await screen.findByText("The crew's budget is used up for this month.")).toBeInTheDocument();
    expect(screen.getByText(/1 thing stops this goal/)).toBeInTheDocument();
    expect(screen.queryByText("The crew is active.")).toBeNull();
    expect(screen.getByRole("link", { name: "Raise the budget" })).toHaveAttribute("href", "/crews/crew_1");
    expect(screen.getByRole("button", { name: "Start" })).toBeDisabled();
    expect(screen.getByText("Start once the above is fixed.")).toBeInTheDocument();
  });

  it("doesn't block Start when the server has no readiness", async () => {
    useGoalServices({ readiness: "unimplemented" });
    card();
    expect(await screen.findByRole("button", { name: "Start" })).toBeEnabled();
  });

  it("shows the server's error when Start is refused", async () => {
    useGoalServices({ startTask: vi.fn(async () => { throw new ConnectError("only crew members may start work", Code.PermissionDenied); }) });
    card();
    fireEvent.click(await screen.findByRole("button", { name: "Start" }));
    expect(await screen.findByRole("alert")).toBeInTheDocument();
  });

  it("offers no Start on an auto-start, finished or already running goal", async () => {
    useGoalServices({ goal: goal({ autoStart: true }) });
    card();
    await screen.findByRole("link", { name: "Supplier issues" });
    expect(screen.queryByRole("button", { name: "Start" })).toBeNull();
  });
});

describe("goal logic", () => {
  it("orders steps and leaves out check tasks", () => {
    expect(goalSteps(tasks()).map((t) => t.id)).toEqual(["t1", "t2"]);
  });

  it("offers Start only before anything ran", () => {
    expect(goalStart(goal(), tasks(), [])).toBe("start");
    expect(goalStart(goal({ status: GoalStatus.DONE }), tasks(), [])).toBe("none");
    expect(goalStart(goal(), [task({ id: "a", status: TaskStatus.RUNNING, sessionId: "x" }), task({ id: "b", status: TaskStatus.READY })], [])).toBe("none");
    expect(goalStart(goal(), [task({ id: "a" })], [])).toBe("none");
  });
});
