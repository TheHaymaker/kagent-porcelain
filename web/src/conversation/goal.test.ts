import { describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { SurfaceStore } from "@/a2ui/store";
import { DeliverableKind, GoalSchema, GoalStatus, TaskStatus, WorkTaskSchema } from "@/gen/workbench/v1/work_pb";
import { deliverableLanes } from "@/work/deliverables";
import { conversationGoalId, goalProgress, laneChecks, laneState, taskHelper } from "./goal";
import type { Entry } from "./state";

const CATALOG = "https://workbench.dev/catalogs/workbench/v1/catalog.json";
const task = (init: object) => create(WorkTaskSchema, { goalId: "g_1", status: TaskStatus.PENDING, ...init });
const goal = (status = GoalStatus.OPEN) => create(GoalSchema, { id: "g_1", title: "Fill tomorrow's schedule gaps", status });

/** The design's goal: a connector done, a page being checked, a report waiting. */
const plan = () => [
  task({ id: "con", title: "Booking system, read-only", position: 1, deliverable: DeliverableKind.CONNECTOR, status: TaskStatus.DONE, sessionId: "s-con", verification: { checks: [{ passed: true }, { passed: true }] } }),
  task({ id: "con-test", title: "Test the tools", position: 2, verifiesTaskId: "con", status: TaskStatus.DONE, sessionId: "s-con-test" }),
  task({ id: "app", title: "Tomorrow's gaps page", position: 3, deliverable: DeliverableKind.APP, status: TaskStatus.AWAITING_VERIFICATION, sessionId: "s-app", dependsOn: ["con"], assignee: "workbench/workbench-builder" }),
  task({ id: "app-try", title: "Try the page", position: 4, verifiesTaskId: "app", status: TaskStatus.RUNNING, sessionId: "s-try", assignee: "workbench/workbench-verifier" }),
  task({ id: "rep", title: "No-shows by office", position: 5, deliverable: DeliverableKind.REPORT, status: TaskStatus.RUNNING, sessionId: "s-rep", dependsOn: ["con"], assignee: "workbench/analyst" }),
];
const lane = (tasks: ReturnType<typeof plan>, id: string) => deliverableLanes(tasks).find((l) => l.id === id)!;

describe("conversationGoalId", () => {
  const store = () => {
    const s = new SurfaceStore();
    const show = (surfaceId: string, component: object) =>
      s.apply([{ createSurface: { surfaceId, catalogId: CATALOG } }, { updateComponents: { surfaceId, components: [{ id: "root", ...component }] } }]);
    show("goal-1", { component: "GoalCard", goalId: "g_1", title: "First" });
    show("chart", { component: "Text", text: "No-shows" });
    show("board-2", { component: "BoardCard", goalId: "g_2", title: "Second" });
    return s;
  };
  const entry = (surfaceId: string): Entry => ({ kind: "surface", surfaceId });

  it("is the goal of the conversation's latest Goal or Board card", () => {
    const s = store();
    expect(conversationGoalId(s, [entry("goal-1")])).toBe("g_1");
    expect(conversationGoalId(s, [entry("goal-1"), entry("chart")])).toBe("g_1");
    expect(conversationGoalId(s, [entry("goal-1"), entry("board-2"), entry("chart")])).toBe("g_2");
  });

  it("is nothing for a conversation with no goal", () => {
    const s = store();
    expect(conversationGoalId(s, [])).toBeUndefined();
    expect(conversationGoalId(s, [entry("chart"), { kind: "message", id: "m" }, entry("gone")])).toBeUndefined();
  });
});

describe("goalProgress", () => {
  it("counts deliverables done", () => {
    expect(goalProgress(goal(), plan())).toMatchObject({ done: 1, total: 3, unit: "deliverable", label: "In progress · 1 of 3 done", tone: "info" });
  });

  it("counts steps when the goal names no deliverable, leaving checks out", () => {
    const steps = [task({ id: "a", status: TaskStatus.DONE, sessionId: "s" }), task({ id: "b", status: TaskStatus.READY }), task({ id: "c", verifiesTaskId: "b" })];
    expect(goalProgress(goal(), steps)).toMatchObject({ done: 1, total: 2, unit: "step", label: "In progress · 1 of 2 done" });
  });

  it("says when nothing has started, when it is done and when something failed", () => {
    expect(goalProgress(goal(), [task({ id: "a", status: TaskStatus.READY, deliverable: DeliverableKind.APP })]).label).toBe("Not started · 0 of 1 done");
    expect(goalProgress(goal(GoalStatus.DONE), [task({ id: "a", status: TaskStatus.DONE, deliverable: DeliverableKind.APP })])).toMatchObject({ label: "Done · 1 of 1 done", tone: "success" });
    expect(goalProgress(goal(), [task({ id: "a", status: TaskStatus.FAILED, sessionId: "s", deliverable: DeliverableKind.APP })])).toMatchObject({ label: "Needs attention · 0 of 1 done", tone: "danger" });
    expect(goalProgress(undefined, []).label).toBe("Not started");
  });
});

describe("laneState", () => {
  it("is Done once the deliverable and its checks are done", () => {
    const tasks = plan();
    expect(laneState(lane(tasks, "con"), tasks)).toMatchObject({ key: "done", label: "Done", tone: "success" });
    expect(laneChecks(lane(tasks, "con"))).toEqual({ passed: 2, total: 2, label: "2/2 checks passed" });
  });

  it("is Checking while its check runs, and names who checks", () => {
    const tasks = plan();
    expect(laneState(lane(tasks, "app"), tasks)).toMatchObject({ key: "checking", label: "Checking", detail: "The Verifier is checking it." });
    expect(laneChecks(lane(tasks, "app"))).toBeUndefined();
  });

  it("is Waiting, and says who for, when a session waits on an approval", () => {
    const tasks = plan();
    const state = laneState(lane(tasks, "rep"), tasks, [{ sessionId: "s-rep", on: "a data steward", approvalId: "ap_1" }]);
    expect(state).toMatchObject({ key: "waiting", label: "Waiting", tone: "warning", detail: "Waiting for a data steward to approve a step." });
    expect(state.waitingTask?.id).toBe("rep");
    // Without the approval it is just in progress.
    expect(laneState(lane(tasks, "rep"), tasks)).toMatchObject({ key: "doing", label: "In progress", detail: "The Analyst is working on it." });
  });

  it("says what a lane that hasn't started waits for", () => {
    const tasks = [
      task({ id: "con", title: "Booking system", position: 1, deliverable: DeliverableKind.CONNECTOR, status: TaskStatus.READY }),
      task({ id: "app", title: "Gaps page", position: 2, deliverable: DeliverableKind.APP, dependsOn: ["con"] }),
    ];
    expect(laneState(lane(tasks, "con"), tasks)).toMatchObject({ key: "ready", label: "Ready to start" });
    expect(laneState(lane(tasks, "app"), tasks)).toMatchObject({ key: "queued", label: "Waiting", detail: "Starts once Booking system is done." });
    const two = [...tasks, task({ id: "rep", title: "Report", position: 3, deliverable: DeliverableKind.REPORT, dependsOn: ["con", "app"] })];
    expect(laneState(lane(two, "rep"), two)).toMatchObject({ key: "queued", detail: "Starts once Booking system and Gaps page are done." });
  });

  it("names Workbench's own helpers plainly, and says when nobody has a task yet", () => {
    expect(taskHelper(task({ assignee: "builder-gemini" }))).toBe("The builder");
    expect(taskHelper(task({ assignee: "workbench/reviewer" }))).toBe("A reviewer");
    expect(taskHelper(task({}))).toBe("Not picked up yet");
  });

  it("needs attention when a step failed, with the reason", () => {
    const tasks = [task({ id: "app", title: "Gaps page", deliverable: DeliverableKind.APP, status: TaskStatus.FAILED, lastError: "The build ran out of attempts." })];
    expect(laneState(lane(tasks, "app"), tasks)).toMatchObject({
      key: "attention",
      tone: "danger",
      detail: "This part stopped before it finished.",
      error: "The build ran out of attempts.",
    });
  });
});
