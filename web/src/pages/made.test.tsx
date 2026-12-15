import { afterEach, describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { setApiTransport } from "@/api/transport";
import { changeTarget, filterMade, madeCounts, madeStatus, madeType } from "@/apps/made";
import { AppOrigin, AppStatus, EnvironmentName, type App, type Environment } from "@/gen/workbench/v1/apps_pb";
import { DANA, ME, makeApp } from "@/mock/world";
import { renderMockPage, useMockWorld } from "@/test/render";
import { AppsPage } from "./AppsPage";

afterEach(() => setApiTransport(undefined));

const LINKED = makeApp({
  id: "app_sample",
  name: "workbench-sample",
  origin: AppOrigin.LINKED,
  status: AppStatus.LIVE,
  owner: DANA,
  crewId: "crew_finance",
  crewName: "Finance apps",
  workItemCount: 1,
  canManage: true,
  repositoryUrl: "https://gitlab.com/acme/workbench-sample",
});
const app = (init: Partial<App>) => makeApp({ id: "a", name: "a", ...init });
const production = { name: EnvironmentName.PRODUCTION, url: "https://x.apps.example.com" } as Environment;

describe("what Made says about each thing (P2.12)", () => {
  it("types a built app as an app and a linked repository as a linked repo, and counts them", () => {
    const built = makeApp({ id: "a", name: "a" });
    expect(madeType(built)).toBe("app");
    expect(madeType(LINKED)).toBe("linked");
    expect(madeCounts([built, LINKED, built])).toEqual({ all: 3, app: 2, report: 0, connector: 0, linked: 1 });
    expect(filterMade([built, LINKED], "linked")).toEqual([LINKED]);
    expect(filterMade([built, LINKED], "report")).toEqual([]);
    expect(filterMade([built, LINKED], "all")).toHaveLength(2);
  });

  it("gives each status a reason", () => {
    expect(madeStatus(app({ status: AppStatus.BUILDING }))).toMatchObject({ label: "Building", tone: "info" });
    expect(madeStatus(app({ status: AppStatus.PREVIEW })).reason).toBe("Ready to try. Not live yet.");
    expect(madeStatus(app({ status: AppStatus.LIVE }))).toMatchObject({ label: "Live", tone: "success", reason: "People are using it." });
    expect(madeStatus(app({ status: AppStatus.FAILED }))).toMatchObject({ label: "Needs attention", tone: "danger" });
    expect(madeStatus(app({ status: AppStatus.ARCHIVED })).label).toBe("Archived");
    expect(madeStatus(app({ status: AppStatus.PREVIEW, pendingApprovalId: "ap_1" }))).toMatchObject({
      label: "Waiting for approval",
      reason: "Going live is waiting for an approver.",
    });
    expect(madeStatus(app({ status: AppStatus.LIVE, pendingApprovalId: "ap_1", environments: [production] })).reason).toBe("A new version is waiting for an approver.");
    expect(madeStatus(LINKED)).toMatchObject({ label: "Linked", reason: "1 item in the Inbox. Deployed by its own pipeline." });
    expect(madeStatus({ ...LINKED, workItemCount: 0 }).reason).toMatch(/^Nothing in the Inbox yet/);
  });

  it("sends Change something to the conversation that built the app, for its owner only", () => {
    const mine = app({ owner: ME, sessionId: "s_1" });
    expect(changeTarget(mine, ME.id)).toBe("/c/s_1");
    expect(changeTarget({ ...mine, sessionId: "" }, ME.id)).toBe("/made/a");
    expect(changeTarget(mine, DANA.id)).toBeUndefined();
    expect(changeTarget({ ...mine, status: AppStatus.ARCHIVED }, ME.id)).toBeUndefined();
    expect(changeTarget(LINKED, ME.id)).toBe("/made/app_sample");
    expect(changeTarget({ ...LINKED, canManage: false }, ME.id)).toBeUndefined();
    expect(changeTarget({ ...LINKED, canManage: false }, DANA.id)).toBe("/made/app_sample");
  });
});

describe("the Made screen (P2.12)", () => {
  it("opens on the Linked repos filter from its address (P5.2)", async () => {
    const world = useMockWorld();
    world.apps.set(LINKED.id, LINKED);
    renderMockPage(<AppsPage />, "/made?type=linked", "/made");
    const rows = within(await screen.findByRole("table", { name: "Made" })).getAllByRole("row");
    expect(rows).toHaveLength(2);
    expect(screen.getByRole("button", { name: /^Linked repos/ })).toHaveAttribute("aria-pressed", "true");
  });

  it("lists what was made in a table with a type, the people, a status with its reason, and a link to the Library", async () => {
    const world = useMockWorld();
    world.apps.set(LINKED.id, LINKED);
    renderMockPage(<AppsPage />, "/made", "/made");

    expect(screen.getByRole("heading", { level: 1, name: "Made" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Library" })).toHaveAttribute("href", "/library");

    const table = await screen.findByRole("table", { name: "Made" });
    expect(table.closest(".table-wrap")).not.toBeNull();
    const row = within(table).getByRole("link", { name: "lunch-poll" }).closest("tr")!;
    expect(within(row).getByText("App")).toBeInTheDocument();
    expect(within(row).getByText(/Ava Chen · updated/)).toBeInTheDocument();
    expect(within(row).getAllByText("Live")).toHaveLength(2);
    expect(within(row).getByText("People are using it.")).toBeInTheDocument();
    expect(within(row).getByRole("link", { name: "Change something in lunch-poll" })).toBeInTheDocument();
    expect(within(row).getByRole("link", { name: /Live/ })).toHaveAttribute("href", "https://lunch-poll.apps.example.com/");
  });

  it("shows one thumbnail at a time where every app shares the preview host", async () => {
    useMockWorld({ previewOrigin: "https://preview.example.com" });
    renderMockPage(<AppsPage />, "/made", "/made");
    const table = await screen.findByRole("table", { name: "Made" });
    expect(within(table).getByRole("columnheader", { name: "Test version" })).toBeInTheDocument();
    expect(table.querySelector("iframe")).toBeNull();
    expect(screen.getByText(/Previews show one at a time here/)).toBeInTheDocument();

    await userEvent.click(within(table).getByRole("button", { name: "Show a preview of lunch-poll" }));
    const first = await screen.findByTitle("Preview of lunch-poll");
    expect(first.getAttribute("src")).toMatch(/^https:\/\/preview\.example\.com\/_workbench\/preview\/open\?t=/);
    expect(first).toHaveAttribute("sandbox", "allow-scripts allow-same-origin");

    await userEvent.click(within(table).getByRole("button", { name: "Show a preview of invoice-reminders" }));
    expect(await screen.findByTitle("Preview of invoice-reminders")).toBeInTheDocument();
    expect(screen.queryByTitle("Preview of lunch-poll")).toBeNull();
    expect(within(table).getByRole("button", { name: "Show a preview of lunch-poll" })).toBeInTheDocument();
  });

  it("shows every thumbnail where each app has its own preview host, and none without a preview proxy", async () => {
    useMockWorld({ previewOrigin: "https://{app}.preview.example.com" });
    const page = renderMockPage(<AppsPage />, "/made", "/made");
    expect((await screen.findByTitle("Preview of lunch-poll")).getAttribute("src")).toMatch(/^https:\/\/lunch-poll\.preview\.example\.com\//);
    expect((await screen.findByTitle("Preview of invoice-reminders")).getAttribute("src")).toMatch(/^https:\/\/invoice-reminders\.preview\.example\.com\//);
    expect(screen.queryByText(/one at a time/)).toBeNull();
    page.unmount();

    useMockWorld();
    renderMockPage(<AppsPage />, "/made", "/made");
    const table = await screen.findByRole("table", { name: "Made" });
    expect(within(table).queryByRole("columnheader", { name: "Test version" })).toBeNull();
    expect(within(table).queryByRole("button", { name: /Show a preview/ })).toBeNull();
  });

  it("opens the conversation's preview panel on the page from a row's Preview, and the test version itself without a preview proxy", async () => {
    useMockWorld({ previewOrigin: "https://preview.example.com" });
    const page = renderMockPage(<AppsPage />, "/made", "/made");
    const table = await screen.findByRole("table", { name: "Made" });
    await userEvent.click(within(table).getByRole("button", { name: "Preview lunch-poll" }));
    const panel = await screen.findByRole("dialog", { name: "Test version · lunch-poll" });
    await waitFor(() => expect(panel.querySelector("iframe")?.getAttribute("src")).toMatch(/^https:\/\/preview\.example\.com\/_workbench\/preview\/open\?t=/));
    // The shared host shows one app: the row's thumbnail is this app's too.
    expect(within(table).queryByRole("button", { name: "Show a preview of lunch-poll" })).toBeNull();
    page.unmount();

    useMockWorld();
    renderMockPage(<AppsPage />, "/made", "/made");
    const row = within(await screen.findByRole("table", { name: "Made" })).getByRole("link", { name: "lunch-poll" }).closest("tr")!;
    expect(within(row).getByRole("link", { name: /Preview/ })).toHaveAttribute("href", "https://lunch-poll-preview.run.example.com/");
  });

  it("sends Change something to the app's page when the conversation that built it is gone", async () => {
    const world = useMockWorld();
    const kept = world.addSession("kept");
    world.apps.set("a1", makeApp({ id: "a1", name: "one", owner: ME, sessionId: kept.id }));
    world.apps.set("a2", makeApp({ id: "a2", name: "two", owner: ME, sessionId: "s_removed" }));
    renderMockPage(<AppsPage />, "/made", "/made");
    await screen.findByRole("table", { name: "Made" });
    await waitFor(() => expect(screen.getByRole("link", { name: "Change something in two" })).toHaveAttribute("href", "/made/a2"));
    expect(screen.getByRole("link", { name: "Change something in one" })).toHaveAttribute("href", `/c/${kept.id}`);
  });

  it("filters by type with counts on the pills", async () => {
    const world = useMockWorld();
    world.apps.set(LINKED.id, LINKED);
    // This test is about apps and the empty Reports pill; the seeded scheduled
    // report (P3.9) would add one to All and Reports.
    world.reportSchedules = [];
    renderMockPage(<AppsPage />, "/made", "/made");
    await screen.findByRole("table", { name: "Made" });

    const pills = screen.getByRole("group", { name: "Type" });
    const names = within(pills)
      .getAllByRole("button")
      .map((b) => b.textContent?.replace(/\d+$/, ""));
    expect(names).toEqual(["All", "Apps", "Reports", "Connectors", "Linked repos"]);
    const total = within(screen.getByRole("table", { name: "Made" })).getAllByRole("row").length - 1;
    expect(within(pills).getByRole("button", { name: /^All/ })).toHaveTextContent(String(total));
    expect(within(pills).getByRole("button", { name: /^Linked repos/ })).toHaveTextContent("1");
    expect(within(pills).getByRole("button", { name: /^Reports/ })).toHaveTextContent("0");

    await userEvent.click(within(pills).getByRole("button", { name: /^Linked repos/ }));
    const rows = within(screen.getByRole("table", { name: "Made" })).getAllByRole("row");
    expect(rows).toHaveLength(2);
    expect(within(rows[1]!).getByRole("link", { name: "workbench-sample" })).toBeInTheDocument();

    await userEvent.click(within(pills).getByRole("button", { name: /^Reports/ }));
    expect(screen.queryByRole("table")).toBeNull();
    expect(screen.getByText("No reports")).toBeInTheDocument();
  });
});
