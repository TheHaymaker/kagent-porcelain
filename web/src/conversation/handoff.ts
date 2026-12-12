/**
 * The handoff card's words (P1.23): a bot's session hands its work item to
 * another bot, or leaves it for a person, and the receiving session links
 * back. The server derives the links from the item's bot runs and routing
 * decisions (WorkItemService.GetSessionHandoffs).
 */
import type { SessionHandoff } from "@/gen/workbench/v1/ingest_pb";
import type { Tone } from "@/lib/format";

/** The next session's live states, as the server names them. */
export type HandoffState = "starting" | "running" | "succeeded" | "failed" | "could_not_start";

export const STATE_LABEL: Record<HandoffState, string> = {
  starting: "Starting",
  running: "Running",
  succeeded: "Succeeded",
  failed: "Failed",
  could_not_start: "Could not start",
};

export const STATE_TONE: Record<HandoffState, Tone> = {
  starting: "info",
  running: "info",
  succeeded: "success",
  failed: "danger",
  could_not_start: "danger",
};

export function handoffState(s: string): HandoffState {
  return s in STATE_LABEL ? (s as HandoffState) : "starting";
}

/** The bot's name for people: its display name, else its name. */
export function botLabel(name: string, displayName: string): string {
  return displayName || name || "a bot";
}

/** Whether the next session may still change, so the card keeps looking. */
export function handoffLive(h: SessionHandoff | undefined): boolean {
  if (!h || h.leftForPerson) return false;
  const s = handoffState(h.toState);
  return s === "starting" || s === "running";
}

/** The Inbox page for a work item. */
export function inboxLink(workItemId: string): string {
  return `/work-items/${workItemId}`;
}

/** Where the card points: the next session, or the item in the Inbox when there is none to open. */
export function handoffTarget(h: SessionHandoff, workItemId: string): { to: string; label: string; note?: string } {
  const id = h.workItemId || workItemId;
  if (h.leftForPerson) return { to: inboxLink(id), label: "Open in the Inbox" };
  const bot = botLabel(h.toBot, h.toBotDisplayName);
  if (h.toSessionId) return { to: `/c/${h.toSessionId}`, label: `Open ${bot} session` };
  if (handoffState(h.toState) === "could_not_start") {
    return { to: inboxLink(id), label: "Open in the Inbox", note: `${bot} could not start, so a person takes it from here.` };
  }
  return { to: inboxLink(id), label: "Open in the Inbox", note: `${bot} hasn't started a session yet.` };
}

/** Whether a tool call is the bot handing its work item on (mcptools.ToolHandoff), however its server prefixes it. */
export function isHandoffTool(name: string | undefined): boolean {
  return !!name && /(^|[^a-z])work_item_handoff$/.test(name);
}
