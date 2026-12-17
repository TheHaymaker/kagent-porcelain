import { afterEach, describe, expect, it } from "vitest";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { setApiTransport } from "@/api/transport";
import { askable } from "@/apps/AskEngineerCard";
import { AppOrigin, AppStatus } from "@/gen/workbench/v1/apps_pb";
import { DANA, ME, makeApp } from "@/mock/world";
import { renderMockPage, useMockWorld } from "@/test/render";
import { AppsPage } from "./AppsPage";

afterEach(() => setApiTransport(undefined));

describe("Ask an engineer (P5.4)", () => {
  it("offers only apps Workbench built that the person owns and hasn't archived", () => {
    const mine = makeApp({ id: "a", name: "a", owner: ME });
    const theirs = makeApp({ id: "b", name: "b", owner: DANA });
    const linked = makeApp({ id: "c", name: "c", owner: ME, origin: AppOrigin.LINKED });
    const archived = makeApp({ id: "d", name: "d", owner: ME, status: AppStatus.ARCHIVED });
    expect(askable([mine, theirs, linked, archived], ME.id)).toEqual([mine]);
    expect(askable([mine], undefined)).toEqual([]);
  });

  it("puts an app in an engineering crew's Inbox in one action from the card at the bottom of Made", async () => {
    const world = useMockWorld();
    renderMockPage(<AppsPage />, "/made", "/made");
    await screen.findByRole("table", { name: "Made" });

    const card = screen.getByRole("region", { name: "Ask an engineer" });
    expect(card.compareDocumentPosition(screen.getByRole("table", { name: "Made" })) & Node.DOCUMENT_POSITION_PRECEDING).toBeTruthy();
    await userEvent.click(within(card).getByRole("button", { name: "Ask an engineer" }));

    const dialog = await screen.findByRole("dialog", { name: "Ask an engineer" });
    const app = await within(dialog).findByLabelText("App");
    expect(within(app).getAllByRole("option").map((o) => o.textContent)).toEqual(["lunch-poll", "invoice-reminders"]);
    const crew = within(dialog).getByLabelText("Crew");
    await userEvent.selectOptions(crew, "Payments");
    await userEvent.type(within(dialog).getByLabelText("What do you need help with? (optional)"), "Votes are counted twice");
    await userEvent.click(within(dialog).getByRole("button", { name: "Send to their Inbox" }));

    expect(await screen.findByText("lunch-poll is in Payments's Inbox.")).toBeInTheDocument();
    const item = world.ops.items.find((w) => w.kind === "handoff");
    expect(item).toMatchObject({ source: "workbench", title: "Help with lunch-poll", status: "unrouted" });
    expect(item?.body).toContain("Votes are counted twice");
    expect(world.apps.get("app_lunch")?.owner?.id).toBe(ME.id);
    expect(world.apps.get("app_lunch")?.origin).toBe(AppOrigin.BUILT);

    // Made says where it is waiting.
    const row = (await screen.findByRole("link", { name: "lunch-poll" })).closest("tr")!;
    expect(await within(row).findByText(/Waiting in Payments's Inbox/)).toBeInTheDocument();
  });

  it("says why when the same crew is asked twice before anyone picked it up", async () => {
    useMockWorld();
    renderMockPage(<AppsPage />, "/made", "/made");
    await screen.findByRole("table", { name: "Made" });
    for (let i = 0; i < 2; i++) {
      await userEvent.click(within(screen.getByRole("region", { name: "Ask an engineer" })).getByRole("button", { name: "Ask an engineer" }));
      const dialog = await screen.findByRole("dialog", { name: "Ask an engineer" });
      await within(dialog).findByLabelText("Crew");
      await userEvent.click(within(dialog).getByRole("button", { name: "Send to their Inbox" }));
    }
    expect(await within(screen.getByRole("dialog", { name: "Ask an engineer" })).findByText(/already has this in its Inbox/)).toBeInTheDocument();
  });
});
