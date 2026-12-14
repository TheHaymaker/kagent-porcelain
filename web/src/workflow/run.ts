import { money } from "@/lib/format";
import { GoalStatus, TaskStatus, type WorkTask } from "@/gen/workbench/v1/work_pb";
import type { WorkflowRun, WorkflowRunNode } from "@/gen/workbench/v1/workflows_pb";

export type RunTone = "neutral" | "info" | "success" | "warning" | "danger";

/** Where one node of a workflow stands in a run. */
export interface RunNodeView {
  nodeId: string;
  /** A few words for the badge on the node: "Running", "Failed". */
  label: string;
  tone: RunTone;
  /** The task behind the node; none for the source and for steps on request. */
  task?: WorkTask;
  /** Set when another node's bot carries this one out (a tool, a query, an approval). */
  carrierNodeId: string;
  /** What the step has spent so far, as money; empty when it has no spend of its own. */
  spend: string;
  canStop: boolean;
  canRetry: boolean;
  /** The node waits for a person's sign-off now. */
  awaitingPerson: boolean;
  onRequest: boolean;
}

/** Millionths of a dollar as money. Under a cent says so rather than $0.00. */
export function spendText(micros: bigint | number | undefined): string {
  const n = Number(micros ?? 0);
  if (n <= 0) return "";
  if (n < 10_000) return "under $0.01";
  return money(Math.round(n / 10_000));
}

const TASK_STATE: Record<number, { label: string; tone: RunTone }> = {
  [TaskStatus.PENDING]: { label: "Waiting", tone: "neutral" },
  [TaskStatus.READY]: { label: "Ready", tone: "neutral" },
  [TaskStatus.RUNNING]: { label: "Running", tone: "info" },
  [TaskStatus.AWAITING_VERIFICATION]: { label: "Being checked", tone: "info" },
  [TaskStatus.DONE]: { label: "Done", tone: "success" },
  [TaskStatus.FAILED]: { label: "Failed", tone: "danger" },
  [TaskStatus.CANCELLED]: { label: "Stopped", tone: "warning" },
};

function approverWords(approver: string): string {
  return approver === "requester" ? "the requester" : "a maintainer";
}

function nodeView(n: WorkflowRunNode, tasks: Map<string, WorkTask>): RunNodeView {
  const base = {
    nodeId: n.nodeId,
    carrierNodeId: n.carrierNodeId,
    spend: spendText(n.spendMicros),
    canStop: n.canStop,
    canRetry: n.canRetry,
    awaitingPerson: n.awaitingPerson,
    onRequest: n.onRequest,
  };
  if (n.onRequest) return { ...base, label: "On request", tone: "neutral" };
  const task = n.taskId ? tasks.get(n.taskId) : undefined;
  if (!task) return { ...base, label: n.taskId ? "Waiting" : "Started", tone: n.taskId ? "neutral" : "success" };
  let state = TASK_STATE[task.status] ?? { label: "Waiting", tone: "neutral" as RunTone };
  if (n.approver) {
    // A person approval: it waits for them once its bot has reported.
    if (n.awaitingPerson) state = { label: `Waiting for ${approverWords(n.approver)}`, tone: "warning" };
    else if (task.status === TaskStatus.DONE) state = { label: "Approved", tone: "success" };
    else if (task.status !== TaskStatus.FAILED && task.status !== TaskStatus.CANCELLED) state = { label: "Not yet", tone: "neutral" };
  } else if (!n.carrierNodeId && task.status === TaskStatus.RUNNING && task.attempts > 1) {
    state = { label: `Running, attempt ${task.attempts}`, tone: "info" };
  }
  return { ...base, ...state, task };
}

/** Every node of the run's graph with its state, by node ID. */
export function runNodes(run: WorkflowRun): Map<string, RunNodeView> {
  const tasks = new Map(run.tasks.map((t) => [t.id, t]));
  return new Map(run.nodes.map((n) => [n.nodeId, nodeView(n, tasks)]));
}

/** The whole run in a few words. */
export function runState(run: WorkflowRun): { label: string; tone: RunTone } {
  const status = run.goal?.status;
  if (status === GoalStatus.DONE) return { label: "Finished", tone: "success" };
  if (status === GoalStatus.CANCELLED) return { label: "Stopped", tone: "warning" };
  const has = (s: TaskStatus) => run.tasks.some((t) => t.status === s);
  if (status === GoalStatus.FAILED || has(TaskStatus.FAILED)) return { label: "Failed", tone: "danger" };
  if (run.nodes.some((n) => n.awaitingPerson)) return { label: "Waiting for a person", tone: "warning" };
  if (has(TaskStatus.RUNNING) || has(TaskStatus.AWAITING_VERIFICATION)) return { label: "Running", tone: "info" };
  if (has(TaskStatus.CANCELLED)) return { label: "Stopped", tone: "warning" };
  if (run.tasks.length > 0 && run.tasks.every((t) => t.status === TaskStatus.DONE)) return { label: "Finished", tone: "success" };
  return { label: "Waiting", tone: "neutral" };
}

/** What started the run, in words. */
export function runTrigger(run: WorkflowRun): string {
  switch (run.trigger) {
    case "work_item":
      return run.item?.title ? `Started by ${run.item.title}` : "Started by incoming work";
    case "schedule":
      return "Started on schedule";
    default:
      return "Started by hand";
  }
}
