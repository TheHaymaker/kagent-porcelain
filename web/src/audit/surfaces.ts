/**
 * Where an act in the Activity record came from (P5.12). A person's act
 * shows where they were; a bot's or Workbench's own act shows what set it
 * off. The server sends one of these for every event, old rows included.
 */
export const SURFACES = [
  { id: "web", label: "Web", hint: "A person, in the web app" },
  { id: "mobile", label: "Mobile", hint: "A person, in the phone app" },
  { id: "teams", label: "Teams", hint: "A person, in Teams" },
  { id: "mcp", label: "/mcp", hint: "A person's own MCP client" },
  { id: "wb", label: "wb", hint: "A person, on the command line" },
  { id: "webhook", label: "Webhook", hint: "Work that came in from a connected system" },
  { id: "schedule", label: "Schedule", hint: "A schedule or heartbeat" },
  { id: "handoff", label: "Handoff", hint: "One bot handing work to another" },
  { id: "system", label: "System", hint: "Workbench's own housekeeping" },
] as const;

export type SurfaceId = (typeof SURFACES)[number]["id"];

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
