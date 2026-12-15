import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { normaliseConfig, setConfig } from "@/config";
import { BotSchema, BotStatus } from "@/gen/workbench/v1/bots_pb";
import { GetMeResponseSchema, Role } from "@/gen/workbench/v1/identity_pb";
import { SessionService } from "@/gen/kagent/api/v1/sessions_pb";
import {
  AssigneeKind,
  BoardColumnSchema,
  BoardSchema,
  DeliverableKind,
  GoalSchema,
  GoalStatus,
  TaskStatus,
  VerificationKind,
  WorkService,
  WorkTaskSchema,
  type AddTasksRequest,
} from "@/gen/workbench/v1/work_pb";
import { peekFirstMessage } from "@/pages/conversation/firstMessage";
import { ME, OTHER } from "@/test/fixtures";
import { renderWithRouter, useServices } from "@/test/render";
import { COLUMNS } from "./logic";
import { WorkBoard } from "./Board";
import { addTaskRequest, assigneeChoices, mayAddTasks, plannerPrompt, taskProblem } from "./goalPlanner";

afterEach(() => setApiTransport(undefined));

const goal = create(GoalSchema, { id: "g1", title: "Census data MCP server", description: "Expose US Census Bureau data", requester: ME, status: GoalStatus.OPEN });
const empty = create(BoardSchema, { goals: [goal], columns: COLUMNS.map((status) => create(BoardColumnSchema, { status })) });

function renderBoard(person = ME, roles: Role[] = [Role.REQUESTER]) {
  setConfig(normaliseConfig({ mock: false, defaultAgent: "workbench/workbench-concierge" }));
  const me = create(GetMeResponseSchema, { person, roles });
  return renderWithRouter(
    <StaticAuthProvider me={me}>
      <WorkBoard scope={{ goalId: "g1" }} />
    </StaticAuthProvider>,
  );
}

describe("goalPlanner logic", () => {
  it("lets the requester, the creator and platform engineers add to an open goal only", () => {
    expect(mayAddTasks(goal, { personId: ME.id, platform: false })).toBe(true);
    expect(mayAddTasks(goal, { personId: OTHER.id, platform: false })).toBe(false);
    expect(mayAddTasks(goal, { personId: OTHER.id, platform: true })).toBe(true);
    expect(mayAddTasks({ ...goal, createdBy: OTHER.id }, { personId: OTHER.id, platform: false })).toBe(true);
    expect(mayAddTasks({ ...goal, status: GoalStatus.DONE }, { personId: ME.id, platform: false })).toBe(false);
  });

  it("offers the builders, and a crew's active bots only on a crew goal", () => {
    const bots = [create(BotSchema, { name: "fix-bot", crewId: "c1", status: BotStatus.ACTIVE }), create(BotSchema, { name: "other-bot", crewId: "c2", status: BotStatus.ACTIVE })];
    expect(assigneeChoices("wb/workbench-concierge", goal, bots).map((c) => c.value)).toEqual(["agent:wb/workbench-builder", "agent:wb/workbench-connector-builder"]);
    expect(assigneeChoices("wb/workbench-concierge", { ...goal, crewId: "c1" }, bots).map((c) => c.value)).toContain("bot:fix-bot");
    expect(assigneeChoices("wb/workbench-concierge", { ...goal, crewId: "c1" }, bots).map((c) => c.value)).not.toContain("bot:other-bot");
    expect(assigneeChoices("", goal, [])).toEqual([]);
  });

  it("builds one sign-off task, a connector deliverable for the connector builder", () => {
    expect(taskProblem({ title: " ", instructions: "", assignee: "agent:wb/workbench-builder" })).toMatch(/title/);
    const req = addTaskRequest("g1", { title: "Build it", instructions: "Population by county", assignee: "agent:wb/workbench-connector-builder" });
    expect(req.goalId).toBe("g1");
    expect(req.tasks).toHaveLength(1);
    expect(req.tasks![0]).toMatchObject({ title: "Build it", assignee: "wb/workbench-connector-builder", assigneeKind: AssigneeKind.AGENT, verificationKind: VerificationKind.NONE, deliverable: DeliverableKind.CONNECTOR });
    expect(addTaskRequest("g1", { title: "Fix", instructions: "", assignee: "bot:fix-bot" }).tasks![0]).toMatchObject({ assignee: "fix-bot", assigneeKind: AssigneeKind.BOT });
  });

  it("asks the chat agent to add to this goal, not make a new one", () => {
    const text = plannerPrompt(goal, "Start with population", false);
    expect(text).toContain("Census data MCP server");
    expect(text).toContain("Expose US Census Bureau data");
    expect(text).toContain("Start with population");
    expect(text).toContain("goalId g1");
  });
});

describe("an empty goal's board", () => {
  it("explains where tasks come from and adds one inline", async () => {
    const added = create(WorkTaskSchema, { id: "t1", goalId: "g1", title: "Build the connector", status: TaskStatus.READY, assignee: "workbench/workbench-connector-builder", assigneeKind: AssigneeKind.AGENT, verificationKind: VerificationKind.NONE });
    const addTasks = vi.fn(async (_req: AddTasksRequest) => ({ tasks: [added] }));
    useServices((r) =>
      r.service(WorkService, {
        async *watchBoard() {
          yield { board: empty };
          await new Promise(() => {});
        },
        addTasks,
      }),
    );
    renderBoard();
    expect(await screen.findByRole("heading", { name: "No tasks yet" })).toBeInTheDocument();
    expect(screen.getByText(/Nothing starts until you press Start/)).toBeInTheDocument();
    // No empty columns while there is nothing to put in them.
    expect(screen.queryByRole("listitem", { name: /Ready/ })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Add a task" }));
    fireEvent.click(screen.getByRole("button", { name: "Add task" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/title/);
    fireEvent.change(screen.getByLabelText("Task"), { target: { value: "Build the connector" } });
    fireEvent.change(screen.getByLabelText("Who does it"), { target: { value: "agent:workbench/workbench-connector-builder" } });
    fireEvent.click(screen.getByRole("button", { name: "Add task" }));
    await waitFor(() => expect(addTasks).toHaveBeenCalled());
    expect(addTasks.mock.calls[0]![0].tasks[0]).toMatchObject({ title: "Build the connector", assignee: "workbench/workbench-connector-builder", deliverable: DeliverableKind.CONNECTOR });
    const ready = await screen.findByRole("listitem", { name: /Ready/ });
    expect(within(ready).getByRole("article", { name: "Build the connector" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Add to this goal" })).toBeInTheDocument();
  });

  it("opens a planning chat with the Concierge about this goal", async () => {
    const createSession = vi.fn(async () => ({ session: { id: "s-plan" } }));
    useServices((r) => {
      r.service(WorkService, {
        async *watchBoard() {
          yield { board: empty };
          await new Promise(() => {});
        },
      });
      r.service(SessionService, { createSession } as never);
    });
    renderBoard();
    fireEvent.change(await screen.findByLabelText(/Anything the plan should know/), { target: { value: "County level first" } });
    fireEvent.click(screen.getByRole("button", { name: "Open the chat" }));
    await waitFor(() => expect(createSession).toHaveBeenCalled());
    expect(createSession.mock.calls[0]).toBeDefined();
    expect((createSession.mock.calls[0] as unknown[])[0]).toMatchObject({ agent: { namespace: "workbench", name: "workbench-concierge" } });
    await waitFor(() => expect(peekFirstMessage("s-plan")).toContain("goalId g1"));
    expect(peekFirstMessage("s-plan")).toContain("County level first");
  });

  it("shows no planner to someone who can't add to the goal", async () => {
    useServices((r) =>
      r.service(WorkService, {
        async *watchBoard() {
          yield { board: empty };
          await new Promise(() => {});
        },
      }),
    );
    renderBoard(OTHER);
    expect(await screen.findByText(/0 of 0 tasks done/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add a task" })).toBeNull();
  });
});
