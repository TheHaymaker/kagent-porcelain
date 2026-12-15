/**
 * The goal a conversation is about (plan item P2.15): which goal it is, how
 * far along it is, and what each of its deliverables is doing. The goal is
 * the one the conversation's Goal or Board card names; everything else
 * comes from the work ledger. Pure, so it is tested without rendering.
 */
import type { SurfaceStore } from "@/a2ui/store";
import {
  AssigneeKind,
  GoalStatus,
  TaskStatus,
  type Goal,
  type WorkTask,
} from "@/gen/workbench/v1/work_pb";
import type { Tone } from "@/lib/format";
import { deliverableLanes, type DeliverableLane } from "@/work/deliverables";
import { helperName } from "@/work/helperName";
import { capitalize, checkCounts, GOAL_STATUS_LABEL } from "@/work/logic";
import type { Entry } from "./state";

const GOAL_CARDS = new Set(["GoalCard", "BoardCard"]);

/**
 * The goal the conversation's latest Goal or Board card shows. A
 * conversation follows one goal at a time: a later card for another goal
 * takes over.
 */
export function conversationGoalId(
  store: SurfaceStore,
  entries: readonly Entry[],
): string | undefined {
  for (let i = entries.length - 1; i >= 0; i -= 1) {
    const entry = entries[i]!;
    if (entry.kind !== "surface") continue;
    const surface = store.get(entry.surfaceId);
    if (!surface || surface.deleted) continue;
    for (const component of Object.values(surface.components)) {
      if (
        GOAL_CARDS.has(component.component) &&
        typeof component.goalId === "string" &&
        component.goalId
      )
        return component.goalId;
    }
  }
  return undefined;
}

export interface GoalProgress {
  done: number;
  total: number;
  /** What is counted: the goal's deliverables, or its steps when it names none. */
  unit: "deliverable" | "step";
  /** "In progress · 1 of 3 done". */
  label: string;
  tone: Tone;
}

/** How far along a goal is: its deliverables done, or its steps when it has none. */
export function goalProgress(
  goal: Goal | undefined,
  tasks: readonly WorkTask[],
): GoalProgress {
  const lanes = deliverableLanes(tasks).filter((l) => l.deliverable);
  const steps = tasks.filter((t) => !t.verifiesTaskId);
  const unit = lanes.length > 0 ? "deliverable" : "step";
  const total = lanes.length > 0 ? lanes.length : steps.length;
  const done =
    lanes.length > 0
      ? lanes.filter((l) => l.deliverable!.status === TaskStatus.DONE).length
      : steps.filter((t) => t.status === TaskStatus.DONE).length;
  const status = goal?.status ?? GoalStatus.OPEN;
  const started = tasks.some(
    (t) =>
      t.sessionId ||
      (t.status !== TaskStatus.PENDING && t.status !== TaskStatus.READY),
  );
  const attention = tasks.some((t) => t.status === TaskStatus.FAILED);
  const state =
    status !== GoalStatus.OPEN
      ? GOAL_STATUS_LABEL[status]
      : attention
        ? "Needs attention"
        : started
          ? "In progress"
          : "Not started";
  const tone: Tone =
    status === GoalStatus.DONE
      ? "success"
      : status !== GoalStatus.OPEN || attention
        ? "danger"
        : started
          ? "info"
          : "neutral";
  return {
    done,
    total,
    unit,
    label: total > 0 ? `${state} · ${done} of ${total} done` : state,
    tone,
  };
}

export type LaneStateKey =
  | "done"
  | "attention"
  | "waiting"
  | "checking"
  | "doing"
  | "queued"
  | "ready";

export interface LaneState {
  key: LaneStateKey;
  /** The state chip, in the Board's own words: "Done", "Being checked", "Waiting"… */
  label: string;
  tone: Tone;
  /** One line saying what is happening, or what it waits for. */
  detail: string;
  /** Why a part that needs attention stopped, as the task recorded it: for engineers. */
  error?: string;
  /** The lane's task that is waiting on a person, when key is "waiting". */
  waitingTask?: WorkTask;
}

/** A pending approval, as far as a lane needs to know it. */
export interface LaneWait {
  /** The session that asked. */
  sessionId: string;
  /** Who it waits for: "a data steward", "Dana". */
  on: string;
  approvalId: string;
}

/**
 * What a deliverable's lane is doing. A lane waiting on a person's approval
 * says who; one that has not started says what it waits for.
 */
export function laneState(
  lane: DeliverableLane,
  all: readonly WorkTask[],
  waits: readonly LaneWait[] = [],
): LaneState {
  const d = lane.deliverable;
  const tasks = lane.tasks;
  const failed = tasks.find(
    (t) => t.status === TaskStatus.FAILED || t.status === TaskStatus.CANCELLED,
  );
  if (failed) {
    return {
      key: "attention",
      label: failed.status === TaskStatus.CANCELLED ? "Cancelled" : "Failed",
      tone: "danger",
      detail: "This part stopped before it finished.",
      error: failed.lastError || undefined,
    };
  }
  if (tasks.length > 0 && tasks.every((t) => t.status === TaskStatus.DONE)) {
    return {
      key: "done",
      label: "Done",
      tone: "success",
      detail: "Finished, and every check on it passed.",
    };
  }
  const waiting = tasks.find(
    (t) => t.sessionId && waits.some((w) => w.sessionId === t.sessionId),
  );
  if (waiting) {
    const wait = waits.find((w) => w.sessionId === waiting.sessionId)!;
    return {
      key: "waiting",
      label: "Waiting",
      tone: "warning",
      detail: `Waiting for ${wait.on} to approve a step.`,
      waitingTask: waiting,
    };
  }
  const checker = tasks.find(
    (t) => t.verifiesTaskId && t.status === TaskStatus.RUNNING,
  );
  if (
    checker ||
    d?.status === TaskStatus.AWAITING_VERIFICATION ||
    d?.status === TaskStatus.DONE
  ) {
    return {
      key: "checking",
      label: "Being checked",
      tone: "info",
      detail: checker
        ? `${taskHelper(checker)} is checking it.`
        : "Built. Waiting for its check.",
    };
  }
  const running = tasks.find((t) => t.status === TaskStatus.RUNNING);
  if (running)
    return {
      key: "doing",
      label: "Running",
      tone: "info",
      detail: `${taskHelper(running)} is working on it.`,
    };
  if (d?.status === TaskStatus.PENDING) {
    const byId = new Map(all.map((t) => [t.id, t]));
    const first = d.dependsOn
      .map((id) => byId.get(id))
      .filter((t): t is WorkTask => !!t && t.status !== TaskStatus.DONE);
    return {
      key: "queued",
      label: "Waiting",
      tone: "neutral",
      detail:
        first.length > 0
          ? `Starts once ${first.map((t) => t.title).join(" and ")} ${first.length > 1 ? "are" : "is"} done.`
          : "Starts once the work before it is done.",
    };
  }
  return {
    key: "ready",
    label: "Ready",
    tone: "neutral",
    detail: "Nothing has started yet.",
  };
}

/**
 * Who has a task, as chat says it: "The builder", "A reviewer", a crew's
 * bot by its name, or "Not picked up yet". Raw helper ids stay off chat.
 */
export function taskHelper(task: WorkTask): string {
  if (!task.assignee) return "Not picked up yet";
  if (task.assigneeKind === AssigneeKind.BOT) return task.assignee;
  return capitalize(helperName(task.assignee));
}

/** "2/2 checks passed", or undefined when the lane has no check recorded. */
export function laneChecks(
  lane: DeliverableLane,
): { passed: number; total: number; label: string } | undefined {
  let passed = 0;
  let total = 0;
  for (const t of lane.tasks) {
    if (t.verifiesTaskId) continue;
    const c = checkCounts(t);
    passed += c.passed;
    total += c.total;
  }
  return total > 0
    ? {
        passed,
        total,
        label: `${passed}/${total} ${total === 1 ? "check" : "checks"} passed`,
      }
    : undefined;
}
