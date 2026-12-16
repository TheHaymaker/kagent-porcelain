import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { setApiTransport } from "@/api/transport";
import {
  IntegrationService,
  IntegrationSetupSchema,
  IntegrationSetupStatus,
  IntegrationSetupStepState,
  IntegrationSetupWayIn,
} from "@/gen/workbench/v1/integrations_pb";
import { renderWithRouter, useServices } from "@/test/render";
import { A2uiSurface } from "./Renderer";
import { addByHandLink, planWords } from "./SetupCard";
import { SurfaceStore } from "./store";

afterEach(() => setApiTransport(undefined));

const plan = { tokenName: "workbench-payments", tokenRole: "developer", tokenScopes: ["api"], tokenDays: 90, secretName: "gitlab-token" };

type SetupInit = MessageInitShape<typeof IntegrationSetupSchema>;

function run(init: SetupInit = {}) {
  const base: SetupInit = {
    id: "set_1",
    url: "https://gitlab.com/platform/api/-/merge_requests/3",
    baseUrl: "https://gitlab.com",
    target: "platform/api",
    crewId: "crew_1",
    crewSlug: "payments",
    wayIn: IntegrationSetupWayIn.MANUAL,
    plan,
    status: IntegrationSetupStatus.OFFERED,
    steps: [
      { key: "add_by_hand", label: "Add platform/api on the Integrations page", state: IntegrationSetupStepState.PENDING },
      { key: "check", label: "Workbench checks the connection", state: IntegrationSetupStepState.PENDING },
    ],
    canCancel: true,
  };
  return create(IntegrationSetupSchema, { ...base, ...init } as SetupInit);
}

function card() {
  const store = new SurfaceStore();
  store.apply([
    { createSurface: { surfaceId: "s", catalogId: "https://workbench.dev/catalogs/workbench/v1/catalog.json" } },
    { updateComponents: { surfaceId: "s", components: [{ id: "root", component: "SetupCard", setupId: "set_1", title: "agent title" }] } },
  ]);
  return renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
}

describe("SetupCard", () => {
  it("says the plan in plain words", () => {
    expect(planWords("platform/api", create(IntegrationSetupSchema, { plan }).plan)).toEqual([
      "A project token named workbench-payments for platform/api, with the Developer role and the api scope, lasting 90 days.",
      "It is stored for the crew's bots as the secret gitlab-token, and is never shown in chat.",
      "The webhook is added under your own GitLab sign-in.",
    ]);
    expect(addByHandLink({ url: "https://gitlab.com/a/b", crewId: "crew_1" })).toBe("/integrations?add=https%3A%2F%2Fgitlab.com%2Fa%2Fb&crew=crew_1");
  });

  it("draws a run by hand from the server, with a link to add it and Cancel", async () => {
    let asked = "";
    let cancelled = "";
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegrationSetup(req) {
          asked = req.id;
          return { setup: run() };
        },
        cancelIntegrationSetup(req) {
          cancelled = req.id;
          return {
            setup: run({
              status: IntegrationSetupStatus.CANCELLED,
              canCancel: false,
              steps: [{ key: "add_by_hand", label: "Add platform/api on the Integrations page", state: IntegrationSetupStepState.SKIPPED }],
            }),
          };
        },
      }),
    );
    card();
    expect(await screen.findByText("platform/api")).toBeInTheDocument();
    expect(asked).toBe("set_1");
    expect(screen.queryByText("agent title")).toBeNull();
    expect(screen.getByText("Not started")).toBeInTheDocument();
    expect(screen.getByText("For crew payments")).toBeInTheDocument();
    expect(screen.getByRole("list", { name: "Steps" }).children).toHaveLength(2);
    expect(screen.getByText(/can't sign in to gitlab.com for you yet/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Add it on Integrations" })).toHaveAttribute(
      "href",
      "/integrations?add=https%3A%2F%2Fgitlab.com%2Fplatform%2Fapi%2F-%2Fmerge_requests%2F3&crew=crew_1",
    );
    // A by-hand run shows no token plan: Workbench makes nothing.
    expect(screen.queryByText("What Workbench will make")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Cancel setup" }));
    expect(await screen.findByText("Cancelled")).toBeInTheDocument();
    expect(cancelled).toBe("set_1");
    expect(screen.queryByRole("button", { name: "Cancel setup" })).toBeNull();
    expect(screen.queryByRole("link", { name: "Add it on Integrations" })).toBeNull();
  });

  it("shows the plan of a Connect run, and the integration once finished", async () => {
    let status = IntegrationSetupStatus.OFFERED;
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegrationSetup() {
          return {
            setup: run({
              wayIn: IntegrationSetupWayIn.CONNECT,
              status,
              canCancel: status === IntegrationSetupStatus.OFFERED,
              integrationId: status === IntegrationSetupStatus.FINISHED ? "int_1" : "",
              tokenExpiresOn: status === IntegrationSetupStatus.FINISHED ? "2027-03-16" : "",
            }),
          };
        },
      }),
    );
    const { unmount } = card();
    expect(await screen.findByText("What Workbench will make")).toBeInTheDocument();
    expect(screen.getByText(/named workbench-payments/)).toBeInTheDocument();
    unmount();
    status = IntegrationSetupStatus.FINISHED;
    card();
    expect(await screen.findByRole("link", { name: "Open the integration" })).toHaveAttribute("href", "/integrations/int_1");
    expect(screen.getByText(/lasts until 2027-03-16/)).toBeInTheDocument();
    expect(screen.queryByText("What Workbench will make")).toBeNull();
  });

  it("lets a maintainer start a Connect run in a window of its own", async () => {
    let started = "";
    const popup = { opener: {} as unknown, location: { href: "" }, close: vi.fn() };
    const open = vi.spyOn(window, "open").mockReturnValue(popup as unknown as Window);
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegrationSetup() {
          return { setup: run({ wayIn: IntegrationSetupWayIn.CONNECT, canStart: true }) };
        },
        startIntegrationSetup(req) {
          started = req.id;
          return {
            setup: run({ wayIn: IntegrationSetupWayIn.CONNECT, status: IntegrationSetupStatus.STARTED, canStart: true }),
            signInUrl: "https://gitlab.com/oauth/authorize?client_id=app-1&state=set_1.x",
          };
        },
      }),
    );
    card();
    fireEvent.click(await screen.findByRole("button", { name: "Start" }));
    expect(open).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(popup.location.href).toBe("https://gitlab.com/oauth/authorize?client_id=app-1&state=set_1.x"));
    expect(started).toBe("set_1");
    expect(popup.opener).toBeNull();
    expect(await screen.findByRole("button", { name: "Sign in again" })).toBeInTheDocument();
    open.mockRestore();
  });

  it("tells a member who presses Start", async () => {
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegrationSetup() {
          return { setup: run({ wayIn: IntegrationSetupWayIn.CONNECT, canStart: false }) };
        },
      }),
    );
    card();
    expect(await screen.findByText("A maintainer of the crew presses Start and signs in to GitLab.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Start" })).toBeNull();
  });

  it("says when the run can't be loaded", async () => {
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegrationSetup() {
          throw new Error("no such setup");
        },
      }),
    );
    card();
    await waitFor(() => expect(screen.getByText(/Couldn't load the setup/)).toBeInTheDocument());
  });
});
