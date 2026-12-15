import { afterEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { BotService } from "@/gen/workbench/v1/bots_pb";
import { GetMeResponseSchema, Role } from "@/gen/workbench/v1/identity_pb";
import {
  AssigneeKind,
  BoardColumnSchema,
  BoardSchema,
  CheckSchema,
  GoalSchema,
  TaskStatus,
  VerificationKind,
  VerificationOutcome,
  WorkService,
  WorkTaskSchema,
  type Board,
  type RecordVerificationRequest,
  type StartTaskRequest,
} from "@/gen/workbench/v1/work_pb";
import { ME, OTHER } from "@/test/fixtures";
import { renderWithRouter, useServices } from "@/test/render";
import { COLUMNS } from "./logic";
import { WorkBoard } from "./Board";
import { STALE_MS } from "./useBoard";

afterEach(() => setApiTransport(undefined));

const goal = create(GoalSchema, { id: "g1", title: "Weekly summary", requester: ME, appId: "app1" });
const ready = create(WorkTaskSchema, { id: "t-ready", goalId: "g1", title: "Post to Teams", status: TaskStatus.READY, verificationKind: VerificationKind.NONE, assignee: "workbench/builder", assigneeKind: AssigneeKind.AGENT });
const signoff = create(WorkTaskSchema, { id: "t-sign", goalId: "g1", title: "Pick the colours", status: TaskStatus.AWAITING_VERIFICATION, verificationKind: VerificationKind.NONE, attempts: 1 });
const failed = create(WorkTaskSchema, {
  id: "t-failed",
  goalId: "g1",
  title: "Try it in preview",
  status: TaskStatus.FAILED,
  assignee: "ci-watcher",
  assigneeKind: AssigneeKind.BOT,
  verificationKind: VerificationKind.VERIFIER,
  attempts: 2,
  maxAttempts: 2,
  sessionId: "sess-9",
  lastError: "Totals show NaN",
  verification: {
    attempt: 2,
    outcome: VerificationOutcome.FAILED,
    checks: [
      create(CheckSchema, {
        kind: VerificationKind.VERIFIER,
        passed: false,
        summary: "Totals show NaN",
        recordedBy: "agent:workbench/verifier",
        evidence: { evidence: [{ ref: "sha256:aa", kind: "screenshot", caption: "Totals row", url: "https://preview.example.com/totals" }, { kind: "screenshot", caption: "Bad link", url: "javascript:alert(1)" }] },
      }),
    ],
  },
});

function board(...tasks: (typeof ready)[]): Board {
  return create(BoardSchema, { goals: [goal], columns: COLUMNS.map((status) => create(BoardColumnSchema, { status, tasks: tasks.filter((t) => t.status === status) })) });
}

function renderBoard(roles: Role[], person = ME) {
  const me = create(GetMeResponseSchema, { person, roles });
  return renderWithRouter(
    <StaticAuthProvider me={me}>
      <WorkBoard scope={{ appId: "app1" }} />
    </StaticAuthProvider>,
  );
}

describe("WorkBoard", () => {
  it("draws tasks in status columns, with the check, its outcome and its https evidence only", async () => {
    useServices((r) => {
      r.service(WorkService, { async *watchBoard() { yield { board: board(ready, failed) }; } });
      r.service(BotService, { listBots: async () => ({ bots: [{ id: "bot_ci", name: "ci-watcher" }] }) });
    });
    renderBoard([Role.REQUESTER]);
    const failedCol = await screen.findByRole("listitem", { name: /Failed/ });
    const card = within(failedCol).getByRole("article", { name: "Try it in preview" });
    expect(within(card).getByText("Attempt 2 of 2")).toBeInTheDocument();
    expect(within(card).getByText("Failed")).toBeInTheDocument();
    expect(within(card).getByRole("link", { name: "Open conversation" })).toHaveAttribute("href", "/c/sess-9");
    expect(await within(card).findByRole("link", { name: "ci-watcher" })).toHaveAttribute("href", "/bots/bot_ci");
    fireEvent.click(within(card).getByText(/^Details/));
    expect(within(card).getByRole("link", { name: /Totals row/ })).toHaveAttribute("href", "https://preview.example.com/totals");
    expect(within(card).getByText("Bad link").closest("a")).toBeNull();
    expect(within(card).getByRole("button", { name: "Retry" })).toBeInTheDocument();
  });

  it("shows a task waiting on its automatic retry as such, with the error in plain words", async () => {
    const retrying = create(WorkTaskSchema, {
      ...failed,
      id: "t-retry",
      title: "Create the project",
      status: TaskStatus.READY,
      attempts: 1,
      maxAttempts: 3,
      lastError: "gitlab_create_project: GitLab upstream returned HTTP 409: User is not allowed to import projects",
    });
    useServices((r) => {
      r.service(WorkService, { async *watchBoard() { yield { board: board(retrying) }; } });
      r.service(BotService, { listBots: async () => ({ bots: [] }) });
    });
    renderBoard([Role.REQUESTER]);
    const card = await screen.findByRole("article", { name: "Create the project" });
    expect(within(card).getByText("Attempt 1 of 3 failed. It will try again.")).toBeInTheDocument();
    expect(within(card).getByText(/couldn't create the GitLab project/)).toBeInTheDocument();
    // The failed attempt's sign-off belongs to that attempt, not to the one coming.
    expect(within(card).queryByText("Failed")).not.toBeInTheDocument();
    expect(within(card).getByText(/HTTP 409/).closest("details")).not.toBeNull();
  });

  it("starts a ready task and moves it to Running without waiting for the next push", async () => {
    const startTask = vi.fn(async (req: StartTaskRequest) => ({ task: { ...ready, id: req.taskId, status: TaskStatus.RUNNING, sessionId: "s-new" } }));
    useServices((r) =>
      r.service(WorkService, {
        async *watchBoard() {
          yield { board: board(ready) };
          await new Promise(() => {});
        },
        startTask,
      }),
    );
    renderBoard([Role.REQUESTER]);
    fireEvent.click(await screen.findByRole("button", { name: "Start" }));
    await waitFor(() => expect(startTask).toHaveBeenCalled());
    expect(startTask.mock.calls[0]![0]).toMatchObject({ taskId: "t-ready" });
    const running = await screen.findByRole("listitem", { name: /Running/ });
    expect(await within(running).findByRole("article", { name: "Post to Teams" })).toBeInTheDocument();
  });

  it("lets the requester sign off a task with no agent check", async () => {
    const record = vi.fn(async (req: RecordVerificationRequest) => ({ task: { ...signoff, status: req.passed ? TaskStatus.DONE : TaskStatus.FAILED } }));
    useServices((r) => r.service(WorkService, { async *watchBoard() { yield { board: board(signoff) }; }, recordVerification: record }));
    renderBoard([Role.REQUESTER]);
    fireEvent.click(await screen.findByRole("button", { name: "Sign off" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByLabelText("Kind of check")).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: "Sign off" }));
    await waitFor(() => expect(record).toHaveBeenCalled());
    expect(record.mock.calls[0]![0]).toMatchObject({ taskId: "t-sign", kind: VerificationKind.NONE, passed: true });
  });

  it("offers no actions to someone the goal is not for, and every action to a platform engineer", async () => {
    useServices((r) => r.service(WorkService, { async *watchBoard() { yield { board: board(ready, signoff) }; } }));
    const { unmount } = renderBoard([Role.REQUESTER], OTHER);
    await screen.findByRole("article", { name: "Post to Teams" });
    expect(screen.queryByRole("button", { name: "Start" })).toBeNull();
    expect(screen.queryByRole("button", { name: /Sign off|Record check/ })).toBeNull();
    unmount();

    renderBoard([Role.REQUESTER, Role.PLATFORM_ENGINEER], OTHER);
    expect(await screen.findByRole("button", { name: "Start" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Record check" })).toBeInTheDocument();
  });

  it("says nothing when the watch first drops, says the board may be out of date after 30 seconds, and clears it once it reconnects", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      let calls = 0;
      let down = true;
      useServices((r) =>
        r.service(WorkService, {
          async *watchBoard() {
            const n = ++calls;
            if (n > 1 && down) throw new ConnectError("upstream reset", Code.Unavailable);
            yield { board: board(ready) };
            if (n === 1) throw new ConnectError("upstream reset", Code.Unavailable);
            await new Promise(() => {});
          },
        }),
      );
      renderBoard([Role.REQUESTER]);
      await screen.findByRole("article", { name: "Post to Teams" });
      await act(() => vi.advanceTimersByTimeAsync(1000));
      expect(screen.queryByText(/stopped updating/)).toBeNull();
      expect(screen.queryByText(/Check your connection/)).toBeNull();

      await act(() => vi.advanceTimersByTimeAsync(STALE_MS + 5000));
      expect(await screen.findByText("This board stopped updating, so it may be out of date.")).toBeInTheDocument();
      expect(screen.getByRole("article", { name: "Post to Teams" })).toBeInTheDocument();

      // The next watch opens and stays open: the notice goes.
      down = false;
      fireEvent.click(screen.getByRole("button", { name: "Reconnect" }));
      await waitFor(() => expect(screen.queryByText(/stopped updating/)).toBeNull());
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("teaching the board (T1-4, T1-6)", () => {
  it("says under each column what its tasks wait on, and leaves Failed and Cancelled out while empty", async () => {
    useServices((r) => r.service(WorkService, { async *watchBoard() { yield { board: board(ready) }; } }));
    renderBoard([Role.REQUESTER]);
    await screen.findByRole("article", { name: "Post to Teams" });
    const waiting = screen.getByRole("listitem", { name: /^Waiting/ });
    expect(waiting).toHaveAccessibleDescription("Waits for an earlier task");
    expect(within(waiting).getByText("None")).toBeInTheDocument();
    expect(screen.getByRole("listitem", { name: /^Ready/ })).toHaveAccessibleDescription("Can start. Press Start.");
    expect(screen.getByRole("listitem", { name: /^Being checked/ })).toHaveAccessibleDescription("Finished, now being checked");
    expect(screen.queryByRole("listitem", { name: /^Failed/ })).toBeNull();
    expect(screen.queryByRole("listitem", { name: /^Cancelled/ })).toBeNull();
    expect(screen.queryByText("Nothing here")).toBeNull();
  });

  it("shows Failed once a task is in it, with what to do", async () => {
    useServices((r) => r.service(WorkService, { async *watchBoard() { yield { board: board(failed) }; } }));
    renderBoard([Role.REQUESTER]);
    expect(await screen.findByRole("listitem", { name: /^Failed/ })).toHaveAccessibleDescription("Didn't pass. Retry or cancel it.");
    expect(screen.queryByRole("listitem", { name: /^Cancelled/ })).toBeNull();
  });

  it("explains agents and bots beside who is doing a task", async () => {
    useServices((r) => r.service(WorkService, { async *watchBoard() { yield { board: board(ready) }; } }));
    renderBoard([Role.REQUESTER]);
    const card = await screen.findByRole("article", { name: "Post to Teams" });
    expect(within(card).getByRole("button", { name: "What agents and bots are" })).toHaveAccessibleDescription(
      "Agents are Workbench's own helpers: planner, builder, tester, reviewer and Verifier. Bots belong to your crew and do one job each.",
    );
  });
});
