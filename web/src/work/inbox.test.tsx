/**
 * The Inbox (P1.15) and the bot detail screen (P1.16) over the mock world,
 * where Finance Systems runs a small software factory: Triage hands issues
 * to the Implementer and the Docs writer.
 */
import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { create } from "@bufbuild/protobuf";
import { timestampNow } from "@bufbuild/protobuf/wkt";
import type { ReactElement } from "react";
import { api } from "@/api/clients";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { BotSchema, BotStatus } from "@/gen/workbench/v1/bots_pb";
import { CrewToolGrantSchema } from "@/gen/workbench/v1/crews_pb";
import { GetMeResponseSchema } from "@/gen/workbench/v1/identity_pb";
import { RoutingDecisionSchema, WorkItemMergeRequestSchema, WorkItemSchema } from "@/gen/workbench/v1/ingest_pb";
import { DEFAULT_BOT_MODEL } from "@/mock/botTemplates";
import { applyPersona } from "@/mock/persona";
import { createMockTransport } from "@/mock/transport";
import { resetMockWorld } from "@/mock/world";
import { BotDetailPage } from "@/pages/BotDetailPage";
import { WorkItemsPage } from "@/pages/WorkItemsPage";
import { dialChange } from "@/bots/logic";
import { handoffComment, inboxCounts, inboxState, mrLabel, mrRunLines, reasonLine, triageTarget } from "./inbox";
import { ConfirmProvider } from "@/ui/useConfirm";
import { answerConfirm } from "@/test/confirm";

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

const item = (init: Parameters<typeof create<typeof WorkItemSchema>>[1]) => create(WorkItemSchema, { crewId: "c1", source: "gitlab", kind: "issue", ...init });
const bot = (name: string, init: Parameters<typeof create<typeof BotSchema>>[1] = {}) =>
  create(BotSchema, { id: `b_${name}`, name, crewId: "c1", status: BotStatus.ACTIVE, ...init });
const decision = (init: Parameters<typeof create<typeof RoutingDecisionSchema>>[1]) => create(RoutingDecisionSchema, { decidedAt: timestampNow(), ...init });

describe("inbox logic", () => {
  const impl = bot("implementer", { spec: { displayName: "Implementer", agent: "crew-apps/implementer" } });
  const triage = bot("triage", { spec: { displayName: "Triage", handoff: true } });
  const label = (n: string) => ({ implementer: "Implementer", triage: "Triage" })[n] ?? n;

  it("puts each item in one state and counts them", () => {
    const items = [
      item({ id: "a", status: "started", sessionId: "s1", bot: "implementer" }),
      item({ id: "b", status: "routed", bot: "implementer", startQueued: true }),
      item({ id: "c", status: "unrouted" }),
      item({ id: "d", status: "failed", lastError: "boom" }),
      item({ id: "e", status: "routed", bot: "triage" }),
      item({ id: "f", status: "ignored" }),
      item({ id: "g", kind: "merge_request", state: "open", status: "started", sessionId: "s2", bot: "implementer" }),
      item({ id: "h", kind: "merge_request", state: "merged", status: "started", sessionId: "s3", bot: "implementer" }),
      item({ id: "i", kind: "merge_request", state: "open", status: "started", sessionId: "s4", bot: "triage" }),
    ];
    expect(items.map(inboxState)).toEqual(["bot", "bot", "person", "person", "person", "ignored", "bot", "bot", "bot"]);
    // Draft MRs: open merge-request items routed to an Implementer bot.
    expect(inboxCounts(items, [impl, triage])).toEqual({ bot: 5, person: 3, draftMrs: 1, ignored: 1 });
  });

  it("counts each open draft merge request once, from what GitLab last said", () => {
    const mr = (init: Parameters<typeof create<typeof WorkItemMergeRequestSchema>>[1]) =>
      create(WorkItemMergeRequestSchema, { url: "https://gitlab.example/g/s/-/merge_requests/3", reference: "g/s!3", iid: 3n, state: "opened", ...init });
    const draft = mr({ draft: true });
    const items = [
      // The issue and its own merge request item: one draft.
      item({ id: "a", status: "started", bot: "implementer", mergeRequest: draft }),
      item({ id: "b", kind: "merge_request", status: "started", bot: "mr-reviewer", mergeRequest: draft }),
      // Marked ready, merged, or ignored: nothing to review.
      item({ id: "c", kind: "merge_request", status: "started", bot: "implementer", mergeRequest: mr({ url: "u4", iid: 4n, draft: false }) }),
      item({ id: "d", kind: "merge_request", status: "started", bot: "implementer", mergeRequest: mr({ url: "u5", iid: 5n, draft: true, state: "merged" }) }),
      item({ id: "e", kind: "merge_request", status: "ignored", mergeRequest: mr({ url: "u6", iid: 6n, draft: true }) }),
    ];
    expect(inboxCounts(items, [impl, triage]).draftMrs).toBe(1);
    expect(mrLabel(draft)).toBe("Draft MR !3");
    expect(mrLabel(mr({ draft: false }))).toBe("MR !3");
    expect(mrLabel(mr({ draft: true, state: "merged" }))).toBe("MR !3 merged");
    expect(mrRunLines(mr({ runs: [{ bot: "ci-watcher", botDisplayName: "CI watcher", used: 1, limit: 2, running: true }] }))).toEqual(["CI watcher: fix 1 of 2, running"]);
    expect(mrRunLines(mr({ runs: [{ bot: "ci-watcher", used: 2, limit: 2 }] }))).toEqual(["ci-watcher: all 2 fixes used, a person takes it from here"]);
  });

  it("gives the honest reason: the bot's own words, the last error, or the routing reason", () => {
    const handoff = decision({ workItemId: "a", rule: "handoff:triage", code: "bot.handoff", bot: "implementer", reason: "This is a small feature in the loans service." });
    expect(reasonLine(item({ status: "started", sessionId: "s", bot: "implementer" }), handoff, handoff, label)).toBe("Triage: this is a small feature in the loans service");
    const undecided = decision({ rule: "bot:triage", code: "bot.undecided", reason: "Triage left it for a person: a product decision, not a code change." });
    expect(reasonLine(item({ status: "unrouted" }), undecided, undefined, label)).toBe("Triage left it for a person: a product decision, not a code change");
    expect(reasonLine(item({ status: "failed", lastError: "the bot is paused" }), undecided, undefined, label)).toBe("the bot is paused");
    // A person restarted it after the handoff: the handoff still says why the bot has it.
    const restart = decision({ rule: "manual", code: "manual.start", bot: "implementer", reason: "started by Ava" });
    expect(reasonLine(item({ status: "started", sessionId: "s", bot: "implementer" }), restart, handoff, label)).toMatch(/^Triage: this is a small feature/);
    expect(reasonLine(item({ status: "unrouted" }), undefined, undefined, label)).toBe("No rule matched, and nothing else routed it.");
  });

  it("points at the item page when the crew or bot the rules name does not exist", () => {
    const missing = decision({ rule: "platform-issues", code: "crew.missing", reason: "rule platform-issues names crew platform, which does not exist" });
    expect(reasonLine(item({ status: "unrouted" }), missing, undefined, label)).toBe("Rule platform-issues names crew platform, which does not exist. Open the item to create it.");
    // Once routed, the hint goes away.
    expect(reasonLine(item({ status: "failed", lastError: "boom" }), missing, undefined, label)).toBe("boom");
  });

  it("writes Triage's comment as the server does", () => {
    const tail = "A draft merge request will link here. Anyone on the crew can take it back from the Workbench Inbox.";
    expect(handoffComment("Triage", "Implementer", "The export job drops rows since 2.3.")).toBe(
      `Triage (Workbench): handed to Implementer, because the export job drops rows since 2.3. ${tail}`,
    );
    expect(handoffComment("Triage", "Implementer", "API keys leak in the logs")).toContain("because API keys leak in the logs. A draft");
    expect(handoffComment("Triage", "Implementer", "a typo in the README")).toContain("because a typo in the README. A draft");
  });

  it("sends to the crew's Triage, or else to each item's default bot", () => {
    const withIg = [item({ id: "a", integrationId: "i1" }), item({ id: "b", integrationId: "i1" })];
    expect(triageTarget(withIg, [triage, impl])).toEqual({ bot: "triage", label: "Triage" });
    expect(triageTarget(withIg, [impl])).toEqual({ bot: "", label: "each item's default bot" });
    expect(triageTarget([item({ id: "c" })], [impl])).toBeUndefined();
    expect(triageTarget([], [triage])).toBeUndefined();
  });
});

describe("Inbox", () => {
  const open = () => renderAs("requester", "/work-items?crew=crew_finance", "/work-items", <WorkItemsPage />);
  const row = async (title: string) => (await screen.findByRole("link", { name: title })).closest("li")!;

  it("counts the items, says who has each one or why it waits, and previews Triage's comment", async () => {
    open();
    expect(await screen.findByRole("heading", { name: "Inbox" })).toBeInTheDocument();
    expect(
      screen.getByText("Work that arrives from your connected tools: issues, merge requests, alerts and Teams mentions. Each one shows who has it, or why it's waiting."),
    ).toBeInTheDocument();
    // The Inbox shows one crew's items here, so Board opens that crew's board (P5.3).
    expect(screen.getByRole("link", { name: "Board" })).toHaveAttribute("href", "/board?crew=crew_finance");
    expect(screen.getByRole("link", { name: "New goal" })).toHaveAttribute("href", "/");
    const counts = screen.getByRole("region", { name: "Counts" });
    await waitFor(() => expect(within(counts).getByText("With a bot").nextSibling).toHaveTextContent("4"));
    expect(within(counts).getByText("Waiting for a person").nextSibling).toHaveTextContent("4");
    expect(within(counts).getByText("Draft MRs to review").nextSibling).toHaveTextContent("1");
    expect(within(counts).getByText("Ignored").nextSibling).toHaveTextContent("1");

    const handed = await row("Let customers pick the reminder language");
    expect(handed).toHaveTextContent("#41");
    await waitFor(() => expect(handed).toHaveTextContent("Triage: this is a small feature in the reminder emails"));
    expect(within(handed).getByText("With Implementer")).toBeInTheDocument();
    await waitFor(() => expect(handed).toHaveTextContent("Draft MR !58, checks running"));
    // Its merge request, the draft state and the CI watcher's fixes on it (P1.21).
    expect(within(handed).getByRole("link", { name: "Draft MR !58" })).toHaveAttribute("href", "https://gitlab.com/acme/finance/invoice-reminders/-/merge_requests/58");
    expect(handed).toHaveTextContent("CI watcher: fix 1 of 2");

    const waiting = await row("Should reminders pause over public holidays?");
    expect(waiting).toHaveTextContent("Triage left it for a person: a product decision, not a code change");
    expect(within(waiting).getByText("Waiting for a person")).toBeInTheDocument();
    expect(within(waiting).getByRole("button", { name: "Start" })).toBeInTheDocument();
    expect(within(waiting).getByRole("button", { name: "Assign" })).toBeInTheDocument();
    expect(within(waiting).getByRole("button", { name: "Ignore" })).toBeInTheDocument();

    const ignored = await row("Reminder emails go out twice (same as #31)");
    expect(within(ignored).getByText("Ignored")).toBeInTheDocument();
    expect(within(ignored).getByRole("button", { name: "Undo" })).toBeInTheDocument();

    const preview = screen.getByRole("heading", { name: /What engineers see on GitLab issue #41/ }).closest("section")!;
    expect(preview).toHaveTextContent(
      "Triage (Workbench): handed to Implementer, because this is a small feature in the reminder emails. A draft merge request will link here. Anyone on the crew can take it back from the Workbench Inbox.",
    );
  });

  it("filters with the pills", async () => {
    open();
    await row("Let customers pick the reminder language");
    fireEvent.click(screen.getByRole("button", { name: /^Ignored/ }));
    expect(screen.getByRole("button", { name: /^Ignored/ })).toHaveAttribute("aria-pressed", "true");
    const list = screen.getByRole("list", { name: "Work items" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(1);
    expect(within(list).getByRole("link", { name: "Reminder emails go out twice (same as #31)" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /^Waiting for a person/ }));
    expect(within(screen.getByRole("list", { name: "Work items" })).getAllByRole("listitem")).toHaveLength(4);
  });

  it("selects items and sends them to Triage, count first, five at a time", async () => {
    open();
    const bulk = vi.spyOn(api.workItems, "bulkWorkItems");
    const bar = await screen.findByRole("region", { name: "Bulk actions" });
    expect(within(bar).getByText("0 selected")).toBeInTheDocument();
    expect(within(bar).getByRole("button", { name: "Ignore" })).toBeDisabled();
    fireEvent.click(await screen.findByRole("checkbox", { name: "Select Should reminders pause over public holidays?" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Select Overdue reminders skip customers with a credit note" }));
    expect(within(bar).getByText("2 selected")).toBeInTheDocument();
    fireEvent.click(within(bar).getByRole("button", { name: "Send to Triage" }));
    expect(await answerConfirm("Send 2 items to Triage?", "Send")).toContain("At most 5 sessions run at a time");
    expect(await screen.findByText("2 items sent to Triage, 5 at a time.")).toBeInTheDocument();
    // First the count, with nothing changed; then the confirmed count.
    expect(bulk.mock.calls.map((c) => [c[0].confirmCount, c[0].bot])).toEqual([
      [0, "triage"],
      [2, "triage"],
    ]);
    expect(within(bar).getByText("0 selected")).toBeInTheDocument();
    const { item: started } = await api.workItems.getWorkItem({ id: "wi_fin_gl_44" });
    expect(started?.bot).toBe("triage");
  });

  it("does nothing when the person cancels at the count", async () => {
    open();
    const bulk = vi.spyOn(api.workItems, "bulkWorkItems");
    fireEvent.click(await screen.findByRole("checkbox", { name: "Select Should reminders pause over public holidays?" }));
    fireEvent.click(within(screen.getByRole("region", { name: "Bulk actions" })).getByRole("button", { name: "Send to Triage" }));
    await answerConfirm("Send 1 item to Triage?", "Cancel");
    await waitFor(() => expect(bulk).toHaveBeenCalledTimes(1));
    expect(bulk.mock.calls[0]![0].confirmCount).toBe(0);
  });

  it("starts one waiting item with its integration's default bot, and undoes an ignore", async () => {
    open();
    const waiting = await row("Should reminders pause over public holidays?");
    fireEvent.click(within(waiting).getByRole("button", { name: "Start" }));
    expect(await screen.findByText("Dependency maintainer started on “Should reminders pause over public holidays?”.")).toBeInTheDocument();
    await waitFor(async () => expect(within(await row("Should reminders pause over public holidays?")).getByText("With Dependency maintainer")).toBeInTheDocument());

    fireEvent.click(within(await row("Reminder emails go out twice (same as #31)")).getByRole("button", { name: "Undo" }));
    expect(await screen.findByText("Taken back: it waits for a person.")).toBeInTheDocument();
    await waitFor(async () => expect(within(await row("Reminder emails go out twice (same as #31)")).getByText("Waiting for a person")).toBeInTheDocument());
  });
});

describe("dial logic", () => {
  const autonomy = { gitlab_commit_files: "draft", gitlab_create_draft_merge_request: "draft", gitlab_mark_merge_request_ready: "ready" };
  const crew = [create(CrewToolGrantSchema, { server: "gitlab-mcp", tool: "*" })];
  const template = [{ server: "gitlab-mcp", tools: ["gitlab_get_file", "gitlab_commit_files", "gitlab_create_draft_merge_request", "gitlab_mark_merge_request_ready"] }];

  it("takes away the tools above the new level", () => {
    const now = [{ server: "gitlab-mcp", tools: ["gitlab_get_file", "gitlab_commit_files", "gitlab_create_draft_merge_request"] }, { server: "build-mcp", tools: ["build_run_checks"] }];
    expect(dialChange(now, "draft", "suggest", autonomy, crew, template)).toEqual({
      level: "suggest",
      grants: [{ server: "gitlab-mcp", tools: ["gitlab_get_file"] }, { server: "build-mcp", tools: ["build_run_checks"] }],
      added: [],
      removed: ["gitlab-mcp/gitlab_commit_files", "gitlab-mcp/gitlab_create_draft_merge_request"],
    });
  });

  it("gives back what the new level unlocks, where the crew allows it", () => {
    const now = [{ server: "gitlab-mcp", tools: ["gitlab_get_file"] }];
    const up = dialChange(now, "suggest", "draft", autonomy, crew, template);
    expect(up.added).toEqual(["gitlab-mcp/gitlab_commit_files", "gitlab-mcp/gitlab_create_draft_merge_request"]);
    expect(up.grants).toEqual([{ server: "gitlab-mcp", tools: ["gitlab_get_file", "gitlab_commit_files", "gitlab_create_draft_merge_request"] }]);
    // Not the ones the crew may not use, nor any without the template.
    expect(dialChange(now, "suggest", "draft", autonomy, [], template).added).toEqual([]);
    expect(dialChange(now, "suggest", "draft", autonomy, crew, undefined).added).toEqual([]);
    // Draft to ready adds only the ready tool: what a person removed at draft stays removed.
    expect(dialChange(now, "draft", "ready", autonomy, crew, template).added).toEqual(["gitlab-mcp/gitlab_mark_merge_request_ready"]);
  });
});

describe("Bot detail", () => {
  it("shows the Implementer as designed: breadcrumb, template, takes work from, recent work, spend, skills and tools", async () => {
    renderAs("requester", "/bots/bot_fin_impl", "/bots/:botId", <BotDetailPage />);
    expect(await screen.findByRole("heading", { level: 1, name: "Implementer" })).toBeInTheDocument();
    const crumbs = screen.getByRole("navigation", { name: "Breadcrumb" });
    expect(within(crumbs).getByRole("link", { name: "Bots" })).toHaveAttribute("href", "/bots");
    expect(await within(crumbs).findByRole("link", { name: "Finance Systems" })).toHaveAttribute("href", "/crews/crew_finance");
    expect(await screen.findByText("Active · from the Implementer template")).toBeInTheDocument();
    // Readiness stays at the top.
    expect(screen.getByRole("heading", { name: /Readiness/i })).toBeInTheDocument();

    const takes = screen.getByRole("heading", { name: "Takes work from" }).closest("section")!;
    expect(takes).toHaveTextContent("It can't hand work on. If it's stuck, the item waits for a person with the reason.");
    expect(await within(takes).findByRole("link", { name: "Triage" })).toHaveAttribute("href", "/bots/bot_fin_triage");
    expect(takes).toHaveTextContent("Handoffs from Triage");
    expect(takes).toHaveTextContent("Anyone on the crew pressing Start with bot on an item in the Inbox");

    const recent = await screen.findByRole("list", { name: "Recent work" });
    expect(within(recent).getAllByRole("listitem")).toHaveLength(4);
    expect(within(recent).getByText(/draft MR !58, checks running/)).toBeInTheDocument();
    expect(within(recent).getByText("Running")).toBeInTheDocument();
    expect(within(recent).getByText("Failed")).toBeInTheDocument();

    const spend = screen.getByRole("heading", { name: "Spend this month" }).closest("section")!;
    expect(within(spend).getByRole("progressbar", { name: "Finance Systems crew budget used" })).toBeInTheDocument();
    expect(spend).toHaveTextContent("Counted at the model gateway. At the limit it stops and the item says so.");
    expect(spend).toHaveTextContent("of $1,500.00");
    // The model beside its spend (P1.21): this one runs on the agent's default.
    await waitFor(() => expect(spend).toHaveTextContent(`Runs on Agent default (${DEFAULT_BOT_MODEL})`));

    const skills = await screen.findByRole("list", { name: "Lessons it follows" });
    await waitFor(() => expect(within(skills).getAllByRole("link")[0]).toHaveTextContent(/uv run pytest/));
    const tools = screen.getByRole("heading", { name: "Tools granted" }).closest("section")!;
    expect(tools).toHaveTextContent("gitlab_create_draft_merge_request");
    expect(tools).toHaveTextContent("Bots can never merge, approve, deploy, change access or delete.");
  });

  it("says Triage hands each item to one bot", async () => {
    renderAs("requester", "/bots/bot_fin_triage", "/bots/:botId", <BotDetailPage />);
    const takes = (await screen.findByRole("heading", { name: "Takes work from" })).closest("section")!;
    expect(takes).toHaveTextContent("It hands each item to one bot of the crew, once, with a one-line reason.");
  });

  it("keeps the dial under the crew's ceiling and shows the tools a change takes away before saving", async () => {
    renderAs("requester", "/bots/bot_fin_impl", "/bots/:botId", <BotDetailPage />);
    const dial = await screen.findByRole("radiogroup", { name: "Autonomy" });
    expect(within(dial).getByRole("radio", { name: /Draft/ })).toHaveAttribute("aria-checked", "true");
    await waitFor(() => expect(screen.getByText(/This crew allows up to Draft/)).toBeInTheDocument());
    const ready = within(dial).getByRole("radio", { name: /Ready/ });
    await waitFor(() => expect(ready).toHaveAttribute("aria-disabled", "true"));
    fireEvent.click(ready);
    expect(ready).toHaveAttribute("aria-checked", "false");
    expect(screen.getAllByText("Bots can never merge, approve, deploy, change access or delete. People do those.")[0]).toBeInTheDocument();

    const updated = vi.spyOn(api.bots, "updateBot");
    fireEvent.click(within(dial).getByRole("radio", { name: /Suggest/ }));
    const diff = await screen.findByRole("region", { name: "What changes" });
    const removed = within(diff).getByRole("list", { name: "Tools removed" });
    expect(within(removed).getAllByRole("listitem").map((li) => li.textContent)).toEqual([
      "− gitlab-mcp/gitlab_create_branch",
      "− gitlab-mcp/gitlab_commit_files",
      "− gitlab-mcp/gitlab_create_draft_merge_request",
    ]);
    expect(updated).not.toHaveBeenCalled();
    fireEvent.click(within(diff).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(updated).toHaveBeenCalled());
    const req = updated.mock.calls[0]![0];
    expect(req.updateMask?.paths).toEqual(["autonomy", "tool_grants"]);
    expect(req.spec?.autonomy).toBe("suggest");
    expect(req.spec?.toolGrants?.flatMap((g) => g.tools ?? [])).not.toContain("gitlab_commit_files");
    await waitFor(() => expect(within(screen.getByRole("radiogroup", { name: "Autonomy" })).getByRole("radio", { name: /Suggest/ })).toHaveAttribute("aria-checked", "true"));

    // And back up: the template's draft tools return, as the diff says.
    fireEvent.click(within(screen.getByRole("radiogroup", { name: "Autonomy" })).getByRole("radio", { name: /Draft/ }));
    const back = await screen.findByRole("region", { name: "What changes" });
    expect(within(within(back).getByRole("list", { name: "Tools added" })).getAllByRole("listitem")).toHaveLength(3);
  });

  it("lets only people who may edit the bot move the dial", async () => {
    renderAs("requester", "/bots/bot_ci", "/bots/:botId", <BotDetailPage />);
    const dial = await screen.findByRole("radiogroup", { name: "Autonomy" });
    expect(dial).toHaveAttribute("aria-readonly", "true");
    fireEvent.click(within(dial).getByRole("radio", { name: /Suggest/ }));
    expect(screen.queryByRole("region", { name: "What changes" })).toBeNull();
    expect(screen.getByText("Only the bot's owner or a platform engineer can move it.")).toBeInTheDocument();
  });
});
