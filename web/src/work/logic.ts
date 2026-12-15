/**
 * What the work board, bots and work item screens draw from the server's
 * records: labels, tones, which actions to offer, and what a check's evidence
 * links to. Pure, so it is tested without rendering.
 */
import type { JsonObject, JsonValue } from "@bufbuild/protobuf";
import { AppStatus, type App } from "@/gen/workbench/v1/apps_pb";
import { BotRunOutcome, BotRunTrigger, BotStatus } from "@/gen/workbench/v1/bots_pb";
import { AssigneeKind, GoalStatus, TaskStatus, VerificationKind, VerificationOutcome, type Goal, type WorkTask } from "@/gen/workbench/v1/work_pb";
import { personName, safeHttpsUrl, type Tone } from "@/lib/format";
import { helperName } from "./helperName";

/**
 * The apps the work board offers: every app in the catalogue the person can
 * see, not only those with goals yet (a board with no work says so). Apps
 * belong to a person, not a crew, so crew boards are chosen separately.
 * Apps with work come first, then the person's own, each in the order the
 * server sent them; archived apps are left out unless they have work.
 */
export function boardApps(apps: App[], goals: Goal[], personId: string | undefined): App[] {
  const withWork = new Set(goals.map((g) => g.appId).filter(Boolean));
  const rank = (a: App) => (withWork.has(a.id) ? 0 : personId && a.owner?.id === personId ? 1 : 2);
  return apps
    .filter((a) => a.status !== AppStatus.ARCHIVED || withWork.has(a.id))
    .map((a, i) => ({ a, i }))
    .sort((x, y) => rank(x.a) - rank(y.a) || x.i - y.i)
    .map((x) => x.a);
}

/** The board's columns, in the order the server sends them. */
export const COLUMNS: TaskStatus[] = [
  TaskStatus.PENDING,
  TaskStatus.READY,
  TaskStatus.RUNNING,
  TaskStatus.AWAITING_VERIFICATION,
  TaskStatus.DONE,
  TaskStatus.FAILED,
  TaskStatus.CANCELLED,
];

export const TASK_STATUS_LABEL: Record<TaskStatus, string> = {
  [TaskStatus.UNSPECIFIED]: "Unknown",
  [TaskStatus.PENDING]: "Waiting",
  [TaskStatus.READY]: "Ready",
  [TaskStatus.RUNNING]: "Running",
  [TaskStatus.AWAITING_VERIFICATION]: "Being checked",
  [TaskStatus.DONE]: "Done",
  [TaskStatus.FAILED]: "Failed",
  [TaskStatus.CANCELLED]: "Cancelled",
};

/** One line under each board column's heading, saying what a task there is waiting on. */
export const COLUMN_HINT: Record<TaskStatus, string> = {
  [TaskStatus.UNSPECIFIED]: "",
  [TaskStatus.PENDING]: "Waits for an earlier task",
  [TaskStatus.READY]: "Can start. Press Start.",
  [TaskStatus.RUNNING]: "An agent or bot is on it",
  [TaskStatus.AWAITING_VERIFICATION]: "Finished, now being checked",
  [TaskStatus.DONE]: "Passed its check",
  [TaskStatus.FAILED]: "Didn't pass. Retry or cancel it.",
  [TaskStatus.CANCELLED]: "Stopped by someone",
};

/** Said beside who is doing a task, since a card names an agent or a bot. */
export const AGENT_OR_BOT_HINT =
  "Agents are Workbench's own helpers: planner, builder, tester, reviewer and Verifier. Bots belong to your crew and do one job each.";

/** Columns left off the board while nothing is in them. */
export const HIDDEN_WHEN_EMPTY: ReadonlySet<TaskStatus> = new Set([TaskStatus.FAILED, TaskStatus.CANCELLED]);

/** The columns a set of tasks shows, each with its tasks: every column but Failed and Cancelled while they are empty. */
export function boardColumns<T extends { status: TaskStatus }>(tasks: readonly T[]): { status: TaskStatus; tasks: T[] }[] {
  return COLUMNS.map((status) => ({ status, tasks: tasks.filter((t) => t.status === status) })).filter((c) => c.tasks.length > 0 || !HIDDEN_WHEN_EMPTY.has(c.status));
}

export const TASK_STATUS_TONE: Record<TaskStatus, Tone> = {
  [TaskStatus.UNSPECIFIED]: "neutral",
  [TaskStatus.PENDING]: "neutral",
  [TaskStatus.READY]: "info",
  [TaskStatus.RUNNING]: "info",
  [TaskStatus.AWAITING_VERIFICATION]: "warning",
  [TaskStatus.DONE]: "success",
  [TaskStatus.FAILED]: "danger",
  [TaskStatus.CANCELLED]: "neutral",
};

export const GOAL_STATUS_LABEL: Record<GoalStatus, string> = {
  [GoalStatus.UNSPECIFIED]: "Unknown",
  [GoalStatus.OPEN]: "Open",
  [GoalStatus.DONE]: "Done",
  [GoalStatus.FAILED]: "Failed",
  [GoalStatus.CANCELLED]: "Cancelled",
};

export const GOAL_STATUS_TONE: Record<GoalStatus, Tone> = {
  [GoalStatus.UNSPECIFIED]: "neutral",
  [GoalStatus.OPEN]: "info",
  [GoalStatus.DONE]: "success",
  [GoalStatus.FAILED]: "danger",
  [GoalStatus.CANCELLED]: "neutral",
};

export const CHECK_LABEL: Record<VerificationKind, string> = {
  [VerificationKind.UNSPECIFIED]: "Check",
  [VerificationKind.CHECKS]: "Tests",
  [VerificationKind.REVIEWER]: "Reviewer",
  [VerificationKind.VERIFIER]: "Verifier",
  [VerificationKind.NONE]: "Sign-off",
};

/**
 * A task's check as its viewer reads it. A task with no agent check waits on
 * the person who asked for the goal: "Your sign-off" to them, "Sign-off by
 * Dana" to anyone else.
 */
export function checkLabel(kind: VerificationKind, goal: Goal | undefined, myId: string): string {
  if (kind !== VerificationKind.NONE || !goal?.requester) return CHECK_LABEL[kind];
  return myId && goal.requester.id === myId ? "Your sign-off" : `Sign-off by ${personName(goal.requester)}`;
}

export const OUTCOME_LABEL: Record<VerificationOutcome, string> = {
  [VerificationOutcome.UNSPECIFIED]: "Not checked yet",
  [VerificationOutcome.PASSED]: "Passed",
  [VerificationOutcome.FAILED]: "Failed",
};

export const BOT_STATUS_LABEL: Record<BotStatus, string> = {
  [BotStatus.UNSPECIFIED]: "Unknown",
  [BotStatus.DRAFT]: "Not turned on",
  [BotStatus.ACTIVE]: "Active",
  [BotStatus.PAUSED]: "Paused",
  [BotStatus.RETIRED]: "Retired",
};

export const BOT_STATUS_TONE: Record<BotStatus, Tone> = {
  [BotStatus.UNSPECIFIED]: "neutral",
  [BotStatus.DRAFT]: "info",
  [BotStatus.ACTIVE]: "success",
  [BotStatus.PAUSED]: "warning",
  [BotStatus.RETIRED]: "neutral",
};

export const RUN_TRIGGER_LABEL: Record<BotRunTrigger, string> = {
  [BotRunTrigger.UNSPECIFIED]: "Run",
  [BotRunTrigger.WORK_ITEM]: "Work item",
  [BotRunTrigger.SCHEDULE]: "Schedule",
  [BotRunTrigger.HEARTBEAT]: "Heartbeat",
  [BotRunTrigger.MANUAL]: "Started by hand",
  [BotRunTrigger.APPROVAL]: "Approval review",
};

export const RUN_OUTCOME_LABEL: Record<BotRunOutcome, string> = {
  [BotRunOutcome.UNSPECIFIED]: "Unknown",
  [BotRunOutcome.RUNNING]: "Running",
  [BotRunOutcome.SUCCEEDED]: "Succeeded",
  [BotRunOutcome.FAILED]: "Failed",
  [BotRunOutcome.TIMED_OUT]: "Timed out",
};

export const RUN_OUTCOME_TONE: Record<BotRunOutcome, Tone> = {
  [BotRunOutcome.UNSPECIFIED]: "neutral",
  [BotRunOutcome.RUNNING]: "info",
  [BotRunOutcome.SUCCEEDED]: "success",
  [BotRunOutcome.FAILED]: "danger",
  [BotRunOutcome.TIMED_OUT]: "warning",
};

/** Work item statuses are free text on the wire; these are the ones the server writes. */
export const WORK_ITEM_STATUSES = ["received", "routed", "started", "unrouted", "ignored", "failed"] as const;
export const WORK_ITEM_SOURCES = ["gitlab", "jira", "cloudmonitoring", "grafana", "teams"] as const;

export function workItemStatusTone(status: string): Tone {
  switch (status) {
    case "started":
      return "success";
    case "routed":
    case "received":
      return "info";
    case "unrouted":
      return "warning";
    case "failed":
      return "danger";
    default:
      return "neutral";
  }
}

const SOURCE_LABEL: Record<string, string> = {
  gitlab: "GitLab",
  jira: "Jira",
  cloudmonitoring: "Cloud Monitoring",
  grafana: "Grafana",
  teams: "Teams",
};
export const sourceLabel = (source: string): string => SOURCE_LABEL[source] ?? source;

/**
 * What ignoring leaves alone, named after where the items came from (T5-39):
 * an alert or a Teams message is not an issue that stays open.
 */
export function nothingChanges(sources: readonly string[]): string {
  const unique = [...new Set(sources.filter(Boolean))];
  return unique.length === 1 ? `Nothing changes in ${sourceLabel(unique[0]!)}.` : "Nothing changes where they came from.";
}

/** What the list and the item page both say after an ignore and after its undo. */
export const IGNORED_MESSAGE = "Ignored. You can undo it.";
export const UNDONE_MESSAGE = "Taken back: it waits for a person.";

export function capitalize(text: string): string {
  return text ? text[0]!.toUpperCase() + text.slice(1) : text;
}

/**
 * "bot:ci-watcher", "agent:workbench/planner" or a person ID, for people.
 * Workbench's helpers read as "the planner", and nothing shows a namespace.
 * `start` capitalizes it for the start of a line.
 */
export function actorLabel(id: string, start = false): string {
  const label = id.startsWith("bot:")
    ? `${id.slice(4).split("/").pop()} (bot)`
    : id.startsWith("agent:")
      ? helperName(id.slice(6))
      : id.startsWith("system:")
        ? "Workbench"
        : id;
  return start ? capitalize(label) : label;
}

export function assigneeLabel(task: WorkTask): string {
  if (!task.assignee) return "Unassigned";
  return task.assigneeKind === AssigneeKind.BOT ? task.assignee : task.assignee.split("/").pop() || task.assignee;
}

export interface TaskActor {
  personId: string;
  platform: boolean;
}

export interface TaskActions {
  start: boolean;
  cancel: boolean;
  retry: boolean;
  /** "any": a platform engineer records any kind of check; "signoff": the requester signs off a task with no agent check. */
  record?: "any" | "signoff";
}

/**
 * Mirrors the conductor's rules: the person the goal is for, or a platform
 * engineer, starts, cancels and retries; only a platform engineer records an
 * agent check from outside, and the requester signs off tasks without one.
 */
export function taskActions(task: WorkTask, goal: Goal | undefined, actor: TaskActor): TaskActions {
  const mayAct = actor.platform || (!!actor.personId && goal?.requester?.id === actor.personId);
  const none: TaskActions = { start: false, cancel: false, retry: false };
  if (!mayAct) return none;
  const s = task.status;
  let record: TaskActions["record"];
  if (s === TaskStatus.AWAITING_VERIFICATION && !task.verifiesTaskId) {
    if (actor.platform) record = "any";
    else if (task.verificationKind === VerificationKind.NONE) record = "signoff";
  }
  return {
    start: s === TaskStatus.READY,
    cancel: s === TaskStatus.PENDING || s === TaskStatus.READY || s === TaskStatus.RUNNING || s === TaskStatus.AWAITING_VERIFICATION,
    retry: s === TaskStatus.FAILED || s === TaskStatus.CANCELLED,
    record,
  };
}

export interface EvidenceItem {
  kind: string;
  caption: string;
  /** Content reference of a screenshot (sha256:…), when there is no link. */
  ref?: string;
  /** An https link the evidence points to: the page that was checked, a build, a pipeline. */
  href?: string;
}

export interface EvidenceStep {
  step: string;
  result: string;
  observed: string;
}

export interface EvidenceView {
  items: EvidenceItem[];
  steps: EvidenceStep[];
  mustFix: string[];
  buildId?: string;
}

const str = (v: JsonValue | undefined): string => (typeof v === "string" ? v : typeof v === "number" ? String(v) : "");
const obj = (v: JsonValue | undefined): JsonObject | undefined => (v && typeof v === "object" && !Array.isArray(v) ? v : undefined);

/**
 * Reads a check's evidence: the Verifier's `{evidence: [{ref, kind, caption,
 * url}], steps}`, a test run's `buildId`, a reviewer's `mustFix`, or plain
 * `links`/`screenshots` lists. Only https links come out as links.
 */
export function readEvidence(evidence: JsonObject | undefined): EvidenceView {
  const view: EvidenceView = { items: [], steps: [], mustFix: [] };
  if (!evidence) return view;
  const list = (key: string): JsonValue[] => {
    const v = evidence[key];
    return Array.isArray(v) ? v : [];
  };
  for (const e of list("evidence")) {
    const o = obj(e);
    if (!o) continue;
    view.items.push({ kind: str(o.kind) || "evidence", caption: str(o.caption) || str(o.kind) || "Evidence", ref: str(o.ref) || undefined, href: safeHttpsUrl(o.url) });
  }
  list("screenshots").forEach((s, i) => {
    const o = obj(s);
    const href = safeHttpsUrl(o ? o.url : s);
    view.items.push({ kind: "screenshot", caption: (o && str(o.caption)) || `Screenshot ${i + 1}`, href, ref: href ? undefined : (o ? str(o.ref) : str(s)) || undefined });
  });
  for (const l of list("links")) {
    const o = obj(l);
    const href = safeHttpsUrl(o ? o.url : l);
    if (href) view.items.push({ kind: "link", caption: (o && str(o.label)) || href.replace(/^https:\/\//, ""), href });
  }
  for (const s of list("steps")) {
    const o = obj(s);
    if (o) view.steps.push({ step: str(o.step), result: str(o.result), observed: str(o.observed) });
  }
  for (const m of [...list("mustFix"), ...list("must_fix")]) if (typeof m === "string") view.mustFix.push(m);
  view.buildId = str(evidence.buildId) || str(evidence.build_id) || undefined;
  return view;
}

/** Durations come as seconds; heartbeats are minutes or hours. */
export function everyLabel(seconds: number): string {
  if (!seconds) return "";
  if (seconds % 3600 === 0) return seconds === 3600 ? "every hour" : `every ${seconds / 3600} hours`;
  if (seconds % 60 === 0) return seconds === 60 ? "every minute" : `every ${seconds / 60} minutes`;
  return `every ${seconds} seconds`;
}

/** Parses "server: tool_a, tool_b" lines, one MCP server per line. */
export function parseToolGrants(text: string): { server: string; tools: string[] }[] {
  return text
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean)
    .map((line) => {
      const [server = "", rest = ""] = line.split(/:(.*)/s);
      return { server: server.trim(), tools: rest.split(",").map((t) => t.trim()).filter(Boolean) };
    })
    .filter((g) => g.server && g.tools.length > 0);
}

export function formatToolGrants(grants: readonly { server: string; tools: readonly string[] }[]): string {
  return grants.map((g) => `${g.server}: ${g.tools.join(", ")}`).join("\n");
}

/** A bot_change approval is a bot_request_change call (optionally server-prefixed) naming the bot. */
export function isBotChangeFor(call: { name: string; args?: JsonObject }, botId: string): boolean {
  return /(^|[_-])bot_request_change$/.test(call.name) && call.args?.botId === botId;
}

/**
 * A goal's board in chat (the Board card, P2.6): the goal's own steps in
 * five lanes, with Failed or cancelled first so a failure is
 * never out of sight. Check tasks are not steps; their results show
 * as the checked step's check counts.
 */
export type LaneKey = "todo" | "doing" | "checking" | "done" | "attention";

export interface Lane {
  key: LaneKey;
  label: string;
  tasks: WorkTask[];
}

const LANE_OF: Record<TaskStatus, LaneKey> = {
  [TaskStatus.UNSPECIFIED]: "todo",
  [TaskStatus.PENDING]: "todo",
  [TaskStatus.READY]: "todo",
  [TaskStatus.RUNNING]: "doing",
  [TaskStatus.AWAITING_VERIFICATION]: "checking",
  [TaskStatus.DONE]: "done",
  [TaskStatus.FAILED]: "attention",
  [TaskStatus.CANCELLED]: "attention",
};

export const LANE_LABEL: Record<LaneKey, string> = {
  todo: "Waiting or ready",
  doing: "Running",
  checking: "Being checked",
  done: "Done",
  attention: "Failed or cancelled",
};

const LANE_ORDER: LaneKey[] = ["attention", "todo", "doing", "checking", "done"];

/** The goal's steps by lane, in plan order; "Failed or cancelled" only when something is in it. */
export function goalLanes(tasks: readonly WorkTask[], goalId: string): Lane[] {
  const steps = tasks.filter((t) => t.goalId === goalId && !t.verifiesTaskId).sort((a, b) => a.position - b.position);
  return LANE_ORDER.map((key) => ({ key, label: LANE_LABEL[key], tasks: steps.filter((t) => LANE_OF[t.status] === key) })).filter(
    (l) => l.key !== "attention" || l.tasks.length > 0,
  );
}

/** How many of a step's checks have passed, of those recorded for its current attempt. */
export function checkCounts(task: WorkTask): { passed: number; total: number } {
  const checks = task.verification?.checks ?? [];
  return { passed: checks.filter((c) => c.passed).length, total: checks.length };
}

const ROLE_LABEL: Record<string, string> = { planner: "Planner", builder: "Builder", tester: "Tester", reviewer: "Reviewer", verifier: "Verifier" };

/** A task's role chip: the agent role it belongs to, or its stage ("phase-2" reads as "Stage 2"). */
export function phaseLabel(phase: string): string {
  const p = phase.trim();
  const role = ROLE_LABEL[p.toLowerCase()];
  if (role) return role;
  const n = p.match(/^phase[\s_-]*(\d+)$/i);
  return n ? `Stage ${n[1]}` : p;
}
