import { afterEach, describe, expect, it } from "vitest";
import { screen, within } from "@testing-library/react";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { BotService } from "@/gen/workbench/v1/bots_pb";
import { GetMeResponseSchema, Role } from "@/gen/workbench/v1/identity_pb";
import { BoardColumnSchema, BoardSchema, DeliverableKind, GoalSchema, TaskStatus, VerificationKind, WorkService, WorkTaskSchema, type WorkTask } from "@/gen/workbench/v1/work_pb";
import { ME } from "@/test/fixtures";
import { renderWithRouter, useServices } from "@/test/render";
import { WorkBoard } from "./Board";
import { deliverableLanes } from "./deliverables";
import { COLUMNS } from "./logic";

afterEach(() => setApiTransport(undefined));

const task = (title: string, position: number, status: TaskStatus, over: MessageInitShape<typeof WorkTaskSchema> = {}) =>
  create(WorkTaskSchema, { id: `task_${position}_${title.length}`, goalId: "g1", position, title, status, verificationKind: VerificationKind.NONE, assignee: "workbench/builder", ...over });

// A goal with a plan, a report, then an app with two checks on it.
const plan = task("Agree the plan", 1, TaskStatus.DONE);
const report = task("No-shows per office", 2, TaskStatus.DONE, { deliverable: DeliverableKind.REPORT });
const app = task("A page to open", 3, TaskStatus.RUNNING, { deliverable: DeliverableKind.APP, verificationKind: VerificationKind.VERIFIER });
const review = task("Review the page", 4, TaskStatus.PENDING, { verifiesTaskId: app.id, verificationKind: VerificationKind.REVIEWER });
const tryIt = task("Try the page", 5, TaskStatus.PENDING, { verifiesTaskId: app.id, verificationKind: VerificationKind.VERIFIER });
const step = task("Load last month's data", 6, TaskStatus.DONE, { parentId: report.id });
const ALL = [tryIt, plan, app, step, report, review];

describe("deliverableLanes", () => {
  it("gives each deliverable a lane with its checks and steps, in plan order", () => {
    const lanes = deliverableLanes(ALL);
    expect(lanes.map((l) => [l.deliverable?.title ?? "other", l.tasks.map((t) => t.title), l.done])).toEqual([
      ["No-shows per office", ["No-shows per office", "Load last month's data"], 2],
      ["A page to open", ["A page to open", "Review the page", "Try the page"], 0],
      ["other", ["Agree the plan"], 1],
    ]);
  });

  it("has no lanes when no task is a deliverable, and no Other lane when every task is in one", () => {
    expect(deliverableLanes([plan, task("Build", 2, TaskStatus.READY)])).toEqual([]);
    expect(deliverableLanes([app, review]).map((l) => l.id)).toEqual([app.id]);
  });

  it("does not loop on tasks that point at each other", () => {
    const a = task("a", 1, TaskStatus.READY, { id: "a", verifiesTaskId: "b" });
    const b = task("b", 2, TaskStatus.READY, { id: "b", verifiesTaskId: "a" });
    expect(deliverableLanes([a, b, report]).map((l) => l.tasks.length)).toEqual([1, 2]);
  });
});

describe("the Board's deliverable lanes", () => {
  function useShown(tasks: WorkTask[]) {
    const board = create(BoardSchema, {
      goals: [create(GoalSchema, { id: "g1", title: "No-shows dashboard", requester: ME })],
      columns: COLUMNS.map((status) => create(BoardColumnSchema, { status, tasks: tasks.filter((t) => t.status === status).sort((x, y) => x.position - y.position) })),
    });
    useServices((r) => {
      r.service(WorkService, {
        async *watchBoard() {
          yield { board };
        },
      });
      r.service(BotService, { listBots: async () => ({ bots: [] }) });
    });
    renderWithRouter(
      <StaticAuthProvider me={create(GetMeResponseSchema, { person: ME, roles: [Role.REQUESTER] })}>
        <WorkBoard scope={{ goalId: "g1" }} />
      </StaticAuthProvider>,
    );
  }

  it("draws one lane per deliverable, each with its own columns", async () => {
    useShown(ALL);
    const appLane = await screen.findByRole("region", { name: /App\s*A page to open/ });
    expect(within(appLane).getByText("0 of 3 done")).toBeInTheDocument();
    // The app and its two checks are in this lane, in their status columns; the report is not.
    const running = within(appLane).getByRole("listitem", { name: /Running/ });
    expect(within(running).getByRole("heading", { name: "A page to open" })).toBeInTheDocument();
    expect(within(appLane).getByRole("heading", { name: "Try the page" })).toBeInTheDocument();
    expect(within(appLane).queryByRole("heading", { name: "No-shows per office" })).not.toBeInTheDocument();

    const reportLane = screen.getByRole("region", { name: /Report\s*No-shows per office/ });
    expect(within(reportLane).getByText("2 of 2 done")).toBeInTheDocument();
    const other = screen.getByRole("region", { name: /Other tasks/ });
    expect(within(other).getByRole("heading", { name: "Agree the plan" })).toBeInTheDocument();
    // The whole board's count is unchanged.
    expect(screen.getByText(/3 of 6 tasks done/)).toBeInTheDocument();
  });

  it("stays one set of columns when no task is a deliverable", async () => {
    useShown([plan, task("Build", 2, TaskStatus.READY)]);
    expect(await screen.findByRole("heading", { name: "Agree the plan" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /Other tasks/ })).not.toBeInTheDocument();
    expect(screen.getAllByRole("list", { name: "Tasks by status" })).toHaveLength(1);
  });
});
