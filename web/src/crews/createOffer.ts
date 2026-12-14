import type { CreateOffer } from "@/gen/workbench/v1/common_pb";

/**
 * What a Create prompt asks (P1.24): Workbench never creates a crew or bot
 * by itself; a person reads this and presses Create.
 */
export function createQuestion(o: CreateOffer, crewName?: string): string {
  if (o.newCrew) {
    const others = o.bots.filter((b) => b !== o.bot);
    const bots = others.length > 0 ? ` It gets ${o.bot} and ${others.length} more bot${others.length === 1 ? "" : "s"} from the standard templates.` : ` It gets bot ${o.bot} from its template.`;
    return `Crew ${o.crew} does not exist. Create it?${bots}`;
  }
  return `Crew ${crewName || "this item's crew"} has no bot ${o.bot}. Add it from its template?`;
}

/** What to say once Create has run. */
export function createdMessage(r: { newCrew: boolean; bots: string[]; skipped: string[]; crewSlug: string; started: boolean }): string {
  const what = r.newCrew ? `Created crew ${r.crewSlug} with ${r.bots.join(", ")}.` : `Added ${r.bots.join(", ")} to crew ${r.crewSlug}.`;
  const skipped = r.skipped.length > 0 ? ` Not made: ${r.skipped.join("; ")}.` : "";
  return what + (r.started ? " The item was routed again and started." : "") + skipped;
}
