/** The Review panel on a merge request's page (P1.19). */
import { afterEach, describe, expect, it } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { create } from "@bufbuild/protobuf";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { GetMeResponseSchema } from "@/gen/workbench/v1/identity_pb";
import { ReviewPanelOfferSchema, ReviewPanelSeatSchema } from "@/gen/workbench/v1/ingest_pb";
import { createMockTransport } from "@/mock/transport";
import { resetMockWorld } from "@/mock/world";
import { applyPersona } from "@/mock/persona";
import { WorkItemDetailPage } from "./WorkItemDetailPage";
import { panelCostLine, panelSeatsLine } from "./ReviewPanelSection";

afterEach(() => setApiTransport(undefined));

function renderItem(id: string) {
  const world = resetMockWorld(0);
  applyPersona(world, "requester");
  setApiTransport(createMockTransport(world));
  const me = create(GetMeResponseSchema, { person: world.me, roles: world.roles });
  return render(
    <StaticAuthProvider me={me}>
      <MemoryRouter initialEntries={[`/work-items/${id}`]}>
        <Routes>
          <Route path="/work-items/:itemId" element={<WorkItemDetailPage />} />
        </Routes>
      </MemoryRouter>
    </StaticAuthProvider>,
  );
}

describe("Review panel", () => {
  it("says the passes and rough cost, and names each reviewer with its model", () => {
    const offer = create(ReviewPanelOfferSchema, {
      seats: [
        create(ReviewPanelSeatSchema, { bot: "review-panel", displayName: "Review panel (Gemini)", model: "gemini-4-neon" }),
        create(ReviewPanelSeatSchema, { bot: "review-panel-oss", displayName: "Review panel (gpt-oss)", model: "gpt-oss-120b" }),
      ],
      estimateMicros: 300_000n,
    });
    expect(panelCostLine(offer)).toBe("two passes, about $0.30");
    expect(panelSeatsLine(offer)).toBe("Review panel (Gemini) on gemini-4-neon and Review panel (gpt-oss) on gpt-oss-120b");
  });

  it("lets a crew member ask on a merge request, after confirming the cost", async () => {
    renderItem("wi_fin_mr_58");
    const ask = await screen.findByRole("button", { name: /Ask the Review panel \(two passes, about \$0\.30\)/ });
    fireEvent.click(ask);
    const dialog = await screen.findByRole("dialog", { name: "Ask the Review panel?" });
    expect(within(dialog).getByText(/from the crew's budget/)).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole("button", { name: "Ask the Review panel" }));
    expect(await screen.findByText("Reviewing")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Ask the Review panel \(/ })).toBeNull();
    expect(screen.getByRole("link", { name: "its reviews" })).toHaveAttribute("href", expect.stringMatching(/^\/board\?goal=/));
  });

  it("is not offered on an issue", async () => {
    renderItem("wi_fin_231");
    expect(await screen.findByRole("heading", { name: "Routing decisions" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Review panel" })).toBeNull();
  });
});
