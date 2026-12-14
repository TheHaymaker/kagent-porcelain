/**
 * WorkflowService in mock mode (P6.2's API, for P6.3's editor): drafts are
 * kept in memory with the server's rules. Publishing checks the draft with
 * the same check as CheckLibraryWorkflow and opens a workflow_publish
 * approval; once that is approved on the Approvals page the workflow is
 * published, with its routing rule and the tools its bots were granted.
 * A published workflow can be started by hand: the run's steps then move on
 * by themselves every few seconds, so the canvas has something to show.
 */
import { create, type JsonObject } from "@bufbuild/protobuf";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { ActionKind, ApprovalState } from "@/gen/workbench/v1/approvals_pb";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import { IntegrationKind } from "@/gen/workbench/v1/integrations_pb";
import { WorkflowIssueSeverity } from "@/gen/workbench/v1/library_pb";
import { GoalSchema, GoalStatus, TaskStatus, WorkTaskSchema, type WorkTask } from "@/gen/workbench/v1/work_pb";
import { WorkflowRunSchema, WorkflowSchema, WorkflowService, WorkflowStatus, type Workflow, type WorkflowGrant, type WorkflowRun } from "@/gen/workbench/v1/workflows_pb";
import { DEFAULT_DATA_SERVER, graphOf, MAX_WORKFLOW_EDGES, MAX_WORKFLOW_NODES, stepBot } from "@/library/workflow";
import { crewState, isPlatform, roleIn } from "./crews";
import { checkWorkflowManifest } from "./library";
import { makeApproval, now, type World } from "./world";

const NAME = /^[a-z][a-z0-9-]{1,38}[a-z0-9]$/;
const MANIFEST_KEYS = ["description", "bot", "agent", "trigger", "steps", "verification", "writeBack", "heartbeat", "routing", "nodes", "edges"];

const stores = new WeakMap<World, Map<string, Workflow>>();

const invalid = (message: string) => new ConnectError(`invalid: ${message}`, Code.InvalidArgument);
const conflict = (message: string) => new ConnectError(`conflict: ${message}`, Code.FailedPrecondition);
const same = (a: JsonObject | undefined, b: JsonObject | undefined) => JSON.stringify(a ?? null) === JSON.stringify(b ?? null);

/** The workflow the Finance Systems crew is drawing: triage, a decision, a draft change and a person's sign-off. */
const SEED: JsonObject = {
  description: "Triage each new issue; small changes get a draft merge request a maintainer signs off, the rest get a docs suggestion.",
  nodes: [
    { id: "issues", kind: "source", label: "GitLab issues", trigger: { source: "gitlab", events: ["issue"] }, match: { project: "acme/finance/invoice-reminders" }, position: { x: 16, y: 104 } },
    { id: "triage", kind: "bot", label: "Triage", bot: "triage", instruction: "Read the issue and say whether it is a small code change.", position: { x: 288, y: 104 } },
    { id: "small", kind: "condition", label: "Small change?", question: "Is it a small code change?", position: { x: 560, y: 104 } },
    { id: "implement", kind: "bot", label: "Implementer", bot: "implementer", instruction: "Open a draft merge request that links the issue.", position: { x: 832, y: 16 } },
    { id: "docs", kind: "bot", label: "Docs writer", bot: "docs-writer", instruction: "Suggest the documentation change on the issue.", autonomy: "suggest", position: { x: 832, y: 192 } },
    { id: "sign-off", kind: "person_approval", label: "Human approval", approver: "maintainers", position: { x: 1104, y: 16 } },
    { id: "merge-request", kind: "output", label: "Draft merge request", target: "draft_merge_request", position: { x: 1376, y: 16 } },
  ],
  edges: [
    { from: "issues", to: "triage" },
    { from: "triage", to: "small" },
    { from: "small", to: "implement", when: "yes" },
    { from: "small", to: "docs", when: "no" },
    { from: "implement", to: "sign-off" },
    { from: "sign-off", to: "implement", retry: 2, label: "changes asked for" },
    { from: "sign-off", to: "merge-request" },
  ],
};

function store(world: World): Map<string, Workflow> {
  let s = stores.get(world);
  if (!s) {
    s = new Map();
    stores.set(world, s);
    if (crewState(world).crews.has("crew_finance")) {
      s.set(
        "wf_issue_to_change",
        create(WorkflowSchema, {
          id: "wf_issue_to_change",
          crewId: "crew_finance",
          name: "issue-to-change",
          description: String(SEED.description),
          status: WorkflowStatus.DRAFT,
          manifest: SEED,
          version: 1,
          createdBy: world.me,
          updatedBy: world.me,
          createdAt: now(),
          updatedAt: now(),
        }),
      );
    }
  }
  return s;
}

const runStores = new WeakMap<World, Map<string, WorkflowRun>>();

function runsOf(world: World): Map<string, WorkflowRun> {
  let r = runStores.get(world);
  if (!r) {
    r = new Map();
    runStores.set(world, r);
  }
  return r;
}

/** How long a mocked step runs before it is done. */
const STEP_MS = 6000;
const OPEN = [TaskStatus.PENDING, TaskStatus.READY, TaskStatus.RUNNING, TaskStatus.AWAITING_VERIFICATION];

/** A run of a published workflow: one task per bot node, in the order drawn; the other nodes ride on the bot before them. */
function startRun(world: World, w: Workflow, note: string): WorkflowRun {
  const g = graphOf(w.published);
  const goalId = `goal_wf_${Math.random().toString(36).slice(2, 8)}`;
  const bots = g.nodes.filter((n) => n.kind === "bot");
  const onRequest = new Set(g.edges.filter((e) => e.onRequest).map((e) => e.to));
  const steps = bots.filter((n) => !onRequest.has(n.id));
  const tasks = steps.map((n, i) =>
    create(WorkTaskSchema, {
      id: `${goalId}_t${i + 1}`,
      goalId,
      position: i,
      title: n.label || n.id,
      assignee: n.bot ?? "",
      status: i === 0 ? TaskStatus.RUNNING : TaskStatus.PENDING,
      attempts: i === 0 ? 1 : 0,
      maxAttempts: 3,
      sessionId: i === 0 ? `ctx_${goalId}_1` : "",
      startedAt: i === 0 ? now() : undefined,
      createdAt: now(),
      updatedAt: now(),
    }),
  );
  const taskOf = new Map(steps.map((n, i) => [n.id, tasks[i]!.id]));
  const carrier = (id: string, seen = new Set<string>()): string => {
    if (taskOf.has(id)) return id;
    seen.add(id);
    for (const e of g.edges) if (e.to === id && !e.retry && !seen.has(e.from)) {
      const c = carrier(e.from, seen);
      if (c) return c;
    }
    return "";
  };
  const run = create(WorkflowRunSchema, {
    goalId,
    workflowId: w.id,
    trigger: "manual",
    goal: create(GoalSchema, { id: goalId, title: `${w.name} (started by hand)`, description: note, crewId: w.crewId, requester: world.me, status: GoalStatus.OPEN, createdAt: now(), updatedAt: now() }),
    tasks,
    manifest: w.published,
    createdAt: now(),
    nodes: g.nodes.map((n) => {
      if (onRequest.has(n.id)) return { nodeId: n.id, onRequest: true };
      if (n.kind === "source") return { nodeId: n.id };
      if (taskOf.has(n.id)) return { nodeId: n.id, taskId: taskOf.get(n.id)! };
      const c = carrier(n.id);
      return { nodeId: n.id, taskId: c ? taskOf.get(c)! : "", carrierNodeId: c, approver: n.kind === "person_approval" ? n.approver || "maintainers" : "" };
    }),
  });
  runsOf(world).set(goalId, run);
  return run;
}

/** Moves a mocked run on: a step that has run long enough is done and the next one starts. `force` finishes the running step now. */
export function advanceMockRun(world: World, goalId: string, force = false): void {
  const run = runsOf(world).get(goalId);
  if (!run) return;
  const running = run.tasks.find((t) => t.status === TaskStatus.RUNNING);
  if (running) {
    const started = running.startedAt ? Number(running.startedAt.seconds) * 1000 : 0;
    if (!force && Date.now() - started < STEP_MS) return refresh(world, run);
    running.status = TaskStatus.DONE;
    running.finishedAt = now();
  }
  if (!run.tasks.some((t) => t.status === TaskStatus.FAILED || t.status === TaskStatus.CANCELLED)) {
    const next = run.tasks.find((t) => t.status === TaskStatus.PENDING);
    if (next && !run.tasks.some((t) => t.status === TaskStatus.RUNNING)) begin(next);
  }
  refresh(world, run);
}

function begin(t: WorkTask): void {
  t.status = TaskStatus.RUNNING;
  t.attempts += 1;
  t.sessionId = `ctx_${t.id}_${t.attempts}`;
  t.startedAt = now();
  t.finishedAt = undefined;
  t.lastError = "";
}

/** Sets what the server works out on every read: spend, what the reader may do, and whether the run is over. */
function refresh(world: World, run: WorkflowRun): void {
  const by = new Map(run.tasks.map((t) => [t.id, t]));
  const mine = run.goal?.requester?.id === world.me.id || roleIn(world, run.goal?.crewId ?? "") === CrewRole.MAINTAINER || isPlatform(world);
  let total = 0n;
  for (const n of run.nodes) {
    const t = by.get(n.taskId);
    if (!t || n.carrierNodeId) continue;
    // 12 cents an attempt started, as a stand-in for what the gateway would report.
    n.spendMicros = BigInt(t.attempts) * 120_000n;
    total += n.spendMicros;
    n.canStop = mine && OPEN.includes(t.status);
    n.canRetry = mine && (t.status === TaskStatus.FAILED || t.status === TaskStatus.CANCELLED);
  }
  run.spendMicros = total;
  if (run.goal) run.goal.status = run.tasks.every((t) => t.status === TaskStatus.DONE) ? GoalStatus.DONE : GoalStatus.OPEN;
}

function member(world: World, crewId: string): CrewRole {
  const crew = crewState(world).crews.get(crewId);
  const role = roleIn(world, crewId);
  if (!crew || crew.archived || (role === CrewRole.UNSPECIFIED && !isPlatform(world))) throw new ConnectError("workflow not found", Code.NotFound);
  return isPlatform(world) ? CrewRole.MAINTAINER : role;
}

/** What publishing adds: the routing rule (a merge request when the crew has a repository) and tool grants for its bots. */
function apply(world: World, w: Workflow): void {
  const g = graphOf(w.published);
  const source = g.nodes.find((n) => n.kind === "source");
  const first = g.nodes.find((n) => n.kind === "bot");
  const crew = crewState(world).crews.get(w.crewId);
  const repo = world.ops.integrationsOf(w.crewId).find((i) => world.ops.integrationSource(i.id)?.kind === IntegrationKind.GITLAB);
  const project = repo ? (world.ops.integrationSource(repo.id)?.target ?? "") : "";
  const match = Object.entries(source?.match ?? {}).map(([k, v]) => `      ${k}: ${v}`);
  const yaml = [
    `- name: workflow-${w.name}`,
    `  match:`,
    `      source: ${source?.trigger?.source ?? "manual"}`,
    ...match,
    `  route:`,
    `      crew: ${crew?.slug ?? w.crewId}`,
    `      bot: ${first?.bot ?? ""}`,
    "",
  ].join("\n");
  w.route = {
    $typeName: "workbench.v1.WorkflowRoute",
    ruleName: `workflow-${w.name}`,
    target: project ? "repository" : "central",
    yaml,
    project,
    mergeRequestUrl: project ? `https://gitlab.com/${project}/-/merge_requests/61` : "",
    removalUrl: "",
    problem: "",
  };
  const grants = new Map<string, WorkflowGrant>();
  for (const n of g.nodes) {
    if (n.kind !== "connector_tool" && n.kind !== "data_query") continue;
    const server = n.server || DEFAULT_DATA_SERVER;
    const user = stepBot(g, n.id);
    const b = world.ops.bots.find((x) => x.crewId === w.crewId && x.name === user?.bot);
    if (!b || (b.spec?.toolGrants ?? []).some((gr) => gr.server === server && (!n.tool || gr.tools.length === 0 || gr.tools.includes(n.tool)))) continue;
    const key = `${b.id}\n${server}`;
    const grant = grants.get(key) ?? { $typeName: "workbench.v1.WorkflowGrant" as const, botId: b.id, bot: b.spec?.displayName || b.name, server, tools: [] };
    if (n.tool && !grant.tools.includes(n.tool)) grant.tools.push(n.tool);
    grants.set(key, grant);
  }
  w.grants = [...grants.values()];
}

/** Catches a workflow in review up with its approval, as the server does on every read. */
function settle(world: World, w: Workflow): Workflow {
  if (w.status === WorkflowStatus.IN_REVIEW) {
    const a = world.approvals.get(w.approvalId);
    if (a?.state === ApprovalState.APPROVED) {
      w.status = WorkflowStatus.PUBLISHED;
      w.publishedAt = now();
      w.reviewNote = "";
      apply(world, w);
      world.recordAudit("workflow.published", `Published the workflow ${w.name}`, { approvalId: a.id });
    } else if (a && a.state !== ApprovalState.PENDING) {
      w.status = WorkflowStatus.DRAFT;
      w.published = undefined;
      w.reviewNote = `The request to publish was refused${a.reason ? `: ${a.reason}` : "."}`;
      w.approvalId = "";
    }
  }
  w.changed = w.status !== WorkflowStatus.DRAFT && !same(w.manifest, w.published);
  return w;
}

export function serveWorkflows(router: ConnectRouter, world: World): void {
  const find = (id: string): Workflow => {
    const w = store(world).get(id);
    if (!w) throw new ConnectError("workflow not found", Code.NotFound);
    member(world, w.crewId);
    return settle(world, w);
  };
  const runOf = (goalId: string): WorkflowRun => {
    const run = runsOf(world).get(goalId);
    if (!run) throw new ConnectError("run not found", Code.NotFound);
    find(run.workflowId);
    return run;
  };
  const step = (goalId: string, nodeId: string) => {
    const run = runOf(goalId);
    const node = run.nodes.find((n) => n.nodeId === nodeId && !n.carrierNodeId);
    const task = run.tasks.find((t) => t.id === node?.taskId);
    if (!task) throw invalid("that is not a bot's step of this run");
    const mine = run.goal?.requester?.id === world.me.id || member(world, run.goal?.crewId ?? "") === CrewRole.MAINTAINER;
    if (!mine) throw new ConnectError("the person this run is for, or a maintainer of the crew, stops and retries its steps", Code.PermissionDenied);
    return { run, task };
  };
  router.service(WorkflowService, {
    async listWorkflows(request) {
      member(world, request.crewId);
      const workflows = [...store(world).values()]
        .filter((w) => w.crewId === request.crewId)
        .map((w) => settle(world, w))
        .sort((a, b) => a.name.localeCompare(b.name));
      return { workflows };
    },
    async getWorkflow(request) {
      return { workflow: find(request.id) };
    },
    async saveWorkflow(request) {
      const manifest = request.manifest ?? {};
      const unknown = Object.keys(manifest).find((k) => !MANIFEST_KEYS.includes(k));
      if (unknown) throw invalid(`the workflow could not be read: unknown field "${unknown}"`);
      const g = graphOf(manifest);
      if (g.nodes.length > MAX_WORKFLOW_NODES || g.edges.length > MAX_WORKFLOW_EDGES) {
        throw invalid(`a workflow has at most ${MAX_WORKFLOW_NODES} nodes and ${MAX_WORKFLOW_EDGES} edges; split this one`);
      }
      if (g.nodes.length === 0 && (manifest.bot || manifest.steps)) throw invalid("a crew's workflow is drawn as nodes and edges; the linear form is published to the Library instead");
      const description = typeof manifest.description === "string" ? manifest.description : "";
      if (!request.id) {
        member(world, request.crewId);
        if (!NAME.test(request.name)) throw invalid("name the workflow in lower-case letters, digits and hyphens, 3 to 40 characters, starting with a letter");
        if ([...store(world).values()].some((w) => w.crewId === request.crewId && w.name === request.name)) throw conflict(`the crew already has a workflow called ${request.name}`);
        const w = create(WorkflowSchema, {
          id: `wf_${Math.random().toString(36).slice(2, 9)}`,
          crewId: request.crewId,
          name: request.name,
          description,
          status: WorkflowStatus.DRAFT,
          manifest,
          version: 1,
          createdBy: world.me,
          updatedBy: world.me,
          createdAt: now(),
          updatedAt: now(),
        });
        store(world).set(w.id, w);
        world.recordAudit("workflow.saved", `Started the workflow ${w.name}`);
        return { workflow: w };
      }
      const w = find(request.id);
      if (request.version && request.version !== w.version) throw conflict("someone else saved this workflow since you opened it; reload and try again");
      w.manifest = manifest;
      w.description = description;
      w.version += 1;
      w.updatedBy = world.me;
      w.updatedAt = now();
      return { workflow: settle(world, w) };
    },
    async deleteWorkflow(request) {
      const w = find(request.id);
      if (w.status !== WorkflowStatus.DRAFT) throw conflict("unpublish the workflow before deleting it");
      store(world).delete(w.id);
      world.recordAudit("workflow.deleted", `Deleted the workflow ${w.name}`);
      return {};
    },
    async publishWorkflow(request) {
      const w = find(request.id);
      if (w.status === WorkflowStatus.IN_REVIEW) return { workflow: w };
      if (w.status === WorkflowStatus.PUBLISHED) {
        if (same(w.manifest, w.published)) return { workflow: w };
        throw conflict(`${w.name} is published as it was drawn before. Unpublish it, then publish the new drawing`);
      }
      const check = checkWorkflowManifest(world, w.crewId, w.manifest ?? {});
      const first = check.issues.find((i) => i.severity === WorkflowIssueSeverity.ERROR);
      if (first) throw invalid(first.message);
      const role = member(world, w.crewId);
      const id = `apr_wf_${Math.random().toString(36).slice(2, 8)}`;
      world.approvals.set(
        id,
        makeApproval({
          id,
          agent: "workflows",
          requester: world.me,
          kind: ActionKind.WORKFLOW_PUBLISH,
          hint: `Publish the workflow ${w.name}: ${w.description}`,
          calls: [
            {
              $typeName: "workbench.v1.ToolCall",
              id: "workflow_publish",
              callId: "workflow_publish",
              name: "workflow_publish",
              args: { workflowId: w.id, workflow: w.name, version: w.version, steps: check.estimate.steps.length, estimateMicros: Number(check.estimate.typicalMicros) },
              kind: ActionKind.WORKFLOW_PUBLISH,
            },
          ],
          approverGroups: ["crew-maintainers"],
          requesterMayDecide: false,
          // The preview has one person in it, so a maintainer may answer their own request there.
          callerMayDecide: role === CrewRole.MAINTAINER,
        }),
      );
      w.status = WorkflowStatus.IN_REVIEW;
      w.published = JSON.parse(JSON.stringify(w.manifest ?? {})) as JsonObject;
      w.approvalId = id;
      w.reviewNote = "";
      w.submittedBy = world.me;
      w.grants = [];
      w.route = undefined;
      world.recordAudit("workflow.submitted", `Asked to publish the workflow ${w.name}`, { approvalId: id });
      return { workflow: settle(world, w) };
    },
    async unpublishWorkflow(request) {
      const w = find(request.id);
      if (member(world, w.crewId) !== CrewRole.MAINTAINER && w.submittedBy?.id !== world.me.id) {
        throw new ConnectError(`only the person who published ${w.name} or a crew maintainer can unpublish it`, Code.PermissionDenied);
      }
      if (w.status === WorkflowStatus.DRAFT) return { workflow: w };
      if (w.status === WorkflowStatus.IN_REVIEW) world.approvals.delete(w.approvalId);
      if (w.route?.target === "repository" && w.route.mergeRequestUrl) w.route.removalUrl = w.route.mergeRequestUrl.replace(/\d+$/, "62");
      else w.route = undefined;
      w.status = WorkflowStatus.DRAFT;
      w.published = undefined;
      w.approvalId = "";
      w.reviewNote = "";
      w.grants = [];
      world.recordAudit("workflow.unpublished", `Unpublished the workflow ${w.name}`);
      return { workflow: settle(world, w) };
    },
    async runWorkflow(request) {
      const w = find(request.id);
      if (w.status !== WorkflowStatus.PUBLISHED) throw conflict(`${w.name} is not published, so it does not run`);
      const run = startRun(world, w, request.note.trim());
      refresh(world, run);
      world.recordAudit("workflow.run_started", `Started a run of the workflow ${w.name}`);
      return { run };
    },
    async listWorkflowRuns(request) {
      find(request.id);
      const runs = [...runsOf(world).values()].filter((r) => r.workflowId === request.id).reverse();
      for (const r of runs) advanceMockRun(world, r.goalId);
      return { runs };
    },
    async getWorkflowRun(request) {
      const run = runOf(request.goalId);
      advanceMockRun(world, run.goalId);
      return { run, workflow: find(run.workflowId) };
    },
    async stopWorkflowStep(request) {
      const { run, task } = step(request.goalId, request.nodeId);
      if (!OPEN.includes(task.status)) throw invalid(`task is already ${TaskStatus[task.status].toLowerCase()}`);
      // The steps after a stopped one cannot run, so they stop too.
      for (const t of run.tasks) {
        if (t.position >= task.position && OPEN.includes(t.status)) {
          t.status = TaskStatus.CANCELLED;
          t.finishedAt = now();
          t.lastError = t === task ? request.reason.trim() || `Stopped by ${world.me.displayName}` : "An earlier step was stopped";
        }
      }
      refresh(world, run);
      world.recordAudit("workflow.step_stopped", `Stopped a step of the workflow ${find(run.workflowId).name}`);
      return { run };
    },
    async retryWorkflowStep(request) {
      const { run, task } = step(request.goalId, request.nodeId);
      if (task.status !== TaskStatus.FAILED && task.status !== TaskStatus.CANCELLED) {
        throw invalid(`task is ${TaskStatus[task.status].toLowerCase()}; only a failed or cancelled task can be retried`);
      }
      for (const t of run.tasks) if (t.position > task.position && t.status === TaskStatus.CANCELLED) t.status = TaskStatus.PENDING;
      begin(task);
      refresh(world, run);
      world.recordAudit("workflow.step_retried", `Retried a step of the workflow ${find(run.workflowId).name}`);
      return { run };
    },
  });
}
