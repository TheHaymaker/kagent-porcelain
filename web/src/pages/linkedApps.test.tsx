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
    const row = (await screen.findByRole("link", { name: "workbench-sample" })).closest("tr")!;
    expect(within(row).getByText("Linked repo")).toBeInTheDocument();
    expect(within(row).getByText(/Finance apps · contact Dana Lee/)).toBeInTheDocument();
    expect(within(row).getByText(/20 items in the Inbox/)).toBeInTheDocument();
    expect(within(row).getByRole("link", { name: /Repository/ })).toHaveAttribute("href", "https://gitlab.com/acme/workbench-sample");
    expect(within(row).queryByText(/Preview|Production/)).toBeNull();
  });

  it("never offers to deploy a linked project", async () => {
    const world = useMockWorld();
    world.apps.set(LINKED.id, LINKED);
    renderMockPage(<AppDetailPage />, `/made/${LINKED.id}`, "/made/:appId");
    expect(await screen.findByRole("heading", { name: "Linked project" })).toBeInTheDocument();
    expect(screen.getByText(/Workbench doesn't deploy it/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "20 items in the Inbox" })).toHaveAttribute("href", "/made/app_sample?tab=inbox");
    expect(screen.getByText("Contact")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Request production" })).toBeNull();
    expect(screen.queryByRole("heading", { name: "Deployment history" })).toBeNull();
    expect(screen.queryByRole("heading", { name: "Where it runs" })).toBeNull();
  });

  it("has an Inbox tab on a linked project with the items its repository brought in (P5.2)", async () => {
    const world = useMockWorld();
    // Link the app to an integration of one of the person's crews that already has items.
    const item = world.ops.items.find((w) => w.integrationId && world.ops.myCrews().includes(w.crewId))!;
    const source = world.ops.integrationSource(item.integrationId)!;
    source.appId = LINKED.id;
    const mine = world.ops.items.filter((w) => w.integrationId === source.id);
    world.apps.set(LINKED.id, { ...LINKED, crewId: source.crewId, workItemCount: mine.length });
    renderMockPage(<AppDetailPage />, "/made/app_sample", "/made/:appId");

    const tabs = await screen.findByRole("tablist", { name: "Work on this project" });
    expect(within(tabs).getByRole("tab", { name: "Board" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("heading", { name: "Work" })).toBeInTheDocument();
    await userEvent.click(within(tabs).getByRole("tab", { name: new RegExp(`^Inbox\\s*${mine.length}$`) }));

    const list = await screen.findByRole("list", { name: "Work items for workbench-sample" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(mine.length);
    const first = within(list).getByRole("link", { name: item.title });
    expect(first).toHaveAttribute("href", `/inbox/${item.id}`);
    expect(screen.queryByRole("heading", { name: "Work" })).toBeNull();
    expect(screen.getByRole("link", { name: "Open in the Inbox" })).toHaveAttribute("href", `/inbox?integration=${source.id}`);
    expect(within(screen.getByRole("group", { name: "Who has it" })).getByRole("button", { name: /^All/ })).toHaveTextContent(String(mine.length));
  });

  it("opens the Inbox tab from its address and says when nothing has arrived (P5.2)", async () => {
    const world = useMockWorld();
    world.apps.set(LINKED.id, { ...LINKED, workItemCount: 0 });
    renderMockPage(<AppDetailPage />, "/made/app_sample?tab=inbox", "/made/:appId");
    expect(await screen.findByText("Nothing in the Inbox yet")).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Inbox" })).toHaveAttribute("aria-selected", "true");
  });

  it("has no Inbox tab on an app Workbench built (P5.2)", async () => {
    useMockWorld();
    renderMockPage(<AppDetailPage />, "/made/app_lunch", "/made/:appId");
    expect(await screen.findByRole("heading", { name: "Work" })).toBeInTheDocument();
    expect(screen.queryByRole("tablist", { name: "Work on this project" })).toBeNull();
    // It says what the test and live versions are (T1-13).
    expect(screen.getByRole("heading", { name: "Where it runs" })).toBeInTheDocument();
    expect(screen.getByText(/The test version is for you and your approvers to try\./)).toBeInTheDocument();
  });

  it("shows the repository's routing rules read-only, with the commit in force and why a newer file is not used (P5.16)", async () => {
    const world = useMockWorld();
    world.apps.set(LINKED.id, LINKED);
    world.appRouting.set(LINKED.id, {
      appId: LINKED.id,
      file: ".workbench/routing.yaml",
      inForce: true,
      checked: true,
      commit: "1111111111aaaaaaaaaa",
      commitUrl: "https://gitlab.com/acme/workbench-sample/-/commit/1111111111aaaaaaaaaa",
      rules: [
        { name: "bugs", match: "kind issue; label bug or urgent", action: "route", bot: "implementer" },
        { name: "quiet", match: "kind pipeline; state success", action: "ignore", bot: "" },
      ],
      default: "route to triage",
      problem: 'routing rules:\n  rule "x": crew "payments" is not this repository\'s crew (e2e); leave crew out',
      problemCommit: "2222222222bbbbbbbbbb",
    });
    renderMockPage(<AppDetailPage />, `/made/${LINKED.id}`, "/made/:appId");
    const section = (await screen.findByRole("heading", { name: "Routing" })).closest("section")!;
    const table = await within(section).findByRole("table");
    expect(within(table).getByRole("row", { name: /bugs kind issue; label bug or urgent implementer/ })).toBeInTheDocument();
    expect(within(table).getByRole("row", { name: /quiet .* Ignored/ })).toBeInTheDocument();
    expect(within(table).getByRole("row", { name: /Anything else .* triage/ })).toBeInTheDocument();
    expect(within(section).getByRole("link", { name: /11111111/ })).toHaveAttribute("href", expect.stringContaining("/-/commit/1111111111aaaaaaaaaa"));
    expect(within(section).getByText(/The newest file \(commit 22222222\) is not in use/)).toBeInTheDocument();
    expect(within(section).getByText(/The rules below stay in force/)).toBeInTheDocument();
    expect(within(section).getByText(/is not this repository's crew/)).toBeInTheDocument();
    // Read-only: nothing here edits the rules.
    expect(within(section).queryByRole("textbox")).toBeNull();
    await userEvent.click(within(section).getByRole("button", { name: "Check again" }));
    expect(await within(section).findByRole("table")).toBeInTheDocument();
  });

  it("says the central rules apply when the repository has no routing file", async () => {
    const world = useMockWorld();
    world.apps.set(LINKED.id, LINKED);
    world.appRouting.set(LINKED.id, { appId: LINKED.id, file: ".workbench/routing.yaml", checked: true });
    renderMockPage(<AppDetailPage />, `/made/${LINKED.id}`, "/made/:appId");
    expect(await screen.findByText(/This repository has no \.workbench\/routing\.yaml, so Workbench's central rules route its items/)).toBeInTheDocument();
    expect(screen.queryByRole("table", { name: /Routing rules/ })).toBeNull();
  });
});
