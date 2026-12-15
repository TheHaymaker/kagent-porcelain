import { afterEach, describe, expect, it } from "vitest";
import { fireEvent, screen, within } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { AppSchema, AppService, AppStatus } from "@/gen/workbench/v1/apps_pb";
import { BotService } from "@/gen/workbench/v1/bots_pb";
import { CrewSchema, CrewService } from "@/gen/workbench/v1/crews_pb";
import { GetMeResponseSchema, Role } from "@/gen/workbench/v1/identity_pb";
import { BoardSchema, GoalSchema, GoalStatus, WorkService } from "@/gen/workbench/v1/work_pb";
import { ME, OTHER } from "@/test/fixtures";
import { renderWithRouter, useServices } from "@/test/render";
import { WorkPage } from "./WorkPage";

afterEach(() => setApiTransport(undefined));

const app = (id: string, name: string, owner = OTHER, status = AppStatus.LIVE) => create(AppSchema, { id, name, owner, status });

describe("WorkPage", () => {
  it("offers every app the person can see, not only apps that already have goals", async () => {
    useServices((r) => {
      r.service(AppService, {
        listApps: async () => ({
          apps: [app("a1", "reading-list"), app("a2", "christmas-gift-list", ME), app("a3", "old-thing", ME, AppStatus.ARCHIVED), app("a4", "payments-ui")],
        }),
      });
      r.service(CrewService, { listCrews: async () => ({ crews: [create(CrewSchema, { id: "c1", name: "Payments" })] }) });
      // The only goal is a crew's, so no app has work yet.
      r.service(WorkService, {
        listGoals: async () => ({ goals: [create(GoalSchema, { id: "g1", title: "Fix CI", crewId: "c1" })] }),
        async *watchBoard() {
          yield { board: create(BoardSchema, {}) };
        },
      });
      r.service(BotService, { listBots: async () => ({ bots: [] }) });
    });
    const me = create(GetMeResponseSchema, { person: ME, roles: [Role.REQUESTER] });
    renderWithRouter(
      <StaticAuthProvider me={me}>
        <WorkPage />
      </StaticAuthProvider>,
    );
    // It opens the newest goal's own board; switching to apps offers the catalogue.
    const kind = await screen.findByLabelText("Board for");
    expect(await screen.findByRole("option", { name: /^Fix CI/ })).toBeInTheDocument();
    expect(kind).toHaveValue("goal");
    fireEvent.change(kind, { target: { value: "app" } });
    const picker = await screen.findByLabelText("App");
    const names = within(picker)
      .getAllByRole("option")
      .map((o) => o.textContent);
    // Their own first, archived apps left out.
    expect(names).toEqual(["christmas-gift-list", "reading-list", "payments-ui"]);
  });

  it("opens on the most recent open goal, even one for the person alone, rather than an empty board", async () => {
    useServices((r) => {
      r.service(AppService, { listApps: async () => ({ apps: [app("a1", "reading-list", ME)] }) });
      r.service(CrewService, { listCrews: async () => ({ crews: [] }) });
      r.service(WorkService, {
        listGoals: async () => ({
          goals: [
            create(GoalSchema, { id: "g-done", title: "Old report", appId: "a1", status: GoalStatus.DONE }),
            create(GoalSchema, { id: "g-mine", title: "Plan the holiday rota", status: GoalStatus.OPEN }),
          ],
        }),
        async *watchBoard(req) {
          yield { board: create(BoardSchema, { goals: req.goalId === "g-mine" ? [create(GoalSchema, { id: "g-mine", title: "Plan the holiday rota", status: GoalStatus.OPEN })] : [] }) };
        },
      });
      r.service(BotService, { listBots: async () => ({ bots: [] }) });
    });
    const me = create(GetMeResponseSchema, { person: ME, roles: [Role.REQUESTER] });
    renderWithRouter(
      <StaticAuthProvider me={me}>
        <WorkPage />
      </StaticAuthProvider>,
    );
    expect(await screen.findByRole("heading", { name: "Plan the holiday rota" })).toBeInTheDocument();
    expect(screen.getByLabelText("Goal")).toHaveValue("g-mine");
    expect(screen.queryByText("No work here yet")).toBeNull();
  });
});
