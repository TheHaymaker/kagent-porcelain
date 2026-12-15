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
    expect(surfaceLabel("mcp")).toBe("Editor");
    expect(surfaceLabel("")).toBe("not reported");
  });

  it("shows a used-up budget with what it holds, and a maintainer raises it with a reason, then undoes it", async () => {
    useUsedUp("crew_finance");
    renderMockPage(<CrewBudgetSection crewId="crew_finance" />, "/usage");
    const banner = await screen.findByRole("region", { name: "Finance Systems used its monthly budget" });
    expect(within(banner).getByText(/Paused bots ·/)).toBeInTheDocument();
    fireEvent.click(within(banner).getByRole("button", { name: "Raise budget" }));

    const dialog = await screen.findByRole("dialog", { name: "Raise the monthly budget" });
    fireEvent.change(within(dialog).getByLabelText("New monthly budget (USD)"), { target: { value: "2000" } });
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
    await expect(api.usage.changeCrewBudget({ crewId: "crew_data", monthlyCents: 200_000n, reason: "more" })).rejects.toMatchObject({
      code: Code.PermissionDenied,
    });
  });

  it("lets a maintainer lower the budget, warns when that pauses the crew, and undoes it", async () => {
    useMockWorld();
    renderMockPage(<CrewBudgetSection crewId="crew_finance" />, "/usage");
    fireEvent.click(await screen.findByRole("button", { name: "Change budget" }));
    const dialog = await screen.findByRole("dialog", { name: "Change the monthly budget" });
    fireEvent.change(within(dialog).getByLabelText("New monthly budget (USD)"), { target: { value: "500" } });
    expect(within(dialog).getByRole("status")).toHaveTextContent(/pause as soon as you save/);
    fireEvent.change(within(dialog).getByLabelText("Reason"), { target: { value: "Quarter-end savings" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Lower budget" }));

    expect(await screen.findByText(/Budget lowered to \$500\.00 · the crew's bots and new work are paused/)).toBeInTheDocument();
    expect(await screen.findByRole("region", { name: "Finance Systems used its monthly budget" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Undo" }));
    expect(await screen.findByText(/Budget back to \$1,500\.00/)).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("region", { name: /used its monthly budget/ })).not.toBeInTheDocument());
  });

  it("hides Change budget from a member who is not a maintainer", async () => {
    useMockWorld();
    renderMockPage(<CrewBudgetSection crewId="crew_data" />, "/usage");
    await screen.findByRole("heading", { name: "Data Platform" });
    expect(screen.queryByRole("button", { name: "Change budget" })).not.toBeInTheDocument();
  });

  it("refuses a change to $0, to the same amount, or with no reason", async () => {
    useMockWorld();
    await expect(api.usage.changeCrewBudget({ crewId: "crew_finance", monthlyCents: 0n, reason: "x" })).rejects.toMatchObject({ code: Code.InvalidArgument });
    await expect(api.usage.changeCrewBudget({ crewId: "crew_finance", monthlyCents: 150_000n, reason: "x" })).rejects.toMatchObject({ code: Code.InvalidArgument });
    await expect(api.usage.changeCrewBudget({ crewId: "crew_finance", monthlyCents: 900_000n, reason: " " })).rejects.toMatchObject({
      code: Code.InvalidArgument,
    });
  });

  it("lists spend per bot and this month's spend by conversation, with where each started", async () => {
    const world = useMockWorld();
    const convo = world.addSession("Bump lodash in the ledger service");
    world.ops.runs.push(create(BotRunSchema, { id: "run_s", botId: "bot_deps", sessionId: convo.id, startedAt: timestampNow(), costCents: 75n }));
    renderMockPage(<CrewBudgetSection crewId="crew_finance" />, "/usage");
    const bars = await screen.findByRole("list", { name: "Spend per bot in Finance Systems" });
    expect(within(bars).getByRole("link", { name: "dependency-maintainer" })).toHaveAttribute("href", "/bots/bot_deps");
    const table = await screen.findByRole("table", { name: "Finance Systems spend by conversation" });
    expect(within(table).getByRole("columnheader", { name: "Who" })).toBeInTheDocument();
    expect(within(table).getByRole("columnheader", { name: "Started from" })).toBeInTheDocument();
    const title = await within(table).findByRole("link", { name: "Bump lodash in the ledger service" });
    expect(title).toHaveAttribute("href", `/c/${encodeURIComponent(convo.id)}`);
    const row = title.closest("tr")!;
    expect(within(row).getByText("Bot")).toBeInTheDocument();
    expect(within(row).getByRole("link", { name: "dependency-maintainer" })).toBeInTheDocument();
  });
  it("says how much of the crew's spend no bot or conversation accounts for, instead of saying nothing was spent", async () => {
    const world = useMockWorld();
    world.ops.runs.length = 0;
    crewState(world).crews.get("crew_finance")!.spentCentsMtd = 470n;
    renderMockPage(<CrewBudgetSection crewId="crew_finance" />, "/usage");
    expect(await screen.findByText("No conversations to list")).toBeInTheDocument();
    expect(screen.queryByText("No usage yet")).not.toBeInTheDocument();
    expect(screen.getByText(/Finance Systems spent \$4\.70 this month/)).toBeInTheDocument();
    expect(screen.getByText(/\$4\.70 of the crew\u2019s spend isn\u2019t matched to a bot/)).toBeInTheDocument();
  });

  it("says No limit for your own spend when the crew sets no limit for each person", async () => {
    useMockWorld();
    renderMockPage(<CrewBudgetSection crewId="crew_finance" />, "/usage");
    expect(await screen.findByText("Your spend in this crew")).toBeInTheDocument();
    expect(screen.queryByText("Your limit in this crew")).not.toBeInTheDocument();
    expect(screen.getByText(/^No limit/)).toBeInTheDocument();
  });

  it("shows no usage yet when the crew spent nothing", async () => {
    const world = useMockWorld();
    world.ops.runs.length = 0;
    crewState(world).crews.get("crew_finance")!.spentCentsMtd = 0n;
    renderMockPage(<CrewBudgetSection crewId="crew_finance" />, "/usage");
    expect(await screen.findByText("No usage yet")).toBeInTheDocument();
    expect(screen.queryByText(/isn\u2019t matched/)).not.toBeInTheDocument();
  });
});
