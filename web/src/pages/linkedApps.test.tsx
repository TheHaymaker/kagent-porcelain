import { afterEach, describe, expect, it } from "vitest";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Route, Routes } from "react-router";
import { setApiTransport } from "@/api/transport";
import { linkable, nameFromProject } from "@/apps/LinkProjectDialog";
import { AppOrigin, AppStatus } from "@/gen/workbench/v1/apps_pb";
import { IntegrationKind, type Integration } from "@/gen/workbench/v1/integrations_pb";
import { DANA, makeApp } from "@/mock/world";
import { renderMockPage, useMockWorld } from "@/test/render";
import { AppDetailPage } from "./AppDetailPage";
import { AppsPage } from "./AppsPage";

afterEach(() => setApiTransport(undefined));

const LINKED = makeApp({
  id: "app_sample",
  name: "workbench-sample",
  origin: AppOrigin.LINKED,
  status: AppStatus.LIVE,
  owner: DANA,
  scaffold: "",
  crewId: "crew_finance",
  crewName: "Finance apps",
  workItemCount: 20,
  repositoryUrl: "https://gitlab.com/acme/workbench-sample",
});

describe("linking a project as an app (P5.1)", () => {
  it("offers only GitLab projects the person manages, with a crew and no app", () => {
    const base = { kind: IntegrationKind.GITLAB, canManage: true, crewId: "crew_a", appId: "" } as Integration;
    expect(linkable(base)).toBe(true);
    expect(linkable({ ...base, kind: IntegrationKind.JIRA })).toBe(false);
    expect(linkable({ ...base, canManage: false })).toBe(false);
    expect(linkable({ ...base, crewId: "" })).toBe(false);
    expect(linkable({ ...base, appId: "app_1" })).toBe(false);
  });

  it("suggests the name the server takes from the project path", () => {
    expect(nameFromProject("acme/sub/My_App.v2")).toBe("my-app-v2");
    expect(nameFromProject("group/9lives")).toBe("lives");
  });

  it("links a project from Made and opens the new app", async () => {
    const world = useMockWorld();
    renderMockPage(
      <Routes>
        <Route path="/made" element={<AppsPage />} />
        <Route path="/made/:appId" element={<AppDetailPage />} />
      </Routes>,
      "/made",
      "/*",
    );
    await userEvent.click(await screen.findByRole("button", { name: "Link a project" }));
    const dialog = await screen.findByRole("dialog", { name: "Link a project" });
    const project = await within(dialog).findByLabelText("Project");
    expect(within(project).getAllByRole("option").length).toBeGreaterThan(0);
    await userEvent.type(within(dialog).getByLabelText("App name (optional)"), "reminders-repo");
    await userEvent.click(within(dialog).getByRole("button", { name: "Link project" }));

    expect(await screen.findByRole("heading", { level: 1, name: "reminders-repo" })).toBeInTheDocument();
    const app = [...world.apps.values()].find((a) => a.name === "reminders-repo");
    expect(app?.origin).toBe(AppOrigin.LINKED);
    expect(app?.crewId).not.toBe("");
    expect(app?.status).toBe(AppStatus.LIVE);
  });

  it("shows a linked project's crew, contact and inbox on Made", async () => {
    const world = useMockWorld();
    world.apps.set(LINKED.id, LINKED);
    renderMockPage(<AppsPage />, "/made", "/made");
    const tile = (await screen.findByRole("link", { name: "workbench-sample" })).closest("article")!;
    expect(within(tile).getByText("Linked repo")).toBeInTheDocument();
    expect(within(tile).getByText(/Finance apps · contact Dana Lee/)).toBeInTheDocument();
    expect(within(tile).getByText("20 items")).toBeInTheDocument();
    expect(within(tile).getByRole("link", { name: /Repository/ })).toHaveAttribute("href", "https://gitlab.com/acme/workbench-sample");
    expect(within(tile).queryByText("Not deployed yet")).toBeNull();
  });

  it("never offers to deploy a linked project", async () => {
    const world = useMockWorld();
    world.apps.set(LINKED.id, LINKED);
    renderMockPage(<AppDetailPage />, `/made/${LINKED.id}`, "/made/:appId");
    expect(await screen.findByRole("heading", { name: "Linked project" })).toBeInTheDocument();
    expect(screen.getByText(/Workbench doesn't deploy it/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "20 items in the Inbox" })).toHaveAttribute("href", "/inbox");
    expect(screen.getByText("Contact")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Request production" })).toBeNull();
    expect(screen.queryByRole("heading", { name: "Deployment history" })).toBeNull();
    expect(screen.queryByRole("heading", { name: "Where it runs" })).toBeNull();
  });
});
