import { describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { BoardColumnSchema, BoardSchema, GoalSchema, TaskStatus, VerificationKind, WorkTaskSchema } from "@/gen/workbench/v1/work_pb";
import { ME, OTHER } from "@/test/fixtures";
import { actorLabel, boardColumns, checkLabel, everyLabel, formatToolGrants, isBotChangeFor, nothingChanges, parseToolGrants, readEvidence, taskActions } from "./logic";
import { withTask } from "./useBoard";

const goal = create(GoalSchema, { id: "g1", requester: ME });
const task = (status: TaskStatus, init: Partial<{ verificationKind: VerificationKind; verifiesTaskId: string }> = {}) =>
  create(WorkTaskSchema, { id: "t1", goalId: "g1", status, verificationKind: VerificationKind.CHECKS, ...init });
const requester = { personId: ME.id, platform: false };
const platform = { personId: OTHER.id, platform: true };
const stranger = { personId: OTHER.id, platform: false };

describe("task actions", () => {
  it("lets the requester or a platform engineer start, cancel and retry, by status", () => {
    expect(taskActions(task(TaskStatus.READY), goal, requester)).toMatchObject({ start: true, cancel: true, retry: false });
    expect(taskActions(task(TaskStatus.RUNNING), goal, platform)).toMatchObject({ start: false, cancel: true, retry: false });
    expect(taskActions(task(TaskStatus.FAILED), goal, requester)).toMatchObject({ start: false, cancel: false, retry: true });
    expect(taskActions(task(TaskStatus.CANCELLED), goal, platform)).toMatchObject({ retry: true });
    expect(taskActions(task(TaskStatus.DONE), goal, requester)).toEqual({ start: false, cancel: false, retry: false, record: undefined });
  });

  it("offers nothing to someone the goal is not for", () => {
    expect(taskActions(task(TaskStatus.READY), goal, stranger)).toEqual({ start: false, cancel: false, retry: false });
    expect(taskActions(task(TaskStatus.AWAITING_VERIFICATION, { verificationKind: VerificationKind.NONE }), goal, stranger).record).toBeUndefined();
  });

  it("lets the requester sign off only tasks with no agent check; platform engineers record any check", () => {
    const awaiting = (kind: VerificationKind) => task(TaskStatus.AWAITING_VERIFICATION, { verificationKind: kind });
    expect(taskActions(awaiting(VerificationKind.NONE), goal, requester).record).toBe("signoff");
    expect(taskActions(awaiting(VerificationKind.VERIFIER), goal, requester).record).toBeUndefined();
    expect(taskActions(awaiting(VerificationKind.VERIFIER), goal, platform).record).toBe("any");
    // A check task's result is recorded on the task it checks.
    expect(taskActions(task(TaskStatus.AWAITING_VERIFICATION, { verifiesTaskId: "t0" }), goal, platform).record).toBeUndefined();
  });
});

describe("check evidence", () => {
  it("reads the Verifier's screenshots, steps and page links, and keeps only https links", () => {
    const ev = readEvidence({
      steps: [{ step: "Add an expense", result: "pass", observed: "It shows" }],
      evidence: [
        { ref: "sha256:abc", kind: "screenshot", caption: "List after adding", url: "https://app.example.com/list" },
        { ref: "sha256:def", kind: "screenshot", caption: "Sneaky", url: "javascript:alert(1)" },
      ],
      mustFix: ["Totals show NaN"],
      buildId: "b-1",
      links: ["http://insecure.example.com", "https://ci.example.com/b/1"],
    });
    expect(ev.items).toEqual([
      { kind: "screenshot", caption: "List after adding", ref: "sha256:abc", href: "https://app.example.com/list" },
      { kind: "screenshot", caption: "Sneaky", ref: "sha256:def", href: undefined },
      { kind: "link", caption: "ci.example.com/b/1", href: "https://ci.example.com/b/1" },
    ]);
    expect(ev.steps).toEqual([{ step: "Add an expense", result: "pass", observed: "It shows" }]);
    expect(ev.mustFix).toEqual(["Totals show NaN"]);
    expect(ev.buildId).toBe("b-1");
  });

  it("reads a plain list of screenshots, as links when they are https and as refs otherwise", () => {
    const ev = readEvidence({ screenshots: ["s1.png", "https://store.example.com/s2.png"] });
    expect(ev.items).toEqual([
      { kind: "screenshot", caption: "Screenshot 1", href: undefined, ref: "s1.png" },
      { kind: "screenshot", caption: "Screenshot 2", href: "https://store.example.com/s2.png", ref: undefined },
    ]);
    expect(readEvidence(undefined).items).toEqual([]);
  });
});

describe("bots", () => {
  it("round-trips tool grants through the edit box", () => {
    const grants = parseToolGrants("gitlab-mcp: gitlab_get_file, gitlab_create_branch\n\nbuild-mcp:build_run_checks\nempty:\n");
    expect(grants).toEqual([
      { server: "gitlab-mcp", tools: ["gitlab_get_file", "gitlab_create_branch"] },
      { server: "build-mcp", tools: ["build_run_checks"] },
    ]);
    expect(parseToolGrants(formatToolGrants(grants))).toEqual(grants);
  });

  it("recognises a bot_change approval for one bot, with or without a server prefix", () => {
    expect(isBotChangeFor({ name: "bot_request_change", args: { botId: "b1" } }, "b1")).toBe(true);
    expect(isBotChangeFor({ name: "workbench_bot_request_change", args: { botId: "b1" } }, "b1")).toBe(true);
    expect(isBotChangeFor({ name: "bot_request_change", args: { botId: "b2" } }, "b1")).toBe(false);
    expect(isBotChangeFor({ name: "create_bucket", args: { botId: "b1" } }, "b1")).toBe(false);
  });

  it("describes heartbeat intervals", () => {
    expect(everyLabel(900)).toBe("every 15 minutes");
    expect(everyLabel(3600)).toBe("every hour");
    expect(everyLabel(7200)).toBe("every 2 hours");
  });
});

describe("board updates", () => {
  it("moves a task the server returned to its new column", () => {
    const ready = create(WorkTaskSchema, { id: "t1", status: TaskStatus.READY, position: 2 });
    const other = create(WorkTaskSchema, { id: "t2", status: TaskStatus.RUNNING, position: 1 });
    const board = create(BoardSchema, {
      columns: [create(BoardColumnSchema, { status: TaskStatus.READY, tasks: [ready] }), create(BoardColumnSchema, { status: TaskStatus.RUNNING, tasks: [other] })],
    });
    const next = withTask(board, { ...ready, status: TaskStatus.RUNNING });
    const col = (s: TaskStatus) => next.columns.find((c) => c.status === s)!.tasks.map((t) => t.id);
    expect(col(TaskStatus.READY)).toEqual([]);
    expect(col(TaskStatus.RUNNING)).toEqual(["t2", "t1"]);
    expect(next.columns).toHaveLength(7);
  });
});

describe("ignoring an Inbox item (T5-39)", () => {
  it("says nothing changes where the items came from, by name when there is one source", () => {
    expect(nothingChanges(["gitlab"])).toBe("Nothing changes in GitLab.");
    expect(nothingChanges(["teams", "teams"])).toBe("Nothing changes in Teams.");
    expect(nothingChanges(["gitlab", "grafana"])).toBe("Nothing changes where they came from.");
    expect(nothingChanges([])).toBe("Nothing changes where they came from.");
  });
});

describe("who did it and what checks a task", () => {
  it("names Workbench's helpers plainly and drops namespaces", () => {
    expect(actorLabel("agent:workbench/planner")).toBe("the planner");
    expect(actorLabel("agent:workbench/verifier", true)).toBe("The Verifier");
    expect(actorLabel("bot:crew-payments/ci-watcher")).toBe("ci-watcher (bot)");
  });

  it("says whose sign-off a task waits on", () => {
    expect(checkLabel(VerificationKind.NONE, goal, ME.id)).toBe("Your sign-off");
    expect(checkLabel(VerificationKind.NONE, goal, OTHER.id)).toBe(`Sign-off by ${ME.displayName}`);
    expect(checkLabel(VerificationKind.CHECKS, goal, ME.id)).toBe("Tests");
  });
});

describe("board columns", () => {
  it("keeps every column but Failed and Cancelled, which show only once something is in them", () => {
    const statuses = (tasks: { status: TaskStatus }[]) => boardColumns(tasks).map((c) => TaskStatus[c.status]);
    expect(statuses([])).toEqual(["PENDING", "READY", "RUNNING", "AWAITING_VERIFICATION", "DONE"]);
    expect(statuses([task(TaskStatus.CANCELLED)])).toEqual(["PENDING", "READY", "RUNNING", "AWAITING_VERIFICATION", "DONE", "CANCELLED"]);
    expect(boardColumns([task(TaskStatus.FAILED), task(TaskStatus.READY)]).find((c) => c.status === TaskStatus.FAILED)?.tasks).toHaveLength(1);
  });
});
