/**
 * Mock mode: every service the app calls, served in-process by
 * `createRouterTransport`. It is substituted *under* the app's transport
 * (`setApiTransport`), so mock and live share every line above the wire —
 * the generated clients, the A2A chat client, the interceptors.
 */
import { canonicalSurface } from "@/audit/surfaces";
import { create, type JsonObject } from "@bufbuild/protobuf";
import { timestampDate, timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, createRouterTransport, type Interceptor, type Transport } from "@connectrpc/connect";
import { config } from "@/config";
import { A2AService, MessageSchema, Role, StreamResponseSchema, TaskState } from "@/gen/a2a_pb";
import { SessionService } from "@/gen/kagent/api/v1/sessions_pb";
import { CheckpointService, CheckpointState } from "@/gen/kagent/api/v1/checkpoints_pb";
import { ScheduledRunService, ScheduledRunExecutionState } from "@/gen/kagent/api/v1/scheduled_runs_pb";
import { IdentityService, Role as WbRole } from "@/gen/workbench/v1/identity_pb";
import { ApprovalService, ApprovalState, InboxView, RememberScope, ActionKind } from "@/gen/workbench/v1/approvals_pb";
import { AppHandoffSchema, AppOrigin, AppService, AppStatus, EnvironmentName } from "@/gen/workbench/v1/apps_pb";
import { WorkItemSchema } from "@/gen/workbench/v1/ingest_pb";
import { IntegrationKind } from "@/gen/workbench/v1/integrations_pb";
import { AuditService } from "@/gen/workbench/v1/audit_pb";
import { NotificationService, NotificationKind } from "@/gen/workbench/v1/notifications_pb";
import { BotSpendSchema, LimitSchema, LimitSubject, UsageGroupBy, UsageService, type Limit } from "@/gen/workbench/v1/usage_pb";
import { BotStatus } from "@/gen/workbench/v1/bots_pb";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import { ComponentService } from "@/gen/workbench/v1/components_pb";
import { ScheduleService } from "@/gen/workbench/v1/schedules_pb";
import { HITL_EXTENSION_URI, readAskUserResponse } from "@/api/chat/hitl";
import { A2A_METADATA } from "@/api/chat/a2aMetadata";
import { MockTask, nextPosition, uuid } from "./runtime";
import { buildScript, followUpScript, ScriptCtx, supersedeFor } from "./script";
import { makeApp, makeApproval, ME, mockWorld, now, type World } from "./world";
import { crewState, roleIn, serveCrews } from "./crews";
import { budgetHandlers } from "./budget";
import { serveLessons } from "./lessons";
import { serveLibrary } from "./library";
import { serveWorkflows } from "./workflows";
import { servePreferences } from "./preferences";
import { serveSecrets } from "./secrets";
import { serveAccess } from "./access";
import { serveSearch } from "./search";
import { serveFleetGraph } from "./graph";
import { serveEstimates } from "./estimates";
import { serveSettings } from "./settings";
import { serveImages } from "./images";
import { attachPreviewVerifier } from "./work";
import { opsServices } from "./opsTransport";
import { serveReadiness } from "./readiness";
import { serveIntegrations } from "./integrations";
import catalog from "../../../catalogue/catalog.json";

function notFound(what: string): ConnectError {
  return new ConnectError(`${what} not found`, Code.NotFound);
}

function textOf(message: { parts: { content: { case?: string; value?: unknown } }[] } | undefined): string {
  return (message?.parts ?? [])
    .map((p) => (p.content.case === "text" ? String(p.content.value) : ""))
    .join("");
}

export function createMockTransport(world: World = mockWorld(), options: { interceptors?: Interceptor[] } = {}): Transport {
  // SearchService asks the other services, through this same transport.
  const self: Transport = createRouterTransport((router) => {
    const { service } = router;
    service(A2AService, {
      async *sendStreamingMessage(request, context) {
        const message = request.message;
        if (!message) throw new ConnectError("message is required", Code.InvalidArgument);
        const sessionId = message.contextId;
        if (!world.sessions.has(sessionId)) throw notFound("conversation");

        // An answer to a parked question resumes the same task.
        if (message.taskId) {
          const task = world.tasks.get(message.taskId);
          if (!task) throw notFound("task");
          const answer = readAskUserResponse(message.metadata, message.extensions);
          if (task.state !== TaskState.INPUT_REQUIRED || !answer || answer.requestId !== task.pendingAskId) {
            throw new ConnectError("That task is not waiting for this answer.", Code.FailedPrecondition);
          }
          task.addHistory(create(MessageSchema, { ...message, metadata: { ...(message.metadata ?? {}), [A2A_METADATA.timelinePosition]: nextPosition() } }));
          const from = task.frames.length;
          task.setStatus(TaskState.WORKING);
          task.open(`ask:${answer.requestId}`, answer.answers);
          yield* task.follow(from, context.signal);
          return;
        }

        const ids = world.sessionTasks.get(sessionId) ?? [];
        const parked = ids.map((id) => world.tasks.get(id)).find((t) => t && t.state === TaskState.INPUT_REQUIRED);
        if (parked) {
          throw new ConnectError(
            parked.pendingApprovalId
              ? "The agent is waiting for an approval before it can continue."
              : "The agent is waiting for a reply to its last question.",
            Code.FailedPrecondition,
          );
        }
        const first = ids.length === 0;
        const task = world.newTask(sessionId, request.tenant);
        task.addHistory(
          create(MessageSchema, {
            ...message,
            taskId: task.id,
            metadata: { ...(message.metadata ?? {}), [A2A_METADATA.timelinePosition]: nextPosition() },
          }),
        );
        const session = world.sessions.get(sessionId)!;
        const prompt = textOf(message);
        if (!session.name) session.name = prompt.length > 48 ? `${prompt.slice(0, 45)}…` : prompt;
        world.recordAudit("conversation.message", `Asked: ${prompt.slice(0, 80)}`, { sessionId, taskId: task.id });
        task.setStatus(TaskState.SUBMITTED);
        const ctx = new ScriptCtx(world, task);
        void (first ? buildScript(ctx, prompt) : followUpScript(ctx, prompt)).catch(() => task.setStatus(TaskState.FAILED));
        yield* task.follow(0, context.signal);
      },
      async *subscribeToTask(request, context) {
        const task = world.tasks.get(request.id);
        if (!task) throw notFound("task");
        const from = task.frames.length;
        yield create(StreamResponseSchema, { payload: { case: "task", value: task.snapshot() } });
        if (task.state === TaskState.INPUT_REQUIRED || task.state === TaskState.COMPLETED || task.state === TaskState.FAILED || task.state === TaskState.CANCELED) return;
        yield* task.follow(from, context.signal);
      },
      async listTasks(request) {
        const ids = world.sessionTasks.get(request.contextId) ?? [];
        const tasks = ids.map((id) => world.tasks.get(id)!).filter(Boolean).map((t) => t.snapshot());
        return { tasks, nextPageToken: "", pageSize: tasks.length, totalSize: tasks.length };
      },
      async getTask(request) {
        const task = world.tasks.get(request.id);
        if (!task) throw notFound("task");
        return task.snapshot();
      },
      async cancelTask(request) {
        const task = world.tasks.get(request.id);
        if (!task) throw notFound("task");
        supersedeFor(world, task.id);
        task.setStatus(TaskState.CANCELED);
        return task.snapshot();
      },
    });

    service(SessionService, {
      async createSession(request) {
        const session = world.addSession(request.name);
        world.recordAudit("conversation.started", `Started a conversation`, { sessionId: session.id });
        return { session };
      },
      async getSession(request) {
        const session = world.sessions.get(request.sessionId);
        if (!session) throw notFound("conversation");
        return { session };
      },
      async listSessions(request) {
        const sessions = [...world.sessions.values()]
          .filter((s) => request.allCreators || s.creator === ME.id)
          .sort((a, b) => Number(b.updatedAt?.seconds ?? 0n) - Number(a.updatedAt?.seconds ?? 0n));
        const limit = request.page?.limit || 50;
        return { sessions: sessions.slice(0, limit), page: { nextPageToken: "" } };
      },
      async updateSessionName(request) {
        const session = world.sessions.get(request.sessionId);
        if (!session) throw notFound("conversation");
        session.name = request.name;
        return { session };
      },
      async createSessionShare(request) {
        const ttl = Number(request.ttl?.seconds ?? 7n * 86400n);
        const share = {
          $typeName: "kagent.api.v1.SessionShare" as const,
          id: uuid(),
          sessionId: request.sessionId,
          createdAt: now(),
          expiresAt: timestampFromDate(new Date(Date.now() + ttl * 1000)),
          token: uuid().replace(/-/g, ""),
        };
        world.shares.push(share);
        world.recordAudit("conversation.shared", "Shared a conversation link", { sessionId: request.sessionId });
        const { token, ...rest } = share;
        return { share: rest, token };
      },
      async listSessionShares(request) {
        return { shares: world.shares.filter((s) => s.sessionId === request.sessionId).map(({ token: _t, ...rest }) => rest) };
      },
      async revokeSessionShare(request) {
        world.shares = world.shares.filter((s) => s.id !== request.shareId);
        return {};
      },
    });

    service(CheckpointService, {
      async listCheckpoints(request) {
        return { checkpoints: world.checkpoints.filter((c) => c.sessionId === request.sessionId) };
      },
      async getCheckpoint(request) {
        const checkpoint = world.checkpoints.find((c) => c.id === request.checkpointId);
        if (!checkpoint) throw notFound("checkpoint");
        return { checkpoint };
      },
      async createCheckpoint(request) {
        const ids = world.sessionTasks.get(request.sessionId) ?? [];
        if (ids.at(-1) !== request.expectedHeadTaskId) throw new ConnectError("The conversation has moved on.", Code.FailedPrecondition);
        world.addCheckpoint(request.sessionId, request.expectedHeadTaskId);
        return { checkpoint: world.checkpoints.at(-1) };
      },
      async forkSession(request) {
        const checkpoint = world.checkpoints.find((c) => c.id === request.checkpointId);
        if (!checkpoint || checkpoint.state !== CheckpointState.READY) throw notFound("checkpoint");
        const source = world.sessions.get(checkpoint.sessionId);
        const fork = world.addSession(`${source?.name || "Conversation"} (try again)`);
        const ids = world.sessionTasks.get(checkpoint.sessionId) ?? [];
        const cut = ids.indexOf(checkpoint.headTaskId);
        for (const id of ids.slice(0, cut + 1)) {
          const original = world.tasks.get(id);
          if (!original) continue;
          const copy = new MockTask(uuid(), fork.id, original.agent);
          for (const m of original.history) copy.addHistory(create(MessageSchema, { ...m, contextId: fork.id, taskId: copy.id }));
          for (const [aid, artifact] of original.artifacts) copy.artifacts.set(aid, artifact);
          copy.status = original.status;
          world.tasks.set(copy.id, copy);
          world.sessionTasks.get(fork.id)!.push(copy.id);
          world.addCheckpoint(fork.id, copy.id);
          for (const surface of world.surfaces.get(checkpoint.sessionId)?.values() ?? []) {
            if (surface.taskId === id) world.storeSurface(fork.id, copy.id, surface.messages);
          }
        }
        world.recordAudit("conversation.forked", `Tried again from an earlier point of “${source?.name ?? ""}”`, { sessionId: fork.id });
        return { session: fork };
      },
      async deleteCheckpoint() {
        return {};
      },
      async updateCheckpointName(request) {
        const checkpoint = world.checkpoints.find((c) => c.id === request.checkpointId);
        if (!checkpoint) throw notFound("checkpoint");
        checkpoint.name = request.name;
        return { checkpoint };
      },
    });

    service(ScheduledRunService, {
      async listScheduledRuns() {
        return { scheduledRuns: world.schedules.filter((s) => !s.deletedAt) };
      },
      async getScheduledRun(request) {
        const run = world.schedules.find((s) => s.id === request.scheduledRunId);
        if (!run) throw notFound("schedule");
        return { scheduledRun: run };
      },
      async createScheduledRun(request) {
        if (!request.config?.prompt.trim()) throw new ConnectError("A schedule needs instructions.", Code.InvalidArgument);
        const run = {
          $typeName: "kagent.api.v1.ScheduledRun" as const,
          id: uuid(),
          creator: ME.id,
          agent: request.agent,
          config: request.config,
          etag: uuid(),
          createdAt: now(),
          updatedAt: now(),
          nextExecutionTime: timestampFromDate(new Date(Date.now() + 86400_000)),
        };
        world.schedules.unshift(run);
        return { scheduledRun: run };
      },
      async updateScheduledRun(request) {
        const run = world.schedules.find((s) => s.id === request.scheduledRunId);
        if (!run) throw notFound("schedule");
        if (run.etag !== request.etag) throw new ConnectError("This schedule changed elsewhere. Reload and try again.", Code.Aborted);
        run.config = request.config;
        run.etag = uuid();
        run.updatedAt = now();
        return { scheduledRun: run };
      },
      async deleteScheduledRun(request) {
        const run = world.schedules.find((s) => s.id === request.scheduledRunId);
        if (!run) throw notFound("schedule");
        run.deletedAt = now();
        return { scheduledRun: run };
      },
      async triggerScheduledRun(request) {
        const run = world.schedules.find((s) => s.id === request.scheduledRunId);
        if (!run) throw notFound("schedule");
        const session = world.addSession(run.config?.name ?? "Scheduled run");
        return {
          execution: {
            id: uuid(),
            creator: ME.id,
            scheduledRunId: run.id,
            trigger: { case: "manualRequestId", value: request.requestId },
            prompt: run.config?.prompt ?? "",
            createdAt: now(),
            sessionId: session.id,
            state: ScheduledRunExecutionState.PENDING,
          },
        };
      },
      async listScheduledRunExecutions() {
        return { executions: [] };
      },
      async getScheduledRunExecution() {
        throw notFound("execution");
      },
    });

    // Workbench's ScheduleService: the same schedules, changed through
    // Workbench so each change is audited (the server refuses a bot's).
    const scheduleOut = (run: (typeof world.schedules)[number]) => ({
      id: run.id,
      agent: run.agent ? `${run.agent.namespace}/${run.agent.name}` : "",
      config: { name: run.config?.name ?? "", cron: run.config?.schedule ?? "", timeZone: run.config?.timeZone ?? "", prompt: run.config?.prompt ?? "", paused: run.config?.paused ?? false },
    });
    const botOwning = (id: string) => world.ops.bots.find((b) => b.spec?.schedules.some((s) => s.scheduledRunId === id));
    const editable = (id: string) => {
      const run = world.schedules.find((s) => s.id === id && !s.deletedAt);
      if (!run) throw notFound("schedule");
      const bot = botOwning(id);
      if (bot) throw new ConnectError(`schedule “${run.config?.name}” belongs to bot ${bot.name}; pause, change or retire it on the bot's page`, Code.FailedPrecondition);
      return run;
    };
    service(ScheduleService, {
      async createSchedule(request) {
        const c = request.config;
        if (!c?.prompt.trim()) throw new ConnectError("say what the schedule should do each time (prompt)", Code.InvalidArgument);
        const [namespace = "", name = ""] = request.agent.split("/");
        const run = {
          $typeName: "kagent.api.v1.ScheduledRun" as const,
          id: uuid(),
          creator: ME.id,
          agent: { $typeName: "kagent.api.v1.ResourceReference" as const, namespace, name },
          config: { $typeName: "kagent.api.v1.ScheduledRunConfig" as const, name: c.name, schedule: c.cron, timeZone: c.timeZone, prompt: c.prompt, paused: c.paused },
          etag: uuid(),
          createdAt: now(),
          updatedAt: now(),
          nextExecutionTime: timestampFromDate(new Date(Date.now() + 86400_000)),
        };
        world.schedules.unshift(run);
        world.recordAudit("schedule.created", `Created schedule “${c.name}” for ${request.agent} (${c.cron}, ${c.paused ? "paused" : "active"})`);
        return { schedule: scheduleOut(run) };
      },
      async updateSchedule(request) {
        const run = editable(request.scheduleId);
        const c = { ...run.config! };
        const mask = request.updateMask;
        if (mask.length === 0) throw new ConnectError("say which fields to change (update_mask)", Code.InvalidArgument);
        const was = c.paused;
        if (mask.includes("name")) c.name = request.config?.name ?? "";
        if (mask.includes("cron")) c.schedule = request.config?.cron ?? "";
        if (mask.includes("time_zone")) c.timeZone = request.config?.timeZone ?? "";
        if (mask.includes("prompt")) c.prompt = request.config?.prompt ?? "";
        if (mask.includes("paused")) c.paused = request.config?.paused ?? false;
        run.config = c;
        run.etag = uuid();
        run.updatedAt = now();
        if (mask.length === 1 && mask[0] === "paused") {
          if (was !== c.paused) world.recordAudit(c.paused ? "schedule.paused" : "schedule.resumed", `${c.paused ? "Paused" : "Resumed"} schedule “${c.name}”`);
        } else world.recordAudit("schedule.updated", `Changed schedule “${c.name}”: ${mask.join(", ")}`);
        return { schedule: scheduleOut(run) };
      },
      async deleteSchedule(request) {
        const run = editable(request.scheduleId);
        run.deletedAt = now();
        world.recordAudit("schedule.deleted", `Deleted schedule “${run.config?.name}”`);
        return {};
      },
      // Scheduled reports (P3.2): the caller's own, while their run exists.
      async listReportSchedules() {
        return { reportSchedules: world.reportSchedules.filter((r) => r.ownerId === world.me.id && world.schedules.some((s) => s.id === r.scheduleId && !s.deletedAt)) };
      },
    });

    service(IdentityService, {
      async getMe() {
        return { person: world.me, groups: world.groups, roles: world.roles, surface: "web" };
      },
      async listLinkedIdentities() {
        return { identities: world.identities };
      },
      async unlinkIdentity(request) {
        world.identities = world.identities.filter((i) => !(i.issuer === request.issuer && i.subject === request.subject));
        return {};
      },
      async linkIdentity() {
        throw new ConnectError("Linking needs a sign-in from the other app.", Code.FailedPrecondition);
      },
    });

    service(ApprovalService, {
      async listInbox(request) {
        const all = [...world.approvals.values()].sort((a, b) => Number(b.createdAt?.seconds ?? 0n) - Number(a.createdAt?.seconds ?? 0n));
        const approvals = all.filter((a) => {
          switch (request.view) {
            case InboxView.TO_DECIDE:
              return a.state === ApprovalState.PENDING && a.callerMayDecide;
            case InboxView.MY_REQUESTS:
              return a.requester?.id === ME.id;
            case InboxView.DECIDED_BY_ME:
              return a.decidedBy?.id === ME.id;
            default:
              return a.callerMayDecide || a.requester?.id === ME.id;
          }
        });
        return { approvals };
      },
      async getApproval(request) {
        const approval = world.approvals.get(request.id);
        if (!approval) throw notFound("approval");
        return { approval };
      },
      async listSessionApprovals(request) {
        return { approvals: [...world.approvals.values()].filter((a) => a.sessionId === request.sessionId) };
      },
      async decide(request) {
        const approval = world.approvals.get(request.approvalId);
        if (!approval) throw notFound("approval");
        if (approval.state !== ApprovalState.PENDING) throw new ConnectError("This approval has already been decided.", Code.FailedPrecondition);
        if (!approval.callerMayDecide) throw new ConnectError("You can't decide this approval.", Code.PermissionDenied);
        if (approval.kind !== ActionKind.ORDINARY && request.remember > RememberScope.ONCE) {
          throw new ConnectError("This kind of step is always asked about.", Code.InvalidArgument);
        }
        approval.state = request.approved ? ApprovalState.APPROVED : ApprovalState.REJECTED;
        approval.decidedBy = ME;
        approval.decidedAt = now();
        approval.reason = request.reason;
        approval.callerMayDecide = false;
        if (request.remember === RememberScope.CONVERSATION || request.remember === RememberScope.ALWAYS) {
          for (const call of approval.calls) {
            world.remembered.unshift({
              $typeName: "workbench.v1.RememberedAnswer",
              id: uuid(),
              scope: request.remember,
              toolName: call.name,
              agent: approval.agent,
              sessionId: request.remember === RememberScope.CONVERSATION ? approval.sessionId : "",
              approved: request.approved,
              createdAt: now(),
            });
          }
        }
        world.recordAudit("approval.decided", `${request.approved ? "Approved" : "Refused"}: ${approval.hint}`, {
          approvalId: approval.id,
          sessionId: approval.sessionId,
          taskId: approval.taskId,
        });
        // Deciding sends the HITL response into the paused task; the agent resumes.
        const task = world.tasks.get(approval.taskId);
        if (task && task.pendingApprovalId === approval.id && task.state === TaskState.INPUT_REQUIRED) {
          task.addHistory(
            create(MessageSchema, {
              messageId: uuid(),
              role: Role.USER,
              contextId: task.contextId,
              taskId: task.id,
              parts: [{ content: { case: "text", value: `${request.approved ? "Approved" : "Rejected"}: ${approval.calls[0]?.name ?? "tool"}` } }],
              extensions: [HITL_EXTENSION_URI],
              metadata: {
                [HITL_EXTENSION_URI]: {
                  type: "tool_approval_response",
                  approvals: approval.calls.map((c) => ({ id: c.id, approved: request.approved, ...(request.reason && !request.approved ? { rejection_reason: request.reason } : {}) })),
                },
                [A2A_METADATA.timelinePosition]: nextPosition(),
              },
            }),
          );
          task.setStatus(TaskState.WORKING);
          task.open(`approval:${approval.id}`, request.approved);
        }
        return { approval };
      },
      async reassign(request) {
        const approval = world.approvals.get(request.approvalId);
        if (!approval) throw notFound("approval");
        approval.approvers = [{ $typeName: "workbench.v1.Person", id: request.assignee, email: request.assignee, displayName: request.assignee }];
        return { approval };
      },
      async listRememberedAnswers() {
        return { answers: world.remembered };
      },
      async forgetRememberedAnswer(request) {
        world.remembered = world.remembered.filter((a) => a.id !== request.id);
        return {};
      },
      async getPolicy() {
        return {
          kinds: [
            { kind: ActionKind.PRODUCTION_DEPLOY, description: "Putting an app into production", approverGroups: ["platform-approvers"], requesterMayDecide: false },
            { kind: ActionKind.IAM_CHANGE, description: "Changing who can access something", approverGroups: ["security"], requesterMayDecide: false },
            { kind: ActionKind.DATA_DELETION, description: "Deleting data", approverGroups: ["data-owners"], requesterMayDecide: false },
            { kind: ActionKind.NEW_SPEND, description: "Starting something that costs money every month", approverGroups: ["finance-leads"], requesterMayDecide: false },
          ],
        };
      },
    });

    // Work items Ask an engineer made, by app: they come through no integration.
    const handoffItems = new Map<string, Set<string>>();
    service(AppService, {
      async listApps(request) {
        let apps = [...world.apps.values()];
        // "Mine" holds a member's crew apps as well as the apps they own.
        if (request.mine) apps = apps.filter((a) => a.owner?.id === ME.id || (!!a.crewId && roleIn(world, a.crewId) !== CrewRole.UNSPECIFIED));
        if (request.status) apps = apps.filter((a) => a.status === request.status);
        if (request.query) {
          const q = request.query.toLowerCase();
          apps = apps.filter((a) => a.name.toLowerCase().includes(q) || a.description.toLowerCase().includes(q));
        }
        apps.sort((a, b) => Number(b.updatedAt?.seconds ?? 0n) - Number(a.updatedAt?.seconds ?? 0n));
        return { apps };
      },
      async getApp(request) {
        const app = world.apps.get(request.id);
        if (!app) throw notFound("app");
        return { app };
      },
      async updateApp(request) {
        const app = world.apps.get(request.id);
        if (!app) throw notFound("app");
        if (request.name) app.name = request.name;
        if (request.description) app.description = request.description;
        return { app };
      },
      async archiveApp(request) {
        const app = world.apps.get(request.id);
        if (!app) throw notFound("app");
        app.status = AppStatus.ARCHIVED;
        for (const i of world.ops.integrationsOf(app.crewId)) {
          const source = world.ops.integrationSource(i.id);
          if (source?.appId === app.id) source.appId = "";
        }
        return { app };
      },
      // LinkApp (P5.1): the checks the server makes, in the same order.
      async linkApp(request) {
        const i = world.ops.integrationSource(request.integrationId);
        const role = i ? roleIn(world, i.crewId) : CrewRole.UNSPECIFIED;
        if (!i || !i.crewId || role === CrewRole.UNSPECIFIED) throw notFound("integration");
        if (role !== CrewRole.MAINTAINER) throw new ConnectError("only the crew's maintainers and platform engineers link its projects as apps", Code.PermissionDenied);
        if (i.kind !== IntegrationKind.GITLAB) throw new ConnectError("only a GitLab project can be linked as an app", Code.InvalidArgument);
        if (i.appId) throw new ConnectError(`the integration ${i.name} is already linked to an app`, Code.FailedPrecondition);
        const target = i.target ?? "";
        const name = (request.name || (target.split("/").pop() ?? "")).toLowerCase().trim();
        if (!/^[a-z][a-z0-9-]{1,38}[a-z0-9]$/.test(name))
          throw new ConnectError(`app name "${name}" must be 3-40 lowercase letters, digits and dashes, starting with a letter`, Code.InvalidArgument);
        if ([...world.apps.values()].some((a) => a.name === name && a.status !== AppStatus.ARCHIVED))
          throw new ConnectError(`an app called "${name}" exists`, Code.FailedPrecondition);
        const app = makeApp({
          id: `app_${uuid().slice(0, 8)}`,
          name,
          description: request.description,
          status: AppStatus.LIVE,
          origin: AppOrigin.LINKED,
          scaffold: "",
          agent: "",
          repositoryUrl: `${(i.baseUrl ?? "").replace(/\/$/, "")}/${target}`,
          crewId: i.crewId,
          crewName: crewState(world).crews.get(i.crewId)?.name ?? "",
          workItemCount: world.ops.items.filter((w) => w.integrationId === i.id).length,
          createdAt: now(),
          updatedAt: now(),
        });
        world.apps.set(app.id, app);
        i.appId = app.id;
        return { app };
      },
      // GetAppRouting and SyncAppRouting (P5.16): a linked project's own
      // routing file, as world.appRouting holds it.
      async getAppRouting(request) {
        const app = world.apps.get(request.appId);
        if (!app) throw notFound("app");
        if (app.origin !== AppOrigin.LINKED) throw new ConnectError("only a linked project has routing rules in its repository", Code.FailedPrecondition);
        return { routing: world.appRouting.get(app.id) ?? { appId: app.id, file: ".workbench/routing.yaml" } };
      },
      async syncAppRouting(request) {
        const app = world.apps.get(request.appId);
        if (!app) throw notFound("app");
        if (app.origin !== AppOrigin.LINKED) throw new ConnectError("only a linked project has routing rules in its repository", Code.FailedPrecondition);
        const routing = { ...(world.appRouting.get(app.id) ?? { appId: app.id, file: ".workbench/routing.yaml" }), checked: true, checkedAt: now() };
        world.appRouting.set(app.id, routing);
        return { routing };
      },
      // ListAppWorkItems (P5.2): an app's Inbox, scoped like ListWorkItems.
      async listAppWorkItems(request) {
        const app = world.apps.get(request.appId);
        if (!app) throw notFound("app");
        const mine = world.ops.isAuditor() ? undefined : world.ops.myCrews();
        const from = new Set(
          world.ops
            .integrationsOf(app.crewId)
            .filter((i) => world.ops.integrationSource(i.id)?.appId === app.id)
            .map((i) => i.id),
        );
        const asked = handoffItems.get(app.id);
        const items = world.ops.items.filter(
          (w) => (from.has(w.integrationId) || asked?.has(w.id)) && (!mine || mine.includes(w.crewId)) && (!request.status || w.status === request.status),
        );
        return { items };
      },
      // GetPreviewLink (requirement 32): the address the preview proxy
      // would open. Nothing serves it in mock mode; it shows what is framed.
      async getPreviewLink(request) {
        const app = world.apps.get(request.appId);
        if (!app) throw notFound("app");
        const origin = config().previewOrigin;
        if (!origin) throw new ConnectError("live preview isn't set up on this Workbench", Code.FailedPrecondition);
        if (!app.environments.some((e) => e.name === EnvironmentName.PREVIEW && e.url)) throw new ConnectError("this app has no test version yet", Code.FailedPrecondition);
        const url = new URL("/_workbench/preview/open", origin.replaceAll("{app}", app.name));
        url.searchParams.set("t", `mock-${uuid().slice(0, 8)}`);
        return { url: url.toString(), expiresAt: timestampFromDate(new Date(Date.now() + 60_000)) };
      },
      // ListEngineerCrews and RequestEngineerHelp (P5.4): Ask an engineer
      // puts the app in a crew's Inbox as one item, waiting for a person.
      async listEngineerCrews() {
        const crews = [...crewState(world).crews.values()].filter((c) => !c.archived && !c.slug.startsWith("my-work-"));
        return { crews: crews.map((c) => ({ id: c.id, name: c.name, description: c.description })) };
      },
      async requestEngineerHelp(request) {
        const app = world.apps.get(request.appId);
        if (!app) throw notFound("app");
        if (app.origin === AppOrigin.LINKED) throw new ConnectError(`${app.name} is a linked project, so it is a crew's already`, Code.InvalidArgument);
        if (app.owner?.id !== world.me.id) throw new ConnectError("only the app's owner asks an engineer about it", Code.PermissionDenied);
        const crew = crewState(world).crews.get(request.crewId);
        if (!crew || crew.archived || crew.slug.startsWith("my-work-")) throw new ConnectError("which crew?", Code.InvalidArgument);
        const earlier = app.latestHandoff;
        const earlierItem = world.ops.items.find((w) => w.id === earlier?.workItemId);
        if (earlier?.crewId === crew.id && earlierItem && ["received", "routed", "unrouted"].includes(earlierItem.status))
          throw new ConnectError(`${crew.name} already has this in its Inbox, waiting for someone to pick it up`, Code.FailedPrecondition);
        const id = `wi_ask_${uuid().slice(0, 8)}`;
        const note = request.note.trim();
        world.ops.items.unshift(
          create(WorkItemSchema, {
            id,
            source: "workbench",
            kind: "handoff",
            title: `Help with ${app.name}`,
            body: `${world.me.displayName} asked for an engineer's help with the app **${app.name}**.${note ? `\n\n> ${note}` : ""}\n\nRepository: ${app.repositoryUrl}`,
            reporter: world.me.displayName,
            project: app.name,
            labels: ["ask-an-engineer"],
            crewId: crew.id,
            status: "unrouted",
            attempts: 0,
            receivedAt: now(),
            updatedAt: now(),
          }),
        );
        handoffItems.set(app.id, (handoffItems.get(app.id) ?? new Set()).add(id));
        const handoff = create(AppHandoffSchema, {
          id: `ho_${uuid().slice(0, 8)}`,
          appId: app.id,
          crewId: crew.id,
          crewName: crew.name,
          askedBy: world.me,
          note,
          workItemId: id,
          workItemStatus: "unrouted",
          waiting: true,
          askedAt: now(),
        });
        world.apps.set(app.id, { ...app, latestHandoff: handoff });
        return { handoff };
      },
      async listDeployments(request) {
        return { deployments: world.deployments.filter((d) => d.appId === request.appId) };
      },
      async requestPromotion(request) {
        const app = world.apps.get(request.appId);
        if (!app) throw notFound("app");
        if (app.pendingApprovalId) return { approvalId: app.pendingApprovalId };
        const preview = app.environments.find((e) => e.name === EnvironmentName.PREVIEW);
        if (!preview) throw new ConnectError("There's no preview to promote yet.", Code.FailedPrecondition);
        const id = `apr_${uuid().slice(0, 8)}`;
        const revision = request.revision || preview.revision;
        world.approvals.set(
          id,
          makeApproval({
            id,
            sessionId: app.sessionId,
            kind: ActionKind.PRODUCTION_DEPLOY,
            hint: `Promote ${app.name} to production`,
            calls: [{ $typeName: "workbench.v1.ToolCall", id: "tool-1", callId: uuid(), name: "promote_to_production", args: { app: app.name, revision, note: request.note } as JsonObject, kind: ActionKind.PRODUCTION_DEPLOY }],
            approverGroups: ["platform-approvers"],
            requesterMayDecide: false,
            callerMayDecide: false,
            appId: app.id,
          }),
        );
        app.pendingApprovalId = id;
        world.recordAudit("approval.requested", `Asked to put ${app.name} into production`, { approvalId: id, appId: app.id });
        return { approvalId: id };
      },
    });

    service(AuditService, {
      async listAuditEvents(request) {
        const since = request.since ? timestampDate(request.since).getTime() : -Infinity;
        const until = request.until ? timestampDate(request.until).getTime() : Infinity;
        const events = world.audit.filter((e) => {
          const t = e.time ? timestampDate(e.time).getTime() : 0;
          return (
            (!request.sessionId || e.sessionId === request.sessionId) &&
            (!request.appId || e.appId === request.appId) &&
            (!request.actorId || e.actor?.id === request.actorId) &&
            (!request.typePrefix || e.type.startsWith(request.typePrefix)) &&
            (request.surfaces.length === 0 || request.surfaces.includes(canonicalSurface(e.surface))) &&
            t >= since &&
            t <= until
          );
        });
        // As the server does, every event shows one of the named surfaces.
        return { events: events.map((e) => ({ ...e, surface: canonicalSurface(e.surface) })) };
      },
      async verifyChain() {
        if (!world.roles.includes(WbRole.AUDITOR) && !world.roles.includes(WbRole.PLATFORM_ENGINEER)) {
          throw new ConnectError("only auditors and platform engineers verify the audit trail", Code.PermissionDenied);
        }
        return world.ops.verifyChain();
      },
    });

    service(NotificationService, {
      async listNotifications(request) {
        const list = request.unreadOnly ? world.notifications.filter((n) => !n.read) : world.notifications;
        return { notifications: list.slice(0, request.page?.pageSize || 30), unreadCount: world.notifications.filter((n) => !n.read).length };
      },
      async markRead(request) {
        for (const n of world.notifications) if (request.all || request.ids.includes(n.id)) n.read = true;
        return {};
      },
      async getPreferences() {
        return { preferences: world.preferences };
      },
      async setPreferences(request) {
        world.preferences = request.preferences;
        return { preferences: world.preferences };
      },
      async registerDevice() {
        return {};
      },
    });

    service(UsageService, {
      async getUsageSummary(request) {
        if (request.groupBy === UsageGroupBy.DAY) {
          const lines = Array.from({ length: 14 }, (_, i) => {
            const d = new Date(Date.now() - (13 - i) * 86400_000);
            const cents = [42, 0, 0, 118, 260, 95, 31, 12, 0, 0, 388, 512, 174, 236][i] ?? 0;
            return { key: d.toISOString().slice(0, 10), inputTokens: BigInt(cents * 900), outputTokens: BigInt(cents * 140), costCents: BigInt(cents) };
          });
          return { lines, totalCostCents: lines.reduce((s, l) => s + l.costCents, 0n) };
        }
        if (request.groupBy === UsageGroupBy.MODEL) {
          const lines = [
            { key: "claude-sonnet", inputTokens: 1_540_000n, outputTokens: 210_000n, costCents: 1720n },
            { key: "claude-haiku", inputTokens: 980_000n, outputTokens: 88_000n, costCents: 168n },
            { key: "Cloud Run (apps)", inputTokens: 0n, outputTokens: 0n, costCents: 424n },
          ];
          return { lines, totalCostCents: 2312n };
        }
        const lines = [...world.apps.values()]
          .filter((a) => a.owner?.id === ME.id)
          .map((a) => ({ key: a.name, inputTokens: 0n, outputTokens: 0n, costCents: a.costCentsMtd }));
        return { lines, totalCostCents: lines.reduce((s, l) => s + l.costCents, 0n) };
      },
      async listLimits() {
        // Names as the server gives them: a crew's or bot's name, not its ID.
        const crews = crewState(world).crews;
        const name = (l: Limit) =>
          l.subject === LimitSubject.CREW || l.subject === LimitSubject.MAKER
            ? (crews.get(l.subjectId)?.name ?? "")
            : l.subject === LimitSubject.BOT
              ? (world.ops.bots.find((b) => b.id === l.subjectId)?.name ?? "")
              : l.subjectName;
        return { limits: world.limits.map((l) => ({ ...l, subjectName: name(l) })) };
      },
      async setLimit(request) {
        const l = request.limit;
        // A bot's crew maintainers set its cap (P0.13); zero removes it.
        if (l?.subject === LimitSubject.BOT) {
          const bot = world.ops.bots.find((b) => b.id === l.subjectId);
          if (!bot) throw new ConnectError("bot not found", Code.NotFound);
          if (!world.ops.isPlatform() && roleIn(world, bot.crewId) !== CrewRole.MAINTAINER) {
            throw new ConnectError("only the bot's crew maintainers set its cap", Code.PermissionDenied);
          }
          const prior = world.limits.find((x) => x.subject === LimitSubject.BOT && x.subjectId === bot.id);
          world.limits = world.limits.filter((x) => x !== prior);
          if (l.monthlyCents > 0n) world.limits.push(create(LimitSchema, { ...l, spentCentsMtd: prior?.spentCentsMtd ?? 0n }));
          return { limit: l };
        }
        throw new ConnectError("Only platform engineers can change limits.", Code.PermissionDenied);
      },
      ...budgetHandlers(world),
      async listBotSpend(request) {
        // A bot's spend this month is its runs' cost, as the gateway would attribute it.
        if (!world.ops.isPlatform() && roleIn(world, request.crewId) === CrewRole.UNSPECIFIED) throw new ConnectError("crew not found", Code.NotFound);
        const from = new Date(new Date().getFullYear(), new Date().getMonth(), 1).getTime();
        const bots = world.ops.bots
          .filter((b) => b.crewId === request.crewId)
          .map((b) => {
            const spent = world.ops.runs
              .filter((r) => r.botId === b.id && r.startedAt && timestampDate(r.startedAt).getTime() >= from)
              .reduce((sum, r) => sum + r.costCents, 0n);
            const cap = world.limits.find((l) => l.subject === LimitSubject.BOT && l.subjectId === b.id)?.monthlyCents ?? 0n;
            const row = create(BotSpendSchema, { botId: b.id, botName: b.name, spentCentsMtd: spent, capCents: cap, atCap: cap > 0n && spent >= cap });
            return b.status === BotStatus.RETIRED && spent === 0n ? undefined : row;
          })
          .filter((b) => b !== undefined);
        bots.sort((a, b) => (a.spentCentsMtd === b.spentCentsMtd ? 0 : a.spentCentsMtd > b.spentCentsMtd ? -1 : 1));
        return { bots };
      },
    });

    service(ComponentService, {
      async listSurfaces(request) {
        const surfaces = [...(world.surfaces.get(request.sessionId)?.values() ?? [])].map((s) => ({
          surfaceId: s.surfaceId,
          sessionId: s.sessionId,
          taskId: s.taskId,
          catalogId: "https://workbench.dev/catalogs/workbench/v1/catalog.json",
          messages: s.messages,
          createdAt: s.createdAt,
          updatedAt: s.updatedAt,
        }));
        return { surfaces };
      },
      async getCatalog() {
        return { catalogId: catalog.catalogId, catalog: catalog as unknown as JsonObject };
      },
      async sendAction(request) {
        world.recordAudit("component.action", `Pressed “${request.name}”`, {});
        world.notify(NotificationKind.TASK_FINISHED, "Action sent", `“${request.name}” was sent to the agent.`, "/");
        return {};
      },
    });

    serveCrews(router, world);
    servePreferences(router, world);
    serveSecrets(router, world);
    serveAccess(router, world);
    serveLessons(router, world);
    serveLibrary(router, world);
    serveWorkflows(router, world);
    attachPreviewVerifier(world);
    opsServices(router, world);
    serveIntegrations(router, world);
    serveReadiness(router, world);
    serveSearch(router, () => self);
    serveFleetGraph(router, () => self);
    serveEstimates(router, world);
    serveSettings(router, world);
    serveImages(router);
  }, { transport: { interceptors: options.interceptors ?? [] } });
  return self;
}
