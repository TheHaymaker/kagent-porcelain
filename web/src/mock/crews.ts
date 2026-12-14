/**
 * Crews in mock mode (requirement 24): three crews the signed-in person sees
 * differently (maintainer of Finance Systems, member of Data Platform, outside
 * Payments, whose work the ledger and work items show), with
 * members by group and by person, tool grants, budgets, a policy ceiling and
 * shared conversations. The rules follow server/internal/crew: platform
 * engineers create, provision, grant and budget; maintainers manage members
 * and the ceiling; a ceiling may only narrow the organisation's policy.
 */
import { clone, create } from "@bufbuild/protobuf";
import { timestampFromDate, type Timestamp } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { ActionKind } from "@/gen/workbench/v1/approvals_pb";
import type { Person } from "@/gen/workbench/v1/common_pb";
import {
  CrewMemberKind,
  CrewMemberSchema,
  CrewProvisionState,
  CrewRole,
  CrewSchema,
  CrewService,
  CrewSessionSchema,
  CrewTemplateSchema,
  CrewToolGrantSchema,
  PolicyCeilingSchema,
  type Crew,
  type CrewMember,
  type CrewSession,
  type CrewToolGrant,
  type PolicyCeiling,
} from "@/gen/workbench/v1/crews_pb";
import { Role as WbRole } from "@/gen/workbench/v1/identity_pb";
import { DANA, ME, now, SAM, seedTurn, type World } from "./world";

const ago = (minutes: number): Timestamp => timestampFromDate(new Date(Date.now() - minutes * 60_000));
const person = (id: string, displayName: string, email: string): Person => ({ $typeName: "workbench.v1.Person", id, displayName, email });
export const PRIYA = person("u-priya", "Priya Shah", "priya.shah@example.com");
export const LEO = person("u-leo", "Leo Brandt", "leo.brandt@example.com");
const PEOPLE = new Map([ME, SAM, DANA, PRIYA, LEO].map((p) => [p.id, p]));

/** The organisation's approval policy, as ApprovalService.GetPolicy serves it in mock mode. */
export const ORG_POLICY: Partial<Record<ActionKind, { approverGroups: string[]; requesterMayDecide: boolean }>> = {
  [ActionKind.PRODUCTION_DEPLOY]: { approverGroups: ["platform-approvers"], requesterMayDecide: false },
  [ActionKind.IAM_CHANGE]: { approverGroups: ["security"], requesterMayDecide: false },
  [ActionKind.DATA_DELETION]: { approverGroups: ["data-owners"], requesterMayDecide: false },
  [ActionKind.NEW_SPEND]: { approverGroups: ["finance-leads"], requesterMayDecide: false },
};

export interface CrewState {
  crews: Map<string, Crew>;
  members: Map<string, CrewMember[]>;
  grants: Map<string, CrewToolGrant[]>;
  ceilings: Map<string, PolicyCeiling>;
  sessions: Map<string, CrewSession[]>;
}

/** The crew templates (agents/crews/defaults.yaml, P1.25). */
export const CREW_TEMPLATES = [
  {
    name: "team",
    title: "Team crew",
    description:
      "A team's own crew. Triage sorts the team's issues; the Implementer drafts fixes; the MR reviewer and CI watcher look after its merge requests; the Docs writer suggests docs.",
    bots: ["triage", "implementer", "mr-reviewer", "ci-watcher", "docs-writer"],
    ifAlertSource: [] as string[],
    defaultBot: "",
  },
  {
    name: "factory",
    title: "Software factory",
    description:
      "Issues to merge requests. Triage takes the linked project's issues and hands them on; the Implementer drafts the change; the MR reviewer and CI watcher look after the merge request; the Docs writer suggests docs; the Dependency maintainer drafts dependency updates on the linked project.",
    bots: ["triage", "implementer", "docs-writer", "mr-reviewer", "ci-watcher", "dependency-maintainer"],
    ifAlertSource: ["oncall-investigator"],
    defaultBot: "triage",
  },
  {
    name: "maker",
    title: "Maker workspace",
    description:
      "A maker's own workspace. The Concierge turns what you want into a goal you start; the Analyst answers questions from data with read-only queries.",
    bots: ["concierge", "analyst"],
    ifAlertSource: [] as string[],
    defaultBot: "",
  },
];

/** The bots each mock crew was given from a template (ApplyCrewTemplate). */
const templateBots = new WeakMap<World, Map<string, Set<string>>>();

const states = new WeakMap<World, CrewState>();

/** The crews part of the fixture world, seeded on first use. */
export function crewState(world: World): CrewState {
  let state = states.get(world);
  if (!state) {
    state = { crews: new Map(), members: new Map(), grants: new Map(), ceilings: new Map(), sessions: new Map() };
    states.set(world, state);
    seed(world, state);
  }
  return state;
}

export function isPlatform(world: World): boolean {
  return world.roles.includes(WbRole.PLATFORM_ENGINEER);
}

/** The signed-in person's role in a crew: maintainer wins over member. */
export function roleIn(world: World, crewId: string): CrewRole {
  const members = crewState(world).members.get(crewId) ?? [];
  let role = CrewRole.UNSPECIFIED;
  for (const m of members) {
    const mine = (m.kind === CrewMemberKind.PERSON && m.subject === world.me.id) || (m.kind === CrewMemberKind.GROUP && world.groups.includes(m.subject));
    if (mine && m.role > role) role = m.role;
  }
  return role;
}

/** Crew ids the signed-in person belongs to. */
export function myCrewIds(world: World): string[] {
  return [...crewState(world).crews.values()].filter((c) => !c.archived && roleIn(world, c.id) !== CrewRole.UNSPECIFIED).map((c) => c.id);
}

function denied(message: string): ConnectError {
  return new ConnectError(message, Code.PermissionDenied);
}

function invalid(message: string): ConnectError {
  return new ConnectError(message, Code.InvalidArgument);
}

function member(kind: CrewMemberKind, subject: string, role: CrewRole, addedBy: Person, minutesAgo: number): CrewMember {
  return create(CrewMemberSchema, { kind, subject, role, person: kind === CrewMemberKind.PERSON ? PEOPLE.get(subject) : undefined, addedBy, addedAt: ago(minutesAgo) });
}

function makeCrew(init: { id: string; slug: string; name: string; description: string; budget: bigint; spent: bigint; state?: CrewProvisionState; createdBy?: Person; minutesAgo: number }): Crew {
  return create(CrewSchema, {
    id: init.id,
    slug: init.slug,
    name: init.name,
    description: init.description,
    namespace: `crew-${init.slug}`,
    gcpServiceAccount: init.state === CrewProvisionState.PENDING ? "" : `crew-${init.slug}@acme-platform.iam.gserviceaccount.com`,
    litellmKeyRef: init.state === CrewProvisionState.PENDING ? "" : `crew-${init.slug}/litellm-key`,
    createdBy: init.createdBy ?? LEO,
    createdAt: ago(init.minutesAgo),
    updatedAt: ago(60 * 3),
    provisionState: init.state ?? CrewProvisionState.READY,
    monthlyBudgetCents: init.budget,
    spentCentsMtd: init.spent,
  });
}

function seed(world: World, state: CrewState): void {
  const day = 60 * 24;
  const fin = makeCrew({
    id: "crew_finance",
    slug: "finance-systems",
    name: "Finance Systems",
    description: "Billing exports, the small apps finance runs (reminders, polls) and the month-end reconciliation jobs.",
    budget: 150_000n,
    spent: 61_240n,
    minutesAgo: day * 40,
  });
  const pay = makeCrew({
    id: "crew_payments",
    slug: "payments",
    name: "Payments",
    description: "Card and bank-transfer integrations; on call for payment alerts.",
    budget: 300_000n,
    spent: 271_500n,
    minutesAgo: day * 75,
  });
  const data = makeCrew({
    id: "crew_data",
    slug: "data-platform",
    name: "Data Platform",
    description: "BigQuery datasets, pipelines and the shared dashboards.",
    budget: 0n,
    spent: 0n,
    state: CrewProvisionState.PENDING,
    minutesAgo: 90,
  });
  for (const c of [fin, pay, data]) state.crews.set(c.id, c);

  state.members.set(fin.id, [
    member(CrewMemberKind.PERSON, ME.id, CrewRole.MAINTAINER, LEO, day * 40),
    member(CrewMemberKind.GROUP, "finance-engineering", CrewRole.MEMBER, LEO, day * 40),
    member(CrewMemberKind.PERSON, SAM.id, CrewRole.MEMBER, ME, day * 12),
    member(CrewMemberKind.PERSON, PRIYA.id, CrewRole.MAINTAINER, LEO, day * 40),
  ]);
  state.members.set(pay.id, [
    member(CrewMemberKind.PERSON, DANA.id, CrewRole.MAINTAINER, LEO, day * 75),
    member(CrewMemberKind.PERSON, SAM.id, CrewRole.MAINTAINER, LEO, day * 75),
    member(CrewMemberKind.GROUP, "payments-oncall", CrewRole.MEMBER, LEO, day * 75),
  ]);
  state.members.set(data.id, [
    member(CrewMemberKind.PERSON, LEO.id, CrewRole.MAINTAINER, LEO, 90),
    member(CrewMemberKind.GROUP, "data-engineering", CrewRole.MEMBER, LEO, 90),
    member(CrewMemberKind.GROUP, "finance-team", CrewRole.MEMBER, LEO, 80),
  ]);

  const grant = (server: string, tool = "*"): CrewToolGrant => ({ $typeName: "workbench.v1.CrewToolGrant", server, tool });
  state.grants.set(fin.id, [grant("gitlab-mcp"), grant("build-mcp"), grant("jira-mcp", "jira_get_issue"), grant("jira-mcp", "jira_add_comment"), grant("bigquery-mcp", "bigquery_query")]);
  state.grants.set(pay.id, [grant("gitlab-mcp"), grant("build-mcp"), grant("cloudrun-mcp", "cloudrun_read_logs")]);
  state.grants.set(data.id, []);

  state.ceilings.set(
    fin.id,
    create(PolicyCeilingSchema, {
      deniedTools: ["cloudrun_delete_*", "gitlab_delete_*"],
      extraRules: [{ kind: ActionKind.NEW_SPEND, tools: ["bigquery_create_*"] }],
      overrides: [{ kind: ActionKind.DATA_DELETION, requesterMayDecide: false, approverGroups: ["data-owners"] }],
      askEveryCall: false,
      updatedBy: PRIYA,
      updatedAt: ago(day * 6),
    }),
  );
  state.ceilings.set(pay.id, create(PolicyCeilingSchema, { askEveryCall: true, updatedBy: DANA, updatedAt: ago(day * 30) }));
  state.ceilings.set(data.id, create(PolicyCeilingSchema, {}));

  // Conversations shared with Finance Systems: one of the signed-in person's
  // own, and a teammate's they can open and steer.
  const invoice = [...world.sessions.values()].find((s) => s.name === "Invoice reminder emails");
  const recon = world.addSession("Nightly ledger reconciliation fails on FX rows", 60 * 20, SAM.id);
  seedTurn(
    world,
    recon.id,
    "The nightly reconciliation job has failed three nights running on rows with a currency conversion. Can you find out why?",
    "The job compares amounts after rounding, but the FX rows are rounded **before** conversion in the billing export and **after** it in the ledger. I've opened a merge request that rounds both sides the same way (to 2 decimal places, half-even) and added a test with last Tuesday's failing rows.",
  );
  const shared = (session: string, creator: Person, addedBy: Person, minutesAgo: number, token = ""): CrewSession =>
    create(CrewSessionSchema, { sessionId: session, crewId: fin.id, agent: "workbench/builder", creator, addedBy, addedAt: ago(minutesAgo), shareToken: token });
  state.sessions.set(fin.id, [shared(recon.id, SAM, SAM, 60 * 19, "mock-share-recon"), ...(invoice ? [shared(invoice.id, ME, ME, 60 * 4)] : [])]);
  state.sessions.set(pay.id, []);
  state.sessions.set(data.id, []);
}

/** A copy of the crew with the caller's role filled in. */
function view(world: World, crew: Crew): Crew {
  return create(CrewSchema, { ...crew, callerRole: roleIn(world, crew.id) });
}

function load(world: World, id: string): Crew {
  const crew = crewState(world).crews.get(id);
  if (!crew || (!isPlatform(world) && roleIn(world, id) === CrewRole.UNSPECIFIED)) throw new ConnectError("crew not found", Code.NotFound);
  return crew;
}

function mayManage(world: World, id: string): void {
  if (!isPlatform(world) && roleIn(world, id) !== CrewRole.MAINTAINER) throw denied("Only the crew's maintainers manage it.");
}

function platformOnly(world: World, what: string): void {
  if (!isPlatform(world)) throw denied(`Only platform engineers ${what}.`);
}

/** Refuses a ceiling that would widen the organisation's policy, as crew/ceiling.go does. */
export function checkCeiling(ceiling: PolicyCeiling): void {
  for (const rule of ceiling.extraRules) {
    if (rule.kind === ActionKind.ORDINARY || rule.kind === ActionKind.UNSPECIFIED) throw invalid("That kind is not an always-ask kind.");
    if (rule.tools.length === 0) throw invalid("A rule names no tools.");
  }
  const seen = new Set<ActionKind>();
  for (const o of ceiling.overrides) {
    if (seen.has(o.kind)) throw invalid("A kind is overridden twice.");
    seen.add(o.kind);
    const org = ORG_POLICY[o.kind];
    if (!org) throw invalid("The organisation's policy has no such kind.");
    if (o.requesterMayDecide === true && !org.requesterMayDecide)
      throw invalid("A crew's policy may only narrow the organisation's: the organisation bars requesters from deciding this kind.");
    for (const g of o.approverGroups) {
      if (!org.approverGroups.includes(g)) throw invalid(`A crew's policy may only narrow the organisation's: “${g}” is not an approver group for this kind.`);
    }
  }
}

export function serveCrews(router: ConnectRouter, world: World): void {
  const state = () => crewState(world);
  // The work ledger, bots and work items (mock/ops.ts) read the same crews.
  world.ops.crewSource = () => [...state().crews.values()].map((c) => view(world, c));
  world.ops.crewGrants = (crewId) => state().grants.get(crewId) ?? [];
  world.ops.crewCeiling = (crewId) => state().ceilings.get(crewId)?.maxAutonomy ?? "";
  router.service(CrewService, {
    async createCrew(request) {
      platformOnly(world, "create crews");
      const slug = request.slug.trim();
      if (!/^[a-z0-9]([a-z0-9-]{0,40}[a-z0-9])?$/.test(slug)) throw invalid("The short name must be lowercase letters, digits and hyphens.");
      if ([...state().crews.values()].some((c) => c.slug === slug)) throw new ConnectError("A crew with that short name already exists.", Code.AlreadyExists);
      if (!request.name.trim()) throw invalid("A crew needs a name.");
      if (request.template && !CREW_TEMPLATES.some((t) => t.name === request.template)) throw invalid(`There is no crew template called "${request.template}".`);
      const id = `crew_${slug.replace(/-/g, "_")}`;
      const crew = makeCrew({ id, slug, name: request.name.trim(), description: request.description.trim(), budget: 0n, spent: 0n, createdBy: world.me, minutesAgo: 0 });
      state().crews.set(id, crew);
      state().members.set(id, [
        member(CrewMemberKind.PERSON, world.me.id, CrewRole.MAINTAINER, world.me, 0),
        ...request.members.filter((m) => m.subject !== world.me.id).map((m) => member(m.kind, m.subject, m.role || CrewRole.MEMBER, world.me, 0)),
      ]);
      state().grants.set(id, []);
      state().ceilings.set(id, create(PolicyCeilingSchema, {}));
      state().sessions.set(id, []);
      world.recordAudit("crew.created", `Created crew ${crew.name}`);
      if (!request.template) return { crew: view(world, crew), bots: [], skipped: [] };
      const template = CREW_TEMPLATES.find((t) => t.name === request.template);
      if (!template) throw invalid(`There is no crew template called "${request.template}".`);
      return { crew: view(world, crew), bots: template.bots, skipped: [] };
    },
    async applyCrewTemplate(request) {
      platformOnly(world, "apply crew templates");
      const crew = load(world, request.crewId);
      if (crew.archived) throw new ConnectError("The crew is archived.", Code.FailedPrecondition);
      const template = CREW_TEMPLATES.find((t) => t.name === request.template);
      if (!template) throw invalid(`There is no crew template called "${request.template}".`);
      let byCrew = templateBots.get(world);
      if (!byCrew) templateBots.set(world, (byCrew = new Map()));
      const has = byCrew.get(crew.id) ?? new Set<string>();
      byCrew.set(crew.id, has);
      const bots = template.bots.filter((b) => !has.has(b));
      bots.forEach((b) => has.add(b));
      if (bots.length) world.recordAudit("crew.template_applied", `Applied the ${template.title} template to crew ${crew.slug}`);
      return { crew: view(world, crew), bots, integrations: [], skipped: [] };
    },
    async listCrewTemplates() {
      return { templates: CREW_TEMPLATES.map((t) => create(CrewTemplateSchema, t)) };
    },
    async duplicateCrew(request) {
      platformOnly(world, "duplicate crews");
      const src = load(world, request.id);
      const slug = request.slug.trim();
      if (!/^[a-z0-9]([a-z0-9-]{0,40}[a-z0-9])?$/.test(slug)) throw invalid("The short name must be lowercase letters, digits and hyphens.");
      if ([...state().crews.values()].some((c) => c.slug === slug)) throw new ConnectError("A crew with that short name already exists.", Code.AlreadyExists);
      if (!request.name.trim()) throw invalid("A crew needs a name.");
      const id = `crew_${slug.replace(/-/g, "_")}`;
      const crew = makeCrew({ id, slug, name: request.name.trim(), description: src.description, budget: src.monthlyBudgetCents, spent: 0n, createdBy: world.me, minutesAgo: 0 });
      state().crews.set(id, crew);
      const copied = request.includeMembers ? (state().members.get(src.id) ?? []).filter((m) => m.subject !== world.me.id) : [];
      state().members.set(id, [member(CrewMemberKind.PERSON, world.me.id, CrewRole.MAINTAINER, world.me, 0), ...copied.map((m) => member(m.kind, m.subject, m.role, world.me, 0))]);
      state().grants.set(id, (state().grants.get(src.id) ?? []).map((g) => clone(CrewToolGrantSchema, g)));
      state().ceilings.set(id, clone(PolicyCeilingSchema, state().ceilings.get(src.id) ?? create(PolicyCeilingSchema, {})));
      state().sessions.set(id, []);
      world.recordAudit("crew.duplicated", `Duplicated crew ${src.slug} as ${slug}`);
      return {
        crew: view(world, crew),
        bots: [],
        integrations: [],
        notCopied: [],
        steps: ["Created namespace " + crew.namespace, "Issued the crew's model gateway key"],
      };
    },
    async getCrew(request) {
      const crew = load(world, request.id);
      return { crew: view(world, crew), members: state().members.get(crew.id) ?? [], grants: state().grants.get(crew.id) ?? [] };
    },
    async listCrews(request) {
      const crews = [...state().crews.values()]
        .filter((c) => request.includeArchived || !c.archived)
        .filter((c) => (request.mine || !isPlatform(world) ? roleIn(world, c.id) !== CrewRole.UNSPECIFIED : true))
        .sort((a, b) => a.name.localeCompare(b.name))
        .map((c) => view(world, c));
      return { crews };
    },
    async updateCrew(request) {
      const crew = load(world, request.id);
      mayManage(world, crew.id);
      if (request.name.trim()) crew.name = request.name.trim();
      crew.description = request.description.trim();
      crew.updatedAt = now();
      return { crew: view(world, crew) };
    },
    async archiveCrew(request) {
      platformOnly(world, "archive crews");
      const crew = load(world, request.id);
      crew.archived = true;
      world.recordAudit("crew.archived", `Archived crew ${crew.name}`);
      return { crew: view(world, crew) };
    },
    async provisionCrew(request) {
      platformOnly(world, "provision crews");
      const crew = load(world, request.id);
      crew.provisionState = CrewProvisionState.READY;
      crew.provisionError = "";
      crew.gcpServiceAccount = `crew-${crew.slug}@acme-platform.iam.gserviceaccount.com`;
      crew.litellmKeyRef = `crew-${crew.slug}/litellm-key`;
      world.recordAudit("crew.provisioned", `Provisioned crew ${crew.name}`);
      return {
        crew: view(world, crew),
        steps: [
          `Namespace ${crew.namespace} exists`,
          `Service account ${crew.gcpServiceAccount} bound through Workload Identity`,
          `Model gateway key stored in ${crew.litellmKeyRef}`,
        ],
      };
    },
    async addCrewMember(request) {
      const crew = load(world, request.crewId);
      mayManage(world, crew.id);
      const m = request.member;
      if (!m || !m.subject.trim()) throw invalid("Name a group or a person.");
      if (m.role !== CrewRole.MEMBER && m.role !== CrewRole.MAINTAINER) throw invalid("A member's role is member or maintainer.");
      const list = state().members.get(crew.id) ?? [];
      const subject = m.subject.trim();
      const existing = list.find((x) => x.kind === m.kind && x.subject === subject);
      if (existing) existing.role = m.role;
      else list.push(member(m.kind, subject, m.role, world.me, 0));
      state().members.set(crew.id, list);
      world.recordAudit("crew.member_added", `Added ${subject} to ${crew.name}`);
      return { members: list };
    },
    async removeCrewMember(request) {
      const crew = load(world, request.crewId);
      mayManage(world, crew.id);
      const list = state().members.get(crew.id) ?? [];
      const target = list.find((x) => x.kind === request.kind && x.subject === request.subject);
      if (!target) throw new ConnectError("member not found", Code.NotFound);
      if (target.role === CrewRole.MAINTAINER && list.filter((x) => x.role === CrewRole.MAINTAINER).length === 1) {
        throw invalid("A crew needs at least one maintainer; add another first.");
      }
      const next = list.filter((x) => x !== target);
      state().members.set(crew.id, next);
      world.recordAudit("crew.member_removed", `Removed ${request.subject} from ${crew.name}`);
      return { members: next };
    },
    async setCrewToolGrants(request) {
      platformOnly(world, "grant tools to crews");
      const crew = load(world, request.crewId);
      for (const g of request.grants) if (!/^[a-z0-9-]+$/.test(g.server) || !g.tool) throw invalid(`“${g.server}/${g.tool}” is not a tool server and tool.`);
      state().grants.set(crew.id, request.grants);
      world.recordAudit("crew.grants_set", `Changed ${crew.name}'s tool grants`);
      return { grants: request.grants };
    },
    async setCrewBudget(request) {
      platformOnly(world, "set crew budgets");
      const crew = load(world, request.crewId);
      if (request.monthlyCents < 0n) throw invalid("A budget can't be negative.");
      crew.monthlyBudgetCents = request.monthlyCents;
      world.recordAudit("crew.budget_set", `Set ${crew.name}'s budget`);
      return { crew: view(world, crew) };
    },
    async getCrewPolicyCeiling(request) {
      const crew = load(world, request.crewId);
      return { ceiling: state().ceilings.get(crew.id) ?? create(PolicyCeilingSchema, {}) };
    },
    async setCrewPolicyCeiling(request) {
      const crew = load(world, request.crewId);
      mayManage(world, crew.id);
      const ceiling = request.ceiling ? clone(PolicyCeilingSchema, request.ceiling) : create(PolicyCeilingSchema, {});
      ceiling.updatedBy = world.me;
      ceiling.updatedAt = now();
      checkCeiling(ceiling);
      state().ceilings.set(crew.id, ceiling);
      world.recordAudit("crew.ceiling_set", `Changed ${crew.name}'s policy ceiling`);
      return { ceiling };
    },
    async shareSessionToCrew(request) {
      const crew = load(world, request.crewId);
      if (roleIn(world, crew.id) === CrewRole.UNSPECIFIED) throw denied("Only members share conversations with a crew.");
      const session = world.sessions.get(request.sessionId);
      if (!session) throw new ConnectError("conversation not found", Code.NotFound);
      if (session.creator !== world.me.id) throw denied("Only the person who started a conversation shares it with a crew.");
      const list = state().sessions.get(crew.id) ?? [];
      let shared = list.find((s) => s.sessionId === session.id);
      if (!shared) {
        shared = create(CrewSessionSchema, { sessionId: session.id, crewId: crew.id, agent: "workbench/builder", creator: world.me, addedBy: world.me, addedAt: now(), shareToken: request.shareToken });
        list.unshift(shared);
        state().sessions.set(crew.id, list);
        world.recordAudit("crew.session_shared", `Shared “${session.name}” with ${crew.name}`, { sessionId: session.id });
      } else if (request.shareToken) shared.shareToken = request.shareToken;
      return { session: shared };
    },
    async unshareSessionFromCrew(request) {
      const crew = load(world, request.crewId);
      const list = state().sessions.get(crew.id) ?? [];
      const shared = list.find((s) => s.sessionId === request.sessionId);
      if (!shared) throw new ConnectError("conversation not found", Code.NotFound);
      if (shared.creator?.id !== world.me.id && roleIn(world, crew.id) !== CrewRole.MAINTAINER && !isPlatform(world)) {
        throw denied("Only the conversation's creator or a maintainer unshares it.");
      }
      state().sessions.set(
        crew.id,
        list.filter((s) => s !== shared),
      );
      world.recordAudit("crew.session_unshared", `Stopped sharing a conversation with ${crew.name}`, { sessionId: request.sessionId });
      return {};
    },
    async listCrewSessions(request) {
      const crew = load(world, request.crewId);
      return { sessions: state().sessions.get(crew.id) ?? [] };
    },
    async steerCrewSession(request) {
      const crew = load(world, request.crewId);
      if (roleIn(world, crew.id) === CrewRole.UNSPECIFIED) throw denied("Only the crew's members steer its conversations.");
      const shared = (state().sessions.get(crew.id) ?? []).find((s) => s.sessionId === request.sessionId);
      if (!shared) throw new ConnectError("conversation not found", Code.NotFound);
      const text = request.text.trim();
      if (!text) throw invalid("Say what the agent should do.");
      seedTurn(world, request.sessionId, text, `Understood — I'll take that into account. (Sent by ${world.me.displayName} for the ${crew.name} crew.)`);
      world.touch(request.sessionId);
      world.recordAudit("crew.session_steered", `Steered a ${crew.name} conversation: ${text.slice(0, 60)}`, { sessionId: request.sessionId });
      return {};
    },
  });
}
