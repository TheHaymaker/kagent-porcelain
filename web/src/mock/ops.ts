/**
 * The mock world's crews, bots, work items and work ledger: two crews, six
 * bots with run history, work that arrived from GitLab, Jira, Cloud
 * Monitoring and Teams with its routing decisions, and three goals whose
 * tasks sit in every board column. Mutable, with change notification so
 * WatchBoard can stream. Nothing here runs at module load (world.ts imports
 * this file, and this file reads world.ts's people only inside functions).
 */
import { create, type JsonObject } from "@bufbuild/protobuf";
import { type Timestamp } from "@bufbuild/protobuf/wkt";
import { ActionKind } from "@/gen/workbench/v1/approvals_pb";
import { BotRunOutcome, BotRunTrigger, BotSchema, BotStatus, BotRunSchema, type Bot, type BotRun, type BotSpec } from "@/gen/workbench/v1/bots_pb";
import type { Person } from "@/gen/workbench/v1/common_pb";
import { CrewRole, type Crew } from "@/gen/workbench/v1/crews_pb";
import { RoutingDecisionSchema, WorkItemMergeRequestSchema, WorkItemSchema, type RoutingDecision, type WorkItem } from "@/gen/workbench/v1/ingest_pb";
import {
  AssigneeKind,
  BoardColumnSchema,
  BoardSchema,
  CheckSchema,
  GoalSchema,
  GoalStatus,
  TaskStatus,
  VerificationKind,
  VerificationOutcome,
  WorkTaskSchema,
  type Board,
  type Check,
  type Goal,
  type WorkTask,
} from "@/gen/workbench/v1/work_pb";
import type { VerifyChainResponse } from "@/gen/workbench/v1/audit_pb";
import { Role as WbRole } from "@/gen/workbench/v1/identity_pb";
import { COLUMNS } from "@/work/logic";
import { uuid } from "./runtime";
import { ago, DANA, makeApproval, ME, now, SAM, seedTurn, type World } from "./world";

const person = (id: string, displayName: string, email: string): Person => ({ $typeName: "workbench.v1.Person", id, displayName, email });

/** The ledger starts task sessions as someone other than the viewer, so they stay off Home's recent list. */
const LEDGER = "workbench-ledger";

export interface BoardScope {
  goalId?: string;
  appId?: string;
  crewId?: string;
}

export class OpsWorld {
  /** The crews, as the crew mock (mock/crews.ts) serves them, with the caller's role. */
  crewSource: () => Crew[] = () => [];
  get crews(): Crew[] {
    return this.crewSource();
  }
  /** An integration's routing settings, as the integrations mock (mock/integrations.ts) holds them. */
  integrationSource: (id: string) => { id: string; name: string; crewId: string; defaultBot: string; kind?: number; baseUrl?: string; target?: string; appId?: string } | undefined = () => undefined;
  /** A crew's integrations' routing settings (mock/integrations.ts). */
  integrationsOf: (crewId: string) => { id: string; name: string; crewId: string; defaultBot: string }[] = () => [];
  /** A crew's tool grants and autonomy ceiling (mock/crews.ts). */
  crewGrants: (crewId: string) => { server: string; tool: string }[] = () => [];
  crewCeiling: (crewId: string) => string = () => "";
  /** Runs before every board read; the preview's Verifier (mock/work.ts) moves along here. */
  beforeRead: (() => void) | undefined;
  bots: Bot[] = [];
  runs: BotRun[] = [];
  items: WorkItem[] = [];
  decisions: RoutingDecision[] = [];
  rawPayloads = new Map<string, string>();
  goals: Goal[] = [];
  tasks: WorkTask[] = [];
  /** Set to make VerifyChain report a break. */
  chainBroken = false;
  version: Timestamp = now();
  private listeners = new Set<() => void>();
  private ticker: ReturnType<typeof setTimeout> | undefined;
  private demoStep = 0;

  constructor(private world: World) {
    seedOps(this, world);
  }

  isPlatform(): boolean {
    return this.world.roles.includes(WbRole.PLATFORM_ENGINEER);
  }
  isAuditor(): boolean {
    return this.isPlatform() || this.world.roles.includes(WbRole.AUDITOR);
  }
  myCrews(): string[] {
    return this.crews.filter((c) => c.callerRole !== CrewRole.UNSPECIFIED).map((c) => c.id);
  }

  /**
   * A sample an integration sent (SendSampleWorkItem): routed to the
   * integration's default bot when it has one, as the consumer would when no
   * rule claims it, and otherwise left unrouted.
   */
  addSampleItem(
    init: Pick<WorkItem, "source" | "kind" | "state" | "externalId" | "dedupeKey" | "title" | "project" | "crewId" | "bot" | "body" | "integrationId">,
  ): WorkItem {
    return this.addIntegrationItem(
      { ...init, labels: ["workbench-sample"], reporter: "workbench-sample", directedBy: this.world.me },
      { workbenchSample: true, dedupeKey: init.dedupeKey },
      "sample",
    );
  }

  /**
   * An open issue an integration imported (ImportOpenIssues): routed like the
   * webhook delivery of its opening would be, and waiting for a start slot.
   */
  addImportedItem(
    init: Pick<
      WorkItem,
      "source" | "kind" | "state" | "externalId" | "dedupeKey" | "title" | "project" | "crewId" | "bot" | "body" | "labels" | "reporter" | "integrationId"
    >,
  ): WorkItem {
    return this.addIntegrationItem(init, { object_kind: "issue", workbenchImport: true, dedupeKey: init.dedupeKey }, "import");
  }

  /**
   * Where the integration fallback sends an item no rule claims, with its
   * reason and code, as the consumer decides: its default bot when the bot
   * is active, otherwise unrouted, saying which setting is missing.
   */
  integrationRoute(integrationId: string, crewId: string, defaultBot: string): { bot: string; code: string; reason: string } {
    const name = this.integrationSource(integrationId)?.name ?? integrationId;
    if (!crewId) return { bot: "", code: "integration.no_crew", reason: `no rule matched, and integration ${name} has no crew` };
    if (!defaultBot) return { bot: "", code: "integration.no_default_bot", reason: `no rule matched, and integration ${name} has no default bot` };
    const b = this.bots.find((x) => x.crewId === crewId && x.name === defaultBot && x.status !== BotStatus.RETIRED);
    if (!b) return { bot: "", code: "integration.default_bot_inactive", reason: `no rule matched, and default bot ${defaultBot} of integration ${name} no longer exists in its crew` };
    if (b.status !== BotStatus.ACTIVE)
      return {
        bot: "",
        code: "integration.default_bot_inactive",
        reason: `no rule matched, and default bot ${defaultBot} of integration ${name} is not active (it is ${BotStatus[b.status].toLowerCase()})`,
      };
    return { bot: defaultBot, code: "integration.default_bot", reason: `no rule matched; default bot ${defaultBot} of integration ${name} chosen` };
  }

  private addIntegrationItem(
    init: Pick<WorkItem, "source" | "kind" | "state" | "externalId" | "dedupeKey" | "title" | "project" | "crewId" | "bot" | "body" | "integrationId"> &
      Partial<Pick<WorkItem, "labels" | "reporter" | "directedBy">>,
    raw: object,
    idTag: string,
  ): WorkItem {
    const id = `wi_${idTag}_${uuid().slice(0, 8)}`;
    const route = this.integrationRoute(init.integrationId, init.crewId, init.bot);
    const routed = !!route.bot;
    const item = create(WorkItemSchema, {
      ...init,
      id,
      status: routed ? "routed" : "unrouted",
      bot: route.bot,
      startQueued: routed && idTag === "import",
      attempts: 1,
      receivedAt: now(),
      updatedAt: now(),
    });
    this.items.unshift(item);
    this.rawPayloads.set(id, JSON.stringify(raw));
    this.decisions.push(
      create(RoutingDecisionSchema, {
        id: uuid(),
        workItemId: id,
        decidedAt: now(),
        rulesVersion: "routes.yaml@7c41e2a",
        rule: routed ? `integration:${init.integrationId}` : "",
        outcome: routed ? "routed" : "unrouted",
        bot: item.bot,
        crewId: init.crewId,
        reason: route.reason,
        code: route.code,
      }),
    );
    this.changed();
    return item;
  }

  changed(): void {
    this.version = now();
    for (const l of [...this.listeners]) l();
  }

  /** Resolves on the next change, or when the signal aborts. */
  nextChange(signal: AbortSignal): Promise<void> {
    return new Promise((resolve) => {
      const done = () => {
        this.listeners.delete(done);
        signal.removeEventListener("abort", done);
        resolve();
      };
      this.listeners.add(done);
      signal.addEventListener("abort", done);
    });
  }

  board(scope: BoardScope): Board {
    this.beforeRead?.();
    const goals = this.goals.filter(
      (g) => (scope.goalId && g.id === scope.goalId) || (scope.appId && g.appId === scope.appId) || (scope.crewId && g.crewId === scope.crewId),
    );
    const ids = new Set(goals.map((g) => g.id));
    const tasks = this.tasks.filter((t) => ids.has(t.goalId));
    return create(BoardSchema, {
      goals,
      columns: COLUMNS.map((status) => create(BoardColumnSchema, { status, tasks: tasks.filter((t) => t.status === status).sort((a, b) => a.position - b.position) })),
      version: this.version,
    });
  }

  goalOf(task: WorkTask): Goal | undefined {
    return this.goals.find((g) => g.id === task.goalId);
  }

  /** Pending tasks whose dependencies are all done become ready. */
  advance(): void {
    for (const t of this.tasks) {
      if (t.status !== TaskStatus.PENDING) continue;
      if (t.dependsOn.every((d) => this.tasks.find((x) => x.id === d)?.status === TaskStatus.DONE)) {
        t.status = TaskStatus.READY;
        t.updatedAt = now();
      }
    }
  }

  /** Starts a task's session the way the conductor does: a new session as the ledger, with the instructions as its first turn. */
  startSession(task: WorkTask, reply: string): string {
    const session = this.world.addSession(task.title, 0, LEDGER);
    seedTurn(this.world, session.id, task.instructions || task.title, reply);
    return session.id;
  }

  /** While someone watches a board, a tester finishes and its check lands, so the board visibly moves. */
  startDemo(): void {
    if (this.ticker || this.world.pace === 0 || this.demoStep > 1) return;
    const step = () => {
      const test = this.tasks.find((t) => t.id === "wt_inv_test");
      if (!test) return;
      if (this.demoStep === 0 && test.status === TaskStatus.RUNNING) {
        test.status = TaskStatus.AWAITING_VERIFICATION;
        test.report = { summary: "Added 6 tests for the weekly summary; all 18 pass locally." };
        test.updatedAt = now();
      } else if (this.demoStep === 1 && test.status === TaskStatus.AWAITING_VERIFICATION) {
        passCheck(test, check(VerificationKind.CHECKS, true, "build_run_checks: 18 passed, 0 failed", "agent:workbench/tester", { buildId: "b-7745" }));
        this.advance();
        this.world.recordAudit("work.task.verified", `“${test.title}” passed its build checks`, { appId: "app_invoice" });
      } else {
        this.ticker = undefined;
        return;
      }
      this.demoStep++;
      this.changed();
      this.ticker = this.demoStep > 1 ? undefined : setTimeout(step, 9000 * this.world.pace);
    };
    this.ticker = setTimeout(step, 9000 * this.world.pace);
  }

  verifyChain(): Omit<VerifyChainResponse, "$typeName"> {
    const checked = BigInt(this.world.audit.length + 2412);
    if (this.chainBroken) {
      return { ok: false, checked: checked - 300n, headSeq: checked, headHash: hex(64), brokenAtSeq: checked - 299n, brokenEventId: "aud_7f2c19", reason: "the event's hash does not match its contents" };
    }
    return { ok: true, checked, headSeq: checked, headHash: hex(64), brokenAtSeq: 0n, brokenEventId: "", reason: "" };
  }

  /**
   * The scripted build in the first conversation also plans a goal, so its
   * progress card is replaced by the board, which moves as the build does.
   */
  scriptStage(stage: "planned" | "tested" | "checked" | "verified", appId: string, sessionId: string): void {
    const id = (k: string) => `wt_exp_${k}`;
    const find = (k: string) => this.tasks.find((t) => t.id === id(k));
    if (stage === "planned") {
      if (this.goals.some((g) => g.appId === appId)) return;
      const goal = makeGoal({ id: "goal_expense", title: "Build expense-tracker", description: "An expense tracker with receipt uploads and monthly totals.", appId, crewId: "", createdBy: "agent:workbench/builder", minutesAgo: 0 });
      this.goals.unshift(goal);
      this.tasks.push(
        makeTask({ id: id("plan"), goalId: goal.id, position: 1, phase: "planner", title: "Plan the app", assignee: "workbench/planner", status: TaskStatus.DONE, verificationKind: VerificationKind.NONE, attempts: 1, sessionId, checks: [check(VerificationKind.NONE, true, "You chose who can use it.", ME.id)] }),
        makeTask({ id: id("build"), goalId: goal.id, position: 2, phase: "builder", title: "Write the app and its tests", assignee: "workbench/builder", status: TaskStatus.RUNNING, verificationKind: VerificationKind.CHECKS, attempts: 1, sessionId, dependsOn: [id("plan")] }),
        makeTask({ id: id("verify"), goalId: goal.id, position: 3, phase: "verifier", title: "Try the preview like you would", assignee: "workbench/verifier", status: TaskStatus.PENDING, verificationKind: VerificationKind.VERIFIER, verifiesTaskId: id("build"), dependsOn: [id("build")] }),
      );
    } else if (stage === "tested") {
      const build = find("build");
      if (build) {
        build.status = TaskStatus.AWAITING_VERIFICATION;
        build.report = { summary: "Wrote the app, 3 pages and 12 tests." };
      }
    } else if (stage === "checked") {
      const build = find("build");
      if (build) passCheck(build, check(VerificationKind.CHECKS, true, "build_run_checks: 12 passed in 1.84s", "agent:workbench/builder", { buildId: "b-1" }));
      this.advance();
      const verify = find("verify");
      if (verify) {
        verify.status = TaskStatus.RUNNING;
        verify.attempts = 1;
        verify.sessionId = this.startSession(verify, "Opening the preview to add an expense and attach a receipt.");
      }
    } else {
      const verify = find("verify");
      if (verify) {
        verify.status = TaskStatus.DONE;
        verify.report = { summary: "Added an expense with a receipt and saw it in March's total." };
        verify.finishedAt = now();
        const build = find("build");
        build?.verification?.checks.push(
          check(VerificationKind.VERIFIER, true, "Adding an expense with a receipt works, and the monthly total updates.", "agent:workbench/verifier", verifierEvidence("https://expense-tracker-preview.run.example.com", true)),
        );
      }
      const goal = this.goals.find((g) => g.appId === appId);
      if (goal) goal.status = GoalStatus.DONE;
    }
    this.changed();
  }
}

function hex(n: number): string {
  return Array.from({ length: n }, () => "0123456789abcdef"[Math.floor(Math.random() * 16)]).join("");
}

export function check(kind: VerificationKind, passed: boolean, summary: string, recordedBy: string, evidence?: JsonObject, minutesAgo = 0, sourceTaskId = ""): Check {
  return create(CheckSchema, { kind, passed, summary, recordedBy, evidence, sourceTaskId, at: ago(minutesAgo) });
}

/** A check passed: the task is done, on this attempt. */
export function passCheck(task: WorkTask, c: Check): void {
  task.verification = { $typeName: "workbench.v1.Verification", attempt: task.attempts, checks: [...(task.verification?.checks ?? []), c], outcome: VerificationOutcome.PASSED };
  task.status = TaskStatus.DONE;
  task.finishedAt = now();
  task.updatedAt = now();
}

export function failCheck(task: WorkTask, c: Check): void {
  task.verification = { $typeName: "workbench.v1.Verification", attempt: task.attempts, checks: [...(task.verification?.checks ?? []), c], outcome: VerificationOutcome.FAILED };
  task.status = TaskStatus.FAILED;
  task.lastError = c.summary;
  task.finishedAt = now();
  task.updatedAt = now();
}

function verifierEvidence(url: string, passed: boolean): JsonObject {
  return {
    phase: "Phase 1",
    url,
    steps: passed
      ? [
          { step: "Add an expense of £42.10 with a receipt", expected: "It appears in the list", result: "pass", observed: "Shown at the top with a paperclip", evidence: ["sha256:5b1e"] },
          { step: "Open March's totals", expected: "The total includes £42.10", result: "pass", observed: "Total £318.40", evidence: ["sha256:9c3a"] },
        ]
      : [
          { step: "Open the weekly summary email preview", expected: "A table of overdue invoices with totals", result: "pass", observed: "The table lists 7 invoices", evidence: ["sha256:1f0d"] },
          { step: "Check the totals row", expected: "The sum of the amounts", result: "fail", observed: "Shows NaN when a credit note is in the list", evidence: ["sha256:a77e"] },
        ],
    evidence: passed
      ? [
          { ref: "sha256:5b1e8f0c2d4a6b8e0f1a3c5d7e9f1b3d5f7a9c1e3a5c7e9b1d3f5a7c9e1b3d5f", kind: "screenshot", caption: "Expense list after adding a receipt", url: `${url}/expenses` },
          { ref: "sha256:9c3a7d1e5f9b3d7f1a5c9e3b7d1f5a9c3e7b1d5f9a3c7e1b5d9f3a7c1e5b9d3f", kind: "screenshot", caption: "March totals", url: `${url}/totals?month=2026-03` },
        ]
      : [
          { ref: "sha256:1f0d2c3b4a5968778695a4b3c2d1e0f1a2b3c4d5e6f708192a3b4c5d6e7f8091", kind: "screenshot", caption: "Summary email preview", url: `${url}/admin/summary-preview` },
          { ref: "sha256:a77e1c2b3d4e5f60718293a4b5c6d7e8f9011223344556677889900aabbccddee", kind: "screenshot", caption: "Totals row showing NaN", url: `${url}/admin/summary-preview#totals` },
        ],
  };
}

function makeGoal(init: { id: string; title: string; description: string; appId: string; crewId: string; createdBy: string; minutesAgo: number; requester?: Person; status?: GoalStatus; source?: string }): Goal {
  return create(GoalSchema, {
    id: init.id,
    title: init.title,
    description: init.description,
    appId: init.appId,
    crewId: init.crewId,
    requester: init.requester ?? ME,
    createdBy: init.createdBy,
    status: init.status ?? GoalStatus.OPEN,
    sourceWorkItemId: init.source ?? "",
    autoStart: true,
    createdAt: ago(init.minutesAgo),
    updatedAt: ago(Math.max(0, init.minutesAgo - 5)),
  });
}

function makeTask(init: {
  id: string;
  goalId: string;
  position: number;
  phase: string;
  title: string;
  instructions?: string;
  assignee: string;
  bot?: boolean;
  status: TaskStatus;
  verificationKind: VerificationKind;
  verifiesTaskId?: string;
  dependsOn?: string[];
  attempts?: number;
  maxAttempts?: number;
  sessionId?: string;
  checks?: Check[];
  outcome?: VerificationOutcome;
  report?: JsonObject;
  lastError?: string;
  minutesAgo?: number;
}): WorkTask {
  const checks = init.checks ?? [];
  const outcome =
    init.outcome ??
    (init.status === TaskStatus.DONE && checks.length ? VerificationOutcome.PASSED : init.status === TaskStatus.FAILED && checks.some((c) => !c.passed) ? VerificationOutcome.FAILED : VerificationOutcome.UNSPECIFIED);
  const at = ago(init.minutesAgo ?? 30);
  return create(WorkTaskSchema, {
    id: init.id,
    goalId: init.goalId,
    position: init.position,
    phase: init.phase,
    title: init.title,
    instructions: init.instructions ?? "",
    assigneeKind: init.bot ? AssigneeKind.BOT : AssigneeKind.AGENT,
    assignee: init.assignee,
    sessionId: init.sessionId ?? "",
    status: init.status,
    report: init.report,
    verificationKind: init.verificationKind,
    verification: { attempt: init.attempts ?? 0, checks, outcome },
    verifiesTaskId: init.verifiesTaskId ?? "",
    dependsOn: init.dependsOn ?? [],
    attempts: init.attempts ?? 0,
    maxAttempts: init.maxAttempts ?? 3,
    lastError: init.lastError ?? "",
    createdAt: at,
    updatedAt: at,
    startedAt: init.attempts ? at : undefined,
    finishedAt: init.status === TaskStatus.DONE || init.status === TaskStatus.FAILED || init.status === TaskStatus.CANCELLED ? at : undefined,
  });
}

function spec(init: Partial<Omit<BotSpec, "$typeName" | "heartbeat" | "schedules" | "toolGrants" | "milestones" | "skills">> & {
  skills?: { entry: string; name: string; version: string }[];
  heartbeat?: { seconds: number; watcher: string; config: JsonObject };
  schedules?: { name: string; cron: string; timeZone: string; prompt: string }[];
  toolGrants?: Record<string, string[]>;
  milestones?: { title: string; status: string; note?: string; minutesAgo: number }[];
}): BotSpec {
  return {
    $typeName: "workbench.v1.BotSpec",
    displayName: init.displayName ?? "",
    goal: init.goal ?? "",
    agent: init.agent ?? "",
    model: init.model ?? "",
    triggers: init.triggers ?? [],
    memoryScope: init.memoryScope ?? "bot",
    lessons: init.lessons ?? [],
    autonomy: init.autonomy ?? "suggest",
    handoff: init.handoff ?? false,
    maxRunsPerMergeRequest: init.maxRunsPerMergeRequest ?? 0,
    heartbeat: init.heartbeat
      ? {
          $typeName: "workbench.v1.BotHeartbeat",
          interval: { $typeName: "google.protobuf.Duration", seconds: BigInt(init.heartbeat.seconds), nanos: 0 },
          watcher: init.heartbeat.watcher,
          config: init.heartbeat.config,
        }
      : undefined,
    schedules: (init.schedules ?? []).map((s) => ({ $typeName: "workbench.v1.BotSchedule", ...s, scheduledRunId: `sr_${s.name}` })),
    toolGrants: Object.entries(init.toolGrants ?? {}).map(([server, tools]) => ({ $typeName: "workbench.v1.ToolGrant", server, tools })),
    milestones: (init.milestones ?? []).map((m, i) => ({ $typeName: "workbench.v1.BotMilestone", id: `ms_${i + 1}`, title: m.title, status: m.status, note: m.note ?? "", updatedAt: ago(m.minutesAgo) })),
    skills: (init.skills ?? []).map((k) => ({ $typeName: "workbench.v1.SkillPin", ...k, digest: "" })),
  };
}

function seedOps(ops: OpsWorld, world: World): void {
  const PRIYA = person("u-priya", "Priya Shah", "priya.shah@example.com");
  // The crews (crew_finance, crew_payments) are mock/crews.ts's, read through ops.crews.

  // Sessions bots and tasks ran in.
  const run = (title: string, ask: string, reply: string) => {
    const s = world.addSession(title, 0, LEDGER);
    seedTurn(world, s.id, ask, reply);
    return s.id;
  };
  const sCi = run("ci-watcher: pipeline #48213", "Pipeline #48213 on payments-api main failed in integration-tests.", "Two failures, both in `TestRefundRounding`: the test compares floats. Fixing it on a branch and running the checks.");
  const sMr = run("mr-reviewer: !912", "Review merge request !912 on payments-api.", "Left 3 comments: missing test for a repeated idempotency key, a log line that prints the card token's last 4 twice, and a naming nit. Not approving: people do that.");
  const sDeps = run("dependency-maintainer: weekly bumps", "Check every finance app for outdated dependencies and open merge requests.", "Opened 2 merge requests: invoice-reminders (jinja2 3.1.4 → 3.1.6) and lunch-poll (flask 3.0.3 → 3.1.1). Checks pass on both.");
  const sTriage = run("ticket-triager: FIN-229", "New ticket FIN-229: Add VAT column to invoice export.", "Labelled it `invoice-export` and `enhancement`, and asked Priya which VAT rate applies to EU customers.");

  // Bots
  const bot = (init: Partial<Omit<Bot, "$typeName">> & { id: string; name: string; spec: BotSpec }) =>
    create(BotSchema, { version: 1, createdAt: ago(60 * 24 * 20), updatedAt: ago(60 * 24), ...init });
  ops.bots.push(
    bot({
      id: "bot_ci",
      name: "ci-watcher",
      crewId: "crew_payments",
      status: BotStatus.ACTIVE,
      owner: SAM,
      version: 4,
      lastHeartbeatAt: ago(6),
      lastRunAt: ago(48),
      lastChangeAt: ago(60 * 24 * 6),
      spec: spec({
        displayName: "CI watcher",
        goal: "Keep main green on payments-api: when a pipeline fails, find out why, fix flaky tests on a branch and open a merge request with the fix.",
        agent: "crew-payments/ci-watcher",
        model: "claude-sonnet",
        triggers: ["gitlab-pipeline-failed"],
        memoryScope: "crew",
        lessons: ["les_go_flaky_time", "les_payments_float"],
        autonomy: "draft",
        heartbeat: { seconds: 900, watcher: "gitlab_pipeline", config: { project: "payments/payments-api", ref: "main" } },
        toolGrants: {
          "gitlab-mcp": ["gitlab_get_pipeline", "gitlab_get_job_log", "gitlab_create_branch", "gitlab_commit_files", "gitlab_create_merge_request"],
          "build-mcp": ["build_run_checks"],
        },
        milestones: [
          { title: "Every red pipeline on main triaged within 30 minutes", status: "done", note: "Held for 4 weeks.", minutesAgo: 60 * 24 * 7 },
          { title: "Flaky test rate under 2%", status: "open", note: "3.1% this week, down from 6.4%.", minutesAgo: 60 * 24 },
        ],
      }),
    }),
    bot({
      id: "bot_mr",
      name: "mr-reviewer",
      crewId: "crew_payments",
      status: BotStatus.ACTIVE,
      owner: SAM,
      version: 2,
      lastRunAt: ago(22),
      lastChangeAt: ago(60 * 24 * 12),
      spec: spec({
        displayName: "MR reviewer",
        goal: "Review every merge request on payments-api within an hour: tests, risky changes and the team's conventions. Comment; never approve or merge.",
        agent: "crew-payments/mr-reviewer",
        model: "claude-sonnet",
        triggers: ["gitlab-merge-request-opened"],
        toolGrants: { "gitlab-mcp": ["gitlab_get_merge_request", "gitlab_list_merge_requests", "gitlab_comment_merge_request"] },
      }),
    }),
    bot({
      id: "bot_deps",
      name: "dependency-maintainer",
      crewId: "crew_finance",
      status: BotStatus.ACTIVE,
      owner: ME,
      version: 3,
      lastRunAt: ago(60 * 26),
      lastChangeAt: ago(60 * 24 * 9),
      spec: spec({
        displayName: "Dependency maintainer",
        goal: "Keep the finance apps' dependencies current: bump patch and minor versions every week, run the checks, and open one merge request per app.",
        agent: "crew-finance-apps/dependency-maintainer",
        model: "claude-haiku",
        autonomy: "draft",
        schedules: [{ name: "weekly-bumps", cron: "0 6 * * 1", timeZone: "Europe/London", prompt: "Check every finance app for outdated dependencies and open merge requests." }],
        toolGrants: {
          "gitlab-mcp": ["gitlab_get_file", "gitlab_create_branch", "gitlab_commit_files", "gitlab_create_merge_request"],
          "build-mcp": ["build_run_checks"],
        },
        milestones: [{ title: "Every finance app on a supported Python", status: "done", minutesAgo: 60 * 24 * 14 }],
      }),
    }),
    bot({
      id: "bot_triage",
      name: "ticket-triager",
      crewId: "crew_finance",
      status: BotStatus.PAUSED,
      owner: ME,
      version: 2,
      lastHeartbeatAt: ago(60 * 24 * 3),
      lastRunAt: ago(60 * 24 * 3 + 30),
      lastChangeAt: ago(60 * 24 * 3),
      spec: spec({
        displayName: "Ticket triager",
        goal: "Read new FIN tickets in Jira: label them, ask for missing details and link duplicates.",
        agent: "crew-finance-apps/ticket-triager",
        model: "claude-haiku",
        triggers: ["jira-fin-new"],
        heartbeat: { seconds: 3600, watcher: "jira_jql", config: { jql: "project = FIN AND status = New ORDER BY created DESC" } },
        toolGrants: { "jira-mcp": ["jira_get_issue", "jira_search", "jira_add_comment", "jira_add_labels", "jira_link_issues"] },
      }),
    }),
    bot({
      id: "bot_oncall",
      name: "oncall-investigator",
      crewId: "crew_payments",
      status: BotStatus.DRAFT,
      owner: DANA,
      spec: spec({
        displayName: "On-call investigator",
        goal: "When a payments alert fires, gather logs, metrics and recent deploys, and post a first look to the on-call channel.",
        agent: "crew-payments/oncall-investigator",
        triggers: ["alert-payments-latency"],
        schedules: [
          { name: "morning-handover", cron: "45 8 * * *", timeZone: "Europe/London", prompt: "Write the morning shift handover." },
          { name: "evening-handover", cron: "45 20 * * *", timeZone: "Europe/London", prompt: "Write the evening shift handover." },
        ],
        milestones: [
          { title: "Handover 11 Dec evening", status: "done", note: "One BigQuery timeout at 14:22 cleared on retry. Nothing open on invoice-reminders.", minutesAgo: 60 * 5 },
          { title: "Handover 11 Dec morning", status: "done", note: "Quiet night. No alerts fired and nothing was handed to a person.", minutesAgo: 60 * 17 },
          { title: "payments-latency 9 Dec", status: "done", note: "Slow queries after the 14:00 deploy; rolled back by Dana.", minutesAgo: 60 * 50 },
        ],
        memoryScope: "none",
        toolGrants: { "observability-mcp": ["logs_query", "metrics_query"], "gitlab-mcp": ["gitlab_list_deployments"] },
      }),
    }),
    bot({
      id: "bot_notes",
      name: "release-notes",
      crewId: "crew_payments",
      status: BotStatus.RETIRED,
      owner: SAM,
      lastRunAt: ago(60 * 24 * 30),
      spec: spec({ displayName: "Release notes", goal: "Draft release notes from merged merge requests every Friday.", agent: "crew-payments/release-notes" }),
    }),
  );

  // Runs, newest first
  const botRun = (botId: string, minutesAgo: number, trigger: BotRunTrigger, ref: string, summary: string, outcome: BotRunOutcome, cents: number, sessionId = "") =>
    create(BotRunSchema, {
      id: uuid(),
      botId,
      trigger,
      triggerRef: ref,
      summary,
      sessionId,
      startedAt: ago(minutesAgo),
      finishedAt: outcome === BotRunOutcome.RUNNING ? undefined : ago(Math.max(0, minutesAgo - 12)),
      outcome,
      costCents: BigInt(cents),
    });
  ops.runs.push(
    botRun("bot_ci", 48, BotRunTrigger.WORK_ITEM, "gitlab:pipeline:48213", "Fixing TestRefundRounding on payments-api main", BotRunOutcome.RUNNING, 61, sCi),
    botRun("bot_ci", 60 * 5, BotRunTrigger.HEARTBEAT, "payments-api@main", "Pipeline #48190 red: a timeout in the sandbox gateway; retried and it passed", BotRunOutcome.SUCCEEDED, 23),
    botRun("bot_ci", 60 * 26, BotRunTrigger.WORK_ITEM, "gitlab:pipeline:48102", "Opened !905: pin the test clock in TestSettlementCutoff", BotRunOutcome.SUCCEEDED, 142),
    botRun("bot_ci", 60 * 50, BotRunTrigger.WORK_ITEM, "gitlab:pipeline:48011", "Could not reproduce the failure in three runs", BotRunOutcome.FAILED, 97),
    botRun("bot_ci", 60 * 73, BotRunTrigger.HEARTBEAT, "payments-api@main", "Session timed out waiting on the job log", BotRunOutcome.TIMED_OUT, 38),
    botRun("bot_mr", 22, BotRunTrigger.WORK_ITEM, "gitlab:merge_request:912", "Reviewed !912: 3 comments, one must-fix", BotRunOutcome.SUCCEEDED, 44, sMr),
    botRun("bot_mr", 60 * 3, BotRunTrigger.WORK_ITEM, "gitlab:merge_request:910", "Reviewed !910: looks fine, one naming nit", BotRunOutcome.SUCCEEDED, 31),
    botRun("bot_mr", 60 * 20, BotRunTrigger.WORK_ITEM, "gitlab:merge_request:906", "Reviewed !906: asked for a test on partial refunds", BotRunOutcome.SUCCEEDED, 52),
    botRun("bot_deps", 60 * 26, BotRunTrigger.SCHEDULE, "weekly-bumps", "Opened 2 merge requests: invoice-reminders and lunch-poll", BotRunOutcome.SUCCEEDED, 18, sDeps),
    botRun("bot_deps", 60 * 24 * 8, BotRunTrigger.SCHEDULE, "weekly-bumps", "Nothing to bump this week", BotRunOutcome.SUCCEEDED, 4),
    botRun("bot_deps", 60 * 24 * 15, BotRunTrigger.MANUAL, "", "Raised inventory-dashboard to Python 3.12; checks pass", BotRunOutcome.SUCCEEDED, 66),
    botRun("bot_triage", 60 * 24 * 3 + 30, BotRunTrigger.WORK_ITEM, "jira:FIN-229", "Labelled FIN-229 and asked about the VAT rate", BotRunOutcome.SUCCEEDED, 9, sTriage),
    botRun("bot_triage", 60 * 24 * 4, BotRunTrigger.HEARTBEAT, "project = FIN AND status = New", "Linked FIN-226 as a duplicate of FIN-219", BotRunOutcome.SUCCEEDED, 7),
  );

  // The dependency maintainer asked to widen its own tools: a bot_change approval.
  world.approvals.set(
    "apr_bot_deps_tools",
    makeApproval({
      id: "apr_bot_deps_tools",
      sessionId: sDeps,
      agent: "crew-finance-apps/dependency-maintainer",
      kind: ActionKind.BOT_CHANGE,
      hint: "dependency-maintainer asks to add jira_create_issue, to raise a ticket when an upgrade needs a person",
      calls: [
        {
          $typeName: "workbench.v1.ToolCall",
          id: "bot_change",
          callId: "call-bot-1",
          name: "bot_request_change",
          args: {
            botId: "bot_deps",
            version: 3,
            change: { tool_grants: [{ server: "jira-mcp", tools: ["jira_create_issue"] }] },
            reason: "Major upgrades (Django 5) need a person to decide; I'd like to open a FIN ticket instead of only mentioning it in the merge request.",
          },
          kind: ActionKind.BOT_CHANGE,
        },
      ],
      approverGroups: ["platform-approvers"],
      requesterMayDecide: false,
      callerMayDecide: false,
      createdAt: ago(95),
    }),
  );

  // Work items and how they were routed
  const item = (init: Partial<Omit<WorkItem, "$typeName">> & { id: string; minutesAgo: number; raw: JsonObject }) => {
    const { minutesAgo, raw, ...rest } = init;
    ops.rawPayloads.set(init.id, JSON.stringify(raw));
    return create(WorkItemSchema, { attempts: 1, receivedAt: ago(minutesAgo), updatedAt: ago(Math.max(0, minutesAgo - 2)), dedupeKey: `${rest.source}:${rest.kind}:${rest.externalId}`, ...rest });
  };
  const decision = (workItemId: string, minutesAgo: number, rule: string, outcome: string, bot: string, crewId: string, reason: string, replay = false) =>
    create(RoutingDecisionSchema, { id: uuid(), workItemId, decidedAt: ago(minutesAgo), rulesVersion: "routes.yaml@7c41e2a", rule, outcome, bot, crewId, reason, replay });

  ops.items.push(
    item({
      id: "wi_pipe_48213",
      source: "gitlab",
      kind: "pipeline",
      state: "failed",
      externalId: "48213",
      title: "payments-api: pipeline #48213 failed on main",
      body: "Stage integration-tests failed: 2 of 418 tests (TestRefundRounding/partial, TestRefundRounding/full).",
      links: ["https://gitlab.example.com/payments/payments-api/-/pipelines/48213"],
      reporter: "GitLab",
      project: "payments/payments-api",
      pipeline: "48213",
      crewId: "crew_payments",
      bot: "ci-watcher",
      sessionId: sCi,
      status: "started",
      minutesAgo: 50,
      raw: { object_kind: "pipeline", object_attributes: { id: 48213, ref: "main", status: "failed", stages: ["build", "unit-tests", "integration-tests"] }, project: { path_with_namespace: "payments/payments-api" } },
    }),
    item({
      id: "wi_mr_912",
      source: "gitlab",
      kind: "merge_request",
      state: "open",
      externalId: "912",
      title: "!912 Add idempotency keys to refunds",
      body: "Refund requests now carry an Idempotency-Key header; repeats within 24 hours return the first result.",
      links: ["https://gitlab.example.com/payments/payments-api/-/merge_requests/912"],
      reporter: "Sam Ortiz",
      project: "payments/payments-api",
      labels: ["refunds", "api"],
      crewId: "crew_payments",
      bot: "mr-reviewer",
      sessionId: sMr,
      status: "started",
      minutesAgo: 25,
      raw: { object_kind: "merge_request", object_attributes: { iid: 912, action: "open", source_branch: "refund-idempotency", target_branch: "main" } },
    }),
    item({
      id: "wi_fin_231",
      source: "jira",
      kind: "issue",
      state: "New",
      externalId: "FIN-231",
      title: "Invoice reminder sent twice to Acme Ltd",
      body: "Acme's accounts team got two reminders for INV-20931 on Monday, a minute apart.",
      links: ["https://jira.example.com/browse/FIN-231"],
      reporter: "Priya Shah",
      directedBy: PRIYA,
      component: "invoice-reminders",
      labels: ["customer-facing"],
      crewId: "crew_finance",
      bot: "ticket-triager",
      status: "routed",
      lastError: "ticket-triager is paused; the item waits until it resumes.",
      minutesAgo: 70,
      raw: { webhookEvent: "jira:issue_created", issue: { key: "FIN-231", fields: { summary: "Invoice reminder sent twice to Acme Ltd", components: [{ name: "invoice-reminders" }] } } },
    }),
    item({
      id: "wi_fin_229",
      source: "jira",
      kind: "issue",
      state: "Waiting for reporter",
      externalId: "FIN-229",
      title: "Add VAT column to invoice export",
      links: ["https://jira.example.com/browse/FIN-229"],
      reporter: "Priya Shah",
      directedBy: PRIYA,
      component: "invoice-export",
      crewId: "crew_finance",
      bot: "ticket-triager",
      sessionId: sTriage,
      status: "started",
      minutesAgo: 60 * 24 * 3 + 35,
      raw: { webhookEvent: "jira:issue_created", issue: { key: "FIN-229" } },
    }),
    item({
      id: "wi_alert_latency",
      source: "cloudmonitoring",
      kind: "alert",
      state: "open",
      externalId: "incident-0.mnb3x1",
      title: "payments-api p95 latency above 800 ms",
      body: "p95 latency 1.12 s for 10 minutes (threshold 800 ms) on payments-api in europe-west2.",
      links: ["https://console.cloud.google.com/monitoring/alerting/incidents/0.mnb3x1"],
      reporter: "Cloud Monitoring",
      alertName: "payments-latency-p95",
      crewId: "crew_payments",
      bot: "oncall-investigator",
      status: "failed",
      attempts: 2,
      lastError: "oncall-investigator is a draft and cannot start sessions.",
      minutesAgo: 140,
      raw: { incident: { incident_id: "0.mnb3x1", policy_name: "payments-latency-p95", state: "open", summary: "p95 latency above 800 ms" } },
    }),
    item({
      id: "wi_teams_lunch",
      source: "teams",
      kind: "message",
      externalId: "1733226000123",
      title: "@Workbench can the lunch poll close at 2pm instead of 3pm?",
      reporter: "Dana Lee",
      crewId: "crew_finance",
      status: "unrouted",
      minutesAgo: 60 * 6,
      raw: { type: "message", text: "<at>Workbench</at> can the lunch poll close at 2pm instead of 3pm?", channelData: { channel: { name: "finance-general" } } },
    }),
    item({
      id: "wi_fin_240",
      source: "jira",
      kind: "issue",
      state: "issue_created",
      externalId: "FIN-240",
      title: "Overdue reminders skip customers with a credit note",
      body: "Customers with any open credit note get no reminder at all, even when they still owe money.",
      links: ["https://acme.atlassian.net/browse/FIN-240"],
      reporter: "Priya Shah",
      crewId: "crew_finance",
      integrationId: "int_fin_jira",
      status: "unrouted",
      minutesAgo: 40,
      raw: { webhookEvent: "jira:issue_created", issue: { key: "FIN-240" } },
    }),
    item({
      id: "wi_pipe_48207",
      source: "gitlab",
      kind: "pipeline",
      state: "failed",
      externalId: "48207",
      title: "payments-api: pipeline #48207 failed on refund-idempotency",
      links: ["https://gitlab.example.com/payments/payments-api/-/pipelines/48207"],
      reporter: "GitLab",
      project: "payments/payments-api",
      pipeline: "48207",
      crewId: "crew_payments",
      status: "ignored",
      minutesAgo: 95,
      raw: { object_kind: "pipeline", object_attributes: { id: 48207, ref: "refund-idempotency", status: "failed" } },
    }),
  );
  ops.decisions.push(
    decision("wi_pipe_48213", 50, "pipeline-failed-main", "routed", "ci-watcher", "crew_payments", "A pipeline on main failed in payments/payments-api."),
    decision("wi_mr_912", 25, "mr-opened-payments", "routed", "mr-reviewer", "crew_payments", "A merge request was opened against main."),
    decision("wi_fin_231", 70, "jira-fin-new", "routed", "ticket-triager", "crew_finance", "New FIN ticket; the bot is paused, so nothing started."),
    decision("wi_fin_229", 60 * 24 * 3 + 35, "jira-fin-new", "routed", "ticket-triager", "crew_finance", "New FIN ticket."),
    decision("wi_alert_latency", 140, "alert-payments", "routed", "oncall-investigator", "crew_payments", "Alert payments-latency-p95 maps to the on-call investigator."),
    decision("wi_alert_latency", 110, "alert-payments", "routed", "oncall-investigator", "crew_payments", "Replayed after the alert reopened.", true),
    decision("wi_teams_lunch", 60 * 6, "", "unrouted", "", "crew_finance", "No rule matches Teams messages in finance-general."),
    create(RoutingDecisionSchema, {
      id: uuid(),
      workItemId: "wi_fin_240",
      decidedAt: ago(40),
      rulesVersion: "routes.yaml@7c41e2a",
      outcome: "unrouted",
      crewId: "crew_finance",
      code: "integration.default_bot_inactive",
      reason: "no rule matched, and default bot ticket-triager of integration FIN board is not active (it is paused)",
    }),
    decision("wi_pipe_48207", 95, "ignore-feature-branches", "ignored", "", "crew_payments", "Pipelines on feature branches are left to their authors."),
  );

  // Goals and tasks: an app's board in every state, a crew's bot-driven goal, a finished one.
  const sInvBuild = run("Build the weekly summary job", "Add a job that emails me overdue invoices every Monday.", "Added `summary.py` with the Monday job and a template. Reporting to the ledger.");
  const sInvUnsub = run("Add an unsubscribe link", "Add an unsubscribe link to the reminder emails.", "Added /unsubscribe with a signed token. Reporting to the ledger for the Verifier.");
  const sInvTest = run("Test the summary job", "Write and run tests for the weekly summary job.", "Writing tests for empty weeks, credit notes and currency formatting.");
  const sInvVerify = run("Try the summary email in preview", "Open the preview and check the weekly summary email.", "The totals row shows NaN when a credit note is in the list. Failing it with screenshots.");
  const preview = "https://invoice-reminders-preview.run.example.com";

  ops.goals.push(
    makeGoal({ id: "goal_invoice_summary", title: "Weekly overdue summary for invoice-reminders", description: "Email Ava every Monday with overdue invoices and totals.", appId: "app_invoice", crewId: "crew_finance", createdBy: "agent:workbench/builder", minutesAgo: 60 * 5 }),
    makeGoal({ id: "goal_ci_48213", title: "Get payments-api main green again", description: "Pipeline #48213 failed in integration-tests.", appId: "", crewId: "crew_payments", createdBy: "bot:ci-watcher", requester: SAM, minutesAgo: 48, source: "wi_pipe_48213" }),
    makeGoal({ id: "goal_lunch_winner", title: "Show last week's winner on lunch-poll", description: "", appId: "app_lunch", crewId: "crew_finance", createdBy: "agent:workbench/builder", minutesAgo: 60 * 47, status: GoalStatus.DONE }),
  );
  ops.tasks.push(
    makeTask({ id: "wt_inv_plan", goalId: "goal_invoice_summary", position: 1, phase: "planner", title: "Plan the weekly summary", assignee: "workbench/planner", status: TaskStatus.DONE, verificationKind: VerificationKind.NONE, attempts: 1, checks: [check(VerificationKind.NONE, true, "Plan looks right: Mondays at 9, totals per customer.", ME.id, undefined, 280)], minutesAgo: 290 }),
    makeTask({ id: "wt_inv_build", goalId: "goal_invoice_summary", position: 2, phase: "builder", title: "Build the weekly summary job", assignee: "workbench/builder", status: TaskStatus.DONE, verificationKind: VerificationKind.CHECKS, attempts: 1, sessionId: sInvBuild, dependsOn: ["wt_inv_plan"], report: { summary: "Added summary.py, a Monday 09:00 schedule and an email template." }, checks: [check(VerificationKind.CHECKS, true, "build_run_checks: 12 passed, 0 failed", "agent:workbench/builder", { buildId: "b-7731" }, 200)], minutesAgo: 210 }),
    makeTask({ id: "wt_inv_unsub", goalId: "goal_invoice_summary", position: 3, phase: "builder", title: "Add an unsubscribe link", assignee: "workbench/builder", status: TaskStatus.AWAITING_VERIFICATION, verificationKind: VerificationKind.VERIFIER, attempts: 2, sessionId: sInvUnsub, dependsOn: ["wt_inv_plan"], report: { summary: "Added /unsubscribe with a signed token; the first attempt's link 404'd behind IAP." }, minutesAgo: 12 }),
    makeTask({ id: "wt_inv_test", goalId: "goal_invoice_summary", position: 4, phase: "tester", title: "Test the summary job", assignee: "workbench/tester", status: TaskStatus.RUNNING, verificationKind: VerificationKind.CHECKS, attempts: 1, sessionId: sInvTest, dependsOn: ["wt_inv_build"], minutesAgo: 8 }),
    makeTask({ id: "wt_inv_verify", goalId: "goal_invoice_summary", position: 5, phase: "verifier", title: "Try the summary email in preview", assignee: "workbench/verifier", status: TaskStatus.FAILED, verificationKind: VerificationKind.VERIFIER, verifiesTaskId: "wt_inv_build", attempts: 2, maxAttempts: 2, sessionId: sInvVerify, dependsOn: ["wt_inv_build"], lastError: "The totals row shows NaN when a credit note is in the list.", checks: [check(VerificationKind.VERIFIER, false, "The email lists the right invoices, but the totals row shows NaN when a credit note is included.", "agent:workbench/verifier", verifierEvidence(preview, false), 40)], minutesAgo: 40 }),
    makeTask({ id: "wt_inv_review", goalId: "goal_invoice_summary", position: 6, phase: "reviewer", title: "Review the change", assignee: "workbench/reviewer", status: TaskStatus.PENDING, verificationKind: VerificationKind.REVIEWER, dependsOn: ["wt_inv_test"] }),
    makeTask({ id: "wt_inv_teams", goalId: "goal_invoice_summary", position: 7, phase: "builder", title: "Also post the summary in the finance Teams channel", assignee: "workbench/builder", status: TaskStatus.READY, verificationKind: VerificationKind.NONE, dependsOn: ["wt_inv_plan"], instructions: "Post the same table to the finance-general channel after the email goes out." }),
    makeTask({ id: "wt_inv_csv", goalId: "goal_invoice_summary", position: 8, phase: "builder", title: "Attach a CSV of the overdue invoices", assignee: "workbench/builder", status: TaskStatus.CANCELLED, verificationKind: VerificationKind.CHECKS, attempts: 1, lastError: "Cancelled by Ava Chen: not needed, the table is enough." }),

    makeTask({ id: "wt_ci_find", goalId: "goal_ci_48213", position: 1, phase: "", title: "Find why integration tests fail", assignee: "ci-watcher", bot: true, status: TaskStatus.DONE, verificationKind: VerificationKind.REVIEWER, attempts: 1, sessionId: sCi, report: { summary: "TestRefundRounding compares floats; it fails when the partial refund is 1/3." }, checks: [check(VerificationKind.REVIEWER, true, "Diagnosis is right; the float comparison is the cause.", "bot:mr-reviewer", { mustFix: [] }, 30, "wt_ci_review")], minutesAgo: 35 }),
    makeTask({ id: "wt_ci_fix", goalId: "goal_ci_48213", position: 2, phase: "", title: "Fix TestRefundRounding with decimal amounts", assignee: "ci-watcher", bot: true, status: TaskStatus.RUNNING, verificationKind: VerificationKind.CHECKS, attempts: 1, sessionId: sCi, dependsOn: ["wt_ci_find"], minutesAgo: 20 }),
    makeTask({ id: "wt_ci_go", goalId: "goal_ci_48213", position: 3, phase: "", title: "Bump Go to 1.27.3 while there", assignee: "dependency-maintainer", bot: true, status: TaskStatus.CANCELLED, verificationKind: VerificationKind.CHECKS, lastError: "Cancelled by Sam Ortiz: the Go bump goes in next week's batch." }),

    makeTask({ id: "wt_lunch_build", goalId: "goal_lunch_winner", position: 1, phase: "builder", title: "Show last week's winner at the top", assignee: "workbench/builder", status: TaskStatus.DONE, verificationKind: VerificationKind.VERIFIER, attempts: 1, checks: [check(VerificationKind.CHECKS, true, "build_run_checks: 9 passed", "agent:workbench/builder", { buildId: "b-7002" }, 60 * 47), check(VerificationKind.VERIFIER, true, "The poll page shows “Last week: Thai Garden” above the vote.", "agent:workbench/verifier", { evidence: [{ ref: "sha256:0d4f", kind: "screenshot", caption: "Poll page with last week's winner", url: "https://lunch-poll-preview.run.example.com/" }] }, 60 * 46)], minutesAgo: 60 * 46 }),
  );

  // What the trail says about bots and the board.
  const botActor = (name: string): Person => person(`bot:${name}`, `${name} (bot)`, "");
  const audit = (minutes: number, type: string, summary: string, actor: Person, extra: Partial<(typeof world.audit)[number]> = {}) =>
    world.audit.push({
      $typeName: "workbench.v1.AuditEvent",
      id: uuid(),
      time: ago(minutes),
      type,
      actor,
      sessionId: "",
      taskId: "",
      appId: "",
      approvalId: "",
      summary,
      surface: "web",
      prevHash: "",
      hash: "",
      ...extra,
    });
  audit(40, "work.task.failed", "“Try the summary email in preview” failed its Verifier check", person("agent:workbench/verifier", "workbench-verifier (agent)", ""), { onBehalfOf: ME, appId: "app_invoice", sessionId: sInvVerify });
  audit(48, "bot.run.started", "ci-watcher started on pipeline #48213", botActor("ci-watcher"), { onBehalfOf: SAM, sessionId: sCi });
  audit(95, "bot.change.requested", "dependency-maintainer asked to add jira_create_issue", botActor("dependency-maintainer"), { onBehalfOf: ME, approvalId: "apr_bot_deps_tools" });
  seedFactory(ops, run, bot, botRun, item);
  world.audit.sort((a, b) => Number(b.time?.seconds ?? 0n) - Number(a.time?.seconds ?? 0n));
}

/**
 * Finance Systems as a small software factory (ADR 0021): Triage hands
 * issues from finance/invoice-reminders to the Implementer or the Docs
 * writer, leaves product questions for a person and sets duplicates aside.
 */
function seedFactory(
  ops: OpsWorld,
  run: (title: string, ask: string, reply: string) => string,
  bot: (init: Partial<Omit<Bot, "$typeName">> & { id: string; name: string; spec: BotSpec }) => Bot,
  botRun: (botId: string, minutesAgo: number, trigger: BotRunTrigger, ref: string, summary: string, outcome: BotRunOutcome, cents: number, sessionId?: string) => BotRun,
  item: (init: Partial<Omit<WorkItem, "$typeName">> & { id: string; minutesAgo: number; raw: JsonObject }) => WorkItem,
): void {
  const FIN = "crew_finance";
  const IG = "int_fin_gitlab";
  const PROJECT = "acme/finance/invoice-reminders";
  const issue = (iid: number) => `https://gitlab.com/${PROJECT}/-/issues/${iid}`;
  const read = ["gitlab_get_project", "gitlab_list_files", "gitlab_get_file"];
  const mr = ["gitlab_list_merge_requests", "gitlab_get_merge_request", "gitlab_comment_merge_request"];

  const sTriage = run("triage: #41", "New issue #41 on finance/invoice-reminders: Let customers pick the reminder language.", "A small feature in the reminder emails: handing it to the Implementer.");
  const sImpl = run("implementer: #41", "Triage handed you #41: Let customers pick the reminder language.", "Opened draft merge request !58 with a language setting per customer and a test per template. Checks are running.");
  const sDocs = run("docs-writer: #38", "Triage handed you #38: README setup skips the SMTP settings.", "Posted the missing SMTP section as a suggestion on the issue.");

  ops.bots.push(
    bot({
      id: "bot_fin_triage",
      name: "triage",
      crewId: FIN,
      status: BotStatus.ACTIVE,
      owner: ME,
      lastRunAt: ago(30),
      lastChangeAt: ago(60 * 24 * 2),
      spec: spec({
        displayName: "Triage",
        goal: "Read each new item that reaches the crew, decide which of the crew's bots should take it, and hand it to that bot with a one-line reason.",
        agent: "crew-finance-systems/triage",
        memoryScope: "crew",
        autonomy: "suggest",
        handoff: true,
      }),
    }),
    bot({
      id: "bot_fin_impl",
      name: "implementer",
      crewId: FIN,
      status: BotStatus.ACTIVE,
      owner: ME,
      version: 2,
      lastRunAt: ago(28),
      lastChangeAt: ago(60 * 24 * 2),
      spec: spec({
        displayName: "Implementer",
        goal: "Turn each issue handed to you into a change: small work as a draft merge request that links the issue, with the checks run; big work as a goal on the board.",
        agent: "crew-finance-systems/implementer",
        memoryScope: "crew",
        autonomy: "draft",
        lessons: ["les_uv", "les_sender"],
        // Pinned to the older version, so the page offers 1.1.0.
        skills: [{ entry: "lib_mr_descriptions", name: "merge-request-descriptions", version: "1.0.0" }],
        toolGrants: {
          "gitlab-mcp": [...read, "gitlab_list_branches", "gitlab_create_branch", "gitlab_commit_files", "gitlab_create_draft_merge_request", ...mr],
          "build-mcp": ["build_run_checks", "build_get_status"],
        },
      }),
    }),
    bot({
      id: "bot_fin_docs",
      name: "docs-writer",
      crewId: FIN,
      status: BotStatus.ACTIVE,
      owner: ME,
      lastRunAt: ago(60 * 3),
      lastChangeAt: ago(60 * 24 * 2),
      spec: spec({
        displayName: "Docs writer",
        goal: "Keep the crew's documentation true to the code: say exactly what to add, fix or remove, and where.",
        agent: "crew-finance-systems/docs-writer",
        memoryScope: "crew",
        autonomy: "suggest",
        toolGrants: { "gitlab-mcp": [...read, ...mr] },
      }),
    }),
  );

  ops.runs.push(
    botRun("bot_fin_impl", 28, BotRunTrigger.WORK_ITEM, "gitlab:issue:41", "#41 Let customers pick the reminder language: draft MR !58, checks running", BotRunOutcome.RUNNING, 74, sImpl),
    botRun("bot_fin_impl", 60 * 24 * 2, BotRunTrigger.WORK_ITEM, "gitlab:issue:35", "#35 Reminder footer shows the wrong VAT number: checks failed twice on the PDF test; left for a person", BotRunOutcome.FAILED, 96),
    botRun("bot_fin_impl", 60 * 24 * 5, BotRunTrigger.WORK_ITEM, "gitlab:issue:33", "#33 Put the invoice number in the reminder subject: MR !52, merged by a maintainer", BotRunOutcome.SUCCEEDED, 120),
    botRun("bot_fin_impl", 60 * 24 * 8, BotRunTrigger.WORK_ITEM, "gitlab:issue:29", "#29 Send reminders in the customer's time zone: too big for one change, planned as a goal", BotRunOutcome.SUCCEEDED, 41),
    botRun("bot_fin_docs", 60 * 3, BotRunTrigger.WORK_ITEM, "gitlab:issue:38", "#38 README setup skips the SMTP settings: suggestion posted on the issue", BotRunOutcome.SUCCEEDED, 12, sDocs),
    botRun("bot_fin_triage", 30, BotRunTrigger.WORK_ITEM, "gitlab:issue:41", "Handed #41 to the Implementer", BotRunOutcome.SUCCEEDED, 3, sTriage),
  );

  const gl = (iid: number, title: string, minutesAgo: number, rest: Partial<Omit<WorkItem, "$typeName">>) =>
    item({
      id: `wi_fin_gl_${iid}`,
      source: "gitlab",
      kind: "issue",
      state: "opened",
      externalId: String(iid),
      title,
      links: [issue(iid)],
      reporter: "Priya Shah",
      project: PROJECT,
      crewId: FIN,
      integrationId: IG,
      minutesAgo,
      raw: { object_kind: "issue", object_attributes: { iid, title, action: "open" }, project: { path_with_namespace: PROJECT } },
      ...rest,
    });
  // The Implementer's draft for #41, and the CI watcher's first fix on it (P1.21).
  const mr58 = create(WorkItemMergeRequestSchema, {
    url: `https://gitlab.com/${PROJECT}/-/merge_requests/58`,
    reference: `${PROJECT}!58`,
    iid: 58n,
    title: "Draft: Let customers pick the reminder language",
    draft: true,
    state: "opened",
    branchBot: "implementer",
    runs: [{ bot: "ci-watcher", botDisplayName: "CI watcher", used: 1, limit: 2 }],
  });
  ops.items.unshift(
    item({
      id: "wi_fin_mr_58",
      source: "gitlab",
      kind: "merge_request",
      state: "open",
      externalId: "58",
      title: "!58 Draft: Let customers pick the reminder language",
      links: [`https://gitlab.com/${PROJECT}/-/merge_requests/58`],
      reporter: "implementer (bot)",
      project: PROJECT,
      crewId: FIN,
      integrationId: IG,
      bot: "implementer",
      sessionId: sImpl,
      status: "started",
      minutesAgo: 20,
      raw: { object_kind: "merge_request", object_attributes: { iid: 58, action: "open", draft: true, source_branch: "implementer/41-reminder-language" } },
      mergeRequest: mr58,
    }),
    gl(41, "Let customers pick the reminder language", 32, { bot: "implementer", sessionId: sImpl, status: "started", labels: ["workbench"], mergeRequest: mr58 }),
    gl(38, "README setup skips the SMTP settings", 60 * 3 + 10, { bot: "docs-writer", sessionId: sDocs, status: "started", labels: ["workbench", "docs"] }),
    gl(44, "Should reminders pause over public holidays?", 60 * 4, { status: "unrouted", labels: ["workbench"] }),
    gl(36, "Reminder emails go out twice (same as #31)", 60 * 5, { status: "ignored", labels: ["workbench"] }),
  );
  const at = (minutesAgo: number, workItemId: string, rule: string, outcome: string, bot: string, code: string, reason: string) =>
    create(RoutingDecisionSchema, { id: uuid(), workItemId, decidedAt: ago(minutesAgo), rulesVersion: "routes.yaml@7c41e2a", rule, outcome, bot, crewId: FIN, reason, code });
  ops.decisions.push(
    at(32, "wi_fin_gl_41", "issues-to-triage", "routed", "triage", "", "New issues on finance/invoice-reminders go to Triage."),
    at(30, "wi_fin_gl_41", "handoff:triage", "routed", "implementer", "bot.handoff", "This is a small feature in the reminder emails"),
    at(60 * 3 + 10, "wi_fin_gl_38", "issues-to-triage", "routed", "triage", "", "New issues on finance/invoice-reminders go to Triage."),
    at(60 * 3 + 8, "wi_fin_gl_38", "handoff:triage", "routed", "docs-writer", "bot.handoff", "Docs only"),
    at(60 * 4, "wi_fin_gl_44", "bot:triage", "unrouted", "", "bot.undecided", "Triage left it for a person: a product decision, not a code change. The crew's maintainers were told"),
    at(60 * 5, "wi_fin_gl_36", "bot:triage", "ignored", "", "bot.ignore", "ignored by Triage: same request as #31, which is still open"),
    at(20, "wi_fin_mr_58", "mr-opened-finance", "routed", "implementer", "", "A merge request from the Implementer's own branch: review comments go back to it."),
  );
}

/** Who may act on a goal's tasks: the person it is for, or a platform engineer. */
export function mayActOnGoal(ops: OpsWorld, goal: Goal | undefined): boolean {
  return ops.isPlatform() || goal?.requester?.id === ME.id;
}

export { makeGoal, makeTask, verifierEvidence };
