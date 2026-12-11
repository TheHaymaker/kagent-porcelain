/**
 * Mock handlers for the crew-era services: WorkService (with a streaming
 * WatchBoard), BotService and WorkItemService (CrewService is mock/crews.ts).
 * They apply the server's permission rules, so role-gated buttons behave as
 * they would live.
 */
import { create, type JsonObject } from "@bufbuild/protobuf";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { BotSchema, BotService, BotStatus, type Bot, type BotSpec } from "@/gen/workbench/v1/bots_pb";
import { WorkItemService } from "@/gen/workbench/v1/ingest_pb";
import { GoalStatus, TaskStatus, VerificationKind, WorkService, type WorkTask } from "@/gen/workbench/v1/work_pb";
import { check, failCheck, mayActOnGoal, passCheck } from "./ops";
import { ME, now, type World } from "./world";
import { uuid } from "./runtime";

const notFound = (what: string) => new ConnectError(`${what} not found`, Code.NotFound);
const denied = (why: string) => new ConnectError(why, Code.PermissionDenied);
const precondition = (why: string) => new ConnectError(why, Code.FailedPrecondition);

export function opsServices(router: ConnectRouter, world: World): void {
  const ops = world.ops;

  const taskFor = (id: string): WorkTask => {
    const t = ops.tasks.find((x) => x.id === id);
    if (!t) throw notFound("task");
    if (!mayActOnGoal(ops, ops.goalOf(t))) throw denied("only the person the goal is for, or a platform engineer, can change its tasks");
    return t;
  };
  const audit = (type: string, summary: string, t: WorkTask) =>
    world.recordAudit(type, summary, { appId: ops.goalOf(t)?.appId ?? "", sessionId: t.sessionId, onBehalfOf: ops.goalOf(t)?.requester });

  router.service(WorkService, {
    async listGoals(req) {
      const goals = ops.goals.filter(
        (g) =>
          (!req.appId || g.appId === req.appId) &&
          (!req.crewId || g.crewId === req.crewId) &&
          (!req.status || g.status === req.status) &&
          (ops.isAuditor() || g.requester?.id === ME.id || ops.myCrews().includes(g.crewId)),
      );
      return { goals };
    },
    async getGoal(req) {
      const goal = ops.goals.find((g) => g.id === req.id);
      if (!goal) throw notFound("goal");
      return { goal, tasks: ops.tasks.filter((t) => t.goalId === goal.id) };
    },
    async getBoard(req) {
      return { board: ops.board(req) };
    },
    async *watchBoard(req, ctx) {
      yield { board: ops.board(req) };
      ops.startDemo();
      while (!ctx.signal.aborted) {
        await ops.nextChange(ctx.signal);
        if (ctx.signal.aborted) return;
        yield { board: ops.board(req) };
      }
    },
    async startTask(req) {
      const t = taskFor(req.taskId);
      if (t.status !== TaskStatus.READY) throw precondition(`This task is ${TaskStatus[t.status].toLowerCase()}; only a ready task can start.`);
      t.status = TaskStatus.RUNNING;
      t.attempts += 1;
      t.startedAt = now();
      t.updatedAt = now();
      t.sessionId = ops.startSession(t, "Starting on it. I'll report to the ledger when I'm done; a separate check decides whether it's finished.");
      audit("work.task.started", `Started “${t.title}”`, t);
      ops.changed();
      return { task: t };
    },
    async cancelTask(req) {
      const t = taskFor(req.taskId);
      if (![TaskStatus.PENDING, TaskStatus.READY, TaskStatus.RUNNING, TaskStatus.AWAITING_VERIFICATION].includes(t.status)) throw precondition("This task has already finished.");
      t.status = TaskStatus.CANCELLED;
      t.lastError = `Cancelled by ${world.me.displayName}${req.reason ? `: ${req.reason}` : ""}`;
      t.finishedAt = now();
      t.updatedAt = now();
      audit("work.task.cancelled", `Cancelled “${t.title}”`, t);
      ops.changed();
      return { task: t };
    },
    async retryTask(req) {
      const t = taskFor(req.taskId);
      if (t.status !== TaskStatus.FAILED && t.status !== TaskStatus.CANCELLED) throw precondition("Only a failed or cancelled task can be retried.");
      const goal = ops.goalOf(t);
      if (goal && goal.status !== GoalStatus.OPEN) goal.status = GoalStatus.OPEN;
      t.status = TaskStatus.PENDING;
      t.lastError = "";
      t.finishedAt = undefined;
      t.verification = { $typeName: "workbench.v1.Verification", attempt: t.attempts + 1, checks: [], outcome: 0 };
      t.updatedAt = now();
      ops.advance();
      audit("work.task.retried", `“${t.title}” will run again`, t);
      ops.changed();
      return { task: t };
    },
    async recordVerification(req) {
      const t = ops.tasks.find((x) => x.id === req.taskId);
      if (!t) throw notFound("task");
      const goal = ops.goalOf(t);
      const signoff = req.kind === VerificationKind.NONE && t.verificationKind === VerificationKind.NONE && goal?.requester?.id === ME.id;
      if (!ops.isPlatform() && !signoff) throw denied("the person the goal is for signs off tasks without a check; other checks come from their own sessions or a platform engineer");
      if (t.verifiesTaskId) throw precondition("This task is itself a check; record the result on the task it checks.");
      if (t.status !== TaskStatus.AWAITING_VERIFICATION) throw precondition("A check is recorded only while the task awaits verification.");
      const c = check(req.kind, req.passed, req.summary, ME.id, req.evidence as JsonObject | undefined);
      if (req.passed) passCheck(t, c);
      else failCheck(t, c);
      ops.advance();
      audit(req.passed ? "work.task.verified" : "work.task.failed", `${req.passed ? "Passed" : "Failed"} “${t.title}”`, t);
      ops.changed();
      return { task: t };
    },
  });

  const botFor = (id: string, manage = false): Bot => {
    const b = ops.bots.find((x) => x.id === id);
    if (!b) throw notFound("bot");
    if (manage && !ops.isPlatform() && b.owner?.id !== ME.id) throw denied("only the bot's owner or a platform engineer can change it");
    return b;
  };
  const touch = (b: Bot, type: string, summary: string) => {
    b.updatedAt = now();
    b.lastChangeAt = now();
    world.recordAudit(type, summary, {});
  };

  router.service(BotService, {
    async listBots(req) {
      const bots = ops.bots.filter(
        (b) => (!req.crewId || b.crewId === req.crewId) && (!req.status || b.status === req.status) && (!req.mine || b.owner?.id === ME.id),
      );
      return { bots };
    },
    async getBot(req) {
      return { bot: botFor(req.id) };
    },
    async updateBot(req) {
      const b = botFor(req.id, true);
      if (b.status === BotStatus.RETIRED) throw precondition("A retired bot cannot change.");
      if (req.version && req.version !== b.version) throw new ConnectError("This bot changed since you opened it. Reload and try again.", Code.Aborted);
      const next = req.spec;
      if (!next || !b.spec) throw new ConnectError("spec is required", Code.InvalidArgument);
      const forbidden = next.toolGrants.flatMap((g) => g.tools).find((t) => /(approve|deploy|delete|accept_merge|iam)/.test(t));
      if (forbidden) throw new ConnectError(`${forbidden} merges, approves, deploys, changes access or deletes; no bot may use it.`, Code.InvalidArgument);
      const fields: Record<string, keyof BotSpec> = { display_name: "displayName", goal: "goal", model: "model", triggers: "triggers", memory_scope: "memoryScope", tool_grants: "toolGrants" };
      for (const path of req.updateMask?.paths ?? []) {
        const key = fields[path];
        if (key) (b.spec as unknown as Record<string, unknown>)[key] = next[key];
      }
      b.version += 1;
      touch(b, "bot.updated", `Changed ${b.name}: ${(req.updateMask?.paths ?? []).join(", ").replace(/_/g, " ")}`);
      return { bot: b };
    },
    async pauseBot(req) {
      const b = botFor(req.id, true);
      if (b.status !== BotStatus.ACTIVE) throw precondition("Only an active bot can be paused.");
      b.status = BotStatus.PAUSED;
      touch(b, "bot.paused", `Paused ${b.name}`);
      return { bot: b };
    },
    async resumeBot(req) {
      const b = botFor(req.id, true);
      if (b.status !== BotStatus.PAUSED && b.status !== BotStatus.DRAFT) throw precondition("Only a draft or paused bot can be resumed.");
      const was = b.status;
      b.status = BotStatus.ACTIVE;
      touch(b, was === BotStatus.DRAFT ? "bot.activated" : "bot.resumed", `${was === BotStatus.DRAFT ? "Activated" : "Resumed"} ${b.name}`);
      return { bot: b };
    },
    async retireBot(req) {
      const b = botFor(req.id, true);
      b.status = BotStatus.RETIRED;
      touch(b, "bot.retired", `Retired ${b.name}`);
      return { bot: b };
    },
    async listBotRuns(req) {
      botFor(req.botId);
      return { runs: ops.runs.filter((r) => r.botId === req.botId) };
    },
    async exportBot(req) {
      const b = botFor(req.id);
      return { document: exportDocument(b, ops.crews.find((c) => c.id === b.crewId)?.slug ?? "") };
    },
    async importBot(req) {
      const parsed = parseDocument(req.document);
      // Like the server, list every problem at once.
      const problems: string[] = [];
      if (parsed.apiVersion !== "workbench.dev/v1") problems.push(`apiVersion: must be workbench.dev/v1 (got "${parsed.apiVersion}")`);
      if (parsed.kind !== "Bot") problems.push(`kind: must be Bot (got "${parsed.kind}")`);
      if (!parsed.name) problems.push("metadata.name: required: 3-40 lowercase letters, digits and dashes, starting with a letter");
      else if (!/^[a-z][a-z0-9-]{1,38}[a-z0-9]$/.test(parsed.name))
        problems.push(`metadata.name: "${parsed.name}" must be 3-40 lowercase letters, digits and dashes, starting with a letter`);
      if (!parsed.goal) problems.push("spec.goal: required: what the bot is for, in a sentence or two");
      if (!parsed.agent) problems.push("spec.agent: required: the kagent Agent it runs as, as namespace/name");
      else if (!/^[a-z0-9-]+\/[a-z0-9-]+$/.test(parsed.agent)) problems.push(`spec.agent: "${parsed.agent}" must be a kagent Agent as namespace/name`);
      if (problems.length > 0) {
        const lead = problems.length === 1 ? "the bot definition has a problem:" : `the bot definition has ${problems.length} problems:`;
        throw new ConnectError([lead, ...problems].join("\n- "), Code.InvalidArgument);
      }
      const source = ops.bots.find((b) => b.name === parsed.name);
      const taken = ops.bots.some((b) => b.name === parsed.name && b.status !== BotStatus.RETIRED);
      const crewId = req.crewId || ops.crews.find((c) => c.slug === parsed.crew)?.id || source?.crewId || "";
      const bot = create(BotSchema, {
        id: `bot_${uuid().slice(0, 8)}`,
        name: taken ? `${parsed.name}-2` : parsed.name,
        crewId,
        status: BotStatus.DRAFT,
        owner: ME,
        version: 1,
        spec: source?.spec ? { ...source.spec, schedules: source.spec.schedules.map((s) => ({ ...s, scheduledRunId: "" })) } : { displayName: parsed.displayName, goal: parsed.goal },
        createdAt: now(),
        updatedAt: now(),
      });
      ops.bots.unshift(bot);
      world.recordAudit("bot.imported", `Imported ${bot.name} as a draft`, {});
      return { bot };
    },
  });

  router.service(WorkItemService, {
    async listWorkItems(req) {
      const crews = ops.isAuditor() ? undefined : ops.myCrews();
      const items = ops.items.filter(
        (w) =>
          (!crews || crews.includes(w.crewId)) &&
          (!req.source || w.source === req.source) &&
          (!req.status || w.status === req.status) &&
          (!req.crewId || w.crewId === req.crewId) &&
          (!req.bot || w.bot === req.bot),
      );
      return { items };
    },
    async getWorkItem(req) {
      const item = ops.items.find((w) => w.id === req.id);
      if (!item) throw notFound("work item");
      if (!ops.isAuditor() && !ops.myCrews().includes(item.crewId)) throw notFound("work item");
      return { item, decisions: ops.decisions.filter((d) => d.workItemId === item.id), rawPayload: ops.isPlatform() ? (ops.rawPayloads.get(item.id) ?? "") : "" };
    },
    async listRoutingDecisions(req) {
      return { decisions: ops.decisions.filter((d) => (!req.workItemId || d.workItemId === req.workItemId) && (!req.crewId || d.crewId === req.crewId) && (!req.outcome || d.outcome === req.outcome)) };
    },
    async replayWorkItem(req) {
      if (!ops.isPlatform()) throw denied("only platform engineers replay work items");
      const item = ops.items.find((w) => w.id === req.id);
      if (!item) throw notFound("work item");
      const last = ops.decisions.filter((d) => d.workItemId === item.id).at(-1);
      const bot = ops.bots.find((b) => b.name === (last?.bot || item.bot));
      const runs = bot?.status === BotStatus.ACTIVE;
      ops.decisions.push({
        ...(last ?? { $typeName: "workbench.v1.RoutingDecision", rule: "", bot: "", crewId: item.crewId, rulesVersion: "routes.yaml@7c41e2a" }),
        id: uuid(),
        workItemId: item.id,
        decidedAt: now(),
        outcome: bot ? "routed" : "unrouted",
        reason: bot ? `Replayed by ${world.me.displayName}.` : "Replayed: still no rule matches.",
        replay: true,
      } as (typeof ops.decisions)[number]);
      item.attempts += 1;
      item.updatedAt = now();
      if (bot && runs) {
        item.status = "started";
        item.lastError = "";
        item.sessionId ||= world.addSession(`${bot.name}: ${item.externalId}`, 0, "workbench-ledger").id;
      } else if (bot) {
        item.status = "failed";
        item.lastError = `${bot.name} is ${BotStatus[bot.status].toLowerCase()} and cannot start sessions.`;
      }
      world.recordAudit("workitem.replayed", `Replayed ${item.title}`, {});
      return { item };
    },
  });
  // CrewService is mock/crews.ts's; ops.crews reads the same crews.
}

export function exportDocument(b: Bot, crew: string): string {
  const s = b.spec;
  const doc = {
    apiVersion: "workbench.dev/v1",
    kind: "Bot",
    metadata: { name: b.name, crew },
    spec: {
      displayName: s?.displayName ?? "",
      goal: s?.goal ?? "",
      agent: s?.agent ?? "",
      model: s?.model ?? "",
      triggers: s?.triggers ?? [],
      schedules: (s?.schedules ?? []).map((x) => ({ name: x.name, cron: x.cron, timeZone: x.timeZone, prompt: x.prompt })),
      ...(s?.heartbeat ? { heartbeat: { interval: `${Number(s.heartbeat.interval?.seconds ?? 0n)}s`, watcher: s.heartbeat.watcher, config: s.heartbeat.config ?? {} } } : {}),
      memoryScope: s?.memoryScope ?? "",
      toolGrants: (s?.toolGrants ?? []).map((g) => ({ server: g.server, tools: g.tools })),
      lessons: s?.lessons ?? [],
    },
  };
  return `${toYaml(doc, 0)}\n`;
}

/** A small YAML writer for the export: strings are JSON-quoted, which is valid YAML. */
function toYaml(value: unknown, indent: number): string {
  const pad = "  ".repeat(indent);
  if (Array.isArray(value)) {
    if (value.length === 0) return "[]";
    return value
      .map((v) => {
        if (v && typeof v === "object") {
          const body = toYaml(v, indent + 1).trimStart();
          return `${pad}- ${body}`;
        }
        return `${pad}- ${scalar(v)}`;
      })
      .join("\n");
  }
  if (value && typeof value === "object") {
    const entries = Object.entries(value as Record<string, unknown>);
    if (entries.length === 0) return "{}";
    return entries
      .map(([k, v]) => {
        if (v && typeof v === "object" && (Array.isArray(v) ? v.length > 0 : Object.keys(v).length > 0)) return `${pad}${k}:\n${toYaml(v, indent + 1)}`;
        return `${pad}${k}: ${v && typeof v === "object" ? toYaml(v, 0) : scalar(v)}`;
      })
      .join("\n");
  }
  return scalar(value);
}

function scalar(v: unknown): string {
  if (typeof v === "string") return /^[A-Za-z0-9_./@-]+$/.test(v) && !/^(true|false|null|yes|no|~|\d.*)$/i.test(v) ? v : JSON.stringify(v);
  return JSON.stringify(v ?? null);
}

/** Reads what the mock needs from an exported bot: JSON, or our own YAML. */
export function parseDocument(text: string): {
  apiVersion: string;
  kind: string;
  name: string;
  crew: string;
  displayName: string;
  goal: string;
  agent: string;
} {
  try {
    const doc = JSON.parse(text) as {
      apiVersion?: string;
      kind?: string;
      metadata?: { name?: string; crew?: string; displayName?: string };
      spec?: { displayName?: string; goal?: string; agent?: string };
    };
    return {
      apiVersion: doc.apiVersion ?? "",
      kind: doc.kind ?? "",
      name: doc.metadata?.name ?? "",
      crew: doc.metadata?.crew ?? "",
      displayName: doc.metadata?.displayName ?? doc.spec?.displayName ?? "",
      goal: doc.spec?.goal ?? "",
      agent: doc.spec?.agent ?? "",
    };
  } catch {
    const field = (key: string) => {
      const m = new RegExp(`^\\s*${key}:\\s*(.+)$`, "m").exec(text);
      if (!m) return "";
      const raw = m[1]!.trim();
      try {
        return raw.startsWith('"') ? (JSON.parse(raw) as string) : raw;
      } catch {
        return raw;
      }
    };
    return {
      apiVersion: field("apiVersion"),
      kind: field("kind"),
      name: field("name"),
      crew: field("crew"),
      displayName: field("displayName"),
      goal: field("goal"),
      agent: field("agent"),
    };
  }
}
