import { afterEach, describe, expect, it } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { create } from "@bufbuild/protobuf";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { AppOrigin, AppSchema, AppService, AppStatus } from "@/gen/workbench/v1/apps_pb";
import { BotSchema, BotService, BotStatus } from "@/gen/workbench/v1/bots_pb";
import { CrewRole, CrewSchema } from "@/gen/workbench/v1/crews_pb";
import { GetMeResponseSchema, Role } from "@/gen/workbench/v1/identity_pb";
import { WorkItemSchema } from "@/gen/workbench/v1/ingest_pb";
import { GoalSchema, GoalStatus, TaskStatus, WorkService, WorkTaskSchema, type CreateGoalRequest, type Goal, type ListGoalsRequest } from "@/gen/workbench/v1/work_pb";
import { ME, OTHER } from "@/test/fixtures";
import { useServices } from "@/test/render";
import { goalProgress, ItemGoals } from "./ItemGoals";
import { goalForChoices } from "./newGoal";

afterEach(() => setApiTransport(undefined));

const CREWS = [create(CrewSchema, { id: "c1", name: "E2E", callerRole: CrewRole.MEMBER }), create(CrewSchema, { id: "c2", name: "Payments" })];
const APPS = [
  create(AppSchema, { id: "a1", name: "gift-list", owner: ME, status: AppStatus.LIVE, origin: AppOrigin.BUILT }),
  // Linked apps belong to a crew; the owner is only its contact.
  create(AppSchema, { id: "a2", name: "workbench-sample", owner: OTHER, status: AppStatus.LIVE, origin: AppOrigin.LINKED, crewId: "c1" }),
  create(AppSchema, { id: "a3", name: "payments-api", owner: OTHER, status: AppStatus.LIVE, origin: AppOrigin.LINKED, crewId: "c2" }),
];
const ITEM = create(WorkItemSchema, { id: "wi_12", title: "Export fails for large lists", body: "Exports over 500 rows time out.", crewId: "c1", externalId: "#12" });
const task = (id: string, status: TaskStatus) => create(WorkTaskSchema, { id, goalId: "g1", title: id, status });

describe("a linked app in the New goal form", () => {
  it("is offered to its crew's members, with the crew whose bots take its tasks", () => {
    expect(goalForChoices(APPS, CREWS, ME.id, false)).toEqual([
      { value: "", label: "Just me", crewId: "" },
      { value: "app:a1", label: "App: gift-list", crewId: "" },
      { value: "app:a2", label: "App: workbench-sample", crewId: "c1" },
      { value: "crew:c1", label: "Crew: E2E", crewId: "c1" },
    ]);
  });
});

describe("goalProgress", () => {
  it("counts done tasks", () => {
    expect(goalProgress([])).toBe("No tasks yet");
    expect(goalProgress([task("a", TaskStatus.DONE)])).toBe("1 of 1 task done");
    expect(goalProgress([task("a", TaskStatus.DONE), task("b", TaskStatus.RUNNING), task("c", TaskStatus.PENDING)])).toBe("1 of 3 tasks done");
  });
});

describe("ItemGoals", () => {
  function useServed(goals: Goal[], sent: CreateGoalRequest[] = [], listed: ListGoalsRequest[] = []) {
    useServices((r) => {
      r.service(AppService, { listApps: async () => ({ apps: APPS }) });
      r.service(BotService, { listBots: async () => ({ bots: [create(BotSchema, { id: "b1", name: "fix-bot", crewId: "c1", status: BotStatus.ACTIVE })] }) });
      r.service(WorkService, {
        listGoals: async (req) => {
          listed.push(req);
          return { goals };
        },
        getGoal: async (req) => ({ goal: goals.find((g) => g.id === req.id), tasks: req.id === "g1" ? [task("a", TaskStatus.DONE), task("b", TaskStatus.RUNNING)] : [] }),
        createGoal: async (req) => {
          sent.push(req);
          const goal = create(GoalSchema, { id: "g9", title: req.title, appId: req.appId, crewId: req.crewId, sourceWorkItemId: req.sourceWorkItemId, status: GoalStatus.OPEN });
          goals.push(goal);
          return { goal };
        },
      });
    });
  }
  const show = (appId?: string) =>
    render(
      <StaticAuthProvider me={create(GetMeResponseSchema, { person: ME, roles: [Role.REQUESTER] })}>
        <MemoryRouter>
          <ItemGoals item={ITEM} appId={appId} crews={CREWS} />
        </MemoryRouter>
      </StaticAuthProvider>,
    );

  it("lists the item's goals with their progress and links to the boards", async () => {
    const listed: ListGoalsRequest[] = [];
    useServed([create(GoalSchema, { id: "g1", title: "Make exports stream", status: GoalStatus.OPEN, sourceWorkItemId: "wi_12", crewId: "c1" })], [], listed);
    show("a2");
    const goal = await screen.findByRole("link", { name: "Make exports stream" });
    expect(goal).toHaveAttribute("href", "/board?goal=g1");
    expect(await screen.findByText("1 of 2 tasks done")).toBeInTheDocument();
    expect(listed[0]!.sourceWorkItemId).toBe("wi_12");
    expect(screen.getByRole("link", { name: /Board for E2E/ })).toHaveAttribute("href", "/board?crew=c1");
    expect(screen.getByRole("link", { name: /Board for this app/ })).toHaveAttribute("href", "/board?app=a2");
  });

  it("plans a goal from the item with its app, title and text prefilled", async () => {
    const sent: CreateGoalRequest[] = [];
    useServed([], sent);
    show("a2");
    expect(await screen.findByText("No goal has been planned from this item.")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Plan as a goal" }));
    const form = within(await screen.findByRole("dialog", { name: "Plan as a goal" }));
    expect(form.getByLabelText("Title")).toHaveValue("Export fails for large lists");
    expect(form.getByLabelText("What should be done")).toHaveValue("Exports over 500 rows time out.");
    // The item's linked app is prefilled once the apps have loaded, and its crew's bots can take the task.
    await waitFor(() => expect(form.getByLabelText("For")).toHaveValue("app:a2"));
    await waitFor(() => expect(form.getByRole("radio", { name: /One task for a bot/ })).not.toHaveAttribute("aria-disabled"));
    fireEvent.click(form.getByRole("button", { name: "Create goal" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ title: "Export fails for large lists", appId: "a2", crewId: "", sourceWorkItemId: "wi_12", builderPhases: true, autoStart: false });
    // The new goal shows on the item.
    expect(await screen.findByRole("link", { name: "Export fails for large lists" })).toHaveAttribute("href", "/board?goal=g9");
  });

  it("prefills the item's crew when it has no app", async () => {
    useServed([]);
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Plan as a goal" }));
    const form = within(await screen.findByRole("dialog", { name: "Plan as a goal" }));
    await waitFor(() => expect(form.getByLabelText("For")).toHaveValue("crew:c1"));
    expect(screen.queryByRole("link", { name: /Board for this app/ })).not.toBeInTheDocument();
  });
});
