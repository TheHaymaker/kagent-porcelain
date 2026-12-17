/**
 * The Verifier's run, read from the work ledger (ADR 0008, ADR 0016). The
 * Verifier task's report is the JSON object its prompt answers with:
 * {verdict, url, steps: [{step, expected, result, observed, evidence: [ref]}],
 * evidence: [{ref, kind, caption, url}], summary}. While the task runs, the
 * report holds the steps done so far.
 */
import type { JsonObject, JsonValue } from "@bufbuild/protobuf";
import { TaskStatus, VerificationKind, VerificationOutcome, type Board, type WorkTask } from "@/gen/workbench/v1/work_pb";

export type StepResult = "pass" | "fail" | "blocked" | "running";

export interface VerifierStep {
  step: string;
  expected: string;
  observed: string;
  result: StepResult;
  evidence: VerifierEvidence[];
}

export interface VerifierEvidence {
  ref: string;
  caption: string;
  /** Only a data: image or an https URL; anything else is dropped. */
  image?: string;
}

export interface VerifierRun {
  task: WorkTask;
  live: boolean;
  verdict: "pass" | "fail" | "inconclusive" | "pending";
  summary: string;
  url: string;
  steps: VerifierStep[];
}

const str = (v: JsonValue | undefined): string => (typeof v === "string" ? v : "");
const arr = (v: JsonValue | undefined): JsonValue[] => (Array.isArray(v) ? v : []);
const obj = (v: JsonValue | undefined): JsonObject => (v && typeof v === "object" && !Array.isArray(v) ? (v as JsonObject) : {});

/** An image source the panel may show: a raster or SVG data URL, or https. Never javascript: or http:. */
export function safeImageSrc(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  if (/^data:image\/(png|jpeg|webp|gif|svg\+xml);base64,[A-Za-z0-9+/=]+$/.test(value)) return value;
  try {
    return new URL(value).protocol === "https:" ? value : undefined;
  } catch {
    return undefined;
  }
}

function isVerifierTask(t: WorkTask): boolean {
  return t.phase === "verifier" || (!!t.verifiesTaskId && t.verificationKind === VerificationKind.VERIFIER);
}

/** The most recent Verifier task on a board, with its steps and screenshots. */
export function latestVerifierRun(board: Board | undefined): VerifierRun | undefined {
  if (!board) return undefined;
  const tasks = board.columns.flatMap((c) => c.tasks).filter(isVerifierTask);
  tasks.sort((a, b) => Number((b.startedAt ?? b.updatedAt)?.seconds ?? 0n) - Number((a.startedAt ?? a.updatedAt)?.seconds ?? 0n));
  const task = tasks[0];
  return task ? readRun(task) : undefined;
}

export function readRun(task: WorkTask): VerifierRun {
  // A finished check carries the evidence too; prefer the task's own report.
  const checkEvidence = task.verification?.checks.find((c) => c.kind === VerificationKind.VERIFIER)?.evidence;
  const report = task.report && Object.keys(task.report).length > 0 ? task.report : (checkEvidence ?? {});
  const evidence = new Map<string, VerifierEvidence>();
  for (const e of arr(report.evidence)) {
    const item = obj(e);
    const ref = str(item.ref);
    if (!ref) continue;
    evidence.set(ref, { ref, caption: str(item.caption), image: safeImageSrc(item.image) ?? safeImageSrc(item.url) });
  }
  const live = task.status === TaskStatus.RUNNING;
  const steps: VerifierStep[] = arr(report.steps).map((s) => {
    const step = obj(s);
    const result = str(step.result);
    return {
      step: str(step.step),
      expected: str(step.expected),
      observed: str(step.observed),
      result: result === "pass" || result === "fail" || result === "blocked" ? result : "running",
      evidence: arr(step.evidence)
        .map((r) => evidence.get(str(r)) ?? { ref: str(r), caption: "" })
        .filter((e) => e.ref),
    };
  });
  const verdictRaw = str(report.verdict);
  const outcome = task.verification?.outcome;
  const verdict =
    verdictRaw === "pass" || verdictRaw === "fail" || verdictRaw === "inconclusive"
      ? verdictRaw
      : outcome === VerificationOutcome.PASSED
        ? "pass"
        : outcome === VerificationOutcome.FAILED
          ? "fail"
          : "pending";
  return { task, live, verdict: live ? "pending" : verdict, summary: str(report.summary), url: str(report.url), steps };
}
