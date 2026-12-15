/**
 * Mock handlers for the crew-era services: WorkService (with a streaming
 * WatchBoard), BotService and WorkItemService (CrewService is mock/crews.ts).
 * They apply the server's permission rules, so role-gated buttons behave as
 * they would live.
 */
import { create, type JsonObject } from "@bufbuild/protobuf";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { BotSchema, BotService, BotStatus, BotWorkSourceSchema, SkillPinSchema, type Bot, type BotSpec } from "@/gen/workbench/v1/bots_pb";
import { BOT_MODELS, BOT_TEMPLATES, DEFAULT_BOT_MODEL, TOOL_AUTONOMY } from "./botTemplates";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import {
  ReviewPanelOfferSchema,
  ReviewPanelRunSchema,
  ReviewPanelSeatSchema,
  RoutingDecisionSchema,
  RoutingRuleSchema,
  RoutingTargetSchema,
  WorkItemAction,
  WorkItemService,
  type ReviewPanelRun,
  type WorkItem,
} from "@/gen/workbench/v1/ingest_pb";
import { timestampNow } from "@bufbuild/protobuf/wkt";
import { AssigneeKind, GoalStatus, TaskStatus, VerificationKind, WorkService, type WorkTask } from "@/gen/workbench/v1/work_pb";
import { check, failCheck, makeGoal, makeTask, mayActOnGoal, passCheck } from "./ops";
import { crewModels } from "./settings";
import { ME, now, type World } from "./world";
import { botLibraryHandlers } from "./botLibrary";
import { uuid } from "./runtime";
import { resolveSkillPin, skillStatuses } from "./library";

const notFound = (what: string) => new ConnectError(`${what} not found`, Code.NotFound);
const denied = (why: string) => new ConnectError(why, Code.PermissionDenied);
const precondition = (why: string) => new ConnectError(why, Code.FailedPrecondition);
const invalid = (why: string) => new ConnectError(why, Code.InvalidArgument);
const AUTONOMY_RANK: Record<string, number> = { suggest: 1, draft: 2, ready: 3 };

/** How many sessions queued starts run at a time per integration (ADR 0021 decision 11). */
export const MAX_SESSIONS_PER_INTEGRATION = 5;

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
    async createGoal(req) {
      if (!req.title.trim()) throw invalid("a goal needs a title");
      if (req.appId && world.apps.get(req.appId)?.owner?.id !== ME.id) throw denied("only an app's owner sets its goals");
      if (req.crewId && !ops.myCrews().includes(req.crewId) && !ops.isPlatform()) throw denied("only the crew's members set its goals");
      const goal = makeGoal({ id: `goal_${uuid()}`, title: req.title, description: req.description, appId: req.appId, crewId: req.crewId, createdBy: ME.id, minutesAgo: 0, source: req.sourceWorkItemId });
      goal.autoStart = req.autoStart;
      const id = (k: string) => `wt_${goal.id}_${k}`;
      const tasks: WorkTask[] = [];
      if (req.builderPhases) {
        tasks.push(
          makeTask({ id: id("plan"), goalId: goal.id, position: 1, phase: "planner", title: "Agree the plan", assignee: "workbench/planner", status: TaskStatus.PENDING, verificationKind: VerificationKind.NONE, minutesAgo: 0 }),
          makeTask({ id: id("build"), goalId: goal.id, position: 2, phase: "builder", title: `Phase 1: ${req.title}`, assignee: "workbench/builder", status: TaskStatus.PENDING, verificationKind: VerificationKind.CHECKS, dependsOn: [id("plan")], minutesAgo: 0 }),
        );
      }
      req.tasks.forEach((t, i) =>
        tasks.push(
          makeTask({ id: id(t.key || String(i + 1)), goalId: goal.id, position: tasks.length + 1, phase: t.phase, title: t.title, instructions: t.instructions, assignee: t.assignee, bot: t.assigneeKind === AssigneeKind.BOT, status: TaskStatus.PENDING, verificationKind: t.verificationKind || VerificationKind.NONE, minutesAgo: 0 }),
        ),
      );
      ops.goals.unshift(goal);
      ops.tasks.push(...tasks);
      ops.advance();
      world.recordAudit("work.goal.created", `Goal “${goal.title}” with ${tasks.length} tasks`, { appId: goal.appId, sessionId: "", onBehalfOf: goal.requester });
      ops.changed();
      return { goal, tasks };
    },
    async listGoals(req) {
      const goals = ops.goals.filter(
        (g) =>
          (!req.appId || g.appId === req.appId) &&
          (!req.crewId || g.crewId === req.crewId) &&
          (!req.status || g.status === req.status) &&
          (!req.sourceWorkItemId || g.sourceWorkItemId === req.sourceWorkItemId) &&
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
    async addTasks(req) {
      const goal = ops.goals.find((g) => g.id === req.goalId);
      if (!goal) throw notFound("goal");
      if (!mayActOnGoal(ops, goal) && goal.createdBy !== ME.id) throw denied("only the person the goal is for, whoever created it, or a platform engineer adds its tasks");
      if (goal.status !== GoalStatus.OPEN) throw invalid(`the goal is ${GoalStatus[goal.status].toLowerCase()}`);
      if (req.tasks.length === 0) throw invalid("propose at least one task");
      const start = ops.tasks.filter((t) => t.goalId === goal.id).length;
      const tasks = req.tasks.map((t, i) => {
        if (!t.title.trim()) throw invalid(`task ${i + 1} needs a title`);
        const bot = t.assigneeKind === AssigneeKind.BOT;
        if (bot && !goal.crewId) throw denied(`task “${t.title}”: only a crew's goal can hand tasks to bots, and this goal has no crew`);
        if (!t.assignee) throw invalid(`task “${t.title}” needs an assignee`);
        return makeTask({
          id: `wt_${goal.id}_${uuid()}`,
          goalId: goal.id,
          position: start + i + 1,
          phase: t.phase,
          title: t.title,
          instructions: t.instructions,
          assignee: t.assignee,
          bot,
          status: TaskStatus.PENDING,
          verificationKind: t.verificationKind || VerificationKind.NONE,
          minutesAgo: 0,
        });
      });
      ops.tasks.push(...tasks);
      ops.advance();
      goal.updatedAt = now();
      world.recordAudit("work.tasks.planned", `Planned ${tasks.length} tasks for “${goal.title}”`, { appId: goal.appId, sessionId: "", onBehalfOf: goal.requester });
      ops.changed();
      return { tasks };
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

  /**
   * Where a bot takes work from, computed as the server does: the
   * integrations it is the default bot of, and the routing rules that name
   * it. The mock world's rules are the routing targets its fixture bots
   * were seeded with.
   */
  const takesWorkFrom = (b: Bot) => {
    if (b.status === BotStatus.RETIRED) return [];
    const out = ops
      .integrationsOf(b.crewId)
      .filter((ig) => ig.defaultBot === b.name)
      .map((ig) => create(BotWorkSourceSchema, { kind: "integration", id: ig.id, name: ig.name }));
    for (const rule of b.spec?.triggers ?? []) out.push(create(BotWorkSourceSchema, { kind: "rule", id: rule, name: rule }));
    return out;
  };

  router.service(BotService, {
    ...botLibraryHandlers(world, botFor),
    async listBots(req) {
      const bots = ops.bots.filter(
        (b) => (!req.crewId || b.crewId === req.crewId) && (!req.status || b.status === req.status) && (!req.mine || b.owner?.id === ME.id),
      );
      return { bots };
    },
    async getBot(req) {
      const bot = botFor(req.id);
      const skills = bot.spec?.skills.length ? skillStatuses(world, bot.crewId, bot.spec.skills) : [];
      return { bot, takesWorkFrom: takesWorkFrom(bot), skills };
    },
    async listBotTemplates() {
      return { templates: BOT_TEMPLATES, toolAutonomy: TOOL_AUTONOMY };
    },
    async listBotModels(req) {
      // A crew's bots are offered only the models the crew allows (P0.11).
      const allowed = req.crewId ? crewModels(world, req.crewId) : undefined;
      return { models: BOT_MODELS.filter((m) => !allowed || allowed.includes(m.name)), defaultModel: DEFAULT_BOT_MODEL };
    },
    async createBot(req) {
      // The server's checks, in short: a free name, a crew, no forbidden
      // tool, only tools the crew may use, and a level within its ceiling.
      const crew = ops.crews.find((c) => c.id === req.crewId);
      if (!crew) throw invalid("choose the crew the bot works for");
      if (!/^[a-z][a-z0-9-]{1,38}[a-z0-9]$/.test(req.name)) throw invalid(`metadata.name: "${req.name}" must be 3-40 lowercase letters, digits and dashes, starting with a letter`);
      if (ops.bots.some((b) => b.crewId === crew.id && b.name === req.name && b.status !== BotStatus.RETIRED))
        throw precondition(`this crew already has a bot called ${req.name}`);
      const sp = req.spec;
      if (!sp?.goal || !sp.agent) throw invalid("spec.goal and spec.agent are required");
      const tools = sp.toolGrants.flatMap((g) => g.tools.map((t) => ({ server: g.server, tool: t })));
      const forbidden = tools.find((t) => /(approve|deploy|delete|accept_merge|iam)/.test(t.tool));
      if (forbidden) throw invalid(`${forbidden.tool} merges, approves, deploys, changes access or deletes; no bot may use it.`);
      const crewGrants = ops.crewGrants(crew.id);
      const refused = tools.find((t) => !crewGrants.some((g) => g.server === t.server && (g.tool === "*" || g.tool === t.tool)));
      if (refused) throw invalid(`the crew may not use ${refused.tool} on ${refused.server}`);
      const level = ["suggest", "draft", "ready"];
      const ceiling = ops.crewCeiling(crew.id) || "draft";
      if (level.indexOf(sp.autonomy || "suggest") > level.indexOf(ceiling)) throw invalid(`spec.autonomy: ${sp.autonomy} is above the crew's ceiling, ${ceiling}`);
      const bot = create(BotSchema, {
        id: `bot_${uuid().slice(0, 8)}`,
        name: req.name,
        crewId: crew.id,
        status: BotStatus.DRAFT,
        owner: ME,
        version: 1,
        spec: { ...sp, memoryScope: sp.memoryScope || "bot" },
        createdAt: now(),
        updatedAt: now(),
      });
      ops.bots.unshift(bot);
      world.recordAudit("bot.created", `Created bot ${bot.name} as a draft`, {});
      return { bot };
    },
    async updateBot(req) {
      const b = botFor(req.id, true);
      if (b.status === BotStatus.RETIRED) throw precondition("A retired bot cannot change.");
      if (req.version && req.version !== b.version) throw new ConnectError("This bot changed since you opened it. Reload and try again.", Code.Aborted);
      const next = req.spec;
      if (!next || !b.spec) throw new ConnectError("spec is required", Code.InvalidArgument);
      const forbidden = next.toolGrants.flatMap((g) => g.tools).find((t) => /(approve|deploy|delete|accept_merge|iam)/.test(t));
      if (forbidden) throw new ConnectError(`${forbidden} merges, approves, deploys, changes access or deletes; no bot may use it.`, Code.InvalidArgument);
      const fields: Record<string, keyof BotSpec> = {
        display_name: "displayName",
        goal: "goal",
        model: "model",
        triggers: "triggers",
        memory_scope: "memoryScope",
        tool_grants: "toolGrants",
        autonomy: "autonomy",
        handoff: "handoff",
        skills: "skills",
      };
      const paths = req.updateMask?.paths ?? [];
      if (paths.includes("skills")) {
        if (next.skills.length > 8) throw invalid("spec.skills: at most 8 skills");
        const seen = new Set<string>();
        next.skills = next.skills.map((p) => {
          if (seen.has(p.entry)) throw invalid(`spec.skills: ${p.entry} is pinned twice`);
          seen.add(p.entry);
          return create(SkillPinSchema, resolveSkillPin(world, b.crewId, p));
        });
      }
      // The server's rules: the level within the crew's ceiling, and no tool above the level.
      const level = paths.includes("autonomy") ? next.autonomy || "suggest" : b.spec.autonomy || "suggest";
      const ceiling = ops.crewCeiling(b.crewId) || "draft";
      if (paths.includes("autonomy") && AUTONOMY_RANK[level] === undefined) throw invalid(`spec.autonomy: "${level}" must be suggest, draft or ready`);
      if (paths.includes("autonomy") && AUTONOMY_RANK[level]! > AUTONOMY_RANK[ceiling]!)
        throw invalid(`spec.autonomy: ${level} is above the crew's ceiling, ${ceiling}: a crew maintainer raises the ceiling first`);
      const grants = paths.includes("tool_grants") ? next.toolGrants : b.spec.toolGrants;
      const tooHigh = grants.flatMap((g) => g.tools).find((t) => (AUTONOMY_RANK[TOOL_AUTONOMY[t] ?? "suggest"] ?? 0) > AUTONOMY_RANK[level]!);
      if (tooHigh) throw invalid(`spec.toolGrants: ${tooHigh} needs spec.autonomy ${TOOL_AUTONOMY[tooHigh]} (it is ${level})`);
      for (const path of paths) {
        const key = fields[path];
        if (key) (b.spec as unknown as Record<string, unknown>)[key] = next[key];
      }
      b.version += 1;
      touch(b, "bot.updated", `Changed ${b.name}: ${paths.join(", ").replace(/_/g, " ")}`);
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

  // People's actions on work items, with the server's rules (ADR 0020 section 2).
  const visibleItem = (id: string): WorkItem => {
    const item = ops.items.find((w) => w.id === id);
    if (!item || (!ops.isPlatform() && !ops.myCrews().includes(item.crewId))) throw notFound("work item");
    return item;
  };
  const maintains = (crewId: string) => ops.isPlatform() || ops.crews.find((c) => c.id === crewId)?.callerRole === CrewRole.MAINTAINER;
  const decide = (w: WorkItem, outcome: string, bot: string, code: string, reason: string) =>
    ops.decisions.push(
      create(RoutingDecisionSchema, { id: uuid(), workItemId: w.id, decidedAt: now(), rule: "manual", outcome, bot, crewId: w.crewId, reason, code }),
    );
  const chooseBot = (w: WorkItem, name: string): string => {
    let botName = name.trim();
    if (!botName && w.integrationId) {
      const ig = ops.integrationSource(w.integrationId);
      if (ig?.crewId === w.crewId) botName = ig.defaultBot;
    }
    if (!botName) throw invalid("choose a bot: the item's integration has no default bot");
    const b = ops.bots.find((x) => x.crewId === w.crewId && x.name === botName && x.status !== BotStatus.RETIRED);
    if (!b) throw invalid(`the item's crew has no bot named ${botName}`);
    if (b.status !== BotStatus.ACTIVE) throw invalid(`the bot ${botName} is ${BotStatus[b.status].toLowerCase()}: activate it first`);
    return botName;
  };
  const startable = (w: WorkItem) => {
    if (w.status === "received") throw precondition("it is still being routed; try again in a moment");
    if (w.status === "started" && w.sessionId) throw precondition("a bot session already works on it");
    if (!w.crewId) throw invalid("it belongs to no crew: connect its integration to a crew first");
  };
  const touchItem = (w: WorkItem, patch: Partial<WorkItem>) => {
    Object.assign(w, patch, { updatedAt: now(), lastError: "" });
    ops.changed();
  };
  const direct = (w: WorkItem, kind: "start" | "assign" | "ignore" | "unignore", bot: string, reason: string, queue: boolean) => {
    const who = world.me.displayName;
    switch (kind) {
      case "start":
      case "assign": {
        startable(w);
        const name = chooseBot(w, bot);
        decide(w, "routed", name, queue ? "manual.bulk_start" : kind === "start" ? "manual.start" : "manual.assign", `${kind === "start" ? "started" : "assigned"} by ${who}`);
        touchItem(w, { status: "routed", bot: name, directedBy: world.me, startQueued: queue && kind === "start" });
        if (kind === "start" && !queue) {
          touchItem(w, { status: "started", sessionId: world.addSession(`${name}: ${w.externalId}`, 0, "workbench-ledger").id });
        }
        world.recordAudit("work_item.directed", `${who} ${kind === "start" ? "started" : "assigned"} ${name} on ${w.title}`, {});
        return;
      }
      case "ignore": {
        const why = reason.trim();
        if (!why) throw invalid("say why the item is ignored");
        if (w.status === "started" && w.sessionId) throw precondition("a bot session is working on it; ignoring would not stop it");
        if (w.status === "ignored") throw precondition("it is already ignored");
        decide(w, "ignored", "", "manual.ignore", `ignored by ${who}: ${why}`);
        touchItem(w, { status: "ignored", startQueued: false });
        world.recordAudit("work_item.ignored", `${who} ignored ${w.title}: ${why}`, {});
        return;
      }
      case "unignore":
        if (w.status !== "ignored") throw precondition("only an ignored item can be taken back");
        decide(w, "unrouted", "", "manual.unignore", `ignore undone by ${who}`);
        touchItem(w, { status: "unrouted", bot: "" });
        world.recordAudit("work_item.ignore_undone", `${who} took back ${w.title}`, {});
    }
  };
  /** The dispatcher, at once: queued starts take the free slots of their integration. */
  const dispatch = () => {
    const running = new Map<string, number>();
    for (const w of ops.items) if (w.status === "started" && w.sessionId && w.integrationId) running.set(w.integrationId, (running.get(w.integrationId) ?? 0) + 1);
    for (const w of [...ops.items].reverse()) {
      if (!w.startQueued) continue;
      const n = running.get(w.integrationId) ?? 0;
      if (n >= MAX_SESSIONS_PER_INTEGRATION) continue;
      running.set(w.integrationId, n + 1);
      touchItem(w, { status: "started", startQueued: false, sessionId: world.addSession(`${w.bot}: ${w.externalId}`, 0, "workbench-ledger").id });
    }
  };
  const bulk = (items: WorkItem[], kind: "start" | "assign" | "ignore", bot: string, reason: string, confirm: number, what: string) => {
    const count = items.length;
    if (confirm === 0) return { count, applied: false, queued: 0, done: 0, problems: [] };
    if (confirm !== count) throw precondition(`you confirmed ${confirm} items, and the action now covers ${count}: look again`);
    if (kind === "ignore" && !reason.trim()) throw invalid("say why the items are ignored");
    let queued = 0;
    let done = 0;
    const problems: { $typeName: "workbench.v1.WorkItemProblem"; id: string; message: string }[] = [];
    for (const w of items) {
      try {
        direct(w, kind, bot, reason, kind === "start");
        if (kind === "start") queued++;
        else done++;
      } catch (err) {
        problems.push({ $typeName: "workbench.v1.WorkItemProblem", id: w.id, message: err instanceof ConnectError ? err.rawMessage : String(err) });
      }
    }
    dispatch();
    world.recordAudit("work_item.bulk_action", `${world.me.displayName}: ${kind} on ${what} (${count} items, ${problems.length} could not)`, {});
    return { count, applied: true, queued, done, problems };
  };
  const BULK_ACTIONS = { [WorkItemAction.START]: "start", [WorkItemAction.ASSIGN]: "assign", [WorkItemAction.IGNORE]: "ignore" } as const;

  // The Review panel (P1.19): any merge request in a crew the caller is
  // in, on the pack's two reviewers.
  const panels = new Map<string, ReviewPanelRun[]>();
  const panelThread = (w: WorkItem) => w.externalId.split("#")[0] ?? w.externalId;
  const panelOffer = (w: WorkItem) => {
    const applies = w.source === "gitlab" && (w.kind === "merge_request" || w.kind === "comment");
    const member = ops.myCrews().includes(w.crewId);
    return create(ReviewPanelOfferSchema, {
      applies,
      canAsk: applies && member,
      unavailable: applies && !member ? "only members of the merge request's crew can ask the Review panel" : "",
      seats: [
        create(ReviewPanelSeatSchema, { bot: "review-panel", displayName: "Review panel (Gemini)", model: "gemini-4-neon" }),
        create(ReviewPanelSeatSchema, { bot: "review-panel-oss", displayName: "Review panel (gpt-oss)", model: "gpt-oss-120b" }),
      ],
      estimateMicros: 300_000n,
    });
  };
  // The central rules file as the mock world has it (P5.5); applies says
  // whether they are shown for an integration.
  const mockRules = (applies: boolean) => {
    const ig = applies;
    const target = (crew: string, name: string) => {
      const b = ops.bots.find((x) => x.name === name && (x.crewId === crew || crew === "*"));
      return create(RoutingTargetSchema, b
        ? { found: true, crewId: b.crewId, botId: b.id, botDisplayName: b.spec?.displayName || b.name, status: BotStatus[b.status].toLowerCase(),
            autonomy: b.spec?.autonomy ?? "", handoff: !!b.spec?.handoff, maxRunsPerMergeRequest: b.spec?.maxRunsPerMergeRequest ?? 0 }
        : {});
    };
    const m = (field: string, ...values: string[]) => ({ field, values });
    const rule = (name: string, match: { field: string; values: string[] }[], action: string, bot = "", crew = "", gitlab = true) =>
      create(RoutingRuleSchema, { name, match, action, bot, crew, mayApply: ig && gitlab, target: action === "route" ? target(crew, bot) : undefined });
    return {
      file: "deploy/routing/rules.yaml",
      version: "7c41e2a",
      configured: true,
      rules: [
        rule("quiet-pipelines", [m("source", "gitlab"), m("kind", "pipeline"), m("state", "success", "canceled", "skipped")], "ignore"),
        rule("failed-pipelines", [m("source", "gitlab"), m("kind", "pipeline"), m("state", "failed")], "route", "ci-watcher", "*"),
        rule("merge-request-review", [m("source", "gitlab"), m("kind", "merge_request"), m("state", "open", "reopen", "update")], "route", "mr-reviewer", "*"),
        rule("alerts", [m("kind", "alert"), m("state", "open", "firing")], "route", "oncall-investigator", "platform", false),
      ],
      default: create(RoutingRuleSchema, { name: "default", action: "unrouted", mayApply: ig }),
      builtIn: [
        { name: "integration:", summary: "An integration's label filter comes first: an issue without one of its labels stays in the Inbox and goes to no bot.", beforeFile: true },
        { name: "closed-merge-request", summary: "Events for a closed or merged merge request wake no bot.", beforeFile: true },
        { name: "integration:", summary: "Work no file rule routes goes to its integration's default bot, if the integration has a crew and the bot is active there.", beforeFile: false },
      ],
    };
  };
  router.service(WorkItemService, {
    async startWorkItem(req) {
      const item = visibleItem(req.id);
      direct(item, "start", req.bot, "", false);
      return { item };
    },
    async assignWorkItem(req) {
      const item = visibleItem(req.id);
      direct(item, "assign", req.bot, "", false);
      return { item };
    },
    async ignoreWorkItem(req) {
      const item = visibleItem(req.id);
      direct(item, "ignore", "", req.reason, false);
      return { item };
    },
    async undoIgnoreWorkItem(req) {
      const item = visibleItem(req.id);
      direct(item, "unignore", "", "", false);
      return { item };
    },
    async bulkWorkItems(req) {
      const kind = BULK_ACTIONS[req.action as keyof typeof BULK_ACTIONS];
      if (!kind) throw invalid("choose start, assign or ignore");
      if (!req.ids.length) throw invalid("choose at least one item");
      const items = [...new Set(req.ids)].map(visibleItem);
      if (items.some((w) => !maintains(w.crewId))) throw denied("bulk actions are for the crew's maintainers");
      return bulk(items, kind, req.bot, req.reason, req.confirmCount, `${items.length} chosen items`);
    },
    async startWaitingWorkItems(req) {
      const ig = ops.integrationSource(req.integrationId);
      if (!ig || (!ops.isPlatform() && !ops.myCrews().includes(ig.crewId))) throw notFound("integration");
      if (!maintains(ig.crewId)) throw denied("bulk actions are for the crew's maintainers");
      const items = ops.items
        .filter((w) => w.integrationId === ig.id && !w.startQueued && (w.status === "unrouted" || (w.status === "routed" && !w.sessionId)))
        .reverse();
      return bulk(items, "start", req.bot, "", req.confirmCount, `every waiting item from integration ${ig.name}`);
    },
    async listWorkItems(req) {
      const crews = ops.isAuditor() ? undefined : ops.myCrews();
      const items = ops.items.filter(
        (w) =>
          (!crews || crews.includes(w.crewId)) &&
          (!req.source || w.source === req.source) &&
          (!req.status || w.status === req.status) &&
          (!req.crewId || w.crewId === req.crewId) &&
          (!req.integrationId || w.integrationId === req.integrationId) &&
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
    async getReviewPanel(req) {
      const item = ops.items.find((w) => w.id === req.workItemId);
      if (!item) throw notFound("work item");
      if (!ops.isAuditor() && !ops.myCrews().includes(item.crewId)) throw notFound("work item");
      return { offer: panelOffer(item), runs: panels.get(panelThread(item)) ?? [] };
    },
    async askReviewPanel(req) {
      const item = ops.items.find((w) => w.id === req.workItemId);
      if (!item) throw notFound("work item");
      const offer = panelOffer(item);
      if (!offer.canAsk) throw new ConnectError(offer.unavailable, Code.FailedPrecondition);
      if ((panels.get(panelThread(item)) ?? []).some((r) => r.status === "running")) {
        throw new ConnectError("a Review panel is already reviewing this merge request", Code.FailedPrecondition);
      }
      const run = create(ReviewPanelRunSchema, {
        id: uuid(),
        goalId: uuid(),
        status: "running",
        via: "workbench",
        requestedBy: ME.id,
        requestedByName: ME.displayName,
        createdAt: timestampNow(),
        estimateMicros: offer.estimateMicros,
        reviewers: offer.seats.map((s) => s.bot),
      });
      panels.set(panelThread(item), [run, ...(panels.get(panelThread(item)) ?? [])]);
      return { run };
    },
    async getSessionHandoffs() {
      // The mock's bot sessions hand nothing on.
      return {};
    },
    async listRoutingDecisions(req) {
      return { decisions: ops.decisions.filter((d) => (!req.workItemId || d.workItemId === req.workItemId) && (!req.crewId || d.crewId === req.crewId) && (!req.outcome || d.outcome === req.outcome)) };
    },
    async getRoutingRules(req) {
      // The central rules file as the mock world has it (P5.5).
      const ig = req.integrationId ? ops.integrationSource(req.integrationId) : undefined;
      if (req.integrationId && (!ig || (!ops.isPlatform() && !ops.myCrews().includes(ig.crewId)))) throw notFound("integration");
      return mockRules(!!ig);
    },
    async dryRunRouting(req) {
      // Which rule would take the item now, recording nothing (P5.5).
      const item = ops.items.find((w) => w.id === req.workItemId);
      if (!item || (!ops.isAuditor() && !ops.myCrews().includes(item.crewId))) throw notFound("work item");
      const rules = mockRules(true);
      const value = (f: string) => ({ source: item.source, kind: item.kind, state: item.state, project: item.project })[f] ?? "";
      const matches = (r: (typeof rules.rules)[number]) => r.match.every((m) => m.values.includes(value(m.field)));
      const chosen = rules.rules.find(matches);
      const routed = chosen?.action === "route";
      const bot = routed ? chosen.bot : "";
      const crewId = routed ? chosen.target?.crewId || item.crewId : "";
      const outcome = !chosen ? "unrouted" : chosen.action === "ignore" ? "ignored" : "routed";
      const last = ops.decisions.filter((d) => d.workItemId === item.id).at(-1);
      return {
        decision: {
          workItemId: item.id,
          rule: chosen?.name ?? "",
          outcome,
          bot,
          crewId,
          reason: chosen ? `Rule ${chosen.name} matches.` : "No rule matches: it would wait in the Inbox for a person.",
          rulesVersion: `${rules.file}@${rules.version}`,
        },
        target: routed ? chosen.target : undefined,
        rulesFile: rules.file,
        rulesVersion: rules.version,
        ruleChecks: rules.rules.map((r) => ({ name: r.name, matches: matches(r), chosen: r === chosen })),
        fileRule: chosen?.name ?? "",
        last,
        sameAsLast: !!last && last.outcome === outcome && last.bot === bot && last.crewId === crewId,
        sessions: item.sessionId
          ? [{ bot: item.bot, botDisplayName: item.bot, sessionId: item.sessionId, state: item.status === "failed" ? "failed" : "running" }]
          : [],
      };
    },
    async replayIntegrationItems(req) {
      if (!ops.isPlatform()) throw denied("only platform engineers replay work items");
      const ig = ops.integrationSource(req.integrationId);
      if (!ig) throw notFound("integration");
      const items = ops.items
        .filter((w) => w.integrationId === ig.id && !w.startQueued && (w.status === "unrouted" || w.status === "failed" || (w.status === "routed" && !w.sessionId)))
        .slice(0, req.limit || 20);
      return bulk(items, "start", ig.defaultBot, "", req.confirmCount, `a replay of integration ${ig.name}`);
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
      ...(s?.skills.length ? { skills: s.skills.map((k) => ({ entry: k.entry, name: k.name, version: k.version, digest: k.digest })) } : {}),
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
