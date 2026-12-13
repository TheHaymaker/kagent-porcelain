/**
 * The Usage screen's crew budget in mock mode (P0.12): GetCrewBudget,
 * ChangeCrewBudget, UndoCrewBudgetChange and ListUsageSessions over the mock
 * crews, bots and runs, with the server's rules: members read, maintainers
 * raise or lower it (with a reason), and whoever changed it may undo.
 */
import { create } from "@bufbuild/protobuf";
import { timestampDate, timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { BotStatus } from "@/gen/workbench/v1/bots_pb";
import { CrewMemberKind, CrewRole } from "@/gen/workbench/v1/crews_pb";
import {
  BotSpendSchema,
  CrewBudgetSchema,
  LimitSubject,
  UsageSessionSchema,
  type CrewBudget,
  type GetCrewBudgetRequest,
  type ListUsageSessionsRequest,
  type ChangeCrewBudgetRequest,
  type UndoCrewBudgetChangeRequest,
} from "@/gen/workbench/v1/usage_pb";
import { crewState, roleIn } from "./crews";
import type { World } from "./world";

const monthStart = () => new Date(new Date().getFullYear(), new Date().getMonth(), 1);

export function budgetHandlers(world: World) {
  const raises: { id: bigint; crewId: string; by: string; from: bigint; to: bigint; undone: boolean }[] = [];
  const crewOf = (id: string) => {
    const c = crewState(world).crews.get(id);
    if (!c || (!world.ops.isPlatform() && roleIn(world, id) === CrewRole.UNSPECIFIED)) throw new ConnectError("crew not found", Code.NotFound);
    return c;
  };
  const budgetOf = (crewId: string): CrewBudget => {
    const c = crewOf(crewId);
    const from = monthStart().getTime();
    const usedUp = c.monthlyBudgetCents > 0n && c.spentCentsMtd >= c.monthlyBudgetCents;
    const bots = world.ops.bots
      .filter((b) => b.crewId === crewId && b.status !== BotStatus.RETIRED)
      .map((b) => {
        const spent = world.ops.runs
          .filter((r) => r.botId === b.id && r.startedAt && timestampDate(r.startedAt).getTime() >= from)
          .reduce((s, r) => s + r.costCents, 0n);
        const cap = world.limits.find((l) => l.subject === LimitSubject.BOT && l.subjectId === b.id)?.monthlyCents ?? 0n;
        const atCap = cap > 0n && spent >= cap;
        return create(BotSpendSchema, { botId: b.id, botName: b.name, spentCentsMtd: spent, capCents: cap, atCap, paused: b.status === BotStatus.ACTIVE && (atCap || usedUp) });
      })
      .sort((a, b) => (a.spentCentsMtd === b.spentCentsMtd ? 0 : a.spentCentsMtd > b.spentCentsMtd ? -1 : 1));
    const maintainers = (crewState(world).members.get(crewId) ?? [])
      .filter((m) => m.role === CrewRole.MAINTAINER)
      .map((m) => (m.kind === CrewMemberKind.GROUP ? `group:${m.subject}` : m.subject));
    const maker = world.limits.find((l) => l.subject === LimitSubject.MAKER && l.subjectId === crewId)?.monthlyCents ?? 0n;
    const mine = world.limits.find((l) => l.subject === LimitSubject.PERSON && l.subjectId === world.me.id)?.spentCentsMtd ?? 0n;
    const next = monthStart();
    next.setMonth(next.getMonth() + 1);
    return create(CrewBudgetSchema, {
      crewId,
      crewName: c.name,
      monthlyCents: c.monthlyBudgetCents,
      spentCentsMtd: c.spentCentsMtd,
      resetsAt: timestampFromDate(next),
      usedUp,
      canChange: world.ops.isPlatform() || roleIn(world, crewId) === CrewRole.MAINTAINER,
      maintainers,
      bots,
      waiting: [],
      makerBudgetCents: maker,
      mySpentCentsMtd: mine,
    });
  };
  return {
    async getCrewBudget(req: GetCrewBudgetRequest) {
      return { budget: budgetOf(req.crewId) };
    },
    async changeCrewBudget(req: ChangeCrewBudgetRequest) {
      const c = crewOf(req.crewId);
      if (!world.ops.isPlatform() && roleIn(world, req.crewId) !== CrewRole.MAINTAINER) {
        throw new ConnectError("only the crew's maintainers change its budget", Code.PermissionDenied);
      }
      if (!req.reason.trim()) throw new ConnectError("say why the budget changes", Code.InvalidArgument);
      if (req.monthlyCents <= 0n) throw new ConnectError("the new budget must be above $0", Code.InvalidArgument);
      if (req.monthlyCents === c.monthlyBudgetCents) throw new ConnectError("the budget is already that", Code.InvalidArgument);
      const verb = c.monthlyBudgetCents === 0n ? "Set" : req.monthlyCents < c.monthlyBudgetCents ? "Lowered" : "Raised";
      const id = BigInt(raises.length + 1);
      raises.push({ id, crewId: c.id, by: world.me.id, from: c.monthlyBudgetCents, to: req.monthlyCents, undone: false });
      c.monthlyBudgetCents = req.monthlyCents;
      world.recordAudit("usage.limit_set", `${verb} crew ${c.name}'s monthly budget: ${req.reason}`, {});
      return { budget: budgetOf(c.id), changeId: id, resumed: 0 };
    },
    async undoCrewBudgetChange(req: UndoCrewBudgetChangeRequest) {
      const c = crewOf(req.crewId);
      const r = raises.filter((x) => x.crewId === c.id).at(-1);
      if (!r || r.id !== req.changeId || r.undone || c.monthlyBudgetCents !== r.to) {
        throw new ConnectError("that is no longer the crew's latest budget change", Code.FailedPrecondition);
      }
      if (r.by !== world.me.id) throw new ConnectError("only the person who changed the budget can undo it", Code.PermissionDenied);
      r.undone = true;
      c.monthlyBudgetCents = r.from;
      return { budget: budgetOf(c.id) };
    },
    async listUsageSessions(req: ListUsageSessionsRequest) {
      if (!req.crewId) return { sessions: [] };
      crewOf(req.crewId);
      const from = monthStart().getTime();
      const sessions = world.ops.runs
        .filter((r) => r.sessionId && r.startedAt && timestampDate(r.startedAt).getTime() >= from)
        .flatMap((r) => {
          const b = world.ops.bots.find((x) => x.id === r.botId && x.crewId === req.crewId);
          return b ? [create(UsageSessionSchema, { sessionId: r.sessionId, actorKind: "bot", actorId: b.id, actorName: b.name, surface: "bot", costCents: r.costCents, lastAt: r.startedAt })] : [];
        });
      return { sessions };
    },
  };
}
