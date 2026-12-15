/**
 * Readiness checklists (ADR 0020 section 3) on the integration, crew and
 * bot pages, over the mock world: what stops work, and the link to each fix.
 */
import { afterEach, describe, expect, it } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { create } from "@bufbuild/protobuf";
import type { ReactElement } from "react";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { GetMeResponseSchema } from "@/gen/workbench/v1/identity_pb";
import { ReadinessCheckSchema, ReadinessKind, ReadinessStatus } from "@/gen/workbench/v1/readiness_pb";
import { createMockTransport } from "@/mock/transport";
import { resetMockWorld } from "@/mock/world";
import { applyPersona } from "@/mock/persona";
import { ToastProvider } from "@/ui/Toast";
import { BotDetailPage } from "@/pages/BotDetailPage";
import { CrewDetailPage } from "@/pages/crews/CrewDetailPage";
import { IntegrationDetailPage } from "@/pages/integrations/IntegrationDetailPage";
import { checkStatusLabel, groupChecks, readinessSummary } from "./logic";

afterEach(() => setApiTransport(undefined));

function renderAt(path: string, route: string, page: ReactElement) {
  const world = resetMockWorld(0);
  applyPersona(world, "requester");
  setApiTransport(createMockTransport(world));
  const me = create(GetMeResponseSchema, { person: world.me, roles: world.roles });
  return render(
    <StaticAuthProvider me={me}>
      <ToastProvider>
        <MemoryRouter initialEntries={[path]}>
          <Routes>
            <Route path={route} element={page} />
          </Routes>
        </MemoryRouter>
      </ToastProvider>
    </StaticAuthProvider>,
  );
}

async function panel() {
  const heading = await screen.findByRole("heading", { name: "Readiness" });
  return heading.closest("section") as HTMLElement;
}

function line(section: HTMLElement, code: string) {
  const li = section.querySelector(`[data-code="${code}"]`);
  if (!li) throw new Error(`no ${code} line`);
  return li as HTMLElement;
}

describe("readiness panels", () => {
  it("lists what stops an integration, with the fix where it is", async () => {
    renderAt("/integrations/int_fin_jira", "/integrations/:integrationId", <IntegrationDetailPage />);
    const section = await panel();
    await waitFor(() => expect(section.querySelector('[data-code="integration.default_bot_inactive"]')).not.toBeNull());
    const paused = line(section, "integration.default_bot_inactive");
    expect(paused).toHaveTextContent("ticket-triager is paused");
    expect(paused).toHaveTextContent("Needs you");
    expect(within(paused).getByRole("link", { name: "Resume the bot" })).toHaveAttribute("href", "/bots/bot_triage");
    expect(line(section, "integration.label_filter")).toHaveTextContent("Optional");
    expect(line(section, "crew.budget_spent")).toHaveTextContent("Ready");
    expect(within(section).getByText(/things? stops? work/)).toBeInTheDocument();
  });

  it("tells a crew with no tool grants that its bots may use none", async () => {
    renderAt("/crews/crew_data", "/crews/:crewId", <CrewDetailPage />);
    const section = await panel();
    await waitFor(() => expect(line(section, "crew.no_tool_grants")).toHaveTextContent("Needs you"));
  });

  it("flags a bot's tools its crew may not use, linking to the crew", async () => {
    renderAt("/bots/bot_oncall", "/bots/:botId", <BotDetailPage />);
    const section = await panel();
    await waitFor(() => expect(line(section, "bot.tools_not_granted")).toHaveTextContent("observability-mcp/logs_query"));
    expect(within(line(section, "bot.tools_not_granted")).getByRole("link", { name: "Grant them to the crew" })).toHaveAttribute("href", "/crews/crew_payments");
    expect(line(section, "bot.draft")).toHaveTextContent("Needs you");
  });
});

describe("readiness logic", () => {
  const check = (code: string, status: ReadinessStatus, subjectKind: ReadinessKind, subjectId: string, subjectName: string) =>
    create(ReadinessCheckSchema, { code, status, subjectKind, subjectId, subjectName, message: code });

  it("groups by subject, needs-you first", () => {
    const groups = groupChecks([
      check("integration.off", ReadinessStatus.READY, ReadinessKind.INTEGRATION, "i1", "sample"),
      check("integration.no_default_bot", ReadinessStatus.NEEDS_YOU, ReadinessKind.INTEGRATION, "i1", "sample"),
      check("crew.budget_spent", ReadinessStatus.READY, ReadinessKind.CREW, "c1", "E2E"),
    ]);
    expect(groups.map((g) => g.title)).toEqual(["Integration: sample", "Crew: E2E"]);
    expect(groups[0]?.checks.map((c) => c.code)).toEqual(["integration.no_default_bot", "integration.off"]);
  });

  it("sums up", () => {
    expect(readinessSummary([])).toBe("Ready for work.");
    expect(readinessSummary([check("a", ReadinessStatus.NEEDS_YOU, ReadinessKind.BOT, "b", "b")])).toBe("1 thing stops work.");
  });

  it("says when only a platform engineer can fix it", () => {
    const engineer = create(ReadinessCheckSchema, { code: "crew.no_gateway_key", status: ReadinessStatus.NEEDS_YOU, fix: { label: "Ask a platform engineer to provision it" } });
    const yours = create(ReadinessCheckSchema, { code: "bot.draft", status: ReadinessStatus.NEEDS_YOU, fix: { label: "Activate" } });
    expect(checkStatusLabel(engineer)).toBe("Needs a platform engineer");
    expect(checkStatusLabel(yours)).toBe("Needs you");
    expect(readinessSummary([engineer])).toBe("1 thing stops work. A platform engineer needs to fix it.");
    expect(readinessSummary([engineer, yours])).toBe("2 things stop work. A platform engineer needs to fix 1 of them.");
  });
});
