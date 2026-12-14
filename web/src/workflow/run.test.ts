import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { GoalSchema, GoalStatus, TaskStatus, WorkTaskSchema } from "@/gen/workbench/v1/work_pb";
import { WorkflowRunSchema } from "@/gen/workbench/v1/workflows_pb";
import { runNodes, runState, runTrigger, spendText } from "./run";

const task = (id: string, status: TaskStatus, attempts = 1) => create(WorkTaskSchema, { id, status, attempts });

function run(statuses: { triage: TaskStatus; fix: TaskStatus; attempts?: number }, awaiting = false) {
  return create(WorkflowRunSchema, {
    goalId: "g1",
    trigger: "work_item",
    item: { id: "wi1", title: "Checkout fails", source: "gitlab" },
    goal: create(GoalSchema, { id: "g1", status: GoalStatus.OPEN }),
    tasks: [task("t1", statuses.triage), task("t2", statuses.fix, statuses.attempts)],
    nodes: [
      { nodeId: "bugs" },
      { nodeId: "read", taskId: "t1", carrierNodeId: "triage" },
      { nodeId: "triage", taskId: "t1", spendMicros: 1_250_000n },
      { nodeId: "fix", taskId: "t2", spendMicros: 4_000n, canStop: statuses.fix === TaskStatus.RUNNING, canRetry: statuses.fix === TaskStatus.FAILED },
      { nodeId: "ok", taskId: "t2", carrierNodeId: "fix", approver: "maintainers", awaitingPerson: awaiting },
      { nodeId: "panel", onRequest: true },
    ],
  });
}

describe("a run on the canvas", () => {
  it("says where each node stands", () => {
    const nodes = runNodes(run({ triage: TaskStatus.DONE, fix: TaskStatus.RUNNING, attempts: 2 }));
    expect(nodes.get("bugs")).toMatchObject({ label: "Started", tone: "success" });
    expect(nodes.get("read")).toMatchObject({ label: "Done", tone: "success", spend: "" });
    expect(nodes.get("triage")).toMatchObject({ label: "Done", spend: "$1.25", canStop: false });
    expect(nodes.get("fix")).toMatchObject({ label: "Running, attempt 2", tone: "info", spend: "under $0.01", canStop: true, canRetry: false });
    expect(nodes.get("ok")).toMatchObject({ label: "Not yet", tone: "neutral" });
    expect(nodes.get("panel")).toMatchObject({ label: "On request", onRequest: true });
  });

  it("shows a failed step and offers the retry the server allows", () => {
    const r = run({ triage: TaskStatus.DONE, fix: TaskStatus.FAILED });
    expect(runNodes(r).get("fix")).toMatchObject({ label: "Failed", tone: "danger", canRetry: true, canStop: false });
    expect(runState(r)).toEqual({ label: "Failed", tone: "danger" });
  });

  it("says when a person is waited for", () => {
    const r = run({ triage: TaskStatus.DONE, fix: TaskStatus.AWAITING_VERIFICATION }, true);
    expect(runNodes(r).get("ok")).toMatchObject({ label: "Waiting for a maintainer", tone: "warning" });
    expect(runNodes(r).get("fix")).toMatchObject({ label: "Being checked" });
    expect(runState(r).label).toBe("Waiting for a person");
  });

  it("sums up the run", () => {
    expect(runState(run({ triage: TaskStatus.RUNNING, fix: TaskStatus.PENDING })).label).toBe("Running");
    expect(runState(run({ triage: TaskStatus.CANCELLED, fix: TaskStatus.CANCELLED })).label).toBe("Stopped");
    expect(runState(run({ triage: TaskStatus.DONE, fix: TaskStatus.DONE })).label).toBe("Finished");
    expect(runTrigger(run({ triage: TaskStatus.DONE, fix: TaskStatus.DONE }))).toBe("Started by Checkout fails");
  });

  it("writes spend as money", () => {
    expect(spendText(0n)).toBe("");
    expect(spendText(500n)).toBe("under $0.01");
    expect(spendText(2_340_000n)).toBe("$2.34");
  });
});
