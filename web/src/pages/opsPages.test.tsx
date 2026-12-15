/**
 * The bot, work-item and audit screens over the mock world, which keeps the
 * server's permission rules: what each role is offered on screen.
 */
import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { create } from "@bufbuild/protobuf";
import type { ReactElement } from "react";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { ListScheduledRunExecutionsResponseSchema, ScheduledRunExecutionState } from "@/gen/kagent/api/v1/scheduled_runs_pb";
import { AuditService } from "@/gen/workbench/v1/audit_pb";
import { GetMeResponseSchema } from "@/gen/workbench/v1/identity_pb";
import { createMockTransport } from "@/mock/transport";
import { ago, resetMockWorld } from "@/mock/world";
import { applyPersona } from "@/mock/persona";
import { useServices } from "@/test/render";
import { BotDetailPage } from "./BotDetailPage";
import { BotsPage } from "./BotsPage";
import { WorkItemDetailPage } from "./WorkItemDetailPage";
import { WorkItemsPage } from "./WorkItemsPage";
import { SchedulesPage } from "./SchedulesPage";
import { api } from "@/api/clients";
import { normaliseConfig, setConfig } from "@/config";
import { VerifyChain } from "./VerifyChain";
import { ConfirmProvider } from "@/ui/useConfirm";
import { answerConfirm, answerReason } from "@/test/confirm";

afterEach(() => {
  setApiTransport(undefined);
  vi.restoreAllMocks();
});

function renderAs(persona: "requester" | "platform", path: string, route: string, page: ReactElement) {
  const world = resetMockWorld(0);
  applyPersona(world, persona);
  setApiTransport(createMockTransport(world));
  const me = create(GetMeResponseSchema, { person: world.me, roles: world.roles });
  return render(
    <StaticAuthProvider me={me}>
      <ConfirmProvider>
        <MemoryRouter initialEntries={[path]}>
          <Routes>
            <Route path={route} element={page} />
          </Routes>
        </MemoryRouter>
      </ConfirmProvider>
    </StaticAuthProvider>,
  );
}

describe("bot detail", () => {
  it("shows the owner the bot's pending change request, linked to its approval, and lets them edit", async () => {
    renderAs("requester", "/bots/bot_deps", "/bots/:botId", <BotDetailPage />);
    expect(await screen.findByRole("heading", { name: "Changes it asked for" })).toBeInTheDocument();
    expect(await screen.findByRole("link", { name: /apr_bot_deps_tools|Review|tool/i })).toHaveAttribute("href", "/approvals/apr_bot_deps_tools");
    expect(screen.getByRole("button", { name: "Edit" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Pause" })).toBeInTheDocument();
  });

  it("offers someone else's bot for export only", async () => {
    renderAs("requester", "/bots/bot_ci", "/bots/:botId", <BotDetailPage />);
    expect(await screen.findByRole("button", { name: "Export" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Edit" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Pause" })).toBeNull();
  });
});

describe("bot import", () => {
  it("shows an example and lists every problem with a document at once", async () => {
    renderAs("requester", "/bots", "/bots", <BotsPage />);
    fireEvent.click(await screen.findByRole("button", { name: /Import a bot/ }));
    const dialog = screen.getByRole("dialog", { name: "Import a bot", hidden: true });
    fireEvent.click(within(dialog).getByText("See an example"));
    expect(within(dialog).getByText(/apiVersion: workbench.dev\/v1/)).toBeInTheDocument();

    const box = within(dialog).getByLabelText(/Exported bot/);
    fireEvent.change(box, { target: { value: "apiVersion: v0\nkind: Robot\nmetadata:\n  name: X\n" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Import as draft", hidden: true }));
    const alert = await within(dialog).findByRole("alert");
    const items = within(alert).getAllByRole("listitem").map((li) => li.textContent);
    expect(items).toEqual([
      expect.stringMatching(/^apiVersion: must be workbench.dev\/v1/),
      expect.stringMatching(/^kind: must be Bot/),
      expect.stringMatching(/^metadata.name: "X" must be/),
      expect.stringMatching(/^spec.goal: required/),
      expect.stringMatching(/^spec.agent: required/),
    ]);
    expect(alert).toHaveTextContent("the bot definition has 5 problems. Fix these, then import again:");

    // The example imports as it stands.
    fireEvent.click(within(dialog).getByRole("button", { name: "Use this example", hidden: true }));
    expect((box as HTMLTextAreaElement).value).toContain("agent: crew-pilot/ticket-triager");
    const imported = vi.spyOn(api.bots, "importBot");
    fireEvent.click(within(dialog).getByRole("button", { name: "Import as draft", hidden: true }));
    await waitFor(() => expect(imported).toHaveBeenCalled());
    await expect(imported.mock.results[0]!.value).resolves.toMatchObject({ bot: { name: expect.stringMatching(/^ticket-triager/) } });
  });
});

describe("schedules", () => {
  it("creates, pauses and deletes through Workbench, so each change shows in Activity", async () => {
    setConfig(normaliseConfig({ defaultAgent: "workbench/builder", mock: true }));
    renderAs("requester", "/schedules", "/schedules", <SchedulesPage />);
    fireEvent.click(await screen.findByRole("button", { name: "New schedule" }));
    const dialog = screen.getByRole("dialog", { name: "New schedule", hidden: true });
    fireEvent.change(within(dialog).getByLabelText("What should the builder do each time?"), { target: { value: "List stale merge requests." } });
    fireEvent.change(within(dialog).getByLabelText("Name (optional)"), { target: { value: "Stale MRs" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Create schedule", hidden: true }));
    const row = (await screen.findByRole("heading", { name: "Stale MRs" })).closest("article")!;
    fireEvent.click(within(row).getByRole("button", { name: "Details" }));
    expect(await within(row).findByText("Hasn't run yet")).toBeInTheDocument();
    expect(within(row).getByText("You")).toBeInTheDocument();
    fireEvent.click(within(row).getByRole("button", { name: "Pause schedule" }));
    expect(await within(row).findByRole("button", { name: "Resume schedule" })).toBeInTheDocument();
    expect(within(row).getByText("Paused", { selector: ".badge" })).toBeInTheDocument();
    fireEvent.click(within(row).getByRole("button", { name: "Resume schedule" }));
    expect(await within(row).findByRole("button", { name: "Pause schedule" })).toBeInTheDocument();
    // Deleting asks first, with no reason needed.
    fireEvent.click(within(row).getByRole("button", { name: "Delete schedule" }));
    const confirm = screen.getByRole("dialog", { name: "Delete “Stale MRs”?", hidden: true });
    expect(screen.getByRole("heading", { name: "Stale MRs" })).toBeInTheDocument();
    fireEvent.click(within(confirm).getByRole("button", { name: "Delete schedule", hidden: true }));
    await waitFor(() => expect(screen.queryByRole("heading", { name: "Stale MRs" })).toBeNull());
    const types = (await api.audit.listAuditEvents({ typePrefix: "schedule." })).events.map((e) => e.type);
    expect(types).toEqual(expect.arrayContaining(["schedule.created", "schedule.paused", "schedule.resumed", "schedule.deleted"]));
  });

  it("lists reports and bot runs as recurring jobs, with filters, search and each job's last and next run", async () => {
    const world = resetMockWorld(0);
    applyPersona(world, "requester");
    const report = world.schedules.find((s) => s.config?.name === "Overdue invoices by customer")!;
    world.schedules.push({ ...report, id: "sr_weekly-bumps", config: { ...report.config!, name: "weekly-bumps" } });
    const transport = createMockTransport(world);
    setApiTransport(transport);
    vi.spyOn(api.schedules, "listScheduledRunExecutions").mockImplementation(async (req) =>
      create(ListScheduledRunExecutionsResponseSchema, {
        executions: req.scheduledRunId === report.id ? [{ id: "ex1", scheduledRunId: report.id, sessionId: "ctx-report-1", state: ScheduledRunExecutionState.SUCCEEDED, createdAt: ago(60) }] : [],
      }),
    );
    const me = create(GetMeResponseSchema, { person: world.me, roles: world.roles });
    render(
      <StaticAuthProvider me={me}>
        <MemoryRouter initialEntries={["/schedules"]}>
          <Routes>
            <Route path="/schedules" element={<SchedulesPage />} />
          </Routes>
        </MemoryRouter>
      </StaticAuthProvider>,
    );
    const row = (await screen.findByRole("heading", { name: "Overdue invoices by customer" })).closest("article")!;
    expect(await within(row).findByText("Report")).toBeInTheDocument();
    expect(within(row).getByText("Active")).toBeInTheDocument();
    expect(within(row).getByText(/Every Monday at 08:00 \(Europe\/London\) · Analyst/)).toBeInTheDocument();
    const pills = screen.getByRole("group", { name: "Kind of job" });
    expect(within(pills).getByRole("button", { name: /All/ })).toHaveTextContent("3");
    expect(within(pills).getByRole("button", { name: /Reports/ })).toHaveTextContent("1");
    expect(within(pills).getByRole("button", { name: /Bot runs/ })).toHaveTextContent("1");

    // Its last run links to what it sent; its next run is shown.
    fireEvent.click(within(row).getByRole("button", { name: "Details" }));
    expect(await within(row).findByRole("link", { name: "Open what it sent" })).toHaveAttribute("href", "/c/ctx-report-1");
    expect(within(row).getByText(/finished/)).toBeInTheDocument();
    expect(within(row).getByText("finance.invoices")).toBeInTheDocument();
    expect(within(row).getByText("Next run").nextElementSibling).not.toHaveTextContent("Paused");

    // The pills and the search box narrow the list.
    fireEvent.click(within(pills).getByRole("button", { name: /Bot runs/ }));
    expect(screen.queryByRole("heading", { name: "Overdue invoices by customer" })).toBeNull();
    expect(screen.getByRole("heading", { name: "weekly-bumps" })).toBeInTheDocument();
    fireEvent.click(within(pills).getByRole("button", { name: /All/ }));
    fireEvent.change(screen.getByLabelText("Search recurring jobs"), { target: { value: "finance.invoices" } });
    expect(screen.getByRole("heading", { name: "Overdue invoices by customer" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "weekly-bumps" })).toBeNull();
    fireEvent.change(screen.getByLabelText("Search recurring jobs"), { target: { value: "zebra" } });
    expect(screen.getByText("No jobs match")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(screen.getByRole("heading", { name: "weekly-bumps" })).toBeInTheDocument();
  });

  it("shows the On-call investigator's latest two handovers, and says so when they can't be loaded", async () => {
    const world = resetMockWorld(0);
    applyPersona(world, "platform");
    setApiTransport(createMockTransport(world));
    const me = create(GetMeResponseSchema, { person: world.me, roles: world.roles });
    const ui = (
      <StaticAuthProvider me={me}>
        <MemoryRouter initialEntries={["/schedules"]}>
          <Routes>
            <Route path="/schedules" element={<SchedulesPage />} />
          </Routes>
        </MemoryRouter>
      </StaticAuthProvider>
    );
    const { unmount } = render(ui);
    const card = await screen.findByRole("article", { name: "On-call investigator handovers" });
    expect(within(card).getByRole("link", { name: "On-call investigator" })).toHaveAttribute("href", "/bots/bot_oncall");
    const notes = within(card).getAllByRole("listitem");
    expect(notes).toHaveLength(2);
    expect(notes[0]).toHaveTextContent("Handover 11 Dec evening");
    expect(notes[0]).toHaveTextContent("One BigQuery timeout at 14:22 cleared on retry.");
    expect(notes[1]).toHaveTextContent("Handover 11 Dec morning");
    // Other milestones are not handovers.
    expect(within(card).queryByText(/payments-latency/)).toBeNull();
    expect(within(card).getByText(/Every day at 08:45 · Every day at 20:45/)).toBeInTheDocument();
    unmount();

    vi.spyOn(api.bots, "listBots").mockRejectedValue(new Error("unavailable"));
    render(ui);
    expect(await screen.findByText("Couldn't load the latest handover")).toBeInTheDocument();
    expect(screen.getByText(/Alerts still reach the on-call person directly/)).toBeInTheDocument();
  });

  it("sends a bot's schedule to the bot", async () => {
    const world = resetMockWorld(0);
    applyPersona(world, "requester");
    const run = world.schedules[0]!;
    world.schedules.push({ ...run, id: "sr_weekly-bumps", config: { ...run.config!, name: "weekly-bumps" } });
    setApiTransport(createMockTransport(world));
    const me = create(GetMeResponseSchema, { person: world.me, roles: world.roles });
    render(
      <StaticAuthProvider me={me}>
        <MemoryRouter initialEntries={["/schedules"]}>
          <Routes>
            <Route path="/schedules" element={<SchedulesPage />} />
          </Routes>
        </MemoryRouter>
      </StaticAuthProvider>,
    );
    const row = (await screen.findByRole("heading", { name: "weekly-bumps" })).closest("article")!;
    expect(await within(row).findByText("Bot")).toBeInTheDocument();
    fireEvent.click(within(row).getByRole("button", { name: "Details" }));
    expect(await within(row).findByRole("link", { name: "dependency-maintainer" })).toHaveAttribute("href", "/bots/bot_deps");
    expect(within(row).queryByRole("button", { name: /Pause/ })).toBeNull();
    expect(within(row).queryByRole("button", { name: /Delete/ })).toBeNull();
    await expect(api.scheduleChanges.updateSchedule({ scheduleId: "sr_weekly-bumps", updateMask: ["paused"], config: { paused: true } })).rejects.toThrow(
      /belongs to bot dependency-maintainer/,
    );
  });
});

describe("work items", () => {
  it("sends a sample item through an integration the person manages, and lists it", async () => {
    renderAs("requester", "/work-items", "/work-items", <WorkItemsPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Send a sample item" }));
    const dialog = screen.getByRole("dialog", { hidden: true });
    // She maintains Finance's integrations; Data's she only sees.
    const choice = await within(dialog).findByLabelText("Integration");
    const names = within(choice).getAllByRole("option", { hidden: true }).map((o) => o.textContent);
    expect(names.some((n) => n?.startsWith("finance/invoice-reminders"))).toBe(true);
    expect(names.some((n) => n?.startsWith("data/pipelines"))).toBe(false);
    fireEvent.change(choice, { target: { value: "int_fin_gitlab" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Send a sample event" }));
    expect(await within(dialog).findByText(/Sample sent:/)).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole("button", { name: /close/i, hidden: true }));
    expect(await screen.findByRole("link", { name: "[Sample] Test issue in acme/finance/invoice-reminders from Workbench" })).toBeInTheDocument();
  });
});

describe("work item detail", () => {
  it("shows the routing decision and no Replay to a crew member", async () => {
    renderAs("requester", "/work-items/wi_fin_231", "/work-items/:itemId", <WorkItemDetailPage />);
    expect(await screen.findByRole("heading", { name: "Where it went" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Replay" })).toBeNull();
  });

  it("leads back to the Inbox through its breadcrumb", async () => {
    renderAs("requester", "/inbox/wi_fin_231", "/inbox/:itemId", <WorkItemDetailPage />);
    const trail = within(await screen.findByRole("navigation", { name: "Breadcrumb" }));
    expect(trail.getByRole("link", { name: "Inbox" })).toHaveAttribute("href", "/inbox");
  });

  it("lets a platform engineer replay it", async () => {
    renderAs("platform", "/work-items/wi_teams_lunch", "/work-items/:itemId", <WorkItemDetailPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Replay" }));
    await answerConfirm("Replay this item?", "Replay");
    await waitFor(() => expect(screen.getAllByText("Replay")).toHaveLength(2));
  });
});

describe("work item actions (ADR 0020 section 2)", () => {
  it("says why an item waits, links to the fix, and lets a crew member start it", async () => {
    renderAs("requester", "/work-items/wi_fin_240", "/work-items/:itemId", <WorkItemDetailPage />);
    const why = (await screen.findByRole("heading", { name: "Why it is waiting" })).closest("section")!;
    expect(why).toHaveTextContent("No rule matched, and default bot ticket-triager of integration FIN board is not active (it is paused).");
    expect(await within(why).findByRole("link", { name: "Activate ticket-triager" })).toHaveAttribute("href", "/bots/bot_triage");
    // Only active bots of the item's crew are offered.
    const bot = await screen.findByLabelText("Bot");
    const offered = within(bot).getAllByRole("option").map((o) => o.textContent);
    expect(offered).toEqual(["Dependency maintainer", "Triage", "Implementer", "Docs writer"]);
    fireEvent.click(screen.getByRole("button", { name: "Start" }));
    await waitFor(() => expect(screen.queryByRole("heading", { name: "Why it is waiting" })).toBeNull());
    // The item page uses the list's words for where it stands.
    expect(screen.getByText("With Dependency maintainer")).toBeInTheDocument();
    expect(screen.getByText("started by Ava Chen")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open the session it started" })).toBeInTheDocument();
  });

  it("ignores an item with a reason, never at the source, and undoes it", async () => {
    renderAs("requester", "/work-items/wi_teams_lunch", "/work-items/:itemId", <WorkItemDetailPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Ignore…" }));
    const ignore = screen.getByRole("button", { name: "Ignore" });
    expect(ignore).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Why ignore it?"), { target: { value: "Asked in the wrong channel" } });
    fireEvent.click(ignore);
    expect(await screen.findByText("Ignored in Workbench only: the issue stays open at its source.")).toBeInTheDocument();
    expect(screen.getAllByText("ignored by Ava Chen: Asked in the wrong channel").length).toBeGreaterThan(0);
    fireEvent.click(screen.getByRole("button", { name: "Undo ignore" }));
    expect(await screen.findByText("ignore undone by Ava Chen")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Ignore…" })).toBeInTheDocument();
  });

  it("offers a platform engineer the actions on any crew's item", async () => {
    renderAs("platform", "/work-items/wi_alert_latency", "/work-items/:itemId", <WorkItemDetailPage />);
    expect(await screen.findByRole("heading", { name: "Set a bot to work" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Why it is waiting" })).toBeInTheDocument();
  });

  it("refuses a person outside the item's crew", async () => {
    renderAs("requester", "/work-items/wi_fin_240", "/work-items/:itemId", <WorkItemDetailPage />);
    await screen.findByRole("heading", { name: "Why it is waiting" });
    await expect(api.workItems.startWorkItem({ id: "wi_alert_latency", bot: "ci-watcher" })).rejects.toThrow(/not found/);
  });

  it("shows the count, then asks, before a maintainer's bulk action", async () => {
    renderAs("requester", "/work-items?crew=crew_finance", "/work-items", <WorkItemsPage />);
    fireEvent.click(await screen.findByRole("checkbox", { name: "Select @Workbench can the lunch poll close at 2pm instead of 3pm?" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Select Overdue reminders skip customers with a credit note" }));
    const bar = screen.getByRole("region", { name: "Bulk actions" });
    expect(within(bar).getByText("2 selected")).toBeInTheDocument();
    fireEvent.click(within(bar).getByRole("button", { name: "Ignore" }));
    await answerReason("Ignore these 2 items?", "Not for this crew", "Next");
    await answerConfirm("Ignore 2 items in Workbench?", "Ignore");
    expect(await screen.findByText("2 items ignored.")).toBeInTheDocument();
  });

  it("starts every waiting item from an integration, five at a time", async () => {
    renderAs("requester", "/work-items?integration=int_fin_jira", "/work-items", <WorkItemsPage />);
    expect(await screen.findByRole("link", { name: "Overdue reminders skip customers with a credit note" })).toBeInTheDocument();
    await api.bots.resumeBot({ id: "bot_triage" });
    fireEvent.click(await screen.findByRole("button", { name: "Start all waiting items from this integration" }));
    expect(await answerConfirm("Start ticket-triager on the 1 waiting item from FIN board?", "Start")).toContain("At most 5 sessions");
    expect(await screen.findByText("1 item queued to start, 5 at a time.")).toBeInTheDocument();
    const { item } = await api.workItems.getWorkItem({ id: "wi_fin_240" });
    expect(item?.status).toBe("started");
  });
});

describe("audit chain", () => {
  it("names the first broken link", async () => {
    useServices((r) =>
      r.service(AuditService, {
        verifyChain: async () => ({ ok: false, checked: 41n, brokenAtSeq: 42n, brokenEventId: "ev_42", reason: "prev_hash does not match event #41" }),
      }),
    );
    render(<VerifyChain />);
    fireEvent.click(screen.getByRole("button", { name: "Verify integrity" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Broken at event #42 (ev_42): prev_hash does not match event #41. 41 events checked.");
  });

  it("says the chain is intact", async () => {
    useServices((r) => r.service(AuditService, { verifyChain: async () => ({ ok: true, checked: 1200n, headSeq: 1200n, headHash: "abcdef0123456789" }) }));
    render(<VerifyChain />);
    fireEvent.click(screen.getByRole("button", { name: "Verify integrity" }));
    expect(await screen.findByText(/Intact: all 1,200 events link up, to #1200/)).toBeInTheDocument();
  });
});
