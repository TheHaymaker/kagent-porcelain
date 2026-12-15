/**
 * Workbench's own words, so every screen calls one thing by one name.
 * Brett agreed this list in the teaching and copy audit (lane T3).
 * Use these in new copy; words.test.ts keeps em dashes and arrows out.
 */

/** What an empty value reads as, in a table cell or a details list. */
export const NONE = "None";

/** The one name for each thing a person meets, and the names to avoid. */
export const WORDS = {
  goal: { use: "goal", avoid: ["request", "project"] },
  task: { use: "task", avoid: ["deliverable", "step", "phase", "work item"] },
  item: { use: "item", avoid: ["work item", "ticket"] },
  conversation: { use: "conversation", avoid: ["session", "run", "turn"] },
  agent: { use: "agent", avoid: ["builder agent", "the agent"] },
  bot: { use: "bot", avoid: ["agent"] },
  testVersion: { use: "test version", avoid: ["preview", "live preview", "In preview"] },
  live: { use: "live", avoid: ["production", "online"] },
  refuse: { use: "Refuse", avoid: ["Request changes", "Keep private", "reject"] },
  integration: { use: "integration", avoid: ["work source", "alert source"] },
  connector: { use: "connector", avoid: ["MCP server", "tool server"] },
  crewTemplate: { use: "crew template", avoid: ["preset", "software factory setup"] },
  result: { use: "result", avoid: ["outcome"] },
  activity: { use: "Activity", avoid: ["audit trail", "activity log"] },
  crewBudget: { use: "budget", avoid: ["maker budget", "personal budget"] },
  personLimit: { use: "limit", avoid: ["personal budget", "cap"] },
  botCap: { use: "cap", avoid: ["budget", "limit"] },
  whoCanHelp: { use: "a crew maintainer, or a platform engineer for Workbench setup", avoid: ["the platform team", "your IT team"] },
} as const;

/** What bots are never allowed to do, said the same way everywhere. */
export const BOTS_NEVER = "Bots can never merge, approve, deploy, change access or delete. People do those.";
