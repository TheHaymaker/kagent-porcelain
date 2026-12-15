/**
 * What a goal's board offers for adding work (the empty-goal fix): who may
 * add tasks, who can take one, the AddTasks request, and the first message
 * of "Plan it in chat". Pure, so it is tested without rendering.
 */
import type { MessageInitShape } from "@bufbuild/protobuf";
import type { Bot } from "@/gen/workbench/v1/bots_pb";
import { AssigneeKind, DeliverableKind, GoalStatus, VerificationKind, type AddTasksRequestSchema, type Goal } from "@/gen/workbench/v1/work_pb";
import type { TaskActor } from "./logic";
import { assignableBots } from "./newGoal";

/**
 * Whether the viewer may add tasks: the goal is open, and they are the
 * person it is for, whoever created it, or a platform engineer (the
 * server's AddTasks rule).
 */
export function mayAddTasks(goal: Goal | undefined, actor: TaskActor): boolean {
  if (!goal || goal.status !== GoalStatus.OPEN) return false;
  if (actor.platform) return true;
  return !!actor.personId && (goal.requester?.id === actor.personId || goal.createdBy === actor.personId);
}

/** Who can take a task added by hand: "bot:<name>" or "agent:<namespace/name>". */
export interface AssigneeChoice {
  value: string;
  label: string;
  hint: string;
}

/**
 * The agents Workbench runs beside the chat agent, in its namespace, and the
 * crew's active bots for a crew's goal. A personal goal hands no task to a
 * bot (crews are a security boundary), so it lists none.
 */
export function assigneeChoices(defaultAgent: string, goal: Goal | undefined, bots: Bot[]): AssigneeChoice[] {
  const out: AssigneeChoice[] = [];
  const [ns] = defaultAgent.split("/", 1);
  if (ns && defaultAgent.includes("/")) {
    out.push(
      { value: `agent:${ns}/workbench-builder`, label: "The builder", hint: "Makes an app, or changes one of yours, and puts up a test version." },
      { value: `agent:${ns}/workbench-connector-builder`, label: "The connector builder", hint: "Makes a connector (an MCP server) that agents use to reach a system or data source." },
    );
  }
  if (goal?.crewId) {
    for (const b of assignableBots(bots, goal.crewId)) out.push({ value: `bot:${b.name}`, label: `Bot: ${b.name}`, hint: "One of the crew's bots." });
  }
  return out;
}

export interface NewTask {
  title: string;
  instructions: string;
  /** An AssigneeChoice value. */
  assignee: string;
}

/** Why the task cannot be added yet, or undefined when it can. */
export function taskProblem(t: NewTask): string | undefined {
  if (!t.title.trim()) return "Give the task a title.";
  if (!t.assignee) return "Choose who does it.";
  return undefined;
}

/**
 * The AddTasks request for one task added by hand. Nobody checks it but the
 * person the goal is for, who signs it off on the board; a connector is the
 * goal's deliverable, so it gets its own lane.
 */
export function addTaskRequest(goalId: string, t: NewTask): MessageInitShape<typeof AddTasksRequestSchema> {
  const [kind, assignee] = t.assignee.startsWith("bot:") ? ["bot", t.assignee.slice(4)] : ["agent", t.assignee.replace(/^agent:/, "")];
  return {
    goalId,
    tasks: [
      {
        key: "task",
        title: t.title.trim(),
        instructions: t.instructions.trim(),
        assigneeKind: kind === "bot" ? AssigneeKind.BOT : AssigneeKind.AGENT,
        assignee,
        verificationKind: VerificationKind.NONE,
        deliverable: assignee.endsWith("/workbench-connector-builder") ? DeliverableKind.CONNECTOR : DeliverableKind.UNSPECIFIED,
      },
    ],
  };
}

/**
 * The first message of "Plan it in chat": the chat agent (the Concierge)
 * plans this goal with the person and adds its tasks to it, instead of
 * making a new goal.
 */
export function plannerPrompt(goal: Pick<Goal, "id" | "title" | "description">, note: string, hasTasks: boolean): string {
  const lines = [
    hasTasks ? `Help me plan more tasks for my goal “${goal.title}”.` : `Help me plan the tasks for my goal “${goal.title}”.`,
  ];
  if (goal.description.trim()) lines.push(`What it's for: ${goal.description.trim()}`);
  if (note.trim()) lines.push(note.trim());
  lines.push(
    `The goal already exists (goalId ${goal.id}), so add the tasks to it with work_plan and that goalId instead of making a new goal. Nothing should start until I press Start.`,
  );
  return lines.join("\n\n");
}
