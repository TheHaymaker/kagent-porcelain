/**
 * SettingsService in mock mode (P5.13): a crew's autonomy ceiling, who may
 * start its bots, the rules nobody can change and the model gateway, as
 * server/internal/api/settings.go serves them.
 */
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { BotStatus } from "@/gen/workbench/v1/bots_pb";
import { BOT_MODELS, DEFAULT_BOT_MODEL } from "./botTemplates";
import { CrewRole, PolicyCeilingSchema } from "@/gen/workbench/v1/crews_pb";
import {
  CrewSettingsSchema,
  SettingsService,
  StartPolicySchema,
  StartRole,
  type CrewSettings,
  type StartPolicy,
} from "@/gen/workbench/v1/settings_pb";
import { crewState, isPlatform, roleIn } from "./crews";
import { now, type World } from "./world";

export const AUTONOMY_LEVELS = [
  { level: "suggest", title: "Suggest", description: "Bots comment with what to change; they never touch code." },
  { level: "draft", title: "Draft", description: "Bots work on their own branch and open draft merge requests for a person to review." },
  { level: "ready", title: "Ready", description: "Bots may also mark their own merge request ready for review. A person still merges." },
];
const RANK: Record<string, number> = { suggest: 1, draft: 2, ready: 3 };
const DEFAULT_CEILING = "draft";

export const LOCKED_RULES = [
  { id: "human_merge", title: "People merge", description: "Bots open merge requests as drafts and comment; only a person merges. No bot may hold a merge or approve tool." },
  { id: "human_production_deploy", title: "People put apps into production", description: "A production deploy needs a person other than the requester to approve it, and no bot ever decides one." },
  { id: "human_access_and_deletes", title: "People change access and delete data", description: "IAM changes and data deletion always ask a person, every time; no bot decides them and no answer is remembered." },
  { id: "human_bot_changes", title: "People change bots", description: "A bot asking to change its own goal, tools or model waits for someone other than the person it works for." },
];

const policies = new WeakMap<World, Map<string, StartPolicy>>();
const allowedModels = new WeakMap<World, Map<string, string[]>>();

/** The models a crew's bots may run on: the mock's whole list until the crew narrows it. */
export function crewModels(world: World, crewId: string): string[] {
  const narrowed = allowedModels.get(world)?.get(crewId);
  return BOT_MODELS.map((m) => m.name).filter((n) => n === DEFAULT_BOT_MODEL || !narrowed || narrowed.includes(n));
}

function startPolicy(world: World, crewId: string): StartPolicy {
  let m = policies.get(world);
  if (!m) policies.set(world, (m = new Map()));
  return m.get(crewId) ?? create(StartPolicySchema, { singleItem: StartRole.MEMBERS, bulk: StartRole.MAINTAINERS });
}

function settings(world: World, crewId: string): CrewSettings {
  const state = crewState(world);
  const crew = state.crews.get(crewId);
  const role = roleIn(world, crewId);
  if (!crew || (!isPlatform(world) && role === CrewRole.UNSPECIFIED)) throw new ConnectError("crew not found", Code.NotFound);
  const ceiling = state.ceilings.get(crewId) ?? create(PolicyCeilingSchema, {});
  const max = ceiling.maxAutonomy || DEFAULT_CEILING;
  const bots = world.ops.bots.filter((b) => b.crewId === crewId && b.status !== BotStatus.RETIRED);
  const enforced = crew.litellmKeyRef !== "";
  const budget = crew.monthlyBudgetCents;
  return create(CrewSettingsSchema, {
    crewId,
    maxAutonomy: max,
    autonomy: AUTONOMY_LEVELS.map((l) => ({
      ...l,
      allowed: (RANK[l.level] ?? 0) <= (RANK[max] ?? 0),
      bots: bots.filter((b) => (b.spec?.autonomy || "suggest") === l.level).length,
    })),
    startPolicy: startPolicy(world, crewId),
    lockedRules: LOCKED_RULES,
    gateway: {
      enforced,
      monthlyBudgetCents: budget,
      summary: !enforced
        ? "No model gateway key: the crew's bots' model calls are not metered or capped by its budget."
        : budget === 0n
          ? "The crew's bots call models through the gateway with the crew's key, so every call is metered. No budget is set."
          : "The crew's bots call models through the gateway with the crew's key: every call is metered and stops at the crew's budget.",
    },
    models: BOT_MODELS.map((m) => ({
      name: m.name,
      family: m.family,
      allowed: crewModels(world, crewId).includes(m.name),
      isDefault: m.name === DEFAULT_BOT_MODEL,
      bots: bots.filter((b) => (b.spec?.model || DEFAULT_BOT_MODEL) === m.name).length,
    })),
    callerMayEdit: isPlatform(world) || role === CrewRole.MAINTAINER,
    updatedBy: ceiling.updatedBy,
    updatedAt: ceiling.updatedAt,
  });
}

function mayEdit(world: World, crewId: string): void {
  if (!settings(world, crewId).callerMayEdit) throw new ConnectError("Only the crew's maintainers change its settings.", Code.PermissionDenied);
}

export function serveSettings(router: ConnectRouter, world: World): void {
  router.service(SettingsService, {
    async getCrewSettings(request) {
      return { settings: settings(world, request.crewId) };
    },
    async setCrewStartPolicy(request) {
      mayEdit(world, request.crewId);
      const single = request.startPolicy?.singleItem || StartRole.MEMBERS;
      const bulk = request.startPolicy?.bulk || StartRole.MAINTAINERS;
      if (bulk < StartRole.MAINTAINERS) throw new ConnectError("bulk starts are for maintainers at least", Code.InvalidArgument);
      if (!policies.has(world)) policies.set(world, new Map());
      policies.get(world)?.set(request.crewId, create(StartPolicySchema, { singleItem: single, bulk }));
      const ceilings = crewState(world).ceilings;
      const c = ceilings.get(request.crewId) ?? create(PolicyCeilingSchema, {});
      ceilings.set(request.crewId, create(PolicyCeilingSchema, { ...c, updatedBy: world.me, updatedAt: now() }));
      world.recordAudit("crew.start_policy_set", "Changed who may start the crew's bots", {});
      return { settings: settings(world, request.crewId) };
    },
    async setCrewAllowedModels(request) {
      mayEdit(world, request.crewId);
      const known = BOT_MODELS.map((m) => m.name);
      const off = request.models.find((m) => !known.includes(m));
      if (off) throw new ConnectError(`model ${off} is not on the organisation's model list`, Code.InvalidArgument);
      if (!allowedModels.has(world)) allowedModels.set(world, new Map());
      if (request.models.length === 0) allowedModels.get(world)?.delete(request.crewId);
      else allowedModels.get(world)?.set(request.crewId, [...request.models]);
      world.recordAudit("crew.models_set", "Changed the models the crew's bots may use", {});
      return { settings: settings(world, request.crewId) };
    },
    async setCrewAutonomyCeiling(request) {
      mayEdit(world, request.crewId);
      if (!RANK[request.maxAutonomy]) throw new ConnectError("autonomy is suggest, draft or ready", Code.InvalidArgument);
      const ceilings = crewState(world).ceilings;
      const c = ceilings.get(request.crewId) ?? create(PolicyCeilingSchema, {});
      ceilings.set(request.crewId, create(PolicyCeilingSchema, { ...c, maxAutonomy: request.maxAutonomy, updatedBy: world.me, updatedAt: now() }));
      world.recordAudit("crew.ceiling_set", `Set the crew's autonomy ceiling to ${request.maxAutonomy}`, {});
      return { settings: settings(world, request.crewId) };
    },
  });
}
