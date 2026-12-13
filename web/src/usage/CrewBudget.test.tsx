import { afterEach, describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { timestampNow } from "@bufbuild/protobuf/wkt";
import { Code } from "@connectrpc/connect";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { setApiTransport } from "@/api/transport";
import { api } from "@/api/clients";
import { BotRunSchema } from "@/gen/workbench/v1/bots_pb";
import { crewState } from "@/mock/crews";
import { renderMockPage, useMockWorld } from "@/test/render";
import { CrewBudgetSection } from "./CrewBudget";
import { parseDollars, surfaceLabel } from "./logic";

afterEach(() => setApiTransport(undefined));

function useUsedUp(crewId: string) {
  const world = useMockWorld();
  const crew = crewState(world).crews.get(crewId)!;
  crew.monthlyBudgetCents = 150_000n;
  crew.spentCentsMtd = 150_000n;
  return world;
}

describe("crew budget on the Usage screen (P0.12)", () => {
  it("parses dollar amounts and names surfaces", () => {
    expect(parseDollars("250")).toBe(25_000n);
    expect(parseDollars("$1,250.50")).toBe(125_050n);
    expect(parseDollars("ten")).toBeUndefined();
    expect(surfaceLabel("mcp")).toBe("/mcp");
    expect(surfaceLabel("")).toBe("not reported");
  });

  it("shows a used-up budget with what it holds, and a maintainer raises it with a reason, then undoes it", async () => {
    useUsedUp("crew_finance");
    renderMockPage(<CrewBudgetSection crewId="crew_finance" />, "/usage");
    const banner = await screen.findByRole("region", { name: "Finance Systems used its monthly budget" });
    expect(within(banner).getByText(/Paused bots ·/)).toBeInTheDocument();
    fireEvent.click(within(banner).getByRole("button", { name: "Raise budget" }));

    const dialog = await screen.findByRole("dialog", { name: "Raise the monthly budget" });
    fireEvent.change(within(dialog).getByLabelText("New monthly cap (USD)"), { target: { value: "2000" } });
    const confirm = within(dialog).getByRole("button", { name: "Raise budget" });
    expect(confirm).toBeDisabled(); // a reason is required
    fireEvent.change(within(dialog).getByLabelText("Reason"), { target: { value: "Month-end reconciliation" } });
    fireEvent.click(confirm);

    expect(await screen.findByText(/Budget raised to \$2,000\.00/)).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("region", { name: /used its monthly budget/ })).not.toBeInTheDocument());

    fireEvent.click(screen.getByRole("button", { name: "Undo" }));
    expect(await screen.findByText(/Budget back to \$1,500\.00/)).toBeInTheDocument();
    expect(await screen.findByRole("region", { name: "Finance Systems used its monthly budget" })).toBeInTheDocument();
  });

  it("sends a member who is not a maintainer to ask one", async () => {
    useUsedUp("crew_data");
    renderMockPage(<CrewBudgetSection crewId="crew_data" />, "/usage");
    const banner = await screen.findByRole("region", { name: "Data Platform used its monthly budget" });
    expect(within(banner).queryByRole("button", { name: "Raise budget" })).not.toBeInTheDocument();
    expect(within(banner).getByRole("link", { name: "Ask a maintainer" })).toHaveAttribute("href", "/crews/crew_data");
    await expect(api.usage.raiseCrewBudget({ crewId: "crew_data", monthlyCents: 200_000n, reason: "more" })).rejects.toMatchObject({
      code: Code.PermissionDenied,
    });
  });

  it("refuses a raise that is not higher or has no reason", async () => {
    useMockWorld();
    await expect(api.usage.raiseCrewBudget({ crewId: "crew_finance", monthlyCents: 100n, reason: "x" })).rejects.toMatchObject({ code: Code.InvalidArgument });
    await expect(api.usage.raiseCrewBudget({ crewId: "crew_finance", monthlyCents: 900_000n, reason: " " })).rejects.toMatchObject({
      code: Code.InvalidArgument,
    });
  });

  it("lists spend per bot and the crew's sessions with their surface", async () => {
    const world = useMockWorld();
    world.ops.runs.push(create(BotRunSchema, { id: "run_s", botId: "bot_deps", sessionId: "sess_42", startedAt: timestampNow(), costCents: 75n }));
    renderMockPage(<CrewBudgetSection crewId="crew_finance" />, "/usage");
    const bars = await screen.findByRole("list", { name: "Spend per bot in Finance Systems" });
    expect(within(bars).getByRole("link", { name: "dependency-maintainer" })).toHaveAttribute("href", "/bots/bot_deps");
    const table = await screen.findByRole("table", { name: "Finance Systems gateway sessions" });
    const row = within(table).getByText("sess_42").closest("tr")!;
    expect(within(row).getByText("bot")).toBeInTheDocument();
    expect(within(row).getByRole("link", { name: "dependency-maintainer" })).toBeInTheDocument();
  });
});
