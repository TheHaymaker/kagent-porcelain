/**
 * The Inbox (ADR 0021, build plan P1.15): which of three states each work
 * item is in, the one honest line that says why, the counts on the stat
 * cards and the comment Triage posts when it hands an issue on.
 */
import { timestampMs } from "@bufbuild/protobuf/wkt";
import { BotStatus, type Bot, type BotRun } from "@/gen/workbench/v1/bots_pb";
import type { RoutingDecision, WorkItem, WorkItemMergeRequest } from "@/gen/workbench/v1/ingest_pb";
import type { Tone } from "@/lib/format";
import { capitalize } from "./logic";

/**
 * Where an item stands for a person reading the Inbox:
 * - bot: a bot has it (a session works on it, or its start waits for a free slot);
 * - person: it waits for a person (no bot, a bot that could not start, or assigned and not started);
 * - ignored: set aside in Workbench;
 * - routing: just arrived, the routing rules have not decided yet.
 */
export type InboxState = "bot" | "person" | "ignored" | "routing";

export function inboxState(w: WorkItem): InboxState {
  if (w.status === "ignored") return "ignored";
  if (w.status === "received") return "routing";
  if (w.startQueued || (w.status === "started" && !!w.sessionId)) return "bot";
  return "person";
}

/** The badge colour for each state, the same in the list and on the item's page. */
export const INBOX_STATE_TONE: Record<InboxState, Tone> = { bot: "accent", person: "warning", ignored: "neutral", routing: "info" };

/**
 * The server's statuses in plain words, for the Status filter. The list says
 * where an item stands with stateLabel; these are the finer steps behind it.
 */
export const WORK_ITEM_STATUS_LABEL: Record<string, string> = {
  received: "Just arrived",
  routed: "Has a bot, not started",
  started: "Started by a bot",
  unrouted: "No routing rule matched",
  ignored: "Ignored",
  failed: "Couldn't start",
};

export type InboxFilter = "all" | "person" | "bot" | "ignored";
export const INBOX_FILTERS: { id: InboxFilter; label: string }[] = [
  { id: "all", label: "All" },
  { id: "person", label: "Waiting for a person" },
  { id: "bot", label: "With a bot" },
  { id: "ignored", label: "Ignored" },
];

export function matchesFilter(w: WorkItem, f: InboxFilter): boolean {
  return f === "all" || inboxState(w) === f;
}

/** The newest decision for each item, whichever order the list came in. */
export function latestDecisions(decisions: readonly RoutingDecision[]): Map<string, RoutingDecision> {
  const out = new Map<string, RoutingDecision>();
  const at = (d: RoutingDecision) => (d.decidedAt ? timestampMs(d.decidedAt) : 0);
  for (const d of decisions) {
    const had = out.get(d.workItemId);
    if (!had || at(d) >= at(had)) out.set(d.workItemId, d);
  }
  return out;
}

/** The newest handoff for each item: Triage's reason stays the item's reason while the next bot works. */
export function latestHandoffs(decisions: readonly RoutingDecision[]): Map<string, RoutingDecision> {
  return latestDecisions(decisions.filter((d) => d.code === "bot.handoff"));
}

/** The bot a bot's decision came from: rules "handoff:<bot>" and "bot:<bot>". */
export function decidingBot(d: RoutingDecision): string {
  for (const prefix of ["handoff:", "bot:"]) if (d.rule.startsWith(prefix)) return d.rule.slice(prefix.length);
  return "";
}

const isUpper = (c: string | undefined) => !!c && c !== c.toLowerCase() && c === c.toUpperCase();
/** Lower-cases the first letter to go mid-sentence, unless the word is an acronym ("API keys"). */
const lower = (s: string) => {
  const [a, b] = [...s];
  return isUpper(a) && !isUpper(b) ? a!.toLowerCase() + s.slice(a!.length) : s;
};
const sentence = (s: string) => {
  const t = s.trim();
  return t ? capitalize(t.replace(/\.$/, "")) : "";
};

/**
 * The honest reason line (ADR 0020 section 1): the bot's own words when a bot
 * decided (Triage's handoff, its "left for a person" or its ignore), the last
 * error when a start failed, otherwise the routing reason.
 */
export function reasonLine(w: WorkItem, latest: RoutingDecision | undefined, handoff: RoutingDecision | undefined, label: (bot: string) => string): string {
  if (w.status === "failed" && w.lastError) return w.lastError;
  if (w.status === "routed" && !w.sessionId && !w.startQueued && w.lastError) return w.lastError;
  if (w.startQueued) return `Waiting for a free slot for ${label(w.bot)}: at most 5 sessions run at a time for its integration.`;
  const said = (h: RoutingDecision) => `${label(decidingBot(h))}: ${lower(sentence(h.reason))}`;
  const d = latest;
  if (d?.code === "bot.handoff") return said(d);
  if (d && (d.code === "bot.undecided" || d.code === "bot.ignore")) return sentence(d.reason);
  // A later decision (a person restarting it) after a handoff: the handoff still says why this bot has it.
  if (handoff && w.bot && handoff.bot === w.bot && inboxState(w) === "bot") return said(handoff);
  // A crew or bot the rules name that does not exist: the item page asks to create it (P1.24).
  if (d?.reason && w.status === "unrouted" && (d.code === "crew.missing" || d.code === "bot.missing")) return `${sentence(d.reason)}. Open the item to create it.`;
  if (d?.reason) return sentence(d.reason);
  if (w.status === "unrouted") return "No rule matched, and nothing else routed it.";
  return "";
}

/** The status chip's words. */
export function stateLabel(w: WorkItem, label: (bot: string) => string): string {
  switch (inboxState(w)) {
    case "bot":
      return `With ${label(w.bot)}`;
    case "ignored":
      return "Ignored";
    case "routing":
      return "Being routed";
    default:
      return "Waiting for a person";
  }
}

/**
 * Bots made from the Implementer template: their agent is the template's
 * Agent (`<namespace>/implementer`), or, for older bots, their name is.
 */
export function isImplementer(b: Bot): boolean {
  return agentName(b.spec?.agent ?? "") === "implementer" || b.name === "implementer";
}

/** The Agent's name without its namespace. */
export function agentName(agent: string): string {
  return agent.includes("/") ? agent.slice(agent.indexOf("/") + 1) : agent;
}

/**
 * "Draft MRs to review": an open draft merge request, as GitLab last said
 * (P1.21), whose item is not ignored. An item the server sent no merge
 * request for falls back to what the list alone shows: a merge-request item
 * routed to an Implementer bot of its crew, as the Implementer opens drafts
 * only (decision 5).
 */
export function isDraftMrToReview(w: WorkItem, bots: readonly Bot[]): boolean {
  if (w.status === "ignored") return false;
  const mr = w.mergeRequest;
  if (mr) return mr.draft && !mrDone(mr);
  if (w.kind !== "merge_request" || !w.bot) return false;
  if (/^(closed|merged)$/i.test(w.state)) return false;
  return bots.some((b) => b.name === w.bot && b.crewId === w.crewId && isImplementer(b));
}

/** Merged or closed: nothing left to review. */
export function mrDone(mr: WorkItemMergeRequest): boolean {
  return /^(closed|merged)$/i.test(mr.state);
}

/** "Draft MR !58", "MR !58", "MR !58 merged". */
export function mrLabel(mr: WorkItemMergeRequest): string {
  const ref = mr.iid ? `!${mr.iid}` : mr.reference;
  const label = `${mr.draft && !mrDone(mr) ? "Draft MR" : "MR"} ${ref}`;
  return mrDone(mr) ? `${label} ${mr.state.toLowerCase()}` : label;
}

/**
 * The CI watcher's fix attempts on the merge request ("CI watcher: fix 1 of
 * 2"), one line per bot with a run limit there; with every run used and
 * none in progress, the merge request waits for a person.
 */
export function mrRunLines(mr: WorkItemMergeRequest): string[] {
  return mr.runs.map((r) => {
    const who = r.botDisplayName || r.bot;
    if (r.used >= r.limit && !r.running) return `${who}: all ${r.limit} fixes used, a person takes it from here`;
    return `${who}: fix ${r.used} of ${r.limit}${r.running ? ", running" : ""}`;
  });
}

export interface InboxCounts {
  bot: number;
  person: number;
  draftMrs: number;
  ignored: number;
}

/** The counts on the Inbox's stat cards. A draft merge request shown on both its issue and its own item counts once. */
export function inboxCounts(items: readonly WorkItem[], bots: readonly Bot[]): InboxCounts {
  const c: InboxCounts = { bot: 0, person: 0, draftMrs: 0, ignored: 0 };
  const drafts = new Set<string>();
  for (const w of items) {
    const s = inboxState(w);
    if (s === "bot") c.bot++;
    else if (s === "person") c.person++;
    else if (s === "ignored") c.ignored++;
    if (isDraftMrToReview(w, bots)) drafts.add(w.mergeRequest ? w.mergeRequest.url || w.mergeRequest.reference || w.id : w.id);
  }
  c.draftMrs = drafts.size;
  return c;
}

/** What a bot's runs say about an item: the newest run on it, matched by the item's source, kind and id. */
export function progressOf(w: WorkItem, runs: readonly BotRun[]): BotRun | undefined {
  const ref = `${w.source}:${w.kind}:${w.externalId}`;
  return runs.filter((r) => r.triggerRef === ref).sort((a, b) => (b.startedAt ? timestampMs(b.startedAt) : 0) - (a.startedAt ? timestampMs(a.startedAt) : 0))[0];
}

/** Triage bots: those allowed to hand off (only Triage is, decision 12), or one named triage. */
export function isTriage(b: Bot): boolean {
  return !!b.spec?.handoff || b.name === "triage";
}

/**
 * Who "Send to Triage" starts: the crews' active Triage bot when every chosen
 * item's crew has one of the same name, otherwise each item's integration's
 * default bot (an empty name, which the server reads so). Undefined when
 * neither works for every item.
 */
export function triageTarget(items: readonly WorkItem[], bots: readonly Bot[]): { bot: string; label: string } | undefined {
  if (items.length === 0) return undefined;
  const crews = [...new Set(items.map((w) => w.crewId))];
  const names = crews.map((c) => bots.find((b) => b.crewId === c && b.status === BotStatus.ACTIVE && isTriage(b))?.name);
  const first = names[0];
  if (first && names.every((n) => n === first)) {
    const b = bots.find((x) => x.name === first);
    return { bot: first, label: b?.spec?.displayName || first };
  }
  if (items.every((w) => !!w.integrationId)) return { bot: "", label: "each item's default bot" };
  return undefined;
}

/**
 * What Triage posts on the issue when it hands it on (ADR 0021 decision 15),
 * word for word as the server writes it (ingest.HandoffComment).
 */
export function handoffComment(from: string, to: string, reason: string): string {
  // "because The export job" reads badly; "because API keys" must stay.
  const r = lower(reason.trim().replace(/\.+$/, ""));
  return `${from} (Workbench): handed to ${to}, because ${r}. A draft merge request will link here. Anyone on the crew can take it back from the Workbench Inbox.`;
}
