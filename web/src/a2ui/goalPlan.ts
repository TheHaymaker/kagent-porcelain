/**
 * What the Goal card says about a goal's plan (plan item P2.14): the
 * labelled lines the Concierge writes into the goal's description, and the
 * cost range the server estimates. Pure, so it is tested without rendering.
 */
import type { GetGoalEstimateResponse } from "@/gen/workbench/v1/estimates_pb";
import { money } from "@/lib/format";

export interface GoalWords {
  /** The goal in the person's words. */
  words: string;
  whoSees?: string;
  data?: string;
  approval?: string;
}

const LABELS: [RegExp, keyof GoalWords | "skip"][] = [
  [/^in your words\s*:\s*/i, "words"],
  [/^who sees it\s*:\s*/i, "whoSees"],
  [/^data it touches\s*:\s*/i, "data"],
  [/^(needs an approval|approvals?)\s*:\s*/i, "approval"],
  // The card lists the deliverables itself, from the goal's tasks.
  [/^what you'll get\s*:\s*/i, "skip"],
];

/**
 * Reads a goal's description as the Concierge writes it: one labelled line
 * each for "In your words", "Who sees it", "Data it touches" and
 * "Approval". A line with no label belongs to the words, so a plain
 * description is shown whole.
 */
export function readGoalWords(description: string): GoalWords {
  const out: GoalWords = { words: "" };
  const plain: string[] = [];
  for (const line of description.split("\n")) {
    const text = line.trim();
    if (!text) continue;
    const hit = LABELS.find(([re]) => re.test(text));
    if (!hit) {
      plain.push(text);
      continue;
    }
    const value = text.replace(hit[0], "").trim();
    if (hit[1] === "skip" || !value) continue;
    if (hit[1] === "words") plain.unshift(value);
    else out[hit[1]] = value;
  }
  out.words = plain.join(" ");
  return out;
}

/** "$0.80 to $1.20", "About $1.20", or "" when there is nothing to go on. */
export function costRange(lowCents: bigint, highCents: bigint): string {
  if (highCents <= 0n) return "";
  return lowCents >= highCents ? `About ${money(highCents)}` : `${money(lowCents)} to ${money(highCents)}`;
}

export interface EstimateWords {
  /** The range, or that there is none yet. */
  value: string;
  /** What the range leaves out or rests on. */
  note: string;
}

/** The Estimated cost row; undefined when the goal names no deliverable. */
export function estimateWords(e: GetGoalEstimateResponse | undefined): EstimateWords | undefined {
  if (!e || e.deliverables.length === 0) return undefined;
  const known = e.deliverables.filter((d) => d.pastRuns > 0);
  if (known.length === 0) return { value: "No estimate yet", note: "Nothing like this has finished here before, so there is nothing to estimate from." };
  const runs = known.reduce((n, d) => n + d.pastRuns, 0);
  const basis = `An estimate from ${runs === 1 ? "1 finished piece of work" : `${runs} finished pieces of work`} like this, not a quote.`;
  if (e.complete) return { value: costRange(e.lowCents, e.highCents), note: basis };
  const missing = e.deliverables.length - known.length;
  return {
    value: `${costRange(e.lowCents, e.highCents)} or more`,
    note: `${basis} It doesn't include ${missing === 1 ? "1 part, because nothing like it has" : `${missing} parts, because nothing like them has`} been made here yet.`,
  };
}
