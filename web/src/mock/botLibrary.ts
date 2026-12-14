/**
 * The bot library in mock mode (P1.26): publishing a crew's bot to the
 * Library, using or copying a library bot into a crew, pinning, and what
 * changed between versions. The rules are the server's (internal/botlib), in
 * short: a used bot keeps its crew's autonomy (within the ceiling) and only
 * the tools the crew may use; a copy no longer follows; only maintainers or
 * platform engineers publish, use or pin.
 */
import { create, type JsonObject, type JsonValue } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { ActionKind } from "@/gen/workbench/v1/approvals_pb";
import { BotLibraryMode, BotLibraryOriginSchema, BotSchema, BotStatus, LibraryBotVersionSchema, type Bot, type BotLibraryOrigin } from "@/gen/workbench/v1/bots_pb";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import { LibraryEntryKind, LibraryEntrySchema, LibraryScope, LibraryVersionSchema, LibraryVersionStatus, type LibraryEntry, type LibraryVersion } from "@/gen/workbench/v1/library_pb";
import { SEMVER } from "@/library/logic";
import { crewState, isPlatform, roleIn } from "./crews";
import { libraryState } from "./library";
import { uuid } from "./runtime";
import { makeApproval, now, type World } from "./world";

interface Use {
  entryId: string;
  mode: BotLibraryMode;
  versionId: string;
  pinnedVersionId: string;
}

interface State {
  uses: Map<string, Use>;
  changes: Map<string, string[]>;
}

const states = new WeakMap<World, State>();

function state(world: World): State {
  let s = states.get(world);
  if (!s) {
    s = {
      // Finance's docs writer follows Payments' library bot.
      uses: new Map([["bot_fin_docs", { entryId: "lib_docs_bot", mode: BotLibraryMode.USE, versionId: "lib_docs_bot_v2", pinnedVersionId: "" }]]),
      changes: new Map([
        ["lib_docs_bot_v2", ["Goal changed", "Tools added: gitlab-mcp/gitlab_list_branches"]],
        ["lib_docs_bot_v1", ["First version"]],
      ]),
    };
    states.set(world, s);
  }
  return s;
}

const RANK: Record<string, number> = { suggest: 1, draft: 2, ready: 3 };
const denied = (why: string) => new ConnectError(why, Code.PermissionDenied);
const precondition = (why: string) => new ConnectError(why, Code.FailedPrecondition);
const invalid = (why: string) => new ConnectError(why, Code.InvalidArgument);
const obj = (v: JsonValue | undefined): JsonObject => (v && typeof v === "object" && !Array.isArray(v) ? (v as JsonObject) : {});
const str = (v: JsonValue | undefined): string => (typeof v === "string" ? v : "");
const published = (v: LibraryVersion) => v.status === LibraryVersionStatus.PUBLISHED || v.status === LibraryVersionStatus.DEPRECATED;

function mayManage(world: World, crewId: string): boolean {
  return isPlatform(world) || roleIn(world, crewId) === CrewRole.MAINTAINER;
}

function entryOf(world: World, entryId: string): LibraryEntry {
  const e = libraryState(world).entries.get(entryId);
  if (!e || e.kind !== LibraryEntryKind.BOT) throw new ConnectError("library bot not found", Code.NotFound);
  return e;
}

function latest(e: LibraryEntry): LibraryVersion | undefined {
  return e.versions.find((v) => v.status === LibraryVersionStatus.PUBLISHED);
}

function originOf(world: World, botId: string): BotLibraryOrigin | undefined {
  const u = state(world).uses.get(botId);
  if (!u) return undefined;
  const e = libraryState(world).entries.get(u.entryId);
  const v = e?.versions.find((x) => x.id === u.versionId);
  const l = e && latest(e);
  return create(BotLibraryOriginSchema, {
    entryId: u.entryId,
    entryName: e?.name ?? "",
    mode: u.mode,
    versionId: u.versionId,
    semver: v?.semver ?? "",
    pinned: !!u.pinnedVersionId,
    latestVersionId: l?.id ?? "",
    latestSemver: l?.semver ?? "",
    scope: e?.scope ?? LibraryScope.UNSPECIFIED,
  });
}

/** Brings a bot to a version: its goal, model and name, keeping the crew's autonomy and only tools it already holds. */
function bring(b: Bot, v: LibraryVersion): void {
  const spec = obj(obj(v.manifest).spec);
  if (!b.spec) return;
  b.spec.goal = str(spec.goal) || b.spec.goal;
  b.spec.model = str(spec.model);
  b.spec.displayName = str(obj(obj(v.manifest).metadata).displayName) || b.spec.displayName;
  b.version += 1;
  b.updatedAt = now();
}

export function botLibraryHandlers(world: World, botFor: (id: string, manage?: boolean) => Bot) {
  const ops = world.ops;
  return {
    async publishBot(req: { botId: string; semver: string; scope: LibraryScope; description: string; note: string }) {
      const b = botFor(req.botId);
      if (!mayManage(world, b.crewId)) throw denied("only the crew's maintainers or a platform engineer publish its bots");
      if (b.status === BotStatus.RETIRED) throw precondition("a retired bot can't be published");
      const use = state(world).uses.get(b.id);
      if (use?.mode === BotLibraryMode.USE) throw precondition("this bot follows a library bot; copy it in to publish your own");
      if (!SEMVER.test(req.semver)) throw invalid(`"${req.semver}" is not a version like 1.2.0`);
      const scope = req.scope === LibraryScope.CREW ? LibraryScope.CREW : LibraryScope.ORGANISATION;
      const lib = libraryState(world);
      let e = [...lib.entries.values()].find((x) => x.kind === LibraryEntryKind.BOT && x.name === b.name && (scope === LibraryScope.ORGANISATION ? x.scope === scope : x.scopeId === b.crewId));
      if (!e) {
        e = create(LibraryEntrySchema, {
          id: `lib_${uuid().slice(0, 8)}`,
          kind: LibraryEntryKind.BOT,
          name: b.name,
          description: req.description.trim() || b.spec?.goal || "",
          scope,
          scopeId: scope === LibraryScope.CREW ? b.crewId : "",
          author: world.me,
          owner: world.me,
          createdAt: now(),
          updatedAt: now(),
        });
        lib.entries.set(e.id, e);
      }
      if (e.versions.some((v) => v.semver === req.semver)) throw precondition(`${e.name} already has a version ${req.semver}`);
      const sp = b.spec;
      const manifest: JsonObject = {
        apiVersion: "workbench.dev/v1",
        kind: "Bot",
        metadata: { name: b.name, displayName: sp?.displayName ?? "" },
        spec: {
          goal: sp?.goal ?? "",
          agent: (sp?.agent ?? "").split("/").pop() ?? "",
          model: sp?.model ?? "",
          memoryScope: sp?.memoryScope ?? "bot",
          autonomy: sp?.autonomy ?? "suggest",
          toolGrants: (sp?.toolGrants ?? []).map((g) => ({ server: g.server, tools: [...g.tools] })),
        },
      };
      const approvalId = `apr_lib_${uuid().slice(0, 6)}`;
      const version = create(LibraryVersionSchema, {
        id: `${e.id}_v${e.versions.length + 1}`,
        entryId: e.id,
        semver: req.semver,
        status: LibraryVersionStatus.IN_REVIEW,
        manifest,
        author: world.me,
        submittedBy: world.me,
        submittedAt: now(),
        approvalId,
        createdAt: now(),
      });
      e.versions.unshift(version);
      const prev = e.versions[1];
      const goalChanged = prev && str(obj(obj(prev.manifest).spec).goal) !== (sp?.goal ?? "");
      state(world).changes.set(version.id, !prev ? ["First version"] : goalChanged ? ["Goal changed"] : ["No change to the definition"]);
      world.approvals.set(
        approvalId,
        makeApproval({
          id: approvalId,
          agent: "library",
          requester: world.me,
          kind: ActionKind.LIBRARY_PUBLISH,
          hint: req.note.trim() || `Publish bot ${e.name} ${req.semver}`,
          calls: [
            {
              $typeName: "workbench.v1.ToolCall",
              id: "publish",
              callId: "publish",
              name: "library_publish",
              args: { versionId: version.id, entryId: e.id, kind: "bot", name: e.name, semver: req.semver, note: req.note },
              kind: ActionKind.LIBRARY_PUBLISH,
            },
          ],
          approverGroups: ["platform-approvers"],
          requesterMayDecide: false,
          callerMayDecide: false,
        }),
      );
      world.recordAudit("bot.library_submitted", `Sent ${b.name} ${req.semver} to the Library for review`, { approvalId });
      return { entryId: e.id, versionId: version.id, semver: version.semver, status: version.status, approvalId };
    },

    async useLibraryBot(req: { crewId: string; entryId: string; versionId: string; copy: boolean }) {
      const e = entryOf(world, req.entryId);
      const crew = crewState(world).crews.get(req.crewId);
      if (!crew) throw invalid("choose the crew the bot works for");
      if (!mayManage(world, crew.id)) throw denied("only the crew's maintainers or a platform engineer add bots to it");
      if (e.scope === LibraryScope.CREW && e.scopeId !== crew.id) throw denied("this bot belongs to another crew; it is shared once it's published to the organisation");
      const v = req.versionId ? e.versions.find((x) => x.id === req.versionId) : latest(e);
      if (!v || !published(v)) throw precondition("only a published version can be used");
      const spec = obj(obj(v.manifest).spec);
      const ceiling = ops.crewCeiling(crew.id) || "draft";
      const want = str(spec.autonomy) || "suggest";
      const autonomy = (RANK[want] ?? 1) > (RANK[ceiling] ?? 2) ? ceiling : want;
      const grants = ops.crewGrants(crew.id);
      const dropped: string[] = [];
      const toolGrants = (Array.isArray(spec.toolGrants) ? spec.toolGrants : []).flatMap((g) => {
        const server = str(obj(g).server);
        const tools = (obj(g).tools as JsonValue[] | undefined)?.map(str) ?? [];
        const kept = tools.filter((t) => {
          const ok = grants.some((x) => x.server === server && (x.tool === "*" || x.tool === t));
          if (!ok) dropped.push(`${server}/${t}`);
          return ok;
        });
        return kept.length ? [{ server, tools: kept }] : [];
      });
      const taken = ops.bots.some((x) => x.crewId === crew.id && x.name === e.name && x.status !== BotStatus.RETIRED);
      const bot = create(BotSchema, {
        id: `bot_${uuid().slice(0, 8)}`,
        name: taken ? `${e.name}-2` : e.name,
        crewId: crew.id,
        status: BotStatus.DRAFT,
        owner: world.me,
        version: 1,
        spec: {
          displayName: str(obj(obj(v.manifest).metadata).displayName),
          goal: str(spec.goal),
          agent: `${crew.namespace}/${str(spec.agent)}`,
          model: str(spec.model),
          memoryScope: str(spec.memoryScope) || "bot",
          autonomy,
          toolGrants,
        },
        createdAt: now(),
        updatedAt: now(),
      });
      ops.bots.unshift(bot);
      const mode = req.copy ? BotLibraryMode.COPY : BotLibraryMode.USE;
      state(world).uses.set(bot.id, { entryId: e.id, mode, versionId: v.id, pinnedVersionId: !req.copy && req.versionId ? v.id : "" });
      world.recordAudit(req.copy ? "bot.library_copied" : "bot.library_used", `${req.copy ? "Copied" : "Used"} ${e.name} ${v.semver} in ${crew.name}`, {});
      return { bot, origin: originOf(world, bot.id), dropped };
    },

    async pinLibraryBot(req: { botId: string; versionId: string }) {
      const b = botFor(req.botId);
      if (!mayManage(world, b.crewId)) throw denied("only the crew's maintainers or a platform engineer pin its bots");
      const u = state(world).uses.get(b.id);
      if (!u) throw precondition("this bot didn't come from the Library");
      if (u.mode === BotLibraryMode.COPY) throw precondition("a copy doesn't follow the Library, so it can't be pinned");
      const e = entryOf(world, u.entryId);
      const v = req.versionId ? e.versions.find((x) => x.id === req.versionId) : latest(e);
      if (!v || !published(v)) throw precondition("only a published version can be pinned");
      bring(b, v);
      u.versionId = v.id;
      u.pinnedVersionId = req.versionId ? v.id : "";
      world.recordAudit("bot.library_pinned", req.versionId ? `Pinned ${b.name} to ${v.semver}` : `${b.name} follows ${e.name} again`, {});
      return { bot: b, origin: originOf(world, b.id) };
    },

    async getBotLibraryOrigin(req: { botId: string }) {
      botFor(req.botId);
      return { origin: originOf(world, req.botId) };
    },

    async listLibraryBotVersions(req: { entryId: string }) {
      const e = entryOf(world, req.entryId);
      return {
        versions: e.versions.filter(published).map((v) =>
          create(LibraryBotVersionSchema, { versionId: v.id, semver: v.semver, status: v.status, publishedAt: v.publishedAt ?? v.createdAt, changes: state(world).changes.get(v.id) ?? [] }),
        ),
      };
    },
  };
}
