import type { ReactElement } from "react";
import { cleanup, fireEvent, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { renderMockPage } from "@/test/render";
import { DOWN, useMockWorldWhere } from "@/test/states";
import { WorkItemsPage } from "./WorkItemsPage";
import { WorkPage } from "./WorkPage";
import { IntegrationsPage } from "./integrations/IntegrationsPage";
import { SettingsPage } from "./SettingsPage";
import { SchedulesPage } from "./SchedulesPage";
import { LessonsPage } from "./LessonsPage";
import { LibraryPage } from "./library/LibraryPage";
import { BotsPage } from "./BotsPage";
import { ApprovalsPage } from "./ApprovalsPage";
import { AppsPage } from "./AppsPage";
import { AuditPage } from "./AuditPage";
import { UsagePage } from "./UsagePage";

/**
 * P2.24: every screen's loading, empty and error states, through the
 * shared ones in ui/States. Each row names the read that fills the page
 * and what the person sees in each state.
 */
interface Screen {
  name: string;
  ui: () => ReactElement;
  path: string;
  /** The RPC(s) whose fate decides the page's state, as named in the proto. */
  reads: string[];
  loading: string;
  errorTitle: string;
  empty: string | RegExp;
}

const SCREENS: Screen[] = [
  { name: "Approvals", ui: () => <ApprovalsPage />, path: "/approvals", reads: ["ListInbox"], loading: "Loading approvals", errorTitle: "Approvals didn't load", empty: "Nothing waiting for you" },
  { name: "Activity", ui: () => <AuditPage />, path: "/audit", reads: ["ListAuditEvents"], loading: "Loading activity", errorTitle: "Activity didn't load", empty: "No activity matches" },
  { name: "Made", ui: () => <AppsPage />, path: "/made", reads: ["ListApps"], loading: "Loading apps", errorTitle: "Apps didn't load", empty: "Nothing made yet" },
  { name: "Usage", ui: () => <UsagePage />, path: "/usage", reads: ["GetUsageSummary", "ListLimits"], loading: "Loading limits", errorTitle: "Limits didn't load", empty: /No spending limits? (are set|applies to you)/ },
  { name: "Bots", ui: () => <BotsPage />, path: "/bots", reads: ["ListBots"], loading: "Loading bots", errorTitle: "Bots didn't load", empty: "No bots yet" },
  { name: "Library", ui: () => <LibraryPage />, path: "/library", reads: ["ListLibraryEntries"], loading: "Loading the Library", errorTitle: "The Library didn't load", empty: "Nothing here yet" },
  { name: "Lessons", ui: () => <LessonsPage />, path: "/lessons", reads: ["ListLessons"], loading: "Loading lessons", errorTitle: "Lessons didn't load", empty: "No lessons here" },
  { name: "Schedules", ui: () => <SchedulesPage />, path: "/schedules", reads: ["ListScheduledRuns"], loading: "Loading schedules", errorTitle: "Schedules didn't load", empty: "No schedules yet" },
  { name: "Settings", ui: () => <SettingsPage />, path: "/settings", reads: ["ListLinkedIdentities", "ListRememberedAnswers", "GetPreferences"], loading: "Loading linked accounts", errorTitle: "Linked accounts didn't load", empty: "No linked accounts." },
  { name: "Integrations", ui: () => <IntegrationsPage />, path: "/integrations", reads: ["ListIntegrations"], loading: "Loading integrations", errorTitle: "Integrations didn't load", empty: "No integrations yet" },
  { name: "Board", ui: () => <WorkPage />, path: "/board", reads: ["ListGoals"], loading: "Loading the board", errorTitle: "Goals didn't load", empty: "No work here yet" },
  { name: "Inbox", ui: () => <WorkItemsPage />, path: "/inbox", reads: ["ListWorkItems"], loading: "Loading work items", errorTitle: "The Inbox didn't load", empty: "Nothing has arrived yet" },
];

const all = (reads: string[], fate: "hang" | "fail" | "empty") => Object.fromEntries(reads.map((r) => [r, fate]));

afterEach(cleanup);

describe.each(SCREENS)("$name", ({ ui, path, reads, loading, errorTitle, empty }) => {
  it("sketches the page while it loads", async () => {
    useMockWorldWhere(all(reads, "hang"));
    renderMockPage(ui(), path);
    expect(await screen.findByText(`${loading}…`)).toBeInTheDocument();
    expect(screen.queryByText(errorTitle)).not.toBeInTheDocument();
  });

  it("says what didn't load, and why, with Try again", async () => {
    useMockWorldWhere(all(reads, "fail"));
    renderMockPage(ui(), path);
    expect(await screen.findByText(errorTitle)).toBeInTheDocument();
    expect(screen.getAllByText(DOWN).length).toBeGreaterThan(0);
    expect(screen.getAllByRole("button", { name: "Try again" }).length).toBeGreaterThan(0);
  });

  it("explains an empty page", async () => {
    useMockWorldWhere(all(reads, "empty"));
    renderMockPage(ui(), path);
    expect(await screen.findByText(empty)).toBeInTheDocument();
    expect(screen.queryByText(errorTitle)).not.toBeInTheDocument();
  });
});

describe("Empty pages blame filters only when filters are set", () => {
  it("Activity names the filters narrowing it, and Clear filters widens it", async () => {
    useMockWorldWhere({ ListAuditEvents: "empty" });
    renderMockPage(<AuditPage />, "/audit");
    expect(await screen.findByText("Filtered by Last 7 days.")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(await screen.findByText("No activity yet")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull();
  });

  it("Bots says no bots yet with no filters, and offers Clear filters once one is set", async () => {
    useMockWorldWhere({ ListBots: "empty" });
    renderMockPage(<BotsPage />, "/bots");
    expect(await screen.findByText("No bots yet")).toBeInTheDocument();
    expect(screen.getByText(/Bots arrive switched off/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("checkbox", { name: /Only bots I own/ }));
    expect(await screen.findByText("No bots match these filters")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(await screen.findByText("No bots yet")).toBeInTheDocument();
  });

  it("the Inbox says nothing has arrived, with a way to connect a tool and to send a sample", async () => {
    useMockWorldWhere({ ListWorkItems: "empty" });
    renderMockPage(<WorkItemsPage />, "/inbox");
    expect(await screen.findByText("Nothing has arrived yet")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Connect GitLab or Jira" })).toHaveAttribute("href", "/integrations");
    expect(screen.getAllByRole("button", { name: "Send a sample item" }).length).toBeGreaterThan(0);
  });

  it("the Inbox offers Clear filters when a filter hides everything", async () => {
    useMockWorldWhere({ ListWorkItems: "empty" });
    renderMockPage(<WorkItemsPage />, "/inbox?source=gitlab", "/inbox");
    expect(await screen.findByText("No items match these filters")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(await screen.findByText("Nothing has arrived yet")).toBeInTheDocument();
  });
});

describe("Settings, notifications", () => {
  it("shows no notification boxes to save until the real settings load", async () => {
    useMockWorldWhere({ GetPreferences: "fail" });
    renderMockPage(<SettingsPage />, "/settings");
    expect(await screen.findByText("Notification settings didn't load")).toBeInTheDocument();
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
  });
});

describe("Board, one board chosen", () => {
  const renderBoard = () => renderMockPage(<WorkPage />, "/board?goal=goal_expense", "/board");

  it("sketches the board while it connects", async () => {
    useMockWorldWhere({ WatchBoard: "hang" });
    renderBoard();
    expect(await screen.findByText("Loading the board…")).toBeInTheDocument();
  });

  it("says the board didn't load, with Try again", async () => {
    useMockWorldWhere({ WatchBoard: "fail" });
    renderBoard();
    expect(await screen.findByText("The board didn't load")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Try again" })).toBeInTheDocument();
  });
});
