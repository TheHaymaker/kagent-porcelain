/**
 * Workbench's own helpers by the names people know them by: "the builder"
 * for "builder-gemini" or "workbench/builder", "the planner" for
 * "workbench/planner". Anything else, such as a crew's bot, keeps its name
 * without its namespace.
 */
const HELPERS: [RegExp, string][] = [
  [/concierge/, "the Concierge"],
  [/planner/, "the planner"],
  [/verifier/, "the Verifier"],
  [/reviewer/, "a reviewer"],
  [/tester/, "the tester"],
  [/builder/, "the builder"],
  [/analyst/, "the Analyst"],
];

/** "the builder", "a reviewer", or the name after its last slash. Starts lower case, for use inside a sentence. */
export function helperName(id: string): string {
  const parts = id.split("/");
  const name = parts.pop() || id;
  const namespace = parts.join("/");
  // Only Workbench's own helpers are renamed; a crew's "mr-reviewer" stays itself.
  if (!namespace || namespace === "workbench") {
    const lower = name.toLowerCase();
    for (const [match, label] of HELPERS) if (match.test(lower)) return label;
  }
  return name;
}
