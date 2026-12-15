import { describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { render, screen } from "@testing-library/react";
import { TaskStatus, WorkTaskSchema } from "@/gen/workbench/v1/work_pb";
import { TaskError } from "./TaskError";
import { plainTaskError, retryLine, retryPending } from "./taskError";

const GITLAB_409 = "gitlab_create_project: GitLab upstream returned HTTP 409: User is not allowed to import projects";

describe("plain task errors (walkthrough copy leftover 3)", () => {
  it("names known failures in plain words", () => {
    expect(plainTaskError(GITLAB_409)).toBe("Workbench couldn't create the GitLab project. A platform engineer needs to check its GitLab permissions.");
    expect(plainTaskError("GitLab upstream returned HTTP 403: Forbidden")).toMatch(/GitLab refused/);
    expect(plainTaskError("crew budget spent: $20.00 of $20.00")).toMatch(/monthly budget/);
    expect(plainTaskError("bot cap reached")).toMatch(/spending cap/);
    expect(plainTaskError("Totals show NaN")).toBeUndefined();
    expect(plainTaskError("")).toBeUndefined();
  });

  it("leads with the plain sentence and keeps the raw text behind Full error", () => {
    render(<TaskError error={GITLAB_409} />);
    expect(screen.getByText(/couldn't create the GitLab project/)).toBeInTheDocument();
    expect(screen.getByText("Full error")).toBeInTheDocument();
    expect(screen.getByText(GITLAB_409).closest("details")).not.toBeNull();
  });

  it("uses the fallback for an unknown error and hides the raw text from makers", () => {
    render(<TaskError error="Totals show NaN" showRaw={false} fallback="This part stopped before it finished." />);
    expect(screen.getByText("This part stopped before it finished.")).toBeInTheDocument();
    expect(screen.queryByText("Totals show NaN")).not.toBeInTheDocument();
  });

  it("tells a task waiting on its automatic retry from one that is only ready", () => {
    const retry = create(WorkTaskSchema, { status: TaskStatus.READY, attempts: 1, maxAttempts: 3, lastError: GITLAB_409 });
    expect(retryPending(retry)).toBe(true);
    expect(retryLine(retry)).toBe("Attempt 1 of 3 failed. It will try again.");
    expect(retryPending(create(WorkTaskSchema, { status: TaskStatus.READY }))).toBe(false);
    expect(retryPending(create(WorkTaskSchema, { status: TaskStatus.READY, attempts: 1, lastError: "Not started: crew budget spent" }))).toBe(false);
    expect(retryPending(create(WorkTaskSchema, { status: TaskStatus.FAILED, attempts: 3, maxAttempts: 3, lastError: GITLAB_409 }))).toBe(false);
  });
});
