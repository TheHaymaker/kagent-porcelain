/**
 * Labels and small helpers for integrations (ADR 0017): what each kind and
 * status is called on screen, and how a parsed URL is described.
 */
import { Code, ConnectError } from "@connectrpc/connect";
import {
  IntegrationCheckState,
  IntegrationKind,
  IntegrationStatus,
  type ImportOpenIssuesResponse,
  type ParseIntegrationURLResponse,
  type TestIntegrationResponse,
} from "@/gen/workbench/v1/integrations_pb";
import type { Tone } from "@/lib/format";

export const KIND_LABEL: Record<IntegrationKind, string> = {
  [IntegrationKind.UNSPECIFIED]: "Unknown",
  [IntegrationKind.GITLAB]: "GitLab",
  [IntegrationKind.JIRA]: "Jira",
  [IntegrationKind.CLOUD_MONITORING]: "Cloud Monitoring",
  [IntegrationKind.GRAFANA]: "Grafana",
};

export const STATUS_LABEL: Record<IntegrationStatus, string> = {
  [IntegrationStatus.UNSPECIFIED]: "Unknown",
  [IntegrationStatus.WAITING]: "Waiting for first delivery",
  [IntegrationStatus.CONNECTED]: "Connected",
  [IntegrationStatus.NEEDS_ATTENTION]: "Needs attention",
  [IntegrationStatus.DISABLED]: "Off",
};

export const STATUS_TONE: Record<IntegrationStatus, Tone> = {
  [IntegrationStatus.UNSPECIFIED]: "neutral",
  [IntegrationStatus.WAITING]: "info",
  [IntegrationStatus.CONNECTED]: "success",
  [IntegrationStatus.NEEDS_ATTENTION]: "warning",
  [IntegrationStatus.DISABLED]: "neutral",
};

/** Kinds that have a URL to paste. */
export function hasUrl(kind: IntegrationKind): boolean {
  return kind === IntegrationKind.GITLAB || kind === IntegrationKind.JIRA;
}

/** Alert sources: Workbench holds no credential for them and never adds their webhook. */
export function isAlertSource(kind: IntegrationKind): boolean {
  return kind === IntegrationKind.CLOUD_MONITORING || kind === IntegrationKind.GRAFANA;
}

export function hostOf(url: string): string {
  try {
    return new URL(url).host;
  } catch {
    return url;
  }
}

/** Whether a string is an http(s) address or an SSH clone URL, worth asking which kind it is. */
export function looksLikeAddress(url: string): boolean {
  const u = url.trim();
  if (/^[\w.-]+@[\w.-]+:[\w./-]+$/.test(u)) return true;
  try {
    const parsed = new URL(u);
    return (parsed.protocol === "https:" || parsed.protocol === "http:") && !!parsed.host;
  } catch {
    return false;
  }
}

export function isJiraCloud(baseUrl: string): boolean {
  return hostOf(baseUrl).endsWith(".atlassian.net");
}

/** "Jira Cloud site acme.atlassian.net, project OPS" or "GitLab project platform/api on gitlab.com". */
export function describeParse(p: Pick<ParseIntegrationURLResponse, "kind" | "baseUrl" | "target">): string {
  const host = hostOf(p.baseUrl);
  if (p.kind === IntegrationKind.JIRA) return `${isJiraCloud(p.baseUrl) ? "Jira Cloud" : "Jira"} site ${host}, project ${p.target}`;
  if (p.kind === IntegrationKind.GITLAB) return `GitLab project ${p.target} on ${host}`;
  return KIND_LABEL[p.kind];
}

/** What an integration points at, in one line. */
export function targetLabel(i: { kind: IntegrationKind; baseUrl: string; target: string }): string {
  if (i.kind === IntegrationKind.JIRA) return `${i.target} on ${hostOf(i.baseUrl)}`;
  if (i.kind === IntegrationKind.GITLAB) return `${i.target} on ${hostOf(i.baseUrl)}`;
  return "Alerts";
}

/** Where a webhook is added, in the source's own word: "GitLab", "Jira". */
export function sourceName(kind: IntegrationKind): string {
  return KIND_LABEL[kind];
}

/** The service answers Unimplemented when the deployment has no `integrations` configuration. */
export function isNotSetUp(err: unknown): boolean {
  return err instanceof ConnectError && err.code === Code.Unimplemented;
}

/** Shows a secret as dots, keeping nothing of it. */
export function masked(secret: string): string {
  return "•".repeat(Math.min(Math.max(secret.length, 8), 24));
}

/** A test's result as shown: a tone, a heading and one line per check. */
export interface TestSummary {
  tone: "success" | "danger" | "info";
  title: string;
  checks: { state: IntegrationCheckState; message: string }[];
}

/**
 * How a test went. Skipped checks (no token: manual setup) are not failures.
 * A server that predates check states sends only ok and results.
 */
export function summarizeTest(t: Pick<TestIntegrationResponse, "ok" | "results" | "checks" | "outcome">): TestSummary {
  const checks =
    t.checks.length > 0
      ? t.checks.map((c) => ({ state: c.state, message: c.message }))
      : t.results.map((message) => ({ state: t.ok ? IntegrationCheckState.PASSED : IntegrationCheckState.FAILED, message }));
  const outcome = t.outcome !== IntegrationCheckState.UNSPECIFIED ? t.outcome : t.ok ? IntegrationCheckState.PASSED : IntegrationCheckState.FAILED;
  if (outcome === IntegrationCheckState.FAILED) return { tone: "danger", title: "A check failed", checks };
  if (outcome === IntegrationCheckState.SKIPPED) return { tone: "info", title: "Nothing to check: checks skipped", checks };
  const skipped = checks.some((c) => c.state === IntegrationCheckState.SKIPPED);
  return { tone: "success", title: skipped ? "Every check that applies passed" : "Every check passed", checks };
}

/** The work item source an integration's deliveries arrive as. */
export const WORK_ITEM_SOURCE: Record<IntegrationKind, string> = {
  [IntegrationKind.UNSPECIFIED]: "",
  [IntegrationKind.GITLAB]: "gitlab",
  [IntegrationKind.JIRA]: "jira",
  [IntegrationKind.CLOUD_MONITORING]: "cloudmonitoring",
  [IntegrationKind.GRAFANA]: "grafana",
};

const issues = (n: number) => `${n} open issue${n === 1 ? "" : "s"}`;
const wasWere = (n: number) => (n === 1 ? "was" : "were");

/**
 * What an import of a GitLab project's open issues did, for its banner:
 * the headline, then what was left alone and why.
 */
export function describeImport(
  r: Pick<ImportOpenIssuesResponse, "found" | "queued" | "alreadyPresent" | "skipped" | "remaining" | "capped" | "anonymous">,
): { title: string; details: string[] } {
  const title =
    r.found === 0
      ? "GitLab lists no open issues in this project"
      : r.queued === 0
        ? "Nothing new to import: Workbench already has every open issue it can import"
        : `Imported ${issues(r.queued)} as new work items`;
  const details: string[] = [];
  if (r.alreadyPresent > 0 && r.queued > 0)
    details.push(`${r.alreadyPresent} ${wasWere(r.alreadyPresent)} already in Workbench (from the webhook or an earlier import) and left alone.`);
  if (r.skipped > 0) details.push(`${r.skipped} confidential ${r.skipped === 1 ? "issue was" : "issues were"} skipped: the webhook doesn't send them either.`);
  if (r.remaining > 0) details.push(`${r.remaining} more ${wasWere(r.remaining)} not imported yet: one import brings in at most ${r.queued}. Import again for the next.`);
  else if (r.capped) details.push(`The project has more than ${r.found} open issues; only the oldest ${r.found} were looked at.`);
  if (r.anonymous) details.push("No token is stored, so Workbench read the project as a public one.");
  return { title, details };
}
