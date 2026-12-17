/**
 * Where an act in the Activity record came from (P5.12). A person's act
 * shows where they were; a bot's or Workbench's own act shows what set it
 * off. The server sends one of these for every event, old rows included.
 */
export const SURFACES = [
  { id: "web", label: "Web", hint: "A person, in the web app", engineer: false },
  { id: "mobile", label: "Mobile", hint: "A person, in the phone app", engineer: false },
  { id: "teams", label: "Teams", hint: "A person, in Teams", engineer: false },
  { id: "mcp", label: "/mcp", hint: "A person's own MCP client", engineer: true },
  { id: "wb", label: "wb", hint: "A person, on the command line", engineer: true },
  { id: "webhook", label: "Webhook", hint: "Work that came in from a connected system", engineer: true },
  { id: "schedule", label: "Schedule", hint: "A schedule or heartbeat", engineer: false },
  { id: "handoff", label: "Handoff", hint: "One bot handing work to another", engineer: false },
  { id: "system", label: "System", hint: "Workbench's own housekeeping", engineer: false },
] as const;

export type SurfaceId = (typeof SURFACES)[number]["id"];

/** The surfaces offered as filters: Maker mode leaves out the technical ones (/mcp, wb, Webhook). */
export function surfaceChoices(maker: boolean): (typeof SURFACES)[number][] {
  return SURFACES.filter((s) => !maker || !s.engineer);
}

/** The pill and column label for a surface; an unknown one shows as sent. */
export function surfaceLabel(surface: string): string {
  return SURFACES.find((s) => s.id === surface)?.label ?? surface;
}

export function surfaceHint(surface: string): string {
  return SURFACES.find((s) => s.id === surface)?.hint ?? "";
}

/**
 * The surface an event recorded under an older label shows, for mock mode.
 * The server's mapping (store.CanonicalSurface) knows more; this covers the
 * labels the mock world uses.
 */
export function canonicalSurface(surface: string): string {
  const s = surface.trim().toLowerCase().replace(/^\//, "");
  if (SURFACES.some((x) => x.id === s)) return s;
  if (s === "cli") return "wb";
  if (s === "ios" || s === "android") return "mobile";
  if (s === "" || s === "agent" || s === "approval" || s === "workbench") return "web";
  // Anything else names where work came in from (gitlab, jira, ...).
  return s === "system" || s === "bot" ? "system" : "webhook";
}
