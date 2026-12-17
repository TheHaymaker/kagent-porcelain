/**
 * What the New goal form (ADR 0020 section 9) offers and sends: who a goal
 * can be for, and the CreateGoal request for each way of starting it. Pure,
 * so it is tested without rendering.
 */
import type { MessageInitShape } from "@bufbuild/protobuf";
import { AppOrigin, AppStatus, type App } from "@/gen/workbench/v1/apps_pb";
import { BotStatus, type Bot } from "@/gen/workbench/v1/bots_pb";
import { CrewRole, type Crew } from "@/gen/workbench/v1/crews_pb";
import { AssigneeKind, VerificationKind, type CreateGoalRequestSchema } from "@/gen/workbench/v1/work_pb";
import type { BoardScope } from "./useBoard";

/** How a new goal starts: the builder's plan, one task for a bot, or no tasks yet. */
export type GoalPlan = "builder" | "bot" | "empty";

/** Who a goal is for: "" is the person alone, otherwise "app:<id>" or "crew:<id>". */
export type GoalFor = string;

export interface GoalForChoice {
  value: GoalFor;
  label: string;
  /** The crew whose bots take the goal's tasks: the crew itself, or a linked app's crew. */
  crewId: string;
}

/**
 * Who the person may set a goal for, by the rules CreateGoal applies: their
 * own apps, the linked apps of their crews (a linked app is its crew's), the
 * crews they belong to (any crew for a platform engineer), and themselves.
 */
export function goalForChoices(apps: App[], crews: Crew[], personId: string | undefined, platform: boolean): GoalForChoice[] {
  const mine = crews.filter((c) => !c.archived && (platform || c.callerRole !== CrewRole.UNSPECIFIED));
  const inCrew = new Set(mine.map((c) => c.id));
  const linked = (a: App) => a.origin === AppOrigin.LINKED;
  return [
    { value: "", label: "Just me", crewId: "" },
    ...apps
      .filter((a) => a.status !== AppStatus.ARCHIVED && (linked(a) ? inCrew.has(a.crewId) : !!personId && a.owner?.id === personId))
      .map((a) => ({ value: `app:${a.id}`, label: `App: ${a.name}`, crewId: linked(a) ? a.crewId : "" })),
    ...mine.map((c) => ({ value: `crew:${c.id}`, label: `Crew: ${c.name}`, crewId: c.id })),
  ];
}

/** The board's own app or crew, when the person may set its goals; otherwise themselves. */
export function defaultGoalFor(scope: BoardScope, choices: GoalForChoice[]): GoalFor {
  const want = scope.appId ? `app:${scope.appId}` : scope.crewId ? `crew:${scope.crewId}` : "";
  return choices.some((c) => c.value === want) ? want : "";
}

export function crewOf(goalFor: GoalFor): string {
  return goalFor.startsWith("crew:") ? goalFor.slice(5) : "";
}

/** The bots that can take a task now: the crew's active ones. */
export function assignableBots(bots: Bot[], crewId: string): Bot[] {
  return bots.filter((b) => b.crewId === crewId && b.status === BotStatus.ACTIVE);
}

export interface NewGoal {
  title: string;
  description: string;
  goalFor: GoalFor;
  plan: GoalPlan;
  /** The crew whose bots can take a task: the goal's crew, or its linked app's. */
  crewId: string;
  /** The bot's name, for a bot task. */
  bot: string;
  autoStart: boolean;
  /** The work item the goal was planned from, if any. */
  sourceWorkItemId?: string;
}

/** Why the form cannot be sent yet, or undefined when it can. */
export function goalProblem(g: NewGoal): string | undefined {
  if (!g.title.trim()) return "Give the goal a title.";
  if (g.plan === "bot" && !g.crewId) return "A bot task needs a crew: choose one of your crews.";
  if (g.plan === "bot" && !g.bot) return "Choose the bot that takes the task.";
  return undefined;
}

export function goalRequest(g: NewGoal): MessageInitShape<typeof CreateGoalRequestSchema> {
  const title = g.title.trim();
  const description = g.description.trim();
  return {
    title,
    description,
    appId: g.goalFor.startsWith("app:") ? g.goalFor.slice(4) : "",
    crewId: crewOf(g.goalFor),
    sourceWorkItemId: g.sourceWorkItemId ?? "",
    autoStart: g.autoStart,
    builderPhases: g.plan === "builder",
    // The bot's one task is the goal itself, and the person who asked signs it off.
    tasks:
      g.plan === "bot"
        ? [{ key: "task", title, instructions: description, assigneeKind: AssigneeKind.BOT, assignee: g.bot, verificationKind: VerificationKind.NONE }]
        : [],
  };
}
