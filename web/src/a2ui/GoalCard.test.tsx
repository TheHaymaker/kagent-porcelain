import { afterEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { setApiTransport } from "@/api/transport";
import { clearComposerHint, useComposerHint } from "@/conversation/composerHint";
import { ReadinessKind, ReadinessService, ReadinessStatus } from "@/gen/workbench/v1/readiness_pb";
import { DeliverableEstimateSchema, EstimateService } from "@/gen/workbench/v1/estimates_pb";
import { DeliverableKind, GoalSchema, GoalStatus, TaskStatus, WorkService, WorkTaskSchema } from "@/gen/workbench/v1/work_pb";
import { renderWithRouter, useServices } from "@/test/render";
import { A2uiSurface } from "./Renderer";
import { goalStart, goalSteps, START_HINT } from "./GoalCard";
import { SurfaceStore } from "./store";

afterEach(() => {
  setApiTransport(undefined);
  act(() => clearComposerHint());
});

/** What the message box would show as its placeholder. */
function ComposerHint() {
  return <p data-testid="composer-hint">{useComposerHint()}</p>;
}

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
    const startButton = await screen.findByRole("button", { name: "Start" });
    // Beside Start: what it does, that it can be stopped and that going live still needs an approval.
    expect(startButton).toHaveAccessibleDescription(START_HINT);
    expect(screen.getByText(START_HINT)).toBeInTheDocument();
    fireEvent.click(startButton);
    await waitFor(() => expect(startTask).toHaveBeenCalledTimes(1));
    expect((startTask.mock.calls[0] as unknown as [{ taskId: string }])[0].taskId).toBe("t1");
    expect(await screen.findByRole("status")).toHaveTextContent("Started. You'll see each part here as it's built and checked.");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByText(START_HINT)).toBeNull();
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

describe("GoalCard plan (P2.14)", () => {
  const planned = goal({
    title: "Fill tomorrow's schedule gaps",
    description:
      "In your words: front desk staff can see tomorrow's open slots.\nWhat you'll get: a connector, an app and a report.\nWho sees it: you, then front desk staff.\nData it touches: appointments and patient names.\nApproval: deploying the connector.",
  });
  const plannedTasks = (init: object = {}) => [
    task({ id: "app", title: "Tomorrow's gaps", position: 2, deliverable: DeliverableKind.APP }),
    task({ id: "con", title: "Booking system", position: 1, status: TaskStatus.READY, deliverable: DeliverableKind.CONNECTOR, ...init }),
    task({ id: "try", title: "Try the page", position: 3, verifiesTaskId: "app" }),
    task({ id: "rep", title: "No-shows by office", position: 4, deliverable: DeliverableKind.REPORT }),
  ];
  function usePlan(tasks = plannedTasks()) {
    useServices((r) => {
      r.service(WorkService, { getGoal: async () => ({ goal: planned, tasks }), startTask: async () => ({}) });
      r.service(ReadinessService, { getReadiness: async () => ({ checks: [], ready: true }) });
      r.service(EstimateService, {
        getGoalEstimate: async () => ({
          deliverables: [
            create(DeliverableEstimateSchema, { taskId: "con", pastRuns: 0 }),
            create(DeliverableEstimateSchema, { taskId: "app", lowCents: 80n, highCents: 120n, pastRuns: 2 }),
            create(DeliverableEstimateSchema, { taskId: "rep", lowCents: 30n, highCents: 30n, pastRuns: 1 }),
          ],
          lowCents: 110n,
          highCents: 150n,
          complete: false,
        }),
      });
    });
  }

  it("shows the words, the deliverables in order, who sees it, the data, approvals and the estimated cost", async () => {
    usePlan();
    card();
    expect(await screen.findByText("front desk staff can see tomorrow's open slots.")).toBeInTheDocument();
    expect(screen.getByText("Ready to start")).toBeInTheDocument();
    const made = screen.getByRole("list", { name: "What I'll make, in this order" });
    expect([...made.querySelectorAll("li")].map((li) => li.textContent)).toEqual([
      "ConnectorBooking system",
      "AppTomorrow's gaps$0.80 to $1.20",
      "ReportNo-shows by officeAbout $0.30",
    ]);
    expect(screen.getByText("Who sees it").nextElementSibling).toHaveTextContent("you, then front desk staff.");
    expect(screen.getByText("Data it touches").nextElementSibling).toHaveTextContent("appointments and patient names.");
    expect(screen.getByText("Needs an approval").nextElementSibling).toHaveTextContent("deploying the connector.");
    const cost = await screen.findByText("Estimated cost");
    expect(cost.nextElementSibling).toHaveTextContent("$1.10 to $1.50 or more");
    expect(cost.nextElementSibling).toHaveTextContent(/An estimate from 3 finished pieces of work like this, not a quote\. It doesn't include 1 part, because nothing like it has been made here yet/);
    expect(screen.queryByText("What you'll get")).toBeNull();
    expect(screen.getByRole("button", { name: "Adjust" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Start" })).toBeEnabled();
  });

  it("drops the estimate and Adjust once the goal has started, and shows each deliverable's state", async () => {
    usePlan(plannedTasks({ status: TaskStatus.RUNNING, sessionId: "s1" }));
    card();
    const made = await screen.findByRole("list", { name: "What I'll make, in this order" });
    expect(made.querySelector("li")).toHaveTextContent(/ConnectorBooking system.+/);
    expect(screen.queryByText("Estimated cost")).toBeNull();
    expect(screen.queryByRole("button", { name: "Adjust" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Start" })).toBeNull();
    expect(screen.queryByText("Ready to start")).toBeNull();
  });

  it("Adjust goes back to the conversation's message box and says what to type there", async () => {
    usePlan();
    const { container } = card();
    const box = document.createElement("textarea");
    box.id = "composer-input";
    container.appendChild(box);
    render(<ComposerHint />);
    fireEvent.click(await screen.findByRole("button", { name: "Adjust" }));
    expect(box).toHaveFocus();
    expect(screen.getByTestId("composer-hint")).toHaveTextContent("Say what to change, for example: only my team should see it.");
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
