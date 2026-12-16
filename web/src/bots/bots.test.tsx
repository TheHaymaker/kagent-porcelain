/**
 * New bot from a template, the Tools picker built from the crew's grants,
 * and the computed "Takes work from" line (ADR 0020 section 4, ADR 0021
 * decision 16), over the mock world.
 */
import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { create } from "@bufbuild/protobuf";
import type { ReactElement } from "react";
import { api } from "@/api/clients";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { BotStatus, ListBotModelsResponseSchema } from "@/gen/workbench/v1/bots_pb";
import { CrewToolGrantSchema } from "@/gen/workbench/v1/crews_pb";
import { GetMeResponseSchema } from "@/gen/workbench/v1/identity_pb";
import { createMockTransport } from "@/mock/transport";
import { resetMockWorld } from "@/mock/world";
import { applyPersona } from "@/mock/persona";
import { BotDetailPage, ModelField, parseCapCents } from "@/pages/BotDetailPage";
import { LimitSchema, LimitSubject } from "@/gen/workbench/v1/usage_pb";
import { BotsPage } from "@/pages/BotsPage";
import { agentInCrew, allowedSelection, clampAutonomy, grantsOf, levelsWithin, toolOptions } from "./logic";

afterEach(() => {
  setApiTransport(undefined);
  vi.restoreAllMocks();
});

function renderAt(path: string, route: string, page: ReactElement, prepare?: (world: ReturnType<typeof resetMockWorld>) => void) {
  const world = resetMockWorld(0);
  applyPersona(world, "requester");
  prepare?.(world);
  setApiTransport(createMockTransport(world));
  const me = create(GetMeResponseSchema, { person: world.me, roles: world.roles });
  return render(
    <StaticAuthProvider me={me}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path={route} element={page} />
          <Route path="/bots/:botId" element={<p>bot page</p>} />
        </Routes>
      </MemoryRouter>
    </StaticAuthProvider>,
  );
}

describe("new bot from a template", () => {
  it("makes an Implementer in the crew's namespace with the crew's tools, through CreateBot", async () => {
    renderAt("/bots", "/bots", <BotsPage />);
    fireEvent.click(await screen.findByRole("button", { name: "New bot" }));
    const dialog = screen.getByRole("dialog", { name: "New bot", hidden: true });
    fireEvent.click(await within(dialog).findByRole("button", { name: /^Implementer/, hidden: true }));
    expect(within(dialog).getByLabelText("Name")).toHaveValue("implementer");
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "fixer" } });
    fireEvent.change(within(dialog).getByLabelText("Crew"), { target: { value: "crew_finance" } });

    // The crew allows up to draft (no ceiling set), the template's level.
    const level = await within(dialog).findByLabelText("How far it goes on its own");
    expect(level).toHaveValue("draft");
    expect(within(level).queryByRole("option", { name: /^Ready/, hidden: true })).toBeNull();
    expect(within(dialog).getByText(/runs on the Implementer template.s agent/)).toBeInTheDocument();

    // Tools come from the crew's grants: GitLab is granted whole, the
    // Workbench API not at all.
    const commit = within(dialog).getByRole("checkbox", { name: /gitlab_commit_files/, hidden: true });
    expect(commit).toBeChecked();
    const reply = within(dialog).getByRole("checkbox", { name: /workbench_reply_to_work_item/, hidden: true });
    expect(reply).not.toBeChecked();
    expect(reply).toBeDisabled();
    expect(within(dialog).getAllByText("(not granted to the crew)").length).toBeGreaterThan(0);

    // Comments only: the tools that change code go, and cannot come back.
    fireEvent.change(level, { target: { value: "suggest" } });
    expect(commit).not.toBeChecked();
    expect(commit).toBeDisabled();
    fireEvent.change(level, { target: { value: "draft" } });
    fireEvent.click(commit);

    const created = vi.spyOn(api.bots, "createBot");
    fireEvent.click(within(dialog).getByRole("button", { name: "Make the bot", hidden: true }));
    await waitFor(() => expect(created).toHaveBeenCalled());
    const req = created.mock.calls[0]![0];
    expect(req).toMatchObject({ crewId: "crew_finance", name: "fixer", spec: { agent: "crew-finance-systems/implementer", autonomy: "draft", triggers: [] } });
    const servers = (req.spec?.toolGrants ?? []).map((g) => g.server);
    expect(servers).toEqual(["gitlab-mcp", "build-mcp"]);
    expect(req.spec?.toolGrants?.[0]?.tools).toContain("gitlab_commit_files");
    expect(await screen.findByText("bot page")).toBeInTheDocument();
  });
});

describe("bot detail", () => {
  it("shows where the bot takes work from instead of a Triggers box", async () => {
    renderAt("/bots/bot_deps", "/bots/:botId", <BotDetailPage />);
    const line = await screen.findByRole("list", { name: "Takes work from" });
    expect(within(line).getByRole("link", { name: "Default bot of integration finance/invoice-reminders" })).toHaveAttribute("href", "/integrations/int_fin_gitlab");
    expect(screen.queryByText("Triggers")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog", { hidden: true });
    expect(within(dialog).queryByLabelText("Triggers")).toBeNull();
    // The picker, from Finance Systems' grants, holds the bot's own tools.
    expect(await within(dialog).findByRole("checkbox", { name: /gitlab_get_file/, hidden: true })).toBeChecked();
    const updated = vi.spyOn(api.bots, "updateBot");
    fireEvent.click(within(dialog).getByRole("checkbox", { name: /build_run_checks/, hidden: true }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save", hidden: true }));
    await waitFor(() => expect(updated).toHaveBeenCalled());
    const req = updated.mock.calls[0]![0];
    expect(req.updateMask?.paths).toEqual(["tool_grants"]);
    expect(req.spec?.toolGrants?.map((g) => g.server)).toEqual(["gitlab-mcp"]);
    expect(req.spec?.triggers ?? []).toEqual([]);
  });

  it("asks to turn a switched-off bot on before it can be an integration's default bot", async () => {
    renderAt("/bots/bot_notes", "/bots/:botId", <BotDetailPage />, (world) => {
      world.ops.bots.find((x) => x.id === "bot_notes")!.status = BotStatus.DRAFT;
    });
    expect(await screen.findByText(/Only a bot that's on can be an integration's default bot/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Make it the default bot/ })).toBeNull();
  });
});

describe("bot model", () => {
  const models = create(ListBotModelsResponseSchema, {
    models: [
      { name: "claude-sonnet", family: "claude" },
      { name: "gemini-2.5-pro", family: "gemini" },
    ],
    defaultModel: "gemini-2.5-flash",
  });
  const optionsOf = (select: HTMLElement) => within(select).getAllByRole("option", { hidden: true }).map((o) => [(o as HTMLOptionElement).value, o.textContent]);

  it("lists the gateway's models after the agent default, with the bot's model selected", () => {
    const onChange = vi.fn();
    render(<ModelField value="gemini-2.5-pro" onChange={onChange} models={models} />);
    const select = screen.getByLabelText("Model");
    expect(select.tagName).toBe("SELECT");
    expect(select).toHaveValue("gemini-2.5-pro");
    expect(optionsOf(select)).toEqual([
      ["", "Agent default (gemini-2.5-flash)"],
      ["claude-sonnet", "claude-sonnet"],
      ["gemini-2.5-pro", "gemini-2.5-pro"],
    ]);
    fireEvent.change(select, { target: { value: "" } });
    expect(onChange).toHaveBeenCalledWith("");
  });

  it("selects the agent default for a bot without a model", () => {
    render(<ModelField value="" onChange={() => {}} models={models} />);
    expect(screen.getByLabelText("Model")).toHaveValue("");
    expect(screen.getByRole("option", { name: "Agent default (gemini-2.5-flash)", hidden: true })).toHaveProperty("selected", true);
  });

  it("keeps a model the gateway does not serve, so saving does not change it", () => {
    render(<ModelField value="claude-haiku" onChange={() => {}} models={models} />);
    const select = screen.getByLabelText("Model");
    expect(select).toHaveValue("claude-haiku");
    expect(optionsOf(select)[1]).toEqual(["claude-haiku", "claude-haiku (not served by the gateway)"]);
  });

  it("falls back to typing the model, and says why, when the gateway's list is unavailable", () => {
    const onChange = vi.fn();
    const none = create(ListBotModelsResponseSchema, { defaultModel: "gemini-2.5-flash", unavailableReason: "no model gateway is configured" });
    render(<ModelField value="claude-haiku" onChange={onChange} models={none} />);
    const input = screen.getByLabelText("Model");
    expect(input.tagName).toBe("INPUT");
    expect(input).toHaveValue("claude-haiku");
    expect(screen.getByText("Models can't be listed: no model gateway is configured.")).toHaveClass("muted");
    fireEvent.change(input, { target: { value: "gemini-2.5-pro" } });
    expect(onChange).toHaveBeenCalledWith("gemini-2.5-pro");
  });

  it("falls back to typing the model when the list cannot be read", () => {
    render(<ModelField value="" onChange={() => {}} error="unavailable" />);
    expect(screen.getByLabelText("Model").tagName).toBe("INPUT");
    expect(screen.getByText("The gateway's models could not be loaded.")).toBeInTheDocument();
  });

  it("offers the gateway's models in the edit form and saves the one picked", async () => {
    renderAt("/bots/bot_deps", "/bots/:botId", <BotDetailPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog", { hidden: true });
    const select = await within(dialog).findByRole("option", { name: "gemini-2.5-pro", hidden: true });
    const field = select.closest("select")!;
    expect(field).toHaveValue("claude-haiku");
    expect(within(field).getByRole("option", { name: "claude-haiku (not served by the gateway)", hidden: true })).toBeInTheDocument();
    expect(within(field).getByRole("option", { name: "Agent default (gemini-2.5-flash)", hidden: true })).toBeInTheDocument();
    fireEvent.change(field, { target: { value: "gemini-2.5-pro" } });
    const updated = vi.spyOn(api.bots, "updateBot");
    fireEvent.click(within(dialog).getByRole("button", { name: "Save", hidden: true }));
    await waitFor(() => expect(updated).toHaveBeenCalled());
    const req = updated.mock.calls[0]![0];
    expect(req.updateMask?.paths).toEqual(["model"]);
    expect(req.spec?.model).toBe("gemini-2.5-pro");
  });

  it("names the agent default on a bot without a model", async () => {
    renderAt("/bots/bot_notes", "/bots/:botId", <BotDetailPage />);
    expect(await screen.findByText("Agent default (gemini-2.5-flash)")).toBeInTheDocument();
  });
});

describe("bot form logic", () => {
  const grant = (server: string, tool: string) => create(CrewToolGrantSchema, { server, tool });
  const autonomy = { gitlab_commit_files: "draft", gitlab_mark_merge_request_ready: "ready" };

  it("offers the crew's tools, and flags known ones it may not use", () => {
    const opts = toolOptions([grant("gitlab-mcp", "*"), grant("jira-mcp", "jira_get_issue")], [{ server: "gitlab-mcp", tools: ["gitlab_get_file", "gitlab_commit_files"] }, { server: "workbench-api", tools: ["memory_recall"] }], autonomy);
    expect(opts.map((s) => [s.server, s.whole, s.tools.map((t) => `${t.tool}:${t.granted}:${t.needs ?? ""}`)])).toEqual([
      ["gitlab-mcp", true, ["gitlab_get_file:true:", "gitlab_commit_files:true:draft"]],
      ["jira-mcp", false, ["jira_get_issue:true:"]],
      ["workbench-api", false, ["memory_recall:false:"]],
    ]);
    const start = allowedSelection(opts, [{ server: "gitlab-mcp", tools: ["gitlab_get_file", "gitlab_commit_files"] }, { server: "workbench-api", tools: ["memory_recall"] }], "suggest");
    expect([...start]).toEqual(["gitlab-mcp/gitlab_get_file"]);
    expect(grantsOf(opts, new Set(["jira-mcp/jira_get_issue", "gitlab-mcp/gitlab_commit_files"]))).toEqual([
      { server: "gitlab-mcp", tools: ["gitlab_commit_files"] },
      { server: "jira-mcp", tools: ["jira_get_issue"] },
    ]);
  });

  it("keeps the dial within the crew's ceiling", () => {
    expect(levelsWithin("")).toEqual(["suggest", "draft"]);
    expect(levelsWithin("ready")).toEqual(["suggest", "draft", "ready"]);
    expect(clampAutonomy("draft", "suggest")).toBe("suggest");
    expect(clampAutonomy("", "")).toBe("suggest");
  });

  it("runs a template's Agent in the crew's namespace", () => {
    expect(agentInCrew("crew-pilot/implementer", "crew-e2e")).toBe("crew-e2e/implementer");
  });
});

describe("bot cap (P0.13)", () => {
  it("parses dollars typed for a cap", () => {
    expect(parseCapCents("5")).toBe(500n);
    expect(parseCapCents("$2.5")).toBe(250n);
    expect(parseCapCents(" 0.50 ")).toBe(50n);
    expect(parseCapCents("")).toBe(0n);
    expect(parseCapCents("2.505")).toBeUndefined();
    expect(parseCapCents("ten")).toBeUndefined();
  });

  it("lets the crew's maintainer set a cap through SetLimit, and shows it", async () => {
    renderAt("/bots/bot_deps", "/bots/:botId", <BotDetailPage />);
    const card = (await screen.findByRole("heading", { name: "Spend this month" })).closest("section")!;
    expect(within(card).getByText(/no cap of its own/)).toBeInTheDocument();
    const set = vi.spyOn(api.usage, "setLimit");
    fireEvent.click(await within(card).findByRole("button", { name: "Set a cap" }));
    const dialog = screen.getByRole("dialog", { name: "Monthly cap for dependency-maintainer", hidden: true });
    fireEvent.change(within(dialog).getByLabelText("Cap in dollars a month"), { target: { value: "0.50" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save", hidden: true }));
    await waitFor(() => expect(set).toHaveBeenCalled());
    expect(set.mock.calls[0]![0].limit).toMatchObject({ subject: LimitSubject.BOT, subjectId: "bot_deps", monthlyCents: 50n });
    expect(await within(card).findByText(/of its \$0\.50 cap/)).toBeInTheDocument();
    expect(within(card).getByRole("button", { name: "Change cap" })).toBeInTheDocument();
  });

  it("says the bot stopped once it reaches its cap", async () => {
    renderAt("/bots/bot_deps", "/bots/:botId", <BotDetailPage />, (world) =>
      world.limits.push(create(LimitSchema, { subject: LimitSubject.BOT, subjectId: "bot_deps", monthlyCents: 50n, spentCentsMtd: 51n })),
    );
    expect(await screen.findByText("Bot cap reached")).toBeInTheDocument();
    expect(screen.getByText(/starts nothing more this month/)).toBeInTheDocument();
  });
});

describe("Library skills on a bot (P2.26 option A)", () => {
  it("shows a pinned skill, says a newer version is published, and moves to it through UpdateBot", async () => {
    renderAt("/bots/bot_fin_impl", "/bots/:botId", <BotDetailPage />);
    const list = await screen.findByRole("list", { name: "Library skills" });
    expect(within(list).getByRole("link", { name: "merge-request-descriptions" })).toHaveAttribute("href", "/library/lib_mr_descriptions");
    expect(within(list).getByText("1.0.0")).toBeInTheDocument();
    expect(await within(list).findByText(/Version 1.1.0 is published/)).toBeInTheDocument();

    const updated = vi.spyOn(api.bots, "updateBot");
    fireEvent.click(within(list).getByRole("button", { name: "Move to 1.1.0" }));
    await waitFor(() => expect(updated).toHaveBeenCalled());
    expect(updated.mock.calls[0]![0]).toMatchObject({ updateMask: { paths: ["skills"] }, spec: { skills: [{ entry: "lib_mr_descriptions", version: "1.1.0", digest: "" }] } });
    expect(await within(await screen.findByRole("list", { name: "Library skills" })).findByText("1.1.0")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByText(/Version 1.1.0 is published/)).toBeNull());
  });

  it("pins a published skill the crew may use at its newest version", async () => {
    renderAt("/bots/bot_fin_docs", "/bots/:botId", <BotDetailPage />);
    expect(await screen.findByText(/No Library skills pinned/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Add a skill" }));
    const pick = await screen.findByLabelText("Published skill");
    await waitFor(() => expect(within(pick).getByRole("option", { name: "merge-request-descriptions 1.1.0" })).toBeInTheDocument());
    // Drafts and skills in review are not offered.
    expect(within(pick).queryByRole("option", { name: /billing-export-guardrails|firestore-in-europe/ })).toBeNull();
    fireEvent.change(pick, { target: { value: "lib_mr_descriptions" } });
    const updated = vi.spyOn(api.bots, "updateBot");
    fireEvent.click(screen.getByRole("button", { name: "Pin it" }));
    await waitFor(() => expect(updated).toHaveBeenCalled());
    expect(updated.mock.calls[0]![0]).toMatchObject({ spec: { skills: [{ entry: "lib_mr_descriptions", version: "1.1.0" }] } });
    const list = await screen.findByRole("list", { name: "Library skills" });
    expect(within(list).getByRole("link", { name: "merge-request-descriptions" })).toBeInTheDocument();
  });
});
