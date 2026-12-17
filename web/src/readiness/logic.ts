import { ReadinessKind, ReadinessStatus, type ReadinessCheck } from "@/gen/workbench/v1/readiness_pb";
import type { Tone } from "@/lib/format";

export const READINESS_STATUS_LABEL: Record<ReadinessStatus, string> = {
  [ReadinessStatus.UNSPECIFIED]: "Unknown",
  [ReadinessStatus.READY]: "Ready",
  [ReadinessStatus.NEEDS_YOU]: "Needs you",
  [ReadinessStatus.OPTIONAL]: "Optional",
};

export const READINESS_STATUS_TONE: Record<ReadinessStatus, Tone> = {
  [ReadinessStatus.UNSPECIFIED]: "neutral",
  [ReadinessStatus.READY]: "success",
  [ReadinessStatus.NEEDS_YOU]: "warning",
  [ReadinessStatus.OPTIONAL]: "neutral",
};

/**
 * Whether only a platform engineer can fix a check: one that stops work
 * and whose fix is to ask one. The server marks those by the fix's label
 * (readiness.go), so "Needs you" isn't shown for something you can't do.
 */
export function needsPlatformEngineer(c: ReadinessCheck): boolean {
  return c.status === ReadinessStatus.NEEDS_YOU && /^ask a platform engineer/i.test(c.fix?.label ?? "");
}

/** A check's status in words: "Needs a platform engineer" where only one can fix it. */
export function checkStatusLabel(c: ReadinessCheck): string {
  return needsPlatformEngineer(c) ? "Needs a platform engineer" : READINESS_STATUS_LABEL[c.status];
}

const SUBJECT_LABEL: Record<ReadinessKind, string> = {
  [ReadinessKind.UNSPECIFIED]: "",
  [ReadinessKind.INTEGRATION]: "Integration",
  [ReadinessKind.CREW]: "Crew",
  [ReadinessKind.BOT]: "Bot",
  [ReadinessKind.ROUTING_RULES]: "",
};

export interface ReadinessGroup {
  key: string;
  title: string;
  checks: ReadinessCheck[];
}

const ORDER = [ReadinessStatus.NEEDS_YOU, ReadinessStatus.OPTIONAL, ReadinessStatus.READY, ReadinessStatus.UNSPECIFIED];

/** Groups checks by what they are about, keeping the server's order of subjects, with what needs you first in each. */
export function groupChecks(checks: ReadinessCheck[]): ReadinessGroup[] {
  const groups: ReadinessGroup[] = [];
  for (const c of checks) {
    const key = `${c.subjectKind}/${c.subjectId}`;
    let g = groups.find((x) => x.key === key);
    if (!g) {
      g = { key, title: [SUBJECT_LABEL[c.subjectKind], c.subjectName].filter(Boolean).join(": "), checks: [] };
      groups.push(g);
    }
    g.checks.push(c);
  }
  for (const g of groups) g.checks.sort((a, b) => ORDER.indexOf(a.status) - ORDER.indexOf(b.status));
  return groups;
}

/** A one-line summary: what the checklist adds up to. */
export function readinessSummary(checks: ReadinessCheck[]): string {
  const needs = checks.filter((c) => c.status === ReadinessStatus.NEEDS_YOU).length;
  if (needs === 0) return "Ready for work.";
  const stops = needs === 1 ? "1 thing stops work." : `${needs} things stop work.`;
  const engineer = checks.filter(needsPlatformEngineer).length;
  if (engineer === 0) return stops;
  if (engineer === needs) return `${stops} A platform engineer needs to fix ${needs === 1 ? "it" : "them"}.`;
  return `${stops} A platform engineer needs to fix ${engineer} of them.`;
}
