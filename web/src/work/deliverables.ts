/**
 * A goal's deliverables on the board (P2.3, ADR 0021 principle 3): each task
 * that hands the person an app, a report, a connector or a change gets a
 * lane, holding that task and the checks on it. Pure, so it is tested
 * without rendering.
 */
import { DeliverableKind, TaskStatus, type WorkTask } from "@/gen/workbench/v1/work_pb";

export const DELIVERABLE_LABEL: Record<DeliverableKind, string> = {
  [DeliverableKind.UNSPECIFIED]: "",
  [DeliverableKind.APP]: "App",
  [DeliverableKind.REPORT]: "Report",
  [DeliverableKind.CONNECTOR]: "Connector",
  [DeliverableKind.CHANGE]: "Change",
};

export interface DeliverableLane {
  /** The deliverable's task ID, or "other" for tasks that belong to none. */
  id: string;
  /** The task that produces the deliverable; undefined for the "other" lane. */
  deliverable?: WorkTask;
  /** The lane's tasks in board order, the deliverable's own task included. */
  tasks: WorkTask[];
  done: number;
}

/**
 * The deliverable a task belongs to: itself if it is one, otherwise the one
 * it checks or is a step of (following verifies, then parent).
 */
function laneOf(task: WorkTask, byId: Map<string, WorkTask>): string | undefined {
  const seen = new Set<string>();
  for (let t: WorkTask | undefined = task; t && !seen.has(t.id); t = byId.get(t.verifiesTaskId || t.parentId)) {
    if (t.deliverable !== DeliverableKind.UNSPECIFIED) return t.id;
    seen.add(t.id);
  }
  return undefined;
}

/**
 * One lane per deliverable, in plan order, then one for every other task
 * (planning, say) if there are any. Empty when no task is a deliverable: the
 * board then has no lanes at all.
 */
export function deliverableLanes(tasks: readonly WorkTask[]): DeliverableLane[] {
  const ordered = [...tasks].sort((a, b) => a.goalId.localeCompare(b.goalId) || a.position - b.position);
  const deliverables = ordered.filter((t) => t.deliverable !== DeliverableKind.UNSPECIFIED);
  if (deliverables.length === 0) return [];
  const byId = new Map(ordered.map((t) => [t.id, t]));
  const lanes = new Map<string, DeliverableLane>(deliverables.map((d) => [d.id, { id: d.id, deliverable: d, tasks: [], done: 0 }]));
  const other: DeliverableLane = { id: "other", tasks: [], done: 0 };
  for (const t of ordered) {
    const lane = lanes.get(laneOf(t, byId) ?? "") ?? other;
    lane.tasks.push(t);
    if (t.status === TaskStatus.DONE) lane.done += 1;
  }
  return other.tasks.length > 0 ? [...lanes.values(), other] : [...lanes.values()];
}
