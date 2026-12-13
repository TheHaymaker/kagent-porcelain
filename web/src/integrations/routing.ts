/**
 * Wording for the read-only routing rules on an integration's page (P5.5).
 * The rules live in Git and change by merge request; these only say them
 * in plain words.
 */
import type {
  RoutingMatch,
  RoutingRule,
  RoutingTarget,
} from "@/gen/workbench/v1/ingest_pb";
import { sourceLabel } from "@/work/logic";

const or = (values: readonly string[]) => values.join(" or ");

/** What a rule matches: "GitLab pipeline · state failed · project apps/*". */
export function matchText(match: readonly RoutingMatch[]): string {
  if (!match.length) return "Everything";
  const field = (name: string) =>
    match.find((m) => m.field === name)?.values ?? [];
  const head = [
    or(field("source").map(sourceLabel)),
    or(field("kind").map((k) => k.replace(/_/g, " "))),
  ]
    .filter(Boolean)
    .join(" ");
  const rest = match
    .filter((m) => m.field !== "source" && m.field !== "kind")
    .map(
      (m) =>
        `${m.field === "label" ? "labelled" : m.field === "alertName" ? "alert" : m.field} ${or(m.values)}`,
    );
  return [head || "Any work", ...rest].join(" · ");
}

/** Who a rule sends work to, or that it drops it. */
export function targetText(rule: RoutingRule): string {
  if (rule.action === "ignore") return "Ignored, recorded";
  if (rule.action === "unrouted") return "Waits in the Inbox for a person";
  const t = rule.target;
  const bot = t?.botDisplayName || rule.bot;
  if (!t?.found)
    return `${bot} in ${rule.crew}, which doesn't exist yet: the item waits with Create`;
  return t.status === "active" ? bot : `${bot} (${t.status})`;
}

/** The limits a rule's bot works under: run limit, handoff, autonomy. */
export function limitText(target?: RoutingTarget): string {
  if (!target?.found) return "";
  const out: string[] = [];
  if (target.maxRunsPerMergeRequest > 0)
    out.push(`At most ${target.maxRunsPerMergeRequest} runs per merge request`);
  if (target.handoff) out.push("1 hop to a bot or a person");
  out.push(
    {
      suggest: "Comments only",
      draft: "Draft merge requests, never merges",
      ready: "Can mark merge requests ready, never merges",
    }[target.autonomy] ?? "",
  );
  return out.filter(Boolean).join(" · ");
}

/**
 * The rules worth showing on an integration: those that can match its work
 * first, in file order (the first match wins), then a count of the others.
 */
export function rulesFor(rules: readonly RoutingRule[]): {
  applies: RoutingRule[];
  others: RoutingRule[];
} {
  return {
    applies: rules.filter((r) => r.mayApply),
    others: rules.filter((r) => !r.mayApply),
  };
}

/** The wb command that lists the integration's items from a terminal. */
export function wbCommand(integrationId: string): string {
  return `wb call WorkItemService/ListWorkItems --json '{"integrationId":"${integrationId}"}'`;
}
