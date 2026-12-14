/** AccessService in mock mode: the same rules as the server (P5.14). Secrets are made up and never kept. */
import { create } from "@bufbuild/protobuf";
import { timestampDate, timestampFromDate, timestampNow } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import {
  AccessScope,
  AccessService,
  AccessTokenKind,
  AccessTokenSchema,
  AccessTokenStatus,
  CrewRefSchema,
  PersonToolSchema,
  RecentCallSchema,
  type AccessToken,
  type RecentCall,
} from "@/gen/workbench/v1/access_pb";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import { crewState, isPlatform, myCrewIds, roleIn } from "./crews";
import type { World } from "./world";

const DAY = 24 * 3600_000;
const MAX_DAYS = 90;
const MAX_LIVE = 20;

interface State {
  tokens: AccessToken[];
  calls: RecentCall[];
  next: number;
}

const states = new WeakMap<World, State>();

function state(world: World): State {
  let s = states.get(world);
  if (!s) {
    const laptop = create(AccessTokenSchema, {
      id: "tok_laptop",
      kind: AccessTokenKind.PERSONAL,
      name: "laptop",
      scope: AccessScope.READ,
      person: world.me,
      hint: "wbp_k3fq",
      createdAt: timestampFromDate(new Date(Date.now() - 20 * DAY)),
      expiresAt: timestampFromDate(new Date(Date.now() + 70 * DAY)),
      lastUsedAt: timestampFromDate(new Date(Date.now() - 2 * 3600_000)),
    });
    s = {
      tokens: [laptop],
      calls: [
        create(RecentCallSchema, { time: timestampFromDate(new Date(Date.now() - 2 * 3600_000)), tool: "list_work_items", surface: "mcp", tokenName: "laptop", tokenKind: AccessTokenKind.PERSONAL, ok: true }),
        create(RecentCallSchema, { time: timestampFromDate(new Date(Date.now() - 26 * 3600_000)), tool: "read_board", surface: "wb", ok: true }),
      ],
      next: 1,
    };
    states.set(world, s);
  }
  return s;
}

/** The person-facing tools /mcp offers; the server reports its own list. */
const TOOLS = [
  create(PersonToolSchema, {
    name: "create_goal",
    title: "Create a goal",
    description: "Create a goal for one of your crews, as New goal does: give it to one bot, use the standard build plan, or leave it for planning.",
    scope: AccessScope.RUN,
  }),
  create(PersonToolSchema, {
    name: "list_work_items",
    title: "List work items",
    description: "List the work items (issues, merge requests, tickets, messages) that came in for your crews, newest first, as the Inbox shows them.",
    scope: AccessScope.READ,
  }),
  create(PersonToolSchema, {
    name: "read_board",
    title: "Read a board",
    description: "Read a crew's board: its goals, and their tasks in board order with status, assignee and summary.",
    scope: AccessScope.READ,
  }),
  create(PersonToolSchema, {
    name: "start_bot",
    title: "Start a bot on a work item",
    description: "Start a bot on a work item, as the Inbox's Start does. It is allowed only if you could do it in Workbench yourself, and it spends the crew's budget.",
    scope: AccessScope.RUN,
  }),
  create(PersonToolSchema, {
    name: "workbench_whoami",
    title: "Who am I",
    description: "Say who Workbench takes you for on this connection: the person, their crews, and, when you connect with a personal token or CI key, its scope, crew and expiry.",
    scope: AccessScope.READ,
  }),
];

function statusOf(t: AccessToken): AccessTokenStatus {
  if (t.revokedAt) return AccessTokenStatus.REVOKED;
  if (t.expiresAt && timestampDate(t.expiresAt).getTime() <= Date.now()) return AccessTokenStatus.EXPIRED;
  return AccessTokenStatus.ACTIVE;
}

function mayRevoke(world: World, t: AccessToken): boolean {
  if (isPlatform(world) || t.person?.id === world.me.id) return true;
  return t.kind === AccessTokenKind.CI && roleIn(world, t.crewId) === CrewRole.MAINTAINER;
}

function out(world: World, t: AccessToken): AccessToken {
  const status = statusOf(t);
  return create(AccessTokenSchema, { ...t, status, canRevoke: status !== AccessTokenStatus.REVOKED && mayRevoke(world, t) });
}

function visible(world: World, t: AccessToken): boolean {
  return t.kind === AccessTokenKind.CI ? myCrewIds(world).includes(t.crewId) : t.person?.id === world.me.id;
}

function secret(kind: AccessTokenKind): string {
  const bytes = crypto.getRandomValues(new Uint8Array(20));
  const body = [...bytes].map((b) => "abcdefghijklmnopqrstuvwxyz234567"[b % 32]).join("");
  return (kind === AccessTokenKind.CI ? "wbk_" : "wbp_") + body + body.slice(0, 20);
}

export function serveAccess(router: ConnectRouter, world: World): void {
  router.service(AccessService, {
    async getAccess() {
      const crews = [...crewState(world).crews.values()].filter((c) => !c.archived && roleIn(world, c.id) === CrewRole.MAINTAINER);
      return {
        tools: TOOLS,
        maxDays: MAX_DAYS,
        keyCrews: crews.sort((a, b) => a.slug.localeCompare(b.slug)).map((c) => create(CrewRefSchema, { id: c.id, slug: c.slug, name: c.name })),
      };
    },
    async listAccessTokens() {
      return { tokens: state(world).tokens.filter((t) => visible(world, t)).map((t) => out(world, t)) };
    },
    async createAccessToken(request) {
      const name = request.name.trim().replace(/\s+/g, " ");
      if (!name) throw new ConnectError('give the token a name that says where it is used, such as "laptop" or "deploy pipeline"', Code.InvalidArgument);
      if ([...name].length > 60) throw new ConnectError("keep the name under 60 characters", Code.InvalidArgument);
      if (request.scope !== AccessScope.READ && request.scope !== AccessScope.RUN)
        throw new ConnectError("choose a scope: read, or run to also start bots and create goals", Code.InvalidArgument);
      const days = request.days || MAX_DAYS;
      if (days < 1 || days > MAX_DAYS) throw new ConnectError("a token lasts between 1 and 90 days", Code.InvalidArgument);
      const s = state(world);
      const token = create(AccessTokenSchema, {
        id: `tok_new_${s.next++}`,
        kind: request.kind,
        name,
        scope: request.scope,
        person: world.me,
        createdAt: timestampNow(),
        expiresAt: timestampFromDate(new Date(Date.now() + days * DAY)),
      });
      if (request.kind === AccessTokenKind.CI) {
        const crew = [...crewState(world).crews.values()].find((c) => !c.archived && (c.id === request.crew || c.slug === request.crew));
        const role = crew ? roleIn(world, crew.id) : CrewRole.UNSPECIFIED;
        if (!crew || (role === CrewRole.UNSPECIFIED && !isPlatform(world))) throw new ConnectError(`no crew "${request.crew}" among yours`, Code.InvalidArgument);
        if (role !== CrewRole.MAINTAINER && !isPlatform(world)) throw new ConnectError(`only ${crew.name}'s maintainers make its CI keys`, Code.PermissionDenied);
        token.crewId = crew.id;
        token.crewSlug = crew.slug;
        token.crewName = crew.name;
      } else if (request.kind === AccessTokenKind.PERSONAL) {
        if (request.crew) throw new ConnectError("a personal token works in all your crews; make a CI key to limit one to a crew", Code.InvalidArgument);
      } else {
        throw new ConnectError("choose personal or ci", Code.InvalidArgument);
      }
      const live = s.tokens.filter(
        (t) => t.kind === token.kind && statusOf(t) === AccessTokenStatus.ACTIVE && (t.kind === AccessTokenKind.CI ? t.crewId === token.crewId : t.person?.id === world.me.id),
      );
      if (live.length >= MAX_LIVE) throw new ConnectError(`there are already ${live.length} working tokens here: revoke one you no longer use first`, Code.InvalidArgument);
      const value = secret(token.kind);
      token.hint = value.slice(0, 8);
      // Only the hint is kept: the mock has nowhere safe to keep a secret.
      s.tokens = [token, ...s.tokens];
      return { token: out(world, token), secret: value };
    },
    async revokeAccessToken(request) {
      const s = state(world);
      const token = s.tokens.find((t) => t.id === request.id);
      if (!token || !visible(world, token)) throw new ConnectError("not found", Code.NotFound);
      if (!mayRevoke(world, token)) throw new ConnectError("only the crew's maintainers revoke its CI keys", Code.PermissionDenied);
      if (token.revokedAt) throw new ConnectError("it is already revoked", Code.InvalidArgument);
      token.revokedAt = timestampNow();
      return { token: out(world, token) };
    },
    async listRecentCalls(request) {
      return { calls: state(world).calls.slice(0, Math.min(request.limit || 20, 100)) };
    },
  });
}
