import { TaskStatus, type WorkTask } from "@/gen/workbench/v1/work_pb";

/**
 * Known failures, as the plain sentence a person reads. A step's raw error
 * is the bot's or a tool's own text (an HTTP status, an upstream message):
 * it stays behind "Full error" for whoever wants it, and the card leads with what
 * happened and who can fix it.
 */
const KNOWN: { test: RegExp; say: string }[] = [
  {
    test: /gitlab[\s\S]*(409|not allowed to (import|create) projects?)|not allowed to (import|create) projects?/i,
    say: "Workbench couldn't create the GitLab project. A platform engineer needs to check its GitLab permissions.",
  },
  {
    test: /gitlab[\s\S]*\b(401|403)\b|gitlab[\s\S]*(forbidden|unauthori[sz]ed|insufficient[_ ]scope)/i,
    say: "GitLab refused Workbench's request. A platform engineer needs to check its GitLab access.",
  },
  {
    test: /bot cap reached/i,
    say: "The bot reached its monthly spending cap. A crew maintainer can raise it.",
  },
  {
    test: /budget spent/i,
    say: "The crew used its monthly budget. A crew maintainer can raise it.",
  },
  {
    test: /deadline exceeded|timed? ?out\b/i,
    say: "The step took too long and was stopped.",
  },
];

/** The plain sentence for a known failure, or undefined for one we don't recognise. */
export function plainTaskError(raw: string): string | undefined {
  const text = raw.trim();
  if (!text) return undefined;
  return KNOWN.find((k) => k.test.test(text))?.say;
}

/**
 * A ready or pending task whose earlier attempt failed and that runs again
 * by itself: the ledger keeps the failed attempt's error and sign-off until
 * the next attempt records its own. A "Not started: …" note is the budget
 * holding the task, not a failed attempt.
 */
export function retryPending(t: WorkTask): boolean {
  return (
    (t.status === TaskStatus.READY || t.status === TaskStatus.PENDING) &&
    t.attempts > 0 &&
    !!t.lastError &&
    !t.lastError.startsWith("Not started:")
  );
}

/** "Attempt 1 of 3 failed. It will try again." */
export function retryLine(t: WorkTask): string {
  const of = t.maxAttempts > 0 ? ` of ${t.maxAttempts}` : "";
  return `Attempt ${t.attempts}${of} failed. It will try again.`;
}
