import { afterEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { setApiTransport } from "@/api/transport";
import { api } from "@/api/clients";
import { ActionKind, KindPolicySchema } from "@/gen/workbench/v1/approvals_pb";
import { CrewMemberKind, CrewRole, CrewService, PolicyCeilingSchema } from "@/gen/workbench/v1/crews_pb";
import { BotRunSchema } from "@/gen/workbench/v1/bots_pb";
import { LimitSchema, LimitSubject } from "@/gen/workbench/v1/usage_pb";
import { timestampNow } from "@bufbuild/protobuf/wkt";
import { checkCeiling } from "@/mock/crews";
import { applyPersona } from "@/mock/persona";
import { CrewDetailPage } from "@/pages/crews/CrewDetailPage";
import { CrewsPage } from "@/pages/crews/CrewsPage";
import { CeilingDialog } from "@/pages/crews/CrewPolicy";
import { renderMockPage, useMockWorld, useServices } from "@/test/render";
import { ToastProvider } from "@/ui/Toast";

afterEach(() => setApiTransport(undefined));

describe("policy ceiling", () => {
  it("accepts a ceiling that only narrows the organisation's policy, and refuses one that widens it", () => {
    expect(() =>
      checkCeiling(
        create(PolicyCeilingSchema, {
          deniedTools: ["cloudrun_delete_*"],
          extraRules: [{ kind: ActionKind.NEW_SPEND, tools: ["bigquery_create_*"] }],
          overrides: [{ kind: ActionKind.PRODUCTION_DEPLOY, approverGroups: ["platform-approvers"], requesterMayDecide: false }],
        }),
      ),
    ).not.toThrow();
    expect(() => checkCeiling(create(PolicyCeilingSchema, { overrides: [{ kind: ActionKind.PRODUCTION_DEPLOY, approverGroups: ["finance-leads"] }] }))).toThrow(
      /may only narrow/,
    );
    expect(() => checkCeiling(create(PolicyCeilingSchema, { overrides: [{ kind: ActionKind.PRODUCTION_DEPLOY, requesterMayDecide: true }] }))).toThrow(/may only narrow/);
    expect(() => checkCeiling(create(PolicyCeilingSchema, { extraRules: [{ kind: ActionKind.ORDINARY, tools: ["x"] }] }))).toThrow();
  });

  it("shows the server's refusal in the editor", async () => {
    const setCrewPolicyCeiling = vi.fn(async () => {
      throw new ConnectError("A crew's policy may only narrow the organisation's: “finance-leads” is not an approver group for this kind.", Code.InvalidArgument);
    });
    useServices((r) => r.service(CrewService, { setCrewPolicyCeiling }));
    const onSaved = vi.fn();
    render(
      <ToastProvider>
        <CeilingDialog
          crewId="crew_1"
          ceiling={create(PolicyCeilingSchema, {})}
          org={[create(KindPolicySchema, { kind: ActionKind.PRODUCTION_DEPLOY, approverGroups: ["platform-approvers"] })]}
          open
          onClose={() => undefined}
          onSaved={onSaved}
        />
      </ToastProvider>,
    );
    fireEvent.change(screen.getByLabelText("Tools the crew's bots may never call"), { target: { value: "cloudrun_delete_*\n\n" } });
    fireEvent.click(screen.getByRole("button", { name: "Save ceiling" }));
    expect(await screen.findByText(/may only narrow the organisation's/)).toBeInTheDocument();
    expect((setCrewPolicyCeiling.mock.calls[0] as unknown[])[0]).toMatchObject({ crewId: "crew_1", ceiling: { deniedTools: ["cloudrun_delete_*"] } });
    expect(onSaved).not.toHaveBeenCalled();
  });
});

describe("CrewDetailPage", () => {
  it("lets a maintainer add members, and shows budget and shared conversations", async () => {
    useMockWorld();
    renderMockPage(<CrewDetailPage />, "/crews/crew_finance", "/crews/:crewId");
    expect(await screen.findByRole("heading", { name: "Finance Systems" })).toBeInTheDocument();
    expect(screen.getByText("$612.40")).toBeInTheDocument();
    expect(await screen.findByText(/Nightly ledger reconciliation fails on FX rows/)).toBeInTheDocument();
    // Tool grants are the platform team's; a maintainer changes the budget, as on Usage.
    expect(await screen.findByRole("button", { name: "Change budget" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Change tools" })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Add member" }));
    const dialog = await screen.findByRole("dialog", { name: "Add a member" });
    fireEvent.click(within(dialog).getByLabelText(/One person/));
    fireEvent.change(within(dialog).getByLabelText("Their Workbench ID or email"), { target: { value: "dana.lee@example.com" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Add" }));
    expect(await screen.findByText("dana.lee@example.com")).toBeInTheDocument();
    const { members } = await api.crews.getCrew({ id: "crew_finance" });
    expect(members.find((m) => m.subject === "dana.lee@example.com")).toMatchObject({ kind: CrewMemberKind.PERSON, role: CrewRole.MEMBER });
  });

  it("hides member management from an ordinary member", async () => {
    useMockWorld();
    renderMockPage(<CrewDetailPage />, "/crews/crew_data", "/crews/:crewId");
    expect(await screen.findByRole("heading", { name: "Data Platform" })).toBeInTheDocument();
    await screen.findByRole("heading", { name: "Approval rules" });
    expect(screen.queryByRole("button", { name: "Add member" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Edit approval rules" })).toBeNull();
    await expect(api.crews.addCrewMember({ crewId: "crew_data", member: { kind: CrewMemberKind.PERSON, subject: "x", role: CrewRole.MEMBER } })).rejects.toThrow(/maintainers/);
  });

  it("gives a platform engineer the budget and tool controls", async () => {
    const world = useMockWorld();
    applyPersona(world, "platform");
    renderMockPage(<CrewDetailPage />, "/crews/crew_finance", "/crews/:crewId");
    expect(await screen.findByRole("button", { name: "Change budget" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Change tools" })).toBeInTheDocument();
  });

  it("lets a platform engineer duplicate a crew without its secrets or history (P1.27)", async () => {
    const world = useMockWorld();
    applyPersona(world, "platform");
    renderMockPage(<CrewDetailPage />, "/crews/crew_finance", "/crews/:crewId");
    fireEvent.click(await screen.findByRole("button", { name: "Duplicate" }));
    const dialog = await screen.findByRole("dialog", { name: "Duplicate Finance Systems" });
    expect(within(dialog).getByText(/Leaves out: Secrets, tokens, the model gateway key/)).toBeInTheDocument();
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "Finance Two" } });
    fireEvent.change(within(dialog).getByLabelText("Short name"), { target: { value: "finance-two" } });
    fireEvent.click(within(dialog).getByLabelText("Copy the members too"));
    fireEvent.click(within(dialog).getByRole("button", { name: "Duplicate" }));
    const done = await screen.findByRole("dialog", { name: "Finance Two is ready" });
    expect(within(done).getByRole("link", { name: "Open Finance Two" })).toHaveAttribute("href", "/crews/crew_finance_two");
    const src = await api.crews.getCrew({ id: "crew_finance" });
    const copy = await api.crews.getCrew({ id: "crew_finance_two" });
    expect(copy.crew?.monthlyBudgetCents).toBe(src.crew?.monthlyBudgetCents);
    expect(copy.grants).toEqual(src.grants);
    expect(copy.members.map((m) => m.subject).sort()).toEqual(src.members.map((m) => m.subject).sort());
    expect((await api.crews.listCrewSessions({ crewId: "crew_finance_two" })).sessions).toEqual([]);
  });

  it("does not offer Duplicate to a maintainer", async () => {
    useMockWorld();
    renderMockPage(<CrewDetailPage />, "/crews/crew_finance", "/crews/:crewId");
    expect(await screen.findByRole("heading", { name: "Finance Systems" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Duplicate" })).toBeNull();
    await expect(api.crews.duplicateCrew({ id: "crew_finance", slug: "x-copy", name: "X" })).rejects.toThrow(/platform/);
  });
});

describe("mock crew service", () => {
  it("shares only the creator's own conversation, with crews they belong to", async () => {
    const world = useMockWorld();
    const mine = [...world.sessions.values()].find((s) => s.creator === world.me.id)!;
    await api.crews.shareSessionToCrew({ crewId: "crew_finance", sessionId: mine.id });
    const { sessions } = await api.crews.listCrewSessions({ crewId: "crew_finance" });
    expect(sessions.map((s) => s.sessionId)).toContain(mine.id);
    // A crew Ava isn't in is not even visible to her.
    await expect(api.crews.shareSessionToCrew({ crewId: "crew_payments", sessionId: mine.id })).rejects.toThrow(/not found/);
    const sams = [...world.sessions.values()].find((s) => s.creator !== world.me.id)!;
    await expect(api.crews.shareSessionToCrew({ crewId: "crew_finance", sessionId: sams.id })).rejects.toThrow(/started a conversation/);
    await waitFor(async () => expect((await api.crews.listCrews({ mine: true })).crews.map((c) => c.id).sort()).toEqual(["crew_data", "crew_finance"]));
  });
});

describe("New crew from a template (P1.25)", () => {
  it("lets a platform engineer start a team's crew from the Team crew template", async () => {
    const world = useMockWorld();
    applyPersona(world, "platform");
    renderMockPage(<CrewsPage />, "/crews", "/crews");
    fireEvent.click(await screen.findByRole("button", { name: "New crew" }));
    const dialog = await screen.findByRole("dialog", { name: "New crew" });
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "Payments" } });
    const start = await within(dialog).findByLabelText("Start from");
    fireEvent.change(start, { target: { value: "team" } });
    expect(within(dialog).getByText(/Bots: triage, implementer, mr-reviewer, ci-watcher, docs-writer/)).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole("button", { name: "Create crew" }));
    await waitFor(async () => expect((await api.crews.listCrews({})).crews.map((c) => c.slug)).toContain("payments"));
    await expect(api.crews.createCrew({ slug: "other", name: "Other", template: "nope" })).rejects.toThrow(/no crew template/);
  });
});

describe("mock crew presets (P5.6)", () => {
  it("applies the Software factory once; applying it again changes nothing", async () => {
    const world = useMockWorld();
    applyPersona(world, "platform");
    const { templates } = await api.crews.listCrewTemplates({});
    expect(templates.find((t) => t.name === "factory")).toMatchObject({ title: "Software factory", defaultBot: "triage", ifAlertSource: ["oncall-investigator"] });
    const first = await api.crews.applyCrewTemplate({ crewId: "crew_finance", template: "factory" });
    expect(first.bots).toContain("triage");
    const again = await api.crews.applyCrewTemplate({ crewId: "crew_finance", template: "factory" });
    expect(again.bots).toEqual([]);
  });

  it("offers the Maker workspace with the Concierge and the Analyst, and applies it once", async () => {
    const world = useMockWorld();
    applyPersona(world, "platform");
    const { templates } = await api.crews.listCrewTemplates({});
    expect(templates.find((t) => t.name === "maker")).toMatchObject({ title: "Maker workspace", bots: ["concierge", "analyst"], defaultBot: "" });
    const first = await api.crews.applyCrewTemplate({ crewId: "crew_finance", template: "maker" });
    expect(first.bots).toEqual(["concierge", "analyst"]);
    const again = await api.crews.applyCrewTemplate({ crewId: "crew_finance", template: "maker" });
    expect(again.bots).toEqual([]);
  });
});

describe("spend by bot (P0.7)", () => {
  it("lists each of the crew's bots with its spend this month and its cap", async () => {
    const world = useMockWorld();
    world.ops.runs.push(create(BotRunSchema, { id: "run_now", botId: "bot_deps", startedAt: timestampNow(), costCents: 75n }));
    world.limits.push(create(LimitSchema, { subject: LimitSubject.BOT, subjectId: "bot_deps", monthlyCents: 50n }));
    renderMockPage(<CrewDetailPage />, "/crews/crew_finance", "/crews/:crewId");
    const table = await screen.findByRole("table", { name: "Spend by bot this month" });
    const link = within(table).getByRole("link", { name: "dependency-maintainer" });
    expect(link).toHaveAttribute("href", "/bots/bot_deps");
    const row = link.closest("tr")!;
    expect(within(row).getByText("$0.50")).toBeInTheDocument();
    expect(within(row).getByText("Cap reached")).toBeInTheDocument();
    // Highest spend first, and only this crew's bots.
    const amounts = within(table)
      .getAllByRole("row")
      .slice(1)
      .map((r) => Number(r.querySelector("td.num")!.textContent!.replace(/[$,]/g, "")));
    expect(amounts).toEqual([...amounts].sort((a, b) => b - a));
    const names = within(table).getAllByRole("link").map((a) => a.textContent);
    expect(names).not.toContain("oncall-investigator");
  });

  it("tells an outsider nothing about another crew's bots", async () => {
    useMockWorld();
    await expect(api.usage.listBotSpend({ crewId: "crew_nope" })).rejects.toMatchObject({ code: Code.NotFound });
  });
});
