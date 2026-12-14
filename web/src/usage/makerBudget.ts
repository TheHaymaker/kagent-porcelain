/**
 * The maker budget as New goal shows it (P2.14): what the person has left
 * of their crew's per-maker monthly amount, or that it is used up. The
 * figures come from UsageService.GetCrewBudget for the crew they work in.
 */
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import type { CrewBudget } from "@/gen/workbench/v1/usage_pb";
import { useWorkspace } from "@/layout/Workspace";
import { toDate } from "@/lib/format";
import { maintainerLabel } from "./logic";

export type MakerBudget =
  /** No crew, no maker budget set, or not loaded: nothing to show. */
  | { state: "none" }
  | { state: "left"; leftCents: bigint; budget: CrewBudget }
  /** The person's maker budget, or the whole crew's budget, is spent. */
  | { state: "spent"; whose: "maker" | "crew"; budget: CrewBudget };

export function makerBudget(budget: CrewBudget | undefined): MakerBudget {
  if (!budget) return { state: "none" };
  if (budget.usedUp) return { state: "spent", whose: "crew", budget };
  if (budget.makerBudgetCents <= 0n) return { state: "none" };
  const left = budget.makerBudgetCents - budget.mySpentCentsMtd;
  return left > 0n ? { state: "left", leftCents: left, budget } : { state: "spent", whose: "maker", budget };
}

/** "Jan 1": the day the month's spend starts again. */
export function resetDay(budget: CrewBudget): string {
  const at = toDate(budget.resetsAt);
  return at ? at.toLocaleDateString(undefined, { month: "short", day: "numeric" }) : "the 1st";
}

/** Who to ask for more: the crew's maintainers by name, or "" when none are listed. */
export function whoToAsk(budget: CrewBudget): string {
  return budget.maintainers.map(maintainerLabel).join(", ");
}

/** The maker budget of the crew chosen in the rail. A failed read shows nothing: the server still refuses what it must. */
export function useMakerBudget(): MakerBudget {
  const { crewId } = useWorkspace();
  const rpc = useRpc(async (signal) => (await api.usage.getCrewBudget({ crewId }, { signal })).budget, [crewId], { enabled: crewId !== "", pollMs: 60000 });
  return crewId && !rpc.error ? makerBudget(rpc.data) : { state: "none" };
}
