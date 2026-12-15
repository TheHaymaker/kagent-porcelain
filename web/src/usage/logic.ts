import { humanGroup } from "@/approvals/logic";
import { LimitSubject, type Limit } from "@/gen/workbench/v1/usage_pb";

/** Dollars typed into an amount field, as cents; undefined when not a sum of money. */
export function parseDollars(text: string): bigint | undefined {
  const t = text.trim().replace(/^\$/, "").replace(/,/g, "");
  if (!/^\d+(\.\d{1,2})?$/.test(t)) return undefined;
  const [whole, frac = ""] = t.split(".");
  return BigInt(whole!) * 100n + BigInt(frac.padEnd(2, "0"));
}

/** How a usage row's surface reads on the screen. */
export const SURFACE_LABEL: Record<string, string> = {
  web: "Web app",
  chat: "Chat",
  mcp: "Editor",
  wb: "Command line",
  bot: "Bot",
  webhook: "Webhook",
};

export function surfaceLabel(surface: string): string {
  return SURFACE_LABEL[surface] ?? "not reported";
}

/** "group:finance-leads" → "finance-leads (group)"; a person's ID as it is. */
export function maintainerLabel(m: string): string {
  return m.startsWith("group:") ? `${m.slice("group:".length)} (group)` : m;
}

/**
 * A limit card's label, by the subject's name (ListLimits' subject_name),
 * never its ID: "Finance Systems budget", "implementer cap". Without a name
 * the label says only what kind of limit it is.
 */
export function limitLabel(l: Limit, myId: string | undefined): string {
  const name = l.subjectName.trim();
  switch (l.subject) {
    case LimitSubject.PERSON:
      return l.subjectId === myId ? "Your monthly limit" : name ? `${name}'s limit` : "Personal limit";
    case LimitSubject.TEAM:
      return `${humanGroup(name || l.subjectId)} limit`;
    case LimitSubject.CREW:
      return name ? `${name} budget` : "Crew budget";
    case LimitSubject.BOT:
      return name ? `${name} cap` : "Bot cap";
    case LimitSubject.MAKER:
      return name ? `Your limit in ${name}` : "Your limit in this crew";
    default:
      return name ? `${name} limit` : "Limit";
  }
}
