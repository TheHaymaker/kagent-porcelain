/** The usage page with nothing recorded and no limits set. */
import { afterEach, describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { createRouterTransport } from "@connectrpc/connect";
import { MemoryRouter } from "react-router";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { GetMeResponseSchema, Role } from "@/gen/workbench/v1/identity_pb";
import { UsageGroupBy, UsageService } from "@/gen/workbench/v1/usage_pb";
import { UsagePage } from "./UsagePage";

afterEach(() => setApiTransport(undefined));

function renderUsage(roles: Role[], appLines: { key: string; costCents: bigint }[] = []) {
  setApiTransport(createRouterTransport((router) =>
    router.service(UsageService, {
      async getUsageSummary(request) {
        const lines = request.groupBy === UsageGroupBy.APP ? appLines : [];
        return { lines, totalCostCents: lines.reduce((s, l) => s + l.costCents, 0n) };
      },
      async listLimits() {
        return { limits: [] };
      },
    }),
  ));
  const me = create(GetMeResponseSchema, { person: { id: "u-ava", displayName: "Ava" }, roles });
  render(
    <StaticAuthProvider me={me}>
      <MemoryRouter>
        <UsagePage />
      </MemoryRouter>
    </StaticAuthProvider>,
  );
}

describe("usage page", () => {
  it("says no limit applies, and how one gets set, instead of an empty section", async () => {
    renderUsage([Role.REQUESTER]);
    expect(await screen.findByText("No spending limit applies to you")).toBeInTheDocument();
    expect(screen.getByText(/A platform engineer can set a monthly limit/)).toBeInTheDocument();
    expect(await screen.findByText(/Nothing recorded for you yet/)).toBeInTheDocument();
    expect(screen.queryByText(/features-check/)).toBeNull();
    // The charts are the caller's own spend, and say that crew spend is not in them.
    expect(screen.getByRole("heading", { name: "Your spend per day, last 14 days" })).toBeInTheDocument();
    expect(screen.getByText(/count only spend tied to you\. Crew spend that isn't tied to a person/)).toBeInTheDocument();
  });

  it("tells platform engineers how to set limits and where to look when nothing is metered", async () => {
    renderUsage([Role.REQUESTER, Role.PLATFORM_ENGINEER]);
    expect(await screen.findByText("No spending limits are set yet")).toBeInTheDocument();
    // The setup steps are in the docs, not on the page.
    expect(screen.getByRole("link", { name: /How to set a limit/ })).toHaveAttribute("href", expect.stringContaining("setup-checklist.md#10-spending-limits"));
    expect(await screen.findByRole("link", { name: /the setup docs say what to check/ })).toHaveAttribute("href", expect.stringContaining("setup-checklist.md#10-spending-limits"));
    expect(screen.queryByText(/SetLimit|features-check|crews\.liteLLM\.agentModel/)).toBeNull();
  });

  it("names usage outside any app", async () => {
    renderUsage([Role.REQUESTER], [{ key: "", costCents: 120n }]);
    expect(await screen.findByText("Not tied to an app")).toBeInTheDocument();
  });
});
