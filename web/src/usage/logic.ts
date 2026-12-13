/** Dollars typed into an amount field, as cents; undefined when not a sum of money. */
export function parseDollars(text: string): bigint | undefined {
  const t = text.trim().replace(/^\$/, "").replace(/,/g, "");
  if (!/^\d+(\.\d{1,2})?$/.test(t)) return undefined;
  const [whole, frac = ""] = t.split(".");
  return BigInt(whole!) * 100n + BigInt(frac.padEnd(2, "0"));
}

/** How a usage row's surface reads on the screen. */
export const SURFACE_LABEL: Record<string, string> = {
  web: "web",
  chat: "chat",
  mcp: "/mcp",
  wb: "wb",
  bot: "bot",
  webhook: "webhook",
};

export function surfaceLabel(surface: string): string {
  return SURFACE_LABEL[surface] ?? "not reported";
}

/** "group:finance-leads" → "finance-leads (group)"; a person's ID as it is. */
export function maintainerLabel(m: string): string {
  return m.startsWith("group:") ? `${m.slice("group:".length)} (group)` : m;
}
