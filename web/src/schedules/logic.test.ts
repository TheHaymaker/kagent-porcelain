import { describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { ScheduledRunExecutionSchema, ScheduledRunExecutionState, ScheduledRunSchema } from "@/gen/kagent/api/v1/scheduled_runs_pb";
import { BotSchema } from "@/gen/workbench/v1/bots_pb";
import { ReportScheduleSchema } from "@/gen/workbench/v1/schedules_pb";
import { executionOutcome, filterJobs, handovers, jobCounts, jobRunner, jobState, toJobs, writesHandovers } from "./logic";

const run = (id: string, name: string, paused = false) => create(ScheduledRunSchema, { id, agent: { namespace: "kagent", name: "workbench-builder" }, config: { name, schedule: "0 8 * * 1", prompt: `Do ${name}`, paused } });

describe("recurring jobs", () => {
  const report = create(ReportScheduleSchema, { id: "rs_1", title: "No-shows by office", scheduleId: "sr_report", source: "bookings.visits", question: "No-shows per office?" });
  const deps = create(BotSchema, { id: "bot_deps", name: "dependency-maintainer", spec: { displayName: "Dependency maintainer", schedules: [{ name: "weekly", scheduledRunId: "sr_bot" }] } });
  const jobs = toJobs([run("sr_report", "No-shows by office"), run("sr_bot", "weekly"), run("sr_mine", "Stale MRs", true)], [report], [deps]);

  it("sorts each run into a report, a bot run or a person's own schedule", () => {
    expect(jobs.map((j) => j.kind)).toEqual(["report", "bot", "personal"]);
    expect(jobCounts(jobs)).toEqual({ all: 3, report: 1, bot: 1, mine: 0 });
    expect(jobs.map(jobRunner)).toEqual(["Analyst", "Dependency maintainer", "workbench-builder"]);
  });

  it("filters by kind and by words in the name, the question, the source or the bot", () => {
    expect(filterJobs(jobs, "report", "").map((j) => j.run.id)).toEqual(["sr_report"]);
    expect(filterJobs(jobs, "all", "BOOKINGS").map((j) => j.run.id)).toEqual(["sr_report"]);
    expect(filterJobs(jobs, "all", "dependency").map((j) => j.run.id)).toEqual(["sr_bot"]);
    expect(filterJobs(jobs, "bot", "stale")).toEqual([]);
    // Yours: the ones the signed-in person set up (T5-36).
    const mine = toJobs([create(ScheduledRunSchema, { id: "sr_me", creator: "p_me", config: { name: "Mine" } }), run("sr_other", "Other")], [], []);
    expect(filterJobs(mine, "mine", "", "p_me").map((j) => j.run.id)).toEqual(["sr_me"]);
    expect(jobCounts(mine, "p_me").mine).toBe(1);
    expect(filterJobs(mine, "mine", "")).toEqual([]);
  });

  it("says a held report is waiting and why, before paused or active", () => {
    expect(jobState(jobs[0]!)).toEqual({ label: "Active", tone: "success" });
    expect(jobState(jobs[2]!)).toEqual({ label: "Paused", tone: "neutral" });
    const held = { ...jobs[0]!, report: create(ReportScheduleSchema, { ...report, holdReason: "Waiting for the Data steward to check the new office column." }) };
    expect(jobState(held)).toEqual({ label: "On hold", tone: "warning", reason: "Waiting for the Data steward to check the new office column." });
  });

  it("puts a last run's outcome in words", () => {
    expect(executionOutcome(create(ScheduledRunExecutionSchema, { state: ScheduledRunExecutionState.SUCCEEDED }))).toBe("finished");
    expect(executionOutcome(create(ScheduledRunExecutionSchema, { state: ScheduledRunExecutionState.FAILED, failureReason: "the agent is not ready" }))).toBe("failed: the agent is not ready");
    expect(executionOutcome(create(ScheduledRunExecutionSchema, { state: ScheduledRunExecutionState.RUNNING, failureReason: "stale" }))).toBe("running now");
  });
});

describe("shift handovers", () => {
  const ts = (s: number) => ({ seconds: BigInt(s), nanos: 0 });
  const oncall = create(BotSchema, {
    id: "bot_oncall",
    name: "oncall-investigator",
    spec: {
      schedules: [{ name: "morning-handover" }, { name: "evening-handover" }],
      milestones: [
        { id: "m1", title: "Handover 10 Dec evening", updatedAt: ts(100) },
        { id: "m2", title: "payments-latency 11 Dec", updatedAt: ts(250) },
        { id: "m3", title: "Handover 11 Dec morning", updatedAt: ts(200) },
        { id: "m4", title: "handover 11 Dec evening", updatedAt: ts(300) },
      ],
    },
  });

  it("finds the bots that write handovers by their schedules", () => {
    expect(writesHandovers(oncall)).toBe(true);
    expect(writesHandovers(create(BotSchema, { spec: { schedules: [{ name: "weekly-bumps" }] } }))).toBe(false);
    expect(writesHandovers(create(BotSchema, {}))).toBe(false);
  });

  it("keeps the newest two handover notes and leaves other milestones out", () => {
    expect(handovers(oncall).map((m) => m.id)).toEqual(["m4", "m3"]);
    expect(handovers(oncall, 5).map((m) => m.id)).toEqual(["m4", "m3", "m1"]);
  });
});
