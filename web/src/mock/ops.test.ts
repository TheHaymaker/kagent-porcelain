/**
 * The crew-era services in mock mode, through the generated clients and the
 * router transport: the board streams, and the mock keeps the server's
 * permission rules, so the screens' role gating is exercised for real.
 */
import { afterEach, describe, expect, it } from "vitest";
import { setApiTransport } from "@/api/transport";
import { api } from "@/api/clients";
import { BotStatus } from "@/gen/workbench/v1/bots_pb";
import { TaskStatus, VerificationKind } from "@/gen/workbench/v1/work_pb";
import { InboxView } from "@/gen/workbench/v1/approvals_pb";
import { createMockTransport } from "./transport";
import { resetMockWorld } from "./world";
import { applyPersona, readPersona } from "./persona";

afterEach(() => setApiTransport(undefined));

function setup(persona: "requester" | "platform" = "requester") {
  const world = resetMockWorld(0);
  applyPersona(world, persona);
  setApiTransport(createMockTransport(world));
  return world;
}

const column = (board: { columns: { status: TaskStatus; tasks: { id: string }[] }[] } | undefined, status: TaskStatus) =>
  board?.columns.find((c) => c.status === status)?.tasks.map((t) => t.id) ?? [];

describe("mock work ledger", () => {
  it("streams the board, then again when a task starts", async () => {
    setup();
    const controller = new AbortController();
    const stream = api.work.watchBoard({ appId: "app_invoice" }, { signal: controller.signal })[Symbol.asyncIterator]();
    const first = (await stream.next()).value!.board!;
    expect(first.goals.map((g: { id: string }) => g.id)).toEqual(["goal_invoice_summary"]);
    expect(column(first, TaskStatus.READY)).toEqual(["wt_inv_teams"]);
    for (const status of [TaskStatus.PENDING, TaskStatus.RUNNING, TaskStatus.AWAITING_VERIFICATION, TaskStatus.DONE, TaskStatus.FAILED, TaskStatus.CANCELLED]) {
      expect(column(first, status).length).toBeGreaterThan(0);
    }

    const next = stream.next();
    const { task } = await api.work.startTask({ taskId: "wt_inv_teams" });
    expect(task?.status).toBe(TaskStatus.RUNNING);
    expect(task?.sessionId).not.toBe("");
    const second = (await next).value!.board!;
    expect(column(second, TaskStatus.RUNNING)).toContain("wt_inv_teams");
    controller.abort();
  });

  it("lets the requester sign off only a task with no agent check", async () => {
    setup();
    await expect(api.work.recordVerification({ taskId: "wt_inv_unsub", kind: VerificationKind.VERIFIER, passed: true })).rejects.toThrow(/sign/);
    await api.work.startTask({ taskId: "wt_inv_teams" });
    // Not awaiting verification yet: refused.
    await expect(api.work.recordVerification({ taskId: "wt_inv_teams", kind: VerificationKind.NONE, passed: true })).rejects.toThrow(/awaits verification/);
  });

  it("lets a platform engineer record a failing check, then retry the task", async () => {
    setup("platform");
    const { task } = await api.work.recordVerification({ taskId: "wt_inv_unsub", kind: VerificationKind.VERIFIER, passed: false, summary: "Link 404s" });
    expect(task?.status).toBe(TaskStatus.FAILED);
    expect(task?.lastError).toBe("Link 404s");
    const retried = (await api.work.retryTask({ taskId: "wt_inv_unsub" })).task;
    expect(retried?.status).toBe(TaskStatus.READY);
  });

  it("refuses task changes on a goal that is someone else's", async () => {
    setup();
    await expect(api.work.cancelTask({ taskId: "wt_ci_fix" })).rejects.toThrow(/person the goal is for/);
  });
});

describe("mock bots", () => {
  it("lets the owner pause a bot, but not someone else's", async () => {
    setup();
    expect((await api.bots.pauseBot({ id: "bot_deps" })).bot?.status).toBe(BotStatus.PAUSED);
    await expect(api.bots.pauseBot({ id: "bot_ci" })).rejects.toThrow(/owner or a platform engineer/);
  });

  it("applies only the masked fields and bumps the version", async () => {
    setup("platform");
    const before = (await api.bots.getBot({ id: "bot_ci" })).bot!;
    const { bot } = await api.bots.updateBot({ id: "bot_ci", version: before.version, spec: { goal: "New goal", model: "ignored" }, updateMask: { paths: ["goal"] } });
    expect(bot?.spec?.goal).toBe("New goal");
    expect(bot?.spec?.model).toBe(before.spec?.model);
    expect(bot?.version).toBe(before.version + 1);
    await expect(api.bots.updateBot({ id: "bot_ci", version: before.version, spec: { goal: "x" }, updateMask: { paths: ["goal"] } })).rejects.toThrow(/changed since/);
  });

  it("exports a bot and imports it back as a draft owned by the caller", async () => {
    const world = setup();
    const { document } = await api.bots.exportBot({ id: "bot_ci" });
    expect(document).toMatch(/^apiVersion: workbench.dev\/v1\nkind: Bot\nmetadata:\n {2}name: ci-watcher/);
    expect(document).not.toMatch(/token|password|secret/i);
    const { bot } = await api.bots.importBot({ crewId: "crew_finance", document });
    expect(bot).toMatchObject({ name: "ci-watcher-2", status: BotStatus.DRAFT, crewId: "crew_finance" });
    expect(bot?.owner?.id).toBe(world.me.id);
    expect(bot?.spec?.goal).toMatch(/Keep main green/);
  });

  it("lists the bot's pending change request in the inbox", async () => {
    setup();
    const mine = (await api.approvals.listInbox({ view: InboxView.MY_REQUESTS })).approvals;
    expect(mine.find((a) => a.id === "apr_bot_deps_tools")?.calls[0]?.args?.botId).toBe("bot_deps");
  });
});

describe("mock work items and audit", () => {
  it("shows a requester only their crews' items, and only platform engineers the raw payload and replay", async () => {
    setup();
    const items = (await api.workItems.listWorkItems({})).items;
    expect(new Set(items.map((w) => w.crewId))).toEqual(new Set(["crew_finance"]));
    const got = await api.workItems.getWorkItem({ id: "wi_fin_231" });
    expect(got.rawPayload).toBe("");
    expect(got.decisions).toHaveLength(1);
    await expect(api.workItems.replayWorkItem({ id: "wi_fin_231" })).rejects.toThrow(/platform engineers/);
    await expect(api.audit.verifyChain({})).rejects.toThrow(/auditors/);
  });

  it("lets a platform engineer replay an item, which records a replay decision", async () => {
    setup("platform");
    expect((await api.workItems.listWorkItems({ source: "gitlab" })).items.every((w) => w.source === "gitlab")).toBe(true);
    const { item } = await api.workItems.replayWorkItem({ id: "wi_teams_lunch" });
    expect(item?.attempts).toBe(2);
    const got = await api.workItems.getWorkItem({ id: "wi_teams_lunch" });
    expect(got.decisions.at(-1)?.replay).toBe(true);
    expect(got.rawPayload).toMatch(/lunch poll/);
    expect((await api.audit.verifyChain({})).ok).toBe(true);
  });
});

describe("mock persona", () => {
  it("is chosen with ?as= and kept for the tab", () => {
    const store = new Map<string, string>();
    const storage = { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => void store.set(k, v) };
    expect(readPersona("", storage)).toBe("requester");
    expect(readPersona("?as=platform", storage)).toBe("platform");
    expect(readPersona("", storage)).toBe("platform");
    expect(readPersona("?as=requester", storage)).toBe("requester");
  });
});
