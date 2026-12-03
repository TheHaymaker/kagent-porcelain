/**
 * The bot, work-item and audit screens over the mock world, which keeps the
 * server's permission rules: what each role is offered on screen.
 */
import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { create } from "@bufbuild/protobuf";
import type { ReactElement } from "react";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { AuditService } from "@/gen/workbench/v1/audit_pb";
import { GetMeResponseSchema } from "@/gen/workbench/v1/identity_pb";
import { createMockTransport } from "@/mock/transport";
import { resetMockWorld } from "@/mock/world";
import { applyPersona } from "@/mock/persona";
import { useServices } from "@/test/render";
import { BotDetailPage } from "./BotDetailPage";
import { WorkItemDetailPage } from "./WorkItemDetailPage";
import { VerifyChain } from "./VerifyChain";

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
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path={route} element={page} />
        </Routes>
      </MemoryRouter>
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

describe("work item detail", () => {
  it("shows the routing decision and no Replay to a crew member", async () => {
    renderAs("requester", "/work-items/wi_fin_231", "/work-items/:itemId", <WorkItemDetailPage />);
    expect(await screen.findByRole("heading", { name: "Where it went" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Replay" })).toBeNull();
  });

  it("lets a platform engineer replay it", async () => {
    vi.spyOn(window, "confirm").mockReturnValue(true);
    renderAs("platform", "/work-items/wi_teams_lunch", "/work-items/:itemId", <WorkItemDetailPage />);
    fireEvent.click(await screen.findByRole("button", { name: "Replay" }));
    await waitFor(() => expect(screen.getAllByText("Replay")).toHaveLength(2));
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
