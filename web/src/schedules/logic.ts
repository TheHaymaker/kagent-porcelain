/**
 * Schedules and on-call (P3.9): what kind of recurring job a kagent scheduled
 * run is, what state it is in, and which of a bot's milestones are shift
 * handovers. Kept apart from the page so it can be tested without rendering.
 */
import type { ScheduledRun } from "@/gen/kagent/api/v1/scheduled_runs_pb";
import { ScheduledRunExecutionState, type ScheduledRunExecution } from "@/gen/kagent/api/v1/scheduled_runs_pb";
import type { Bot, BotMilestone } from "@/gen/workbench/v1/bots_pb";
import type { ReportSchedule } from "@/gen/workbench/v1/schedules_pb";

export type JobKind = "report" | "bot" | "personal";
export type JobFilter = "all" | "report" | "bot" | "mine";

/** One recurring job: a scheduled run and what Workbench knows about it. */
export interface Job {
  run: ScheduledRun;
  kind: JobKind;
  /** The saved report this run sends, for a report. */
  report?: ReportSchedule;
  /** The bot that owns this run, for a bot run. */
  bot?: Bot;
}

export const JOB_FILTERS: { id: JobFilter; label: string }[] = [
  { id: "all", label: "All" },
  { id: "report", label: "Reports" },
  { id: "bot", label: "Bots" },
  { id: "mine", label: "Yours" },
];

/** A job the signed-in person set up: their own schedules and the reports they asked for (T5-36). */
function isMine(job: Job, me: string): boolean {
  return !!me && job.run.creator === me;
}

export const JOB_KIND_LABEL: Record<JobKind, string> = { report: "Report", bot: "Bot", personal: "Schedule" };

/** Joins kagent's runs with the reports and bots that own some of them. */
export function toJobs(runs: ScheduledRun[], reports: ReportSchedule[], bots: Bot[]): Job[] {
  return runs.map((run) => {
    const report = reports.find((r) => r.scheduleId === run.id);
    if (report) return { run, kind: "report", report };
    const bot = bots.find((b) => b.spec?.schedules.some((s) => s.scheduledRunId === run.id));
    if (bot) return { run, kind: "bot", bot };
    return { run, kind: "personal" };
  });
}

export function jobName(job: Job): string {
  return job.run.config?.name || job.report?.title || "Untitled schedule";
}

export function jobCounts(jobs: Job[], me = ""): Record<JobFilter, number> {
  return {
    all: jobs.length,
    report: jobs.filter((j) => j.kind === "report").length,
    bot: jobs.filter((j) => j.kind === "bot").length,
    mine: jobs.filter((j) => isMine(j, me)).length,
  };
}

/** The filter pill and the search box together; search matches the name, what it does and who runs it. */
export function filterJobs(jobs: Job[], filter: JobFilter, query: string, me = ""): Job[] {
  const q = query.trim().toLowerCase();
  return jobs.filter((j) => {
    if (filter === "mine" ? !isMine(j, me) : filter !== "all" && j.kind !== filter) return false;
    if (!q) return true;
    return [jobName(j), j.run.config?.prompt, j.report?.question, j.report?.source, j.bot?.name, j.bot?.spec?.displayName, JOB_KIND_LABEL[j.kind]]
      .some((t) => t?.toLowerCase().includes(q));
  });
}

export interface JobState {
  label: string;
  tone: "success" | "neutral" | "warning";
  /** Why a held job is waiting. */
  reason?: string;
}

/** On hold (a report waiting for a check) wins over paused, which wins over active. */
export function jobState(job: Job): JobState {
  const hold = job.report?.holdReason;
  if (hold) return { label: "On hold", tone: "warning", reason: hold };
  if (job.run.config?.paused) return { label: "Paused", tone: "neutral" };
  return { label: "Active", tone: "success" };
}

/** Who runs the job, in words: the bot, or the agent's name without its namespace. */
export function jobRunner(job: Job): string {
  if (job.bot) return job.bot.spec?.displayName || job.bot.name;
  if (job.kind === "report") return "Analyst";
  return job.run.agent?.name ?? "";
}

const EXECUTION_STATE: Record<number, string> = {
  [ScheduledRunExecutionState.PENDING]: "starting",
  [ScheduledRunExecutionState.RUNNING]: "running now",
  [ScheduledRunExecutionState.SUCCEEDED]: "finished",
  [ScheduledRunExecutionState.FAILED]: "failed",
  [ScheduledRunExecutionState.TIMED_OUT]: "ran out of time",
};

/** How a run's last execution ended, in words. */
export function executionOutcome(e: ScheduledRunExecution): string {
  const state = EXECUTION_STATE[e.state] ?? "started";
  return e.failureReason && (e.state === ScheduledRunExecutionState.FAILED || e.state === ScheduledRunExecutionState.TIMED_OUT) ? `${state}: ${e.failureReason}` : state;
}

/** A bot that writes shift handovers: it has a schedule named for one (the On-call investigator's morning- and evening-handover). */
export function writesHandovers(bot: Bot): boolean {
  return bot.spec?.schedules.some((s) => /handover/i.test(s.name)) ?? false;
}

/** The bot's handover notes (milestones titled "Handover ..."), newest first. */
export function handovers(bot: Bot, limit = 2): BotMilestone[] {
  const at = (m: BotMilestone) => Number(m.updatedAt?.seconds ?? 0n);
  return (bot.spec?.milestones ?? [])
    .filter((m) => /^handover\b/i.test(m.title.trim()))
    .sort((a, b) => at(b) - at(a))
    .slice(0, limit);
}
