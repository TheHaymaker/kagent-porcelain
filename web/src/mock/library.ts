/**
 * The Library in mock mode (requirement 29): entries of all five kinds in
 * every scope and lifecycle status, two drafted from lessons, installs into a
 * crew. Manifests are checked with a subset of server/internal/library's
 * rules and refused with its kind of message, so the editor's error path is
 * real. Submitting opens a library_publish approval; installing "opens" a
 * merge request.
 */
import { create, type JsonObject, type JsonValue, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromDate, type Timestamp } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { ActionKind } from "@/gen/workbench/v1/approvals_pb";
import type { Person } from "@/gen/workbench/v1/common_pb";
import {
  LibraryEntryKind,
  LibraryEntrySchema,
  LibraryInstallSchema,
  LibraryInstallStatus,
  LibraryConnectorSecretSchema,
  LibraryScope,
  LibraryService,
  LibraryToolCheckOutcome,
  LibraryToolCheckSchema,
  LibraryVersionSchema,
  LibraryVersionStatus,
  WorkflowIssueSeverity,
  type LibraryConnectorSecret,
  type LibraryEntry,
  type LibraryInstall,
  type LibraryVersion,
} from "@/gen/workbench/v1/library_pb";
import { canTransition, SEMVER } from "@/library/logic";
import { DEFAULT_DATA_SERVER, graphOf, graphProblems, nodeName, reachable, stepBot, type GraphIssue, type WorkflowGraph } from "@/library/workflow";
import { BotStatus } from "@/gen/workbench/v1/bots_pb";
import { crewState, isPlatform, LEO, myCrewIds, PRIYA } from "./crews";
import { crewSecretsOf } from "./secrets";
import { makeApproval, ME, now, type World } from "./world";

const ago = (minutes: number): Timestamp => timestampFromDate(new Date(Date.now() - minutes * 60_000));
const CONSOLIDATOR: Person = { $typeName: "workbench.v1.Person", id: "bot:lesson-consolidator", displayName: "Lesson consolidator", email: "" };
const REPOSITORY = "europe-docker.pkg.dev/acme-platform/workbench-library";

interface LibraryState {
  entries: Map<string, LibraryEntry>;
  installs: LibraryInstall[];
  mrCounter: number;
}

const states = new WeakMap<World, LibraryState>();

export function libraryState(world: World): LibraryState {
  let state = states.get(world);
  if (!state) {
    state = { entries: new Map(), installs: [], mrCounter: 41 };
    states.set(world, state);
    seed(state);
  }
  return state;
}

/** A stable fake sha256 digest for a version. */
function digestFor(seed: string): string {
  let h = 0x811c9dc5;
  let out = "";
  for (let round = 0; out.length < 64; round++) {
    for (const ch of `${seed}:${round}`) h = Math.imul(h ^ ch.charCodeAt(0), 0x01000193) >>> 0;
    out += h.toString(16).padStart(8, "0");
  }
  return `sha256:${out.slice(0, 64)}`;
}

const KIND_PATH: Record<LibraryEntryKind, string> = {
  [LibraryEntryKind.UNSPECIFIED]: "",
  [LibraryEntryKind.AGENT]: "agent",
  [LibraryEntryKind.SKILL]: "skill",
  [LibraryEntryKind.MCP_SERVER]: "mcp-server",
  [LibraryEntryKind.WORKFLOW]: "workflow",
  [LibraryEntryKind.APP_VIEW]: "app-view",
  [LibraryEntryKind.BOT]: "bot",
};

function pin(entry: LibraryEntry, version: LibraryVersion): void {
  version.digest = digestFor(`${entry.id}@${version.semver}`);
  version.ociRef = `${REPOSITORY}/${KIND_PATH[entry.kind]}/${entry.id}@${version.digest}`;
}

function seed(state: LibraryState): void {
  const day = 60 * 24;
  const entry = (init: Omit<MessageInitShape<typeof LibraryEntrySchema>, "$typeName"> & { id: string; kind: LibraryEntryKind; name: string; scope: LibraryScope }, minutesAgo: number, versions: Omit<MessageInitShape<typeof LibraryVersionSchema>, "$typeName">[]) => {
    const e = create(LibraryEntrySchema, { owner: init.owner ?? init.author, createdAt: ago(minutesAgo), updatedAt: ago(Math.max(0, minutesAgo - day)), ...init });
    e.versions = versions.map((v, i) => {
      const version = create(LibraryVersionSchema, {
        id: `${init.id}_v${versions.length - i}`,
        entryId: e.id,
        author: e.author,
        createdAt: ago(minutesAgo - i * 60),
        ...v,
      });
      if (version.status !== LibraryVersionStatus.DRAFT) {
        pin(e, version);
        version.submittedBy = version.author;
        version.submittedAt = version.createdAt;
      }
      if (version.status === LibraryVersionStatus.PUBLISHED || version.status === LibraryVersionStatus.DEPRECATED || version.status === LibraryVersionStatus.RETIRED) {
        version.publishedBy = LEO;
        version.publishedAt = version.createdAt;
      }
      return version;
    });
    e.latestPublished = e.versions.find((v) => v.status === LibraryVersionStatus.PUBLISHED);
    state.entries.set(e.id, e);
  };

  entry(
    { id: "lib_fx_bot", kind: LibraryEntryKind.WORKFLOW, name: "fx-reconciliation-bot", description: "Watches the nightly reconciliation pipeline and fixes FX rounding failures with a reviewed merge request.", scope: LibraryScope.CREW, scopeId: "crew_finance", author: ME },
    day * 10,
    [
      {
        semver: "1.1.0",
        status: LibraryVersionStatus.DRAFT,
        manifest: {
          description: "Fix FX rounding failures in the nightly reconciliation, now with a Jira comment.",
          bot: "fx-reconciliation-bot",
          agent: "crew-finance-systems/engineer",
          trigger: { source: "gitlab", events: ["pipeline_failed"] },
          steps: [
            { name: "diagnose", instruction: "Read the failed job's log and find the rows that did not match." },
            { name: "fix", instruction: "Open a merge request that rounds both sides the same way, with a test." },
          ],
          verification: { kind: "checks", detail: "build_run_checks on the merge request" },
          writeBack: { target: "jira_comment" },
        },
      },
      {
        semver: "1.0.0",
        status: LibraryVersionStatus.PUBLISHED,
        manifest: {
          description: "Fix FX rounding failures in the nightly reconciliation.",
          bot: "fx-reconciliation-bot",
          agent: "crew-finance-systems/engineer",
          trigger: { source: "gitlab", events: ["pipeline_failed"] },
          steps: [{ name: "fix", instruction: "Open a merge request that rounds both sides the same way, with a test." }],
          verification: { kind: "checks" },
          writeBack: { target: "merge_request_note" },
        },
      },
    ],
  );
  // A bot a crew published (P1.26): Finance's docs writer uses it.
  const docsBot = (goal: string, gitlab: string[]) => ({
    apiVersion: "workbench.dev/v1",
    kind: "Bot",
    metadata: { name: "docs-writer", displayName: "Docs writer" },
    spec: { goal, agent: "docs-writer", memoryScope: "crew", autonomy: "draft", toolGrants: [{ server: "gitlab-mcp", tools: gitlab }] },
  });
  entry(
    { id: "lib_docs_bot", kind: LibraryEntryKind.BOT, name: "docs-writer", description: "Keeps a crew's documentation true to its code, from Payments.", scope: LibraryScope.ORGANISATION, author: LEO },
    day * 20,
    [
      {
        semver: "1.1.0",
        status: LibraryVersionStatus.PUBLISHED,
        manifest: docsBot("Keep the crew's documentation true to the code: say exactly what to add, fix or remove, and where.", ["gitlab_get_file", "gitlab_list_files", "gitlab_list_branches"]),
      },
      {
        semver: "1.0.0",
        status: LibraryVersionStatus.PUBLISHED,
        manifest: docsBot("Keep the crew's documentation true to the code.", ["gitlab_get_file", "gitlab_list_files"]),
      },
    ],
  );
  entry(
    { id: "lib_billing_guard", kind: LibraryEntryKind.SKILL, name: "billing-export-guardrails", description: "Drafted from a lesson Finance Systems confirmed in 5 conversations: never change the billing export's schema.", scope: LibraryScope.CREW, scopeId: "crew_finance", author: CONSOLIDATOR, owner: ME, promotedFromLessonId: "les_schema" },
    day * 2,
    [
      {
        semver: "0.1.0",
        status: LibraryVersionStatus.DRAFT,
        manifest: { description: "Guardrails for work that touches the billing export." },
        files: {
          "SKILL.md":
            "---\nname: billing-export-guardrails\ndescription: Use when a change would touch the billing export or its consumers.\n---\n\n# Billing export guardrails\n\n1. Never change the export's schema (columns, types, order).\n2. If a change needs one, open a Jira ticket for Data Platform and stop.\n3. Read-only queries against the export are fine.\n",
        },
      },
    ],
  );
  entry(
    { id: "lib_mr_descriptions", kind: LibraryEntryKind.SKILL, name: "merge-request-descriptions", description: "How a merge request description is laid out: what changed for a reader, then how, then how it was checked.", scope: LibraryScope.ORGANISATION, author: LEO },
    day * 9,
    [
      {
        semver: "1.1.0",
        status: LibraryVersionStatus.PUBLISHED,
        manifest: { description: "Adds a line on how the change was checked." },
        files: {
          "SKILL.md":
            "---\nname: merge-request-descriptions\ndescription: Use when you open or update a merge request.\n---\n\n# Merge request descriptions\n\n1. Before: what a reader sees today.\n2. After: what they see once it merges.\n3. How: the change in two or three lines.\n4. Checked: the tests or checks that ran.\n",
        },
      },
      {
        semver: "1.0.0",
        status: LibraryVersionStatus.PUBLISHED,
        manifest: { description: "How a merge request description is laid out." },
        files: {
          "SKILL.md":
            "---\nname: merge-request-descriptions\ndescription: Use when you open or update a merge request.\n---\n\n# Merge request descriptions\n\n1. Before: what a reader sees today.\n2. After: what they see once it merges.\n3. How: the change in two or three lines.\n",
        },
      },
    ],
  );
  entry(
    { id: "lib_firestore_eu", kind: LibraryEntryKind.SKILL, name: "firestore-in-europe", description: "Drafted from an organisation lesson: personal data stays in Firestore in europe-west2.", scope: LibraryScope.ORGANISATION, author: CONSOLIDATOR, owner: PRIYA, promotedFromLessonId: "les_firestore" },
    day * 3,
    [
      {
        semver: "0.1.0",
        status: LibraryVersionStatus.IN_REVIEW,
        approvalId: "apr_lib_firestore",
        manifest: { description: "Where and how apps keep personal data." },
        files: { "SKILL.md": "---\nname: firestore-in-europe\ndescription: Use when an app stores personal data.\n---\n\n# Firestore in europe-west2\n\nUse the (default) database in europe-west2 and prefix collections with the app's name.\n" },
      },
    ],
  );
  entry(
    { id: "lib_jira_mcp", kind: LibraryEntryKind.MCP_SERVER, name: "jira-mcp", description: "Read issues, comment, and move them along their workflow. Comments say which bot acted for whom.", scope: LibraryScope.ORGANISATION, author: LEO },
    day * 60,
    [
      {
        semver: "1.2.0",
        status: LibraryVersionStatus.PUBLISHED,
        manifest: {
          description: "Jira Cloud tools for bots.",
          url: "http://jira-mcp.workbench-tools.svc:8080/mcp",
          tools: [
            { name: "jira_get_issue", policyClass: "ordinary" },
            { name: "jira_add_comment", policyClass: "ordinary" },
            { name: "jira_transition_issue", policyClass: "workflow_change" },
          ],
          egress: [{ origin: "https://acme.atlassian.net", secretRef: { name: "jira-token", key: "token", header: "Authorization", prefix: "Basic" } }],
        },
      },
      { semver: "1.1.0", status: LibraryVersionStatus.DEPRECATED, reviewNote: "Use 1.2.0: transitions now ask first.", deprecatedAt: ago(day * 20), manifest: { description: "Jira Cloud tools for bots.", url: "http://jira-mcp.workbench-tools.svc:8080/mcp", tools: [{ name: "jira_get_issue", policyClass: "ordinary" }] } },
      { semver: "1.0.0", status: LibraryVersionStatus.RETIRED, reviewNote: "Sent comments without attribution.", retiredAt: ago(day * 45), manifest: { description: "Jira Cloud tools.", url: "http://jira-mcp.workbench-tools.svc:8080/mcp", tools: [{ name: "jira_get_issue", policyClass: "ordinary" }] } },
    ],
  );
  entry(
    { id: "lib_ci_board", kind: LibraryEntryKind.APP_VIEW, name: "ci-health-board", description: "A crew tab: failing pipelines, flaky tests and who is looking at them.", scope: LibraryScope.ORGANISATION, author: PRIYA },
    day * 25,
    [
      {
        semver: "1.0.0",
        status: LibraryVersionStatus.PUBLISHED,
        manifest: {
          title: "CI health",
          dataSources: [{ name: "board", kind: "workbench_api", method: "workbench.v1.WorkService/GetBoard" }],
          requiredRoles: ["requester"],
          renderer: { kind: "declarative", layout: [{ id: "root", component: "Column", children: ["h"] }, { id: "h", component: "Text", text: "CI health", variant: "h2" }] },
        },
      },
    ],
  );
  entry(
    { id: "lib_dep_bot", kind: LibraryEntryKind.AGENT, name: "dependency-maintainer", description: "Keeps live apps' dependencies current, opening changes that still go through preview and approval.", scope: LibraryScope.ORGANISATION, author: LEO },
    day * 15,
    [
      {
        semver: "2.0.0",
        status: LibraryVersionStatus.PUBLISHED,
        manifest: {
          description: "Dependency updates for live apps.",
          harnessRef: "claude-code",
          modelConfigRef: "default-model",
          systemPrompt: "You keep an app's dependencies current. Open one merge request per update…",
          tools: [{ server: "gitlab-mcp" }, { server: "build-mcp", tools: ["build_run_checks"] }],
        },
      },
    ],
  );
  entry(
    { id: "lib_mr_skill", kind: LibraryEntryKind.SKILL, name: "gitlab-merge-requests", description: "How bots write merge requests reviewers can approve quickly: small, tested, explained.", scope: LibraryScope.ORGANISATION, author: LEO },
    day * 40,
    [{ semver: "1.3.0", status: LibraryVersionStatus.PUBLISHED, manifest: { description: "Writing merge requests." }, files: { "SKILL.md": "---\nname: gitlab-merge-requests\ndescription: Use when opening a merge request.\n---\n\n# Merge requests\n" } }],
  );
  entry(
    { id: "lib_my_triage", kind: LibraryEntryKind.AGENT, name: "invoice-triage", description: "My helper that sorts incoming invoice queries into billing, disputes and everything else.", scope: LibraryScope.PERSONAL, scopeId: ME.id, author: ME },
    day * 5,
    [{ semver: "0.1.0", status: LibraryVersionStatus.DRAFT, manifest: { description: "Sorts invoice queries.", harnessRef: "claude-code", modelConfigRef: "default-model", systemPrompt: "Sort each query into billing, disputes or other." } }],
  );
  entry(
    { id: "lib_payments_runbook", kind: LibraryEntryKind.SKILL, name: "payments-alert-runbook", description: "What the on-call bot does first for each payment alert.", scope: LibraryScope.CREW, scopeId: "crew_payments", author: { $typeName: "workbench.v1.Person", id: "u-dana", displayName: "Dana Lee", email: "dana.lee@example.com" } },
    day * 8,
    [{ semver: "1.0.0", status: LibraryVersionStatus.PUBLISHED, manifest: { description: "Payment alert runbook." }, files: { "SKILL.md": "---\nname: payments-alert-runbook\ndescription: Use when a payment alert fires.\n---\n" } }],
  );

  // A connector the mock person made for a crew (P4.7): tested tool by tool,
  // with its secret in the crew's store. The CRM has refused the secret since
  // it was stored, so the listing asks for a reconnect.
  entry(
    { id: "lib_crm_lookup", kind: LibraryEntryKind.MCP_SERVER, name: "crm-lookup", description: "Look up customer records in the CRM and add a note to one.", scope: LibraryScope.CREW, scopeId: "crew_data", author: ME },
    day * 3,
    [
      {
        semver: "0.1.0",
        status: LibraryVersionStatus.DRAFT,
        manifest: {
          description: "CRM lookup for the crew's bots.",
          url: "http://crm-lookup.crew-data-platform.svc.cluster.local:8080/mcp",
          egress: [{ origin: "https://crm.example.com", secretRef: { name: "crm-lookup-upstream", key: "token", header: "Authorization", prefix: "Bearer " } }],
          tools: [
            { name: "records_search", description: "Find records by name or email.", policyClass: "ordinary" },
            { name: "records_get", description: "Read one record.", policyClass: "ordinary" },
            { name: "records_add_note", description: "Add a note to a record.", policyClass: "ordinary" },
          ],
        },
        toolChecks: [
          { tool: "records_add_note", outcome: LibraryToolCheckOutcome.SECRET_REJECTED, summary: "The CRM answered 401: the key was not accepted.", latencyMs: 96, checkedBy: ME, checkedAt: ago(60 * 5) },
          { tool: "records_get", outcome: LibraryToolCheckOutcome.PASSED, summary: "Returned 1 record with 14 fields.", latencyMs: 212, checkedBy: ME, checkedAt: ago(day * 2) },
          { tool: "records_search", outcome: LibraryToolCheckOutcome.PASSED, summary: "Returned 3 records for a test name.", latencyMs: 340, checkedBy: ME, checkedAt: ago(day * 2) },
        ],
      },
    ],
  );

  const install = (id: string, entryId: string, versionId: string, crewId: string, status: LibraryInstallStatus, mr: number, minutesAgo: number, target = ""): LibraryInstall =>
    create(LibraryInstallSchema, {
      id,
      entryId,
      versionId,
      crewId,
      namespace: crewId === "crew_finance" ? "crew-finance-systems" : "crew-payments",
      target,
      requestedBy: crewId === "crew_finance" ? PRIYA : LEO,
      branch: `library/install-${entryId.replace(/^lib_/, "").replace(/_/g, "-")}`,
      mergeRequestUrl: `https://gitlab.example.com/acme/crews-gitops/-/merge_requests/${mr}`,
      status,
      createdAt: ago(minutesAgo),
    });
  state.installs.push(
    install("ins_1", "lib_jira_mcp", "lib_jira_mcp_v3", "crew_finance", LibraryInstallStatus.MERGED, 37, day * 18),
    install("ins_2", "lib_fx_bot", "lib_fx_bot_v1", "crew_finance", LibraryInstallStatus.MERGED, 39, day * 9),
    install("ins_3", "lib_ci_board", "lib_ci_board_v1", "crew_finance", LibraryInstallStatus.OPENED, 41, 60 * 6),
    install("ins_4", "lib_jira_mcp", "lib_jira_mcp_v3", "crew_payments", LibraryInstallStatus.MERGED, 33, day * 30),
  );
}

/** The library_publish approval the seeded in-review skill waits on. */
export function seedLibraryApprovals(world: World): void {
  if (world.approvals.has("apr_lib_firestore")) return;
  world.approvals.set(
    "apr_lib_firestore",
    makeApproval({
      id: "apr_lib_firestore",
      agent: "library",
      requester: PRIYA,
      kind: ActionKind.LIBRARY_PUBLISH,
      hint: "Publish skill firestore-in-europe 0.1.0 to organisation scope",
      calls: [
        {
          $typeName: "workbench.v1.ToolCall",
          id: "publish",
          callId: "publish",
          name: "library_publish",
          args: { entryId: "lib_firestore_eu", kind: "skill", name: "firestore-in-europe", scope: "organisation", semver: "0.1.0" },
          kind: ActionKind.LIBRARY_PUBLISH,
        },
      ],
      approverGroups: ["platform-approvers"],
      requesterMayDecide: false,
      callerMayDecide: false,
      createdAt: ago(60 * 24 * 3),
    }),
  );
}

function mayView(world: World, e: LibraryEntry): boolean {
  if (isPlatform(world) || e.scope === LibraryScope.ORGANISATION) return true;
  if (e.scope === LibraryScope.PERSONAL) return e.owner?.id === world.me.id;
  return myCrewIds(world).includes(e.scopeId);
}

function mayEdit(world: World, e: LibraryEntry): boolean {
  return e.owner?.id === world.me.id || isPlatform(world);
}

/** As library.ScopeMayChange: only while no version has been sent for review. */
function scopeMayChange(e: LibraryEntry): boolean {
  return e.versions.every((v) => !v.submittedAt && (v.status === LibraryVersionStatus.DRAFT || v.status === LibraryVersionStatus.RETIRED));
}

/** The secrets a connector version needs and whether its crew has stored them (library/connectors.go). */
function connectorSecrets(world: World, e: LibraryEntry, v: LibraryVersion): LibraryConnectorSecret[] {
  const crewId = e.scope === LibraryScope.CREW ? e.scopeId : "";
  const stored = crewId ? crewSecretsOf(world, crewId) : [];
  const refused = Math.max(0, ...v.toolChecks.filter((c) => c.outcome === LibraryToolCheckOutcome.SECRET_REJECTED).map((c) => Number(c.checkedAt?.seconds ?? 0n)));
  const seen = new Set<string>();
  const out: LibraryConnectorSecret[] = [];
  for (const eg of arr(v.manifest?.egress)) {
    const ref = obj(obj(eg).secretRef);
    const name = str(ref.name);
    if (!name || seen.has(name)) continue;
    seen.add(name);
    const have = stored.find((s) => s.name === name);
    out.push(
      create(LibraryConnectorSecretSchema, {
        name,
        origin: str(obj(eg).origin),
        crewId,
        stored: !!have,
        setAt: have?.setAt,
        setBy: have?.setBy,
        needsReconnect: !!have && refused > Number(have.setAt?.seconds ?? 0n),
      }),
    );
  }
  return out;
}

/** An entry as GetLibraryEntry returns it: with what depends on the caller and on the crew's secret store. */
function detail(world: World, e: LibraryEntry): LibraryEntry {
  const versions = e.versions.map((v) =>
    e.kind === LibraryEntryKind.MCP_SERVER ? create(LibraryVersionSchema, { ...v, secrets: connectorSecrets(world, e, v) }) : v,
  );
  return create(LibraryEntrySchema, { ...e, versions, callerMayEdit: mayEdit(world, e), scopeMayChange: scopeMayChange(e) });
}

function findVersion(world: World, versionId: string): { entry: LibraryEntry; version: LibraryVersion } {
  for (const entry of libraryState(world).entries.values()) {
    const version = entry.versions.find((v) => v.id === versionId);
    if (version && mayView(world, entry)) return { entry, version };
  }
  throw new ConnectError("version not found", Code.NotFound);
}

/** The linear form read as a chain, as the server's WorkflowManifest.Graph does. */
function linearChain(m: JsonObject): WorkflowGraph {
  const trigger = obj(m.trigger);
  const source = str(trigger.source);
  const g: WorkflowGraph = { nodes: [{ id: "trigger", kind: "source", label: source, trigger: { source } }], edges: [] };
  let prev = "trigger";
  arr(m.steps).forEach((raw, i) => {
    const step = obj(raw);
    const id = `step-${i + 1}`;
    g.nodes.push({ id, kind: "bot", label: str(step.name), bot: str(m.bot), instruction: str(step.instruction) });
    g.edges.push({ from: prev, to: id });
    prev = id;
  });
  const target = str(obj(m.writeBack).target);
  if (target && target !== "none") {
    g.nodes.push({ id: "write-back", kind: "output", label: target.replaceAll("_", " "), target });
    g.edges.push({ from: prev, to: "write-back" });
  }
  return g;
}

const RANK: Record<string, number> = { suggest: 1, draft: 2, ready: 3 };
const STATUS_WORDS: Record<number, string> = { [BotStatus.DRAFT]: "draft", [BotStatus.PAUSED]: "paused", [BotStatus.RETIRED]: "retired" };

/** A graph against the crew's bots, grants and autonomy ceiling, as the server's crewProblems. */
function crewProblems(world: World, crewId: string, g: WorkflowGraph): GraphIssue[] {
  const out: GraphIssue[] = [];
  const bots = new Map(world.ops.bots.filter((b) => b.crewId === crewId && b.status !== BotStatus.RETIRED).map((b) => [b.name, b]));
  const grants = world.ops.crewGrants(crewId);
  const ceiling = world.ops.crewCeiling(crewId) || "draft";
  for (const n of g.nodes) {
    const name = nodeName(n);
    if (n.kind === "bot" && n.bot) {
      const b = bots.get(n.bot);
      if (!b) {
        out.push({ severity: "error", code: "bot_missing", nodeId: n.id, message: `${name}: the crew has no bot called "${n.bot}". Add it to the crew, or choose another bot` });
        continue;
      }
      const shown = b.spec?.displayName || b.name;
      if (b.status !== BotStatus.ACTIVE) {
        out.push({ severity: "error", code: "bot_inactive", nodeId: n.id, message: `${name}: ${shown} is ${STATUS_WORDS[b.status] ?? "not active"}, so it would not take the work. Start it on its page first` });
      }
      const own = b.spec?.autonomy || "suggest";
      const want = n.autonomy || own;
      if (!RANK[want]) continue;
      if (RANK[want]! > RANK[ceiling]!) {
        out.push({ severity: "error", code: "autonomy", nodeId: n.id, message: `${name}: ${want} is above the crew's ceiling, ${ceiling}. A crew maintainer raises the ceiling first` });
      } else if (RANK[want]! > RANK[own]!) {
        out.push({ severity: "error", code: "autonomy", nodeId: n.id, message: `${name}: ${shown} is set to ${own}, and a workflow step cannot raise that to ${want}. Change the bot on its page first` });
      }
    }
    if (n.kind === "connector_tool" || n.kind === "data_query") {
      const server = n.server || (n.kind === "data_query" ? DEFAULT_DATA_SERVER : "");
      const tool = n.tool ?? "";
      if (!server || (n.kind === "connector_tool" && !tool)) continue;
      if (!grants.some((gr) => gr.server === server && (gr.tool === "*" || !tool || gr.tool === tool))) {
        out.push({ severity: "error", code: "tool_not_granted", nodeId: n.id, message: `${name}: the crew has not been granted ${tool ? `${tool} on ${server}` : server}. A platform engineer grants it on the crew's page` });
        continue;
      }
      const user = stepBot(g, n.id);
      if (!user) {
        out.push({ severity: "error", code: "no_bot", nodeId: n.id, message: `${name}: no bot comes after or before it to carry it out. Join it to the bot that uses it` });
        continue;
      }
      const b = bots.get(user.bot ?? "");
      if (b && !(b.spec?.toolGrants ?? []).some((gr) => gr.server === server && (!tool || gr.tools.length === 0 || gr.tools.includes(tool)))) {
        out.push({ severity: "warning", code: "bot_grant", nodeId: n.id, message: `${name}: ${b.spec?.displayName || b.name} does not use ${server} yet. Publishing the workflow asks for it to be granted` });
      }
    }
  }
  return out;
}

/** Each bot step's average run cost and how often a retry edge may repeat it. */
function estimateSteps(world: World, crewId: string, g: WorkflowGraph): { nodeId: string; bot: string; averageMicros: number; runs: number; attempts: number }[] {
  const next = new Map<string, string[]>();
  for (const e of g.edges) if (!e.retry) next.set(e.from, [...(next.get(e.from) ?? []), e.to]);
  const attempts = new Map<string, number>();
  for (const e of g.edges) {
    if (!e.retry || e.retry < 0) continue;
    const after = reachable(e.to, next);
    for (const n of g.nodes) if (after.has(n.id) && reachable(n.id, next).has(e.from)) attempts.set(n.id, (attempts.get(n.id) ?? 0) + e.retry);
  }
  const out = [];
  for (const n of g.nodes) {
    const b = n.kind === "bot" ? world.ops.bots.find((x) => x.crewId === crewId && x.name === n.bot) : undefined;
    if (!b) continue;
    const runs = world.ops.runs.filter((r) => r.botId === b.id && r.finishedAt);
    const total = runs.reduce((sum, r) => sum + Number(r.costCents) * 10_000, 0);
    out.push({ nodeId: n.id, bot: b.name, averageMicros: runs.length ? Math.round(total / runs.length) : 0, runs: runs.length, attempts: 1 + (attempts.get(n.id) ?? 0) });
  }
  return out;
}

function invalid(message: string): ConnectError {
  return new ConnectError(`invalid: ${message}`, Code.InvalidArgument);
}

const DNS = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;
const ALLOWED_KEYS: Record<LibraryEntryKind, string[]> = {
  [LibraryEntryKind.UNSPECIFIED]: [],
  [LibraryEntryKind.AGENT]: ["description", "templateRef", "modelConfigRef", "harnessRef", "systemPrompt", "tools", "egressPolicyRefs", "skills"],
  [LibraryEntryKind.SKILL]: ["description"],
  [LibraryEntryKind.MCP_SERVER]: ["description", "url", "protocol", "actorJwtAudiences", "egress", "tools"],
  [LibraryEntryKind.WORKFLOW]: ["description", "bot", "agent", "trigger", "steps", "verification", "writeBack", "heartbeat", "routing", "nodes", "edges"],
  [LibraryEntryKind.APP_VIEW]: ["title", "description", "dataSources", "requiredRoles", "renderer"],
  [LibraryEntryKind.BOT]: ["apiVersion", "kind", "metadata", "spec"],
};
const POLICY_CLASSES = ["ordinary", "library_publish", "new_spend", "data_deletion", "bot_change", "iam_change", "production_deploy", "workflow_change"];

const str = (v: JsonValue | undefined): string => (typeof v === "string" ? v : "");
const arr = (v: JsonValue | undefined): JsonValue[] => (Array.isArray(v) ? v : []);
const obj = (v: JsonValue | undefined): JsonObject => (v && typeof v === "object" && !Array.isArray(v) ? (v as JsonObject) : {});

/** A subset of library.ValidateManifest, with the same kind of messages. */
/** The server's PinnedSkill, in short: a published or deprecated version of a skill the crew may use, with its name and digest filled in. */
export function resolveSkillPin(world: World, crewId: string, pin: { entry: string; version: string; digest: string }): { entry: string; name: string; version: string; digest: string } {
  const e = libraryState(world).entries.get(pin.entry);
  const usable = e && e.kind === LibraryEntryKind.SKILL && (e.scope === LibraryScope.ORGANISATION || (e.scope === LibraryScope.CREW && e.scopeId === crewId));
  if (!e || !usable) throw new ConnectError(`skill ${pin.entry} not found`, Code.NotFound);
  const v = e.versions.find((x) => x.semver === pin.version);
  if (!v) throw new ConnectError(`skill ${e.name} has no version ${pin.version}`, Code.NotFound);
  if (v.status !== LibraryVersionStatus.PUBLISHED && v.status !== LibraryVersionStatus.DEPRECATED)
    throw new ConnectError(`skill ${e.name} ${v.semver} is not published`, Code.FailedPrecondition);
  if (pin.digest && pin.digest !== v.digest) throw new ConnectError(`skill ${e.name} ${v.semver} is not the version that was pinned`, Code.FailedPrecondition);
  return { entry: e.id, name: e.name, version: v.semver, digest: v.digest };
}

/** The server's SkillStatuses: whether each pin still resolves, and the newest published version when it is another. */
export function skillStatuses(world: World, crewId: string, pins: { entry: string; name: string; version: string; digest: string }[]) {
  return pins.map((p) => {
    try {
      const got = resolveSkillPin(world, crewId, p);
      const latest = libraryState(world).entries.get(p.entry)?.latestPublished?.semver ?? "";
      return { ...got, newerVersion: latest && latest !== p.version ? latest : "", problem: "" };
    } catch (err) {
      return { ...p, newerVersion: "", problem: err instanceof ConnectError ? err.rawMessage : String(err) };
    }
  });
}

export function validateManifest(kind: LibraryEntryKind, name: string, m: JsonObject, files: Record<string, string>): void {
  for (const key of Object.keys(m)) {
    if (!ALLOWED_KEYS[kind].includes(key)) throw invalid(`manifest: json: unknown field "${key}"`);
  }
  for (const p of Object.keys(files)) {
    if (!p || p.startsWith("/") || p.split("/").includes("..") || p.includes("\\")) throw invalid(`file path "${p}" must be relative and clean`);
  }
  switch (kind) {
    case LibraryEntryKind.AGENT: {
      if (!str(m.description).trim()) throw invalid("agent: description is required");
      if (!DNS.test(str(m.harnessRef))) throw invalid("agent: harnessRef must name a Harness");
      if (str(m.templateRef)) {
        if (str(m.systemPrompt) || arr(m.tools).length || str(m.modelConfigRef)) throw invalid("agent: give either templateRef or the template's fields (prompt, model, tools, skills), not both");
      } else {
        if (!str(m.systemPrompt).trim()) throw invalid("agent: systemPrompt is required without templateRef");
        if (!DNS.test(str(m.modelConfigRef))) throw invalid("agent: modelConfigRef must name a ModelConfig");
      }
      for (const t of arr(m.tools)) if (!DNS.test(str(obj(t).server))) throw invalid(`agent: tool binding server "${str(obj(t).server)}" must name a RemoteMCPServer`);
      return;
    }
    case LibraryEntryKind.SKILL: {
      const body = files["SKILL.md"];
      if (body === undefined) throw invalid("skill: SKILL.md is required");
      const fm = body.match(/^---\r?\n([\s\S]*?)\r?\n---\r?\n/);
      if (!fm) throw invalid("skill: SKILL.md must start with front matter (--- name, description ---)");
      const named = fm[1]!.match(/^name:\s*(.+)$/m)?.[1]?.trim();
      if (named !== name) throw invalid(`skill: SKILL.md names "${named ?? ""}" but the entry is "${name}"`);
      if (!fm[1]!.match(/^description:\s*\S/m)) throw invalid("skill: SKILL.md front matter needs a description");
      return;
    }
    case LibraryEntryKind.MCP_SERVER: {
      if (!str(m.description).trim()) throw invalid("mcp_server: description is required");
      if (!/^https?:\/\/[^/\s]+/.test(str(m.url))) throw invalid("mcp_server: url must be an http(s) URL");
      const tools = arr(m.tools);
      if (tools.length === 0) throw invalid("mcp_server: list the tools it exposes");
      for (const t of tools) {
        const tool = obj(t);
        if (!/^[A-Za-z0-9_.-]{1,128}$/.test(str(tool.name))) throw invalid(`mcp_server: bad tool name "${str(tool.name)}"`);
        if (!POLICY_CLASSES.includes(str(tool.policyClass))) throw invalid(`mcp_server: tool ${str(tool.name)}: unknown policy class "${str(tool.policyClass)}"`);
      }
      return;
    }
    case LibraryEntryKind.WORKFLOW: {
      if (!str(m.description).trim()) throw invalid("workflow: description is required");
      if (arr(m.nodes).length > 0 || arr(m.edges).length > 0) {
        // The graph form (P6.1): nodes and edges and nothing else.
        const problem = graphProblems(graphOf(m))[0];
        if (problem) throw invalid(`workflow: ${problem.message}`);
        return;
      }
      if (!DNS.test(str(m.bot))) throw invalid("workflow: bot must be a lowercase name");
      if (!str(m.agent).includes("/")) throw invalid("workflow: agent must be namespace/name");
      const source = str(obj(m.trigger).source);
      if (!["gitlab", "jira", "alert", "teams", "schedule", "manual"].includes(source)) throw invalid(`workflow: trigger source "${source}" is not gitlab, jira, alert, teams, schedule or manual`);
      if (arr(m.steps).length === 0) throw invalid("workflow: at least one step is required");
      const verification = str(obj(m.verification).kind);
      if (!["checks", "reviewer", "verifier", "none"].includes(verification)) throw invalid(`workflow: verification kind "${verification}" is not checks, reviewer, verifier or none`);
      const target = str(obj(m.writeBack).target);
      if (!["merge_request_note", "jira_comment", "teams_reply", "none"].includes(target)) throw invalid(`workflow: write-back target "${target}" is not merge_request_note, jira_comment, teams_reply or none`);
      return;
    }
    case LibraryEntryKind.APP_VIEW: {
      if (!str(m.title).trim()) throw invalid("app_view: title is required");
      const kindOf = str(obj(m.renderer).kind);
      if (kindOf !== "declarative" && kindOf !== "micro_frontend") throw invalid("app_view: renderer kind is declarative or micro_frontend");
      for (const d of arr(m.dataSources)) {
        const ds = obj(d);
        if (str(ds.kind) === "workbench_api" && !/^workbench\.v1\.[A-Z][A-Za-z]+Service\/(Get|List)[A-Za-z]*$/.test(str(ds.method)))
          throw invalid(`app_view: data source ${str(ds.name)}: only Workbench read methods (Get…, List…) may be called`);
      }
      return;
    }
  }
}

/**
 * CheckLibraryWorkflow's answer for a manifest in a crew. WorkflowService's
 * mock (mock/workflows.ts) publishes through the same check.
 */
export function checkWorkflowManifest(world: World, crewId: string, m: JsonObject) {
  if (!crewId) throw invalid("name the crew the workflow is for");
  if (!isPlatform(world) && !myCrewIds(world).includes(crewId)) throw new ConnectError("crew not found", Code.NotFound);
  const linear = arr(m.nodes).length === 0 && arr(m.edges).length === 0;
  const graph = linear ? linearChain(m) : graphOf(m);
  const issues: GraphIssue[] = [];
  if (!str(m.description).trim()) issues.push({ severity: "error", code: "bad_node", message: "say what the workflow does: description is required" });
  if (!linear) issues.push(...graphProblems(graph), ...crewProblems(world, crewId, graph));
  const steps = linear ? [] : estimateSteps(world, crewId, graph);
  for (const st of steps) {
    if (st.runs === 0) {
      const n = graph.nodes.find((x) => x.id === st.nodeId)!;
      issues.push({ severity: "warning", code: "no_history", nodeId: n.id, message: `${nodeName(n)}: ${st.bot} has finished no runs in the last 30 days, so the estimate leaves this step out` });
    }
  }
  const known = steps.filter((st) => st.runs > 0);
  return {
    valid: !issues.some((i) => i.severity === "error"),
    linear,
    issues: issues.map((i) => ({
      severity: i.severity === "error" ? WorkflowIssueSeverity.ERROR : WorkflowIssueSeverity.WARNING,
      code: i.code,
      nodeId: i.nodeId ?? "",
      edgeFrom: i.from ?? "",
      edgeTo: i.to ?? "",
      message: i.message,
    })),
    estimate: {
      typicalMicros: BigInt(known.reduce((sum, st) => sum + st.averageMicros, 0)),
      maxMicros: BigInt(known.reduce((sum, st) => sum + st.averageMicros * st.attempts, 0)),
      complete: known.length === steps.length,
      steps: steps.map((st) => ({ ...st, averageMicros: BigInt(st.averageMicros) })),
    },
    graph: JSON.parse(JSON.stringify(graph)) as JsonObject,
  };
}

export function serveLibrary(router: ConnectRouter, world: World): void {
  const state = () => libraryState(world);
  seedLibraryApprovals(world);
  const touch = (e: LibraryEntry) => {
    e.updatedAt = now();
    e.latestPublished = e.versions.find((v) => v.status === LibraryVersionStatus.PUBLISHED);
  };
  router.service(LibraryService, {
    async createLibraryEntry(request) {
      const name = request.name.trim();
      if (!DNS.test(name)) throw invalid("name must be lowercase letters, digits and hyphens");
      if (!request.kind) throw invalid("choose a kind");
      let scopeId = request.scopeId;
      if (request.scope === LibraryScope.PERSONAL) scopeId = world.me.id;
      else if (request.scope === LibraryScope.ORGANISATION) scopeId = "";
      else if (request.scope === LibraryScope.CREW) {
        if (!crewState(world).crews.has(scopeId)) throw invalid("choose a crew");
        if (!isPlatform(world) && !myCrewIds(world).includes(scopeId)) throw new ConnectError("Only the crew's members can add to its library.", Code.PermissionDenied);
      } else throw invalid("choose a scope");
      if ([...state().entries.values()].some((e) => e.kind === request.kind && e.name === name && e.scope === request.scope && e.scopeId === scopeId)) {
        throw new ConnectError("An entry with that name already exists here.", Code.AlreadyExists);
      }
      const entry = create(LibraryEntrySchema, {
        id: `lib_${Math.random().toString(36).slice(2, 9)}`,
        kind: request.kind,
        name,
        description: request.description.trim(),
        scope: request.scope,
        scopeId,
        owner: world.me,
        author: world.me,
        createdAt: now(),
        updatedAt: now(),
      });
      state().entries.set(entry.id, entry);
      world.recordAudit("library.entry_created", `Created Library entry ${name}`);
      return { entry: create(LibraryEntrySchema, { ...entry, versions: [], callerMayEdit: true, scopeMayChange: true }) };
    },
    async getLibraryEntry(request) {
      const entry = state().entries.get(request.id);
      if (!entry || !mayView(world, entry)) throw new ConnectError("entry not found", Code.NotFound);
      return { entry: detail(world, entry) };
    },
    async changeLibraryEntryScope(request) {
      const entry = state().entries.get(request.id);
      if (!entry || !mayView(world, entry)) throw new ConnectError("entry not found", Code.NotFound);
      if (!mayEdit(world, entry)) throw new ConnectError("only the entry's owner can change who may use it", Code.PermissionDenied);
      if (!scopeMayChange(entry)) throw new ConnectError("a version has been sent for review; to share it differently, add a new entry", Code.FailedPrecondition);
      let scopeId = request.scopeId;
      if (request.scope === LibraryScope.PERSONAL) scopeId = entry.owner?.id ?? world.me.id;
      else if (request.scope === LibraryScope.ORGANISATION) scopeId = "";
      else if (request.scope === LibraryScope.CREW) {
        if (!crewState(world).crews.has(scopeId)) throw invalid("name the crew");
        if (!isPlatform(world) && !myCrewIds(world).includes(scopeId)) throw new ConnectError("only the crew's members can add to its library", Code.PermissionDenied);
      } else throw invalid("scope must be personal, crew or organisation");
      if ([...state().entries.values()].some((e) => e !== entry && e.kind === entry.kind && e.name === entry.name && e.scope === request.scope && e.scopeId === scopeId)) {
        throw new ConnectError("An entry with that name already exists there.", Code.AlreadyExists);
      }
      entry.scope = request.scope;
      entry.scopeId = scopeId;
      entry.updatedAt = now();
      world.recordAudit("library.entry_scope_changed", `Changed who may use ${entry.name}`);
      return { entry: detail(world, entry) };
    },
    async recordLibraryToolChecks(request) {
      const { entry, version } = findVersion(world, request.versionId);
      if (!mayEdit(world, entry) && version.author?.id !== world.me.id) throw new ConnectError("only the entry's owner can record tool checks", Code.PermissionDenied);
      if (entry.kind !== LibraryEntryKind.MCP_SERVER) throw invalid("only an MCP server has tools to check");
      if (request.checks.length === 0) throw invalid("send at least one check");
      const listed = new Set(arr(version.manifest?.tools).map((t) => str(obj(t).name)));
      for (const c of request.checks) {
        if (!listed.has(c.tool)) throw invalid(`${entry.name} ${version.semver} has no tool called "${c.tool}"`);
        if (!c.outcome) throw invalid(`tool ${c.tool}: outcome must be passed, failed or secret_rejected`);
        if (c.summary.length > 300 || /[\r\n]/.test(c.summary)) throw invalid("a check's summary is one line of at most 300 characters");
      }
      const named = new Set(request.checks.map((c) => c.tool));
      version.toolChecks = [
        ...version.toolChecks.filter((c) => !named.has(c.tool)),
        ...request.checks.map((c) => create(LibraryToolCheckSchema, { tool: c.tool, outcome: c.outcome, summary: c.summary.trim(), latencyMs: c.latencyMs, checkedBy: world.me, checkedAt: now() })),
      ].sort((a, b) => a.tool.localeCompare(b.tool));
      world.recordAudit("library.tools_checked", `Tested ${request.checks.length} tool(s) of ${entry.name} ${version.semver}`);
      return { checks: version.toolChecks };
    },
    async checkLibraryWorkflow(request) {
      return checkWorkflowManifest(world, request.crewId, request.manifest ?? {});
    },
    async listLibraryEntries(request) {
      const q = request.query.trim().toLowerCase();
      const entries = [...state().entries.values()]
        .filter((e) => mayView(world, e))
        .filter((e) => !request.kind || e.kind === request.kind)
        .filter((e) => !request.scope || e.scope === request.scope)
        .filter((e) => !request.scopeId || e.scopeId === request.scopeId)
        .filter((e) => !request.publishedOnly || !!e.latestPublished)
        .filter((e) => !q || e.name.includes(q) || e.description.toLowerCase().includes(q))
        .sort((a, b) => Number(b.updatedAt?.seconds ?? 0n) - Number(a.updatedAt?.seconds ?? 0n))
        .map((e) => create(LibraryEntrySchema, { ...e, versions: [], callerMayEdit: mayEdit(world, e) }));
      return { entries };
    },
    async createLibraryVersion(request) {
      const entry = state().entries.get(request.entryId);
      if (!entry || !mayView(world, entry)) throw new ConnectError("entry not found", Code.NotFound);
      if (entry.owner?.id !== world.me.id && !isPlatform(world)) throw new ConnectError("Only the entry's owner can add versions.", Code.PermissionDenied);
      const semver = request.semver.trim();
      if (!SEMVER.test(semver)) throw invalid(`version "${semver}" is not semantic (e.g. 1.2.0)`);
      if (entry.versions.some((v) => v.semver === semver)) throw new ConnectError(`Version ${semver} already exists; versions never change.`, Code.AlreadyExists);
      validateManifest(entry.kind, entry.name, request.manifest ?? {}, request.files);
      const version = create(LibraryVersionSchema, {
        id: `${entry.id}_v${entry.versions.length + 1}`,
        entryId: entry.id,
        semver,
        manifest: request.manifest ?? {},
        files: request.files,
        status: LibraryVersionStatus.DRAFT,
        author: world.me,
        createdAt: now(),
      });
      entry.versions.unshift(version);
      touch(entry);
      world.recordAudit("library.version_created", `Drafted ${entry.name} ${semver}`);
      return { version };
    },
    async submitLibraryVersion(request) {
      const { entry, version } = findVersion(world, request.versionId);
      if (entry.owner?.id !== world.me.id && version.author?.id !== world.me.id) throw new ConnectError("Only the entry's owner or the version's author can submit it.", Code.PermissionDenied);
      if (!canTransition(version.status, LibraryVersionStatus.IN_REVIEW)) throw new ConnectError("Only a draft can be submitted for review.", Code.FailedPrecondition);
      pin(entry, version);
      const id = `apr_lib_${Math.random().toString(36).slice(2, 8)}`;
      const scope = entry.scope === LibraryScope.ORGANISATION ? "organisation" : entry.scope === LibraryScope.CREW ? "crew" : "personal";
      const kind = { 1: "agent", 2: "skill", 3: "mcp_server", 4: "workflow", 5: "app_view", 6: "bot" }[entry.kind as 1 | 2 | 3 | 4 | 5 | 6] ?? "entry";
      const approval = makeApproval({
        id,
        agent: "library",
        requester: world.me,
        kind: ActionKind.LIBRARY_PUBLISH,
        hint: request.note.trim() || `Publish ${kind} ${entry.name} ${version.semver} to ${scope} scope`,
        calls: [
          {
            $typeName: "workbench.v1.ToolCall",
            id: "publish",
            callId: "publish",
            name: "library_publish",
            args: { versionId: version.id, entryId: entry.id, kind, name: entry.name, scope, scopeId: entry.scopeId, semver: version.semver, ociRef: version.ociRef, note: request.note },
            kind: ActionKind.LIBRARY_PUBLISH,
          },
        ],
        approverGroups: ["platform-approvers"],
        requesterMayDecide: false,
        callerMayDecide: false,
      });
      world.approvals.set(id, approval);
      version.status = LibraryVersionStatus.IN_REVIEW;
      version.approvalId = id;
      version.submittedBy = world.me;
      version.submittedAt = now();
      version.reviewNote = "";
      touch(entry);
      world.recordAudit("library.version_submitted", `Submitted ${entry.name} ${version.semver} for review`, { approvalId: id });
      return { version, approval };
    },
    async deprecateLibraryVersion(request) {
      const { entry, version } = findVersion(world, request.versionId);
      if (entry.owner?.id !== world.me.id && !isPlatform(world)) throw new ConnectError("Only the entry's owner or a platform engineer can do that.", Code.PermissionDenied);
      if (!canTransition(version.status, LibraryVersionStatus.DEPRECATED)) throw new ConnectError("Only a published version can be deprecated.", Code.FailedPrecondition);
      version.status = LibraryVersionStatus.DEPRECATED;
      version.deprecatedAt = now();
      version.reviewNote = request.note.trim();
      touch(entry);
      world.recordAudit("library.version_deprecated", `Deprecated ${entry.name} ${version.semver}`);
      return { version };
    },
    async retireLibraryVersion(request) {
      const { entry, version } = findVersion(world, request.versionId);
      if (entry.owner?.id !== world.me.id && !isPlatform(world)) throw new ConnectError("Only the entry's owner or a platform engineer can do that.", Code.PermissionDenied);
      if (!canTransition(version.status, LibraryVersionStatus.RETIRED)) throw new ConnectError("A version in review can't be retired; wait for the review.", Code.FailedPrecondition);
      version.status = LibraryVersionStatus.RETIRED;
      version.retiredAt = now();
      version.reviewNote = request.note.trim();
      touch(entry);
      world.recordAudit("library.version_retired", `Retired ${entry.name} ${version.semver}`);
      return { version };
    },
    async installLibraryVersion(request) {
      const { entry, version } = findVersion(world, request.versionId);
      if (version.status !== LibraryVersionStatus.PUBLISHED) throw new ConnectError("Only a published version can be installed.", Code.FailedPrecondition);
      const crew = crewState(world).crews.get(request.crewId);
      if (!crew) throw invalid("choose a crew");
      if (!isPlatform(world) && !myCrewIds(world).includes(crew.id)) throw new ConnectError("Only the crew's members can install into it.", Code.PermissionDenied);
      if (entry.scope === LibraryScope.CREW && entry.scopeId !== crew.id) throw new ConnectError("This entry belongs to another crew; publish it to the organisation to share it.", Code.PermissionDenied);
      if (entry.kind === LibraryEntryKind.SKILL && !request.target.trim()) throw invalid("name the agent template that gains the skill");
      state().mrCounter += 1;
      const install = create(LibraryInstallSchema, {
        id: `ins_${Math.random().toString(36).slice(2, 8)}`,
        versionId: version.id,
        entryId: entry.id,
        crewId: crew.id,
        namespace: crew.namespace,
        target: request.target.trim(),
        requestedBy: world.me,
        branch: `library/${crew.slug}/${entry.name}-${version.semver}`,
        mergeRequestUrl: `https://gitlab.example.com/acme/crews-gitops/-/merge_requests/${state().mrCounter}`,
        status: LibraryInstallStatus.OPENED,
        createdAt: now(),
      });
      state().installs.unshift(install);
      world.recordAudit("library.install_requested", `Asked to install ${entry.name} ${version.semver} into ${crew.name}`);
      return { install };
    },
    async listLibraryInstalls(request) {
      const mine = myCrewIds(world);
      const installs = state().installs.filter(
        (i) => (!request.crewId || i.crewId === request.crewId) && (!request.entryId || i.entryId === request.entryId) && (isPlatform(world) || mine.includes(i.crewId)),
      );
      return { installs };
    },
  });
}
