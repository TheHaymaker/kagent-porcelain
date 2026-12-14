/**
 * What the Made screen (P2.12) shows for each thing a person or their
 * crews made: its type, its status with the reason for it, and where
 * "Change something" goes.
 */
import { AppOrigin, AppStatus, EnvironmentName, type App } from "@/gen/workbench/v1/apps_pb";
import type { Tone } from "@/lib/format";

/** The filter pills, in order. Reports are scheduled reports (P3.6); connectors have no rows yet. */
export type MadeFilter = "all" | "app" | "report" | "connector" | "linked";

export type MadeType = Exclude<MadeFilter, "all">;

export const MADE_TYPE_LABEL: Record<MadeType, string> = {
  app: "App",
  report: "Report",
  connector: "Connector",
  linked: "Linked repo",
};

export const MADE_FILTERS: { id: MadeFilter; label: string }[] = [
  { id: "all", label: "All" },
  { id: "app", label: "Apps" },
  { id: "report", label: "Reports" },
  { id: "connector", label: "Connectors" },
  { id: "linked", label: "Linked repos" },
];

/** Made lists apps only for now: built ones and linked repositories. */
export function madeType(app: App): MadeType {
  return app.origin === AppOrigin.LINKED ? "linked" : "app";
}

export function madeCounts(apps: App[]): Record<MadeFilter, number> {
  const counts: Record<MadeFilter, number> = { all: apps.length, app: 0, report: 0, connector: 0, linked: 0 };
  for (const a of apps) counts[madeType(a)]++;
  return counts;
}

/** Adds a person's scheduled reports to the pill counts. */
export function withReports(counts: Record<MadeFilter, number>, reports: number): Record<MadeFilter, number> {
  return { ...counts, all: counts.all + reports, report: counts.report + reports };
}

/** Reports whose title, question or source contains the search text. */
export function filterReports<T extends { title: string; question: string; source: string }>(reports: T[], query: string): T[] {
  const q = query.trim().toLowerCase();
  return q ? reports.filter((r) => [r.title, r.question, r.source].some((f) => f.toLowerCase().includes(q))) : reports;
}

export function filterMade(apps: App[], filter: MadeFilter): App[] {
  return filter === "all" ? apps : apps.filter((a) => madeType(a) === filter);
}

export interface MadeStatus {
  label: string;
  tone: Tone;
  /** Why it has that status, or what happens next, in a few words. */
  reason: string;
}

const items = (n: number) => (n === 1 ? "1 item" : `${n} items`);

export function madeStatus(app: App): MadeStatus {
  if (app.status === AppStatus.ARCHIVED) return { label: "Archived", tone: "neutral", reason: "No longer in use." };
  if (app.origin === AppOrigin.LINKED) {
    return {
      label: "Linked",
      tone: "info",
      reason: app.workItemCount > 0 ? `${items(app.workItemCount)} in the Inbox. Deployed by its own pipeline.` : "Nothing in the Inbox yet. Deployed by its own pipeline.",
    };
  }
  const live = app.environments.some((e) => e.name === EnvironmentName.PRODUCTION);
  if (app.pendingApprovalId) {
    return { label: "Waiting for approval", tone: "warning", reason: live ? "A new version is waiting for an approver." : "Production is waiting for an approver." };
  }
  switch (app.status) {
    case AppStatus.BUILDING:
      return { label: "Building", tone: "info", reason: "The builder is working on it." };
    case AppStatus.PREVIEW:
      return { label: "In preview", tone: "info", reason: "Ready to try. Not in production yet." };
    case AppStatus.LIVE:
      return { label: "Live", tone: "success", reason: "In production." };
    case AppStatus.FAILED:
      return { label: "Needs attention", tone: "danger", reason: "The last build or deploy failed." };
    default:
      return { label: "Unknown", tone: "neutral", reason: "" };
  }
}

/**
 * Where "Change something" goes, or undefined when this person can't
 * change it: the conversation that built the app, where the next change is
 * asked for, or the app's own page (a linked repository's board and inbox).
 */
export function changeTarget(app: App, myId: string | undefined): string | undefined {
  if (app.status === AppStatus.ARCHIVED) return undefined;
  if (app.origin === AppOrigin.LINKED) return app.canManage || app.owner?.id === myId ? `/made/${app.id}` : undefined;
  if (app.owner?.id !== myId) return undefined;
  return app.sessionId ? `/c/${app.sessionId}` : `/made/${app.id}`;
}
