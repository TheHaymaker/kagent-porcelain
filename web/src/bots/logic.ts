/**
 * Bot forms: the tools a crew's bot may be given, the autonomy dial within
 * the crew's ceiling (ADR 0021), and the computed "Takes work from" line
 * (decision 16).
 */
import type { Bot, BotTemplate, BotWorkSource } from "@/gen/workbench/v1/bots_pb";
import type { CrewToolGrant } from "@/gen/workbench/v1/crews_pb";

export type Autonomy = "suggest" | "draft" | "ready";
export const AUTONOMY_LEVELS: Autonomy[] = ["suggest", "draft", "ready"];
/** Each level's name, as the dial and every screen show it. */
export const AUTONOMY_TITLE: Record<Autonomy, string> = { suggest: "Suggest", draft: "Draft", ready: "Ready" };
/** What each level lets a bot do, said the same way everywhere (T3-15). */
export const AUTONOMY_WHAT: Record<Autonomy, string> = {
  suggest: "Comments only",
  draft: "Opens draft merge requests on its own branch",
  ready: "Also marks its merge request ready for review when checks pass",
};
export const AUTONOMY_LABEL: Record<Autonomy, string> = {
  suggest: `Suggest: ${AUTONOMY_WHAT.suggest.toLowerCase()}`,
  draft: `Draft: ${AUTONOMY_WHAT.draft.toLowerCase()}`,
  ready: `Ready: ${AUTONOMY_WHAT.ready.toLowerCase()}`,
};
/** A crew that has set no ceiling may go up to draft. */
export const DEFAULT_CEILING: Autonomy = "draft";

export function rank(level: string): number {
  return AUTONOMY_LEVELS.indexOf((level || "suggest") as Autonomy);
}

/** The levels a crew's ceiling allows. */
export function levelsWithin(ceiling: string): Autonomy[] {
  const top = rank(ceiling || DEFAULT_CEILING);
  return AUTONOMY_LEVELS.filter((_, i) => i <= (top < 0 ? rank(DEFAULT_CEILING) : top));
}

/** A level brought down to the ceiling. */
export function clampAutonomy(level: string, ceiling: string): Autonomy {
  const allowed = levelsWithin(ceiling);
  const want = (rank(level) < 0 ? "suggest" : level || "suggest") as Autonomy;
  return allowed.includes(want) ? want : (allowed[allowed.length - 1] ?? "suggest");
}

export interface Grant {
  server: string;
  tools: string[];
}

export interface ToolOption {
  tool: string;
  /** The crew may use it. */
  granted: boolean;
  /** The autonomy level it needs, when above suggest. */
  needs?: Autonomy;
}

export interface ServerOptions {
  server: string;
  /** The crew was granted every tool on the server ("*"). */
  whole: boolean;
  tools: ToolOption[];
}

export const key = (server: string, tool: string) => `${server}/${tool}`;

/**
 * The tools a picker offers: every tool the crew was granted by name, the
 * known tools (the template's or the bot's own) of servers granted whole,
 * and, flagged, known tools the crew may not use, so a bot that has them
 * can drop them.
 */
export function toolOptions(crewGrants: readonly CrewToolGrant[], known: readonly Grant[], toolAutonomy: Record<string, string>): ServerOptions[] {
  const out: ServerOptions[] = [];
  const server = (name: string) => {
    let s = out.find((x) => x.server === name);
    if (!s) {
      s = { server: name, whole: false, tools: [] };
      out.push(s);
    }
    return s;
  };
  const allows = (srv: string, tool: string) => crewGrants.some((g) => g.server === srv && (g.tool === "*" || g.tool === tool));
  const add = (srv: string, tool: string) => {
    const s = server(srv);
    if (s.tools.some((t) => t.tool === tool)) return;
    const needs = toolAutonomy[tool] as Autonomy | undefined;
    s.tools.push({ tool, granted: allows(srv, tool), needs: needs && rank(needs) > 0 ? needs : undefined });
  };
  for (const g of crewGrants) {
    if (g.tool === "*") server(g.server).whole = true;
    else add(g.server, g.tool);
  }
  for (const g of known) for (const t of g.tools) add(g.server, t);
  return out.filter((s) => s.whole || s.tools.length > 0);
}

/** The tools of grants the crew allows and the level permits: what a new bot starts with. */
export function allowedSelection(options: ServerOptions[], grants: readonly Grant[], autonomy: string): Set<string> {
  const ok = new Set<string>();
  for (const s of options) for (const t of s.tools) if (t.granted && (!t.needs || rank(t.needs) <= rank(autonomy))) ok.add(key(s.server, t.tool));
  return new Set(grants.flatMap((g) => g.tools.map((t) => key(g.server, t))).filter((k) => ok.has(k)));
}

/** The selected tools as grants, one per server, in the picker's order. */
export function grantsOf(options: ServerOptions[], selected: ReadonlySet<string>): Grant[] {
  const out: Grant[] = [];
  for (const s of options) {
    const tools = s.tools.filter((t) => selected.has(key(s.server, t.tool))).map((t) => t.tool);
    if (tools.length > 0) out.push({ server: s.server, tools });
  }
  return out;
}

/** "Takes work from", one entry per source, in words. */
export function describeWorkSource(w: BotWorkSource): string {
  switch (w.kind) {
    case "integration":
      return `Default bot of integration ${w.name}`;
    case "rule":
      return `Routing rule ${w.name}`;
    case "default_rule":
      return "The routing rules' catch-all: everything no rule matches";
    default:
      return w.name;
  }
}

/** A bot's agent in its crew's namespace: the template's Agent, which the bot pack deploys to every crew. */
export function agentInCrew(templateAgent: string, namespace: string): string {
  const name = templateAgent.includes("/") ? templateAgent.slice(templateAgent.indexOf("/") + 1) : templateAgent;
  return namespace && name ? `${namespace}/${name}` : templateAgent;
}

/** The dial's three tiles (ADR 0021): what each level lets a bot do. */
export const DIAL: { id: Autonomy; title: string; description: string }[] = AUTONOMY_LEVELS.map((id) => ({ id, title: AUTONOMY_TITLE[id], description: AUTONOMY_WHAT[id] }));

/** The Agent's name without its namespace. */
function agentName(agent: string): string {
  return agent.includes("/") ? agent.slice(agent.indexOf("/") + 1) : agent;
}

/**
 * What each built-in template does, for people (T5-13). A template's goal is
 * written to the bot, so screens show this first and the goal under
 * "Instructions". Keyed by template name, which is also its Agent's name.
 */
export const TEMPLATE_SUMMARY: Record<string, string> = {
  "agent-builder": "Helps people in the crew make a bot of their own, and checks it fits the crew before they import it.",
  analyst: "Answers questions about company data with read-only queries, as tables and charts.",
  "approval-reviewer": "Takes a first look at the crew's approval requests and passes the risky ones to a person.",
  "ci-watcher": "Explains a failed pipeline to the people who own the change, and suggests a fix.",
  concierge: "Turns what you want done into a goal you can start, and tells you how it's going.",
  "connector-builder": "Builds a read-only connector from a request and opens it as a draft merge request for review.",
  "dependency-maintainer": "Reports outdated and unsafe packages each week and suggests upgrades.",
  designer: "Suggests layouts for design items and reviews the screens in draft merge requests.",
  "docs-writer": "Points out where the crew's documentation no longer matches the code.",
  implementer: "Turns issues into draft merge requests for people to review, or into goals for bigger work.",
  "mr-reviewer": "Gives each merge request a first review against the crew's lessons. It never approves or merges.",
  "oncall-investigator": "Looks into alerts without changing anything, and leaves notes for the next shift.",
  "review-panel": "Reviews one merge request when asked, on its own, and backs each finding with evidence.",
  "review-panel-oss": "Reviews one merge request when asked, on its own, and backs each finding with evidence.",
  triage: "Sorts each new item and hands it to the crew bot that fits, or leaves it for a person.",
};

/** The people's summary of a template, or of the template a bot runs, when there is one. */
export function templateSummary(agentOrName: string): string | undefined {
  return TEMPLATE_SUMMARY[agentName(agentOrName)];
}

/**
 * The template a bot was made from, when it can be told: the bot runs the
 * template's Agent (the bot pack deploys `<crew namespace>/<template>`). The
 * bot's record does not keep its template.
 */
export function templateOf(bot: Bot, templates: readonly BotTemplate[]): BotTemplate | undefined {
  const mine = agentName(bot.spec?.agent ?? "");
  return mine ? templates.find((t) => agentName(t.spec?.agent ?? "") === mine) : undefined;
}

export interface DialChange {
  level: Autonomy;
  grants: Grant[];
  /** Picker keys (server/tool) the change adds and removes. */
  added: string[];
  removed: string[];
}

/**
 * What moving the dial does to a bot's tools, as the Tools picker does: the
 * tools above the new level go, since the server refuses them. Going up, the
 * tools its template has for the levels it passes come back, where the crew
 * allows them (without the crew's grants or a template, nothing is added).
 */
export function dialChange(
  current: readonly Grant[],
  from: string,
  level: Autonomy,
  toolAutonomy: Record<string, string>,
  crewGrants?: readonly CrewToolGrant[],
  templateGrants?: readonly Grant[],
): DialChange {
  const needs = (tool: string) => rank(toolAutonomy[tool] || "suggest");
  const fits = (tool: string) => needs(tool) <= rank(level);
  const removed: string[] = [];
  const grants: Grant[] = current.map((g) => {
    for (const t of g.tools) if (!fits(t)) removed.push(key(g.server, t));
    return { server: g.server, tools: g.tools.filter(fits) };
  });
  const added: string[] = [];
  const allows = (server: string, tool: string) => !!crewGrants?.some((g) => g.server === server && (g.tool === "*" || g.tool === tool));
  for (const g of templateGrants ?? []) {
    for (const t of g.tools) {
      // Only what the new level unlocks: a tool a person took away at the old level stays away.
      if (needs(t) <= rank(from) || !fits(t) || !allows(g.server, t)) continue;
      let into = grants.find((x) => x.server === g.server);
      if (!into) {
        into = { server: g.server, tools: [] };
        grants.push(into);
      }
      if (into.tools.includes(t)) continue;
      into.tools.push(t);
      added.push(key(g.server, t));
    }
  }
  return { level, grants: grants.filter((g) => g.tools.length > 0), added, removed };
}
