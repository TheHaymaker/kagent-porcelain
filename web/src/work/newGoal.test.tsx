import { afterEach, describe, expect, it } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { AppSchema, AppService, AppStatus } from "@/gen/workbench/v1/apps_pb";
import { BotSchema, BotService, BotStatus } from "@/gen/workbench/v1/bots_pb";
import { CrewRole, CrewSchema, CrewService } from "@/gen/workbench/v1/crews_pb";
import { GetMeResponseSchema, Role } from "@/gen/workbench/v1/identity_pb";
import { AssigneeKind, BoardSchema, GoalSchema, VerificationKind, WorkService, type CreateGoalRequest } from "@/gen/workbench/v1/work_pb";
import { WorkPage } from "@/pages/WorkPage";
import { ME, OTHER } from "@/test/fixtures";
import { useServices } from "@/test/render";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { assignableBots, defaultGoalFor, goalForChoices, goalProblem, goalRequest, type NewGoal } from "./newGoal";

afterEach(() => setApiTransport(undefined));

const APPS = [
  create(AppSchema, { id: "a1", name: "gift-list", owner: ME, status: AppStatus.LIVE }),
  create(AppSchema, { id: "a2", name: "reading-list", owner: OTHER, status: AppStatus.LIVE }),
  create(AppSchema, { id: "a3", name: "old-thing", owner: ME, status: AppStatus.ARCHIVED }),
];
const CREWS = [
  create(CrewSchema, { id: "c1", name: "E2E", callerRole: CrewRole.MEMBER }),
  create(CrewSchema, { id: "c2", name: "Payments" }),
  create(CrewSchema, { id: "c3", name: "Old crew", callerRole: CrewRole.MAINTAINER, archived: true }),
];
const BOTS = [
  create(BotSchema, { id: "b1", name: "fix-bot", crewId: "c1", status: BotStatus.ACTIVE }),
  create(BotSchema, { id: "b2", name: "draft-bot", crewId: "c1", status: BotStatus.DRAFT }),
  create(BotSchema, { id: "b3", name: "pay-bot", crewId: "c2", status: BotStatus.ACTIVE }),
];
const draft = (over: Partial<NewGoal> = {}): NewGoal => ({ title: "Fix flaky tests", description: "The login test fails one run in five.", goalFor: "", crewId: "", plan: "builder", bot: "", autoStart: false, ...over });

describe("new goal logic", () => {
  it("offers the person's own apps and crews, and any crew to a platform engineer", () => {
    expect(goalForChoices(APPS, CREWS, ME.id, false).map((c) => c.value)).toEqual(["", "app:a1", "crew:c1"]);
    expect(goalForChoices(APPS, CREWS, ME.id, true).map((c) => c.value)).toEqual(["", "app:a1", "crew:c1", "crew:c2"]);
  });

  it("prefills the board's app or crew only when the person may set its goals", () => {
    const choices = goalForChoices(APPS, CREWS, ME.id, false);
    expect(defaultGoalFor({ appId: "a1" }, choices)).toBe("app:a1");
    expect(defaultGoalFor({ crewId: "c1" }, choices)).toBe("crew:c1");
    expect(defaultGoalFor({ appId: "a2" }, choices)).toBe("");
    expect(defaultGoalFor({ crewId: "c2" }, choices)).toBe("");
    expect(defaultGoalFor({}, choices)).toBe("");
  });

  it("gives a task only to the crew's active bots", () => {
    expect(assignableBots(BOTS, "c1").map((b) => b.name)).toEqual(["fix-bot"]);
    expect(assignableBots(BOTS, "")).toEqual([]);
  });

  it("builds the request for each way of starting", () => {
    expect(goalRequest(draft({ title: "  Fix flaky tests ", goalFor: "app:a1" }))).toMatchObject({ title: "Fix flaky tests", appId: "a1", crewId: "", builderPhases: true, autoStart: false, tasks: [] });
    expect(goalRequest(draft({ goalFor: "crew:c1", crewId: "c1", plan: "bot", bot: "fix-bot", autoStart: true }))).toMatchObject({
      appId: "",
      crewId: "c1",
      builderPhases: false,
      autoStart: true,
      tasks: [{ title: "Fix flaky tests", instructions: "The login test fails one run in five.", assigneeKind: AssigneeKind.BOT, assignee: "fix-bot", verificationKind: VerificationKind.NONE }],
    });
    expect(goalRequest(draft({ plan: "empty" }))).toMatchObject({ appId: "", crewId: "", builderPhases: false, tasks: [] });
  });

  it("says what is missing", () => {
    expect(goalProblem(draft({ title: " " }))).toMatch(/title/);
    expect(goalProblem(draft({ plan: "bot" }))).toMatch(/crew/);
    expect(goalProblem(draft({ plan: "bot", goalFor: "crew:c1", crewId: "c1" }))).toMatch(/bot/);
    expect(goalProblem(draft({ plan: "bot", goalFor: "crew:c1", crewId: "c1", bot: "fix-bot" }))).toBeUndefined();
    expect(goalProblem(draft())).toBeUndefined();
  });
});

describe("New goal on the Board", () => {
  function useServed(createGoal: (req: CreateGoalRequest) => void) {
    const goals = [create(GoalSchema, { id: "g1", title: "Fix CI", crewId: "c1" })];
    useServices((r) => {
      r.service(AppService, { listApps: async () => ({ apps: APPS }) });
      r.service(CrewService, { listCrews: async () => ({ crews: CREWS }) });
      r.service(BotService, { listBots: async (req) => ({ bots: BOTS.filter((b) => !req.crewId || b.crewId === req.crewId) }) });
      r.service(WorkService, {
        listGoals: async () => ({ goals }),
        async *watchBoard() {
          yield { board: create(BoardSchema, {}) };
        },
        createGoal: async (req) => {
          createGoal(req);
          const goal = create(GoalSchema, { id: "g2", title: req.title, appId: req.appId, crewId: req.crewId });
          goals.unshift(goal);
          return { goal };
        },
      });
    });
  }
  const page = (path: string) =>
    render(
      <StaticAuthProvider me={create(GetMeResponseSchema, { person: ME, roles: [Role.REQUESTER] })}>
        <MemoryRouter initialEntries={[path]}>
          <WorkPage />
        </MemoryRouter>
      </StaticAuthProvider>,
    );

  it("creates a goal for the board's crew with one bot task, without a chat", async () => {
    const sent: CreateGoalRequest[] = [];
    useServed((req) => sent.push(req));
    page("/board?crew=c1");
    fireEvent.click(await screen.findByRole("button", { name: "Add a goal" }));
    const dialog = await screen.findByRole("dialog", { name: "Add a goal" });
    expect(within(dialog).getByRole("link", { name: "Start in chat" })).toHaveAttribute("href", "/");
    const form = within(dialog);
    // The board's crew is prefilled, and crews the person is not in are not offered.
    await waitFor(() => expect(form.getByLabelText("For")).toHaveValue("crew:c1"));
    expect(within(form.getByLabelText("For")).getAllByRole("option").map((o) => o.textContent)).toEqual(["Just me", "App: gift-list", "Crew: E2E"]);

    // Nothing is sent without a title.
    fireEvent.click(form.getByRole("button", { name: "Create goal" }));
    expect(await form.findByText("Give the goal a title.")).toBeInTheDocument();
    expect(sent).toHaveLength(0);

    fireEvent.change(form.getByLabelText("Title"), { target: { value: "Fix flaky tests" } });
    fireEvent.change(form.getByLabelText("What should be done"), { target: { value: "The login test fails one run in five." } });
    const bot = form.getByRole("radio", { name: /One task for a bot/ });
    await waitFor(() => expect(bot).not.toHaveAttribute("aria-disabled"));
    fireEvent.click(bot);
    // Only the crew's active bots can take it.
    const picker = await form.findByLabelText("Bot");
    await waitFor(() => expect(picker).toHaveValue("fix-bot"));
    expect(within(picker).getAllByRole("option").map((o) => o.textContent)).toEqual(["fix-bot"]);
    // Auto-start is off unless asked for.
    expect(form.getByRole("checkbox", { name: /Start tasks as soon as they are ready/ })).not.toBeChecked();
    fireEvent.click(form.getByRole("button", { name: "Create goal" }));

    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ title: "Fix flaky tests", description: "The login test fails one run in five.", crewId: "c1", appId: "", builderPhases: false, autoStart: false });
    expect(sent[0]!.tasks).toHaveLength(1);
    expect(sent[0]!.tasks[0]).toMatchObject({ assigneeKind: AssigneeKind.BOT, assignee: "fix-bot", verificationKind: VerificationKind.NONE });
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Add a goal" })).not.toBeInTheDocument());
  });

  it("plans with the builder for the person alone, and a bot task needs a crew", async () => {
    const sent: CreateGoalRequest[] = [];
    useServed((req) => sent.push(req));
    // Someone else's app: its board is readable, but its goals are not theirs to set.
    page("/board?app=a2");
    fireEvent.click(await screen.findByRole("button", { name: "Add a goal" }));
    const form = within(await screen.findByRole("dialog", { name: "Add a goal" }));
    expect(form.getByLabelText("For")).toHaveValue("");
    expect(form.getByRole("radio", { name: /One task for a bot/ })).toHaveAttribute("aria-disabled", "true");
    expect(form.getByRole("radio", { name: /Plan it first/ })).toHaveAttribute("aria-checked", "true");
    fireEvent.change(form.getByLabelText("Title"), { target: { value: "A holiday planner" } });
    fireEvent.click(form.getByRole("button", { name: "Create goal" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ title: "A holiday planner", appId: "", crewId: "", builderPhases: true });
    expect(sent[0]!.tasks).toHaveLength(0);
  });

  it("keeps the form open and says why when the server refuses", async () => {
    useServed(() => {
      throw new ConnectError("only the crew's members set its goals", Code.PermissionDenied);
    });
    page("/board?crew=c1");
    fireEvent.click(await screen.findByRole("button", { name: "Add a goal" }));
    const form = within(await screen.findByRole("dialog", { name: "Add a goal" }));
    fireEvent.change(form.getByLabelText("Title"), { target: { value: "Fix flaky tests" } });
    fireEvent.click(form.getByRole("radio", { name: /Start empty/ }));
    fireEvent.click(form.getByRole("button", { name: "Create goal" }));
    expect(await form.findByRole("alert")).toBeInTheDocument();
    expect(form.getByLabelText("Title")).toHaveValue("Fix flaky tests");
  });

  it("says in plain words when the builder isn't set up, and stops offering it", async () => {
    useServed(() => {
      throw new ConnectError("invalid: the builder phase template needs work.phaseAgents.planner and builder in the server configuration", Code.InvalidArgument);
    });
    page("/board?crew=c1");
    fireEvent.click(await screen.findByRole("button", { name: "Add a goal" }));
    const dialog = await screen.findByRole("dialog", { name: "Add a goal" });
    const form = within(dialog);
    fireEvent.change(form.getByLabelText("Title"), { target: { value: "A holiday planner" } });
    fireEvent.click(form.getByRole("button", { name: "Create goal" }));
    expect(await form.findByText(/Planning with the builder isn't set up in this Workbench yet/)).toBeInTheDocument();
    expect(dialog).not.toHaveTextContent("phaseAgents");
    const builder = form.getByRole("radio", { name: /Plan it first/ });
    expect(builder).toHaveAttribute("aria-disabled", "true");
    expect(builder).toHaveTextContent("Not set up in this Workbench yet");
    expect(form.getByRole("radio", { name: /Start empty/ })).toHaveAttribute("aria-checked", "true");
  });
});
