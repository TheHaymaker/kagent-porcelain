import { describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { DeliverableEstimateSchema, GetGoalEstimateResponseSchema } from "@/gen/workbench/v1/estimates_pb";
import { costRange, estimateWords, readGoalWords } from "./goalPlan";

describe("readGoalWords", () => {
  it("reads the lines the Concierge labels", () => {
    expect(
      readGoalWords(
        "In your words: a sheet where people put their name down for Friday lunch.\nWhat you'll get: an app.\nWho sees it: your team.\nData it touches: names people enter.\nApproval: going live needs your manager's yes.",
      ),
    ).toEqual({
      words: "a sheet where people put their name down for Friday lunch.",
      whoSees: "your team.",
      data: "names people enter.",
      approval: "going live needs your manager's yes.",
    });
  });

  it("shows a plain description whole", () => {
    expect(readGoalWords("Log supplier issues.\nOne per line.")).toEqual({ words: "Log supplier issues. One per line." });
    expect(readGoalWords("")).toEqual({ words: "" });
  });
});

const estimate = (deliverables: { low: bigint; high: bigint; runs: number }[]) => {
  const known = deliverables.filter((d) => d.runs > 0);
  return create(GetGoalEstimateResponseSchema, {
    deliverables: deliverables.map((d, i) => create(DeliverableEstimateSchema, { taskId: `t${i}`, lowCents: d.low, highCents: d.high, pastRuns: d.runs })),
    lowCents: known.reduce((n, d) => n + d.low, 0n),
    highCents: known.reduce((n, d) => n + d.high, 0n),
    complete: deliverables.length > 0 && known.length === deliverables.length,
  });
};

describe("the estimated cost", () => {
  it("is a range, or about one figure", () => {
    expect(costRange(80n, 120n)).toBe("$0.80 to $1.20");
    expect(costRange(120n, 120n)).toBe("About $1.20");
    expect(costRange(0n, 0n)).toBe("");
  });

  it("is labelled an estimate and says what it rests on", () => {
    const words = estimateWords(estimate([{ low: 80n, high: 120n, runs: 2 }, { low: 30n, high: 30n, runs: 1 }]))!;
    expect(words.value).toBe("$1.10 to $1.50");
    expect(words.note).toBe("An estimate from 3 finished pieces of work like this, not a quote.");
  });

  it("says what it leaves out when a deliverable has nothing to go on", () => {
    const words = estimateWords(estimate([{ low: 80n, high: 120n, runs: 2 }, { low: 0n, high: 0n, runs: 0 }]))!;
    expect(words.value).toBe("$0.80 to $1.20 or more");
    expect(words.note).toMatch(/It doesn't include 1 part, because nothing like it has been made here yet\./);
  });

  it("says there is none yet, and nothing for a goal with no deliverable", () => {
    expect(estimateWords(estimate([{ low: 0n, high: 0n, runs: 0 }]))!.value).toBe("No estimate yet");
    expect(estimateWords(estimate([]))).toBeUndefined();
    expect(estimateWords(undefined)).toBeUndefined();
  });
});
