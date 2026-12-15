/** Plain-language names for what an agent's tool calls did. */

export type ToolCategory = "read" | "saved" | "ran" | "deployed" | "showed" | "asked";

export function toolCategory(name: string): ToolCategory {
  const n = name.toLowerCase();
  if (/workbench_show$/.test(n)) return "showed";
  if (/deploy|promote|release|publish/.test(n)) return "deployed";
  if (/(^|_)(read|get|list|fetch|search|find|view|cat|grep|glob|ls|describe|query)(_|$)/.test(n)) return "read";
  if (/(^|_)(write|save|create|update|put|edit|patch|apply|commit|push|mkdir|delete|remove|set)(_|$)/.test(n)) return "saved";
  if (/ask/.test(n)) return "asked";
  return "ran";
}

export const CATEGORY_LABEL: Record<ToolCategory, string> = {
  read: "Read",
  saved: "Saved",
  ran: "Ran",
  deployed: "Deployed",
  showed: "Shared",
  asked: "Asked",
};

/** Where a step stands: only a done step has done what its category says. */
export type StepStatus = "running" | "waiting" | "done" | "failed" | "not_run";

export const STEP_STATUS_LABEL: Record<StepStatus, string> = {
  running: "Running",
  waiting: "Waiting for approval",
  done: "Done",
  failed: "Failed",
  not_run: "Not run",
};

/**
 * The label a step's badge shows: what it did once it is done ("Deployed"),
 * and where it stands until then ("Waiting for approval"), so a deploy that
 * waits for a yes never reads as deployed.
 */
export function stepLabel(name: string, status: StepStatus): string {
  return status === "done" ? CATEGORY_LABEL[toolCategory(name)] : STEP_STATUS_LABEL[status];
}

/** "write_file" → "Write file"; strips an MCP server prefix ("github__create_pr"). */
export function humanToolName(name: string): string {
  if (/workbench_show$/.test(name)) return "Progress update";
  const base = name.includes("__") ? name.split("__").pop() ?? name : name;
  const words = base.replace(/[_\-.]+/g, " ").replace(/([a-z])([A-Z])/g, "$1 $2").trim().toLowerCase();
  return words ? words[0]!.toUpperCase() + words.slice(1) : name;
}

/** The single most telling argument (a path, a URL, a name), for a one-line summary. */
export function argSummary(args: unknown): string | undefined {
  if (!args || typeof args !== "object" || Array.isArray(args)) return undefined;
  const record = args as Record<string, unknown>;
  for (const key of ["path", "file", "filename", "file_path", "url", "name", "app", "app_name", "query", "command", "revision", "bucket"]) {
    const value = record[key];
    if (typeof value === "string" && value !== "") return value.length > 80 ? `${value.slice(0, 77)}…` : value;
  }
  return undefined;
}

/** A step in words a maker reads: what was done, and what is being done now. */
export interface PlainStep {
  done: string;
  doing: string;
}

/** The last part of a path ("src/pages/Home.tsx" → "Home.tsx"), or undefined. */
function fileName(args: unknown): string | undefined {
  if (!args || typeof args !== "object" || Array.isArray(args)) return undefined;
  const a = args as Record<string, unknown>;
  const v = a.path ?? a.file ?? a.file_path ?? a.filename;
  if (typeof v !== "string" || !v.trim()) return undefined;
  return v.trim().split("/").filter(Boolean).at(-1);
}

/**
 * One tool call as a maker reads it in Maker mode: no tool names, commands
 * or paths, only what it means for the app. Engineer mode keeps the tool's
 * own name; the Steps panel keeps the details either way.
 */
export function plainStep(name: string, args?: unknown): PlainStep {
  const n = name.toLowerCase();
  const file = fileName(args);
  if (/workbench_show$/.test(n)) return { done: "Shared an update", doing: "sharing an update" };
  if (/ask/.test(n)) return { done: "Asked you a question", doing: "asking you a question" };
  if (/(^|_)(test|tests|check|lint|verify|typecheck|build)(_|$)/.test(n)) return { done: "Checked the app", doing: "checking the app" };
  const category = toolCategory(name);
  if (category === "deployed") return { done: "Put the new version live", doing: "putting the new version live" };
  if (/(^|_)(git|commit|push|merge|pr|pull_request|branch)(_|$)/.test(n)) return { done: "Saved the work", doing: "saving the work" };
  if (category === "read") {
    if (/search|find|grep|query/.test(n)) return { done: "Looked something up", doing: "looking something up" };
    return file ? { done: `Looked at ${file}`, doing: `looking at ${file}` } : { done: "Looked something up", doing: "looking something up" };
  }
  if (category === "saved") {
    if (/delete|remove/.test(n)) return file ? { done: `Removed ${file}`, doing: `removing ${file}` } : { done: "Tidied up", doing: "tidying up" };
    return file ? { done: `Changed ${file}`, doing: `changing ${file}` } : { done: "Saved changes", doing: "saving changes" };
  }
  return { done: "Worked on the app", doing: "working on the app" };
}

/** A step in plain words, as it stands: done, under way, waiting or stopped. */
export function plainStepText(name: string, args: unknown, status: StepStatus): string {
  const step = plainStep(name, args);
  switch (status) {
    case "done":
      return step.done;
    case "running":
      return step.doing[0]!.toUpperCase() + step.doing.slice(1);
    case "waiting":
      return `Waiting for approval: ${step.doing}`;
    case "failed":
      return `Failed while ${step.doing}`;
    case "not_run":
      return `Stopped before ${step.doing}`;
  }
}
