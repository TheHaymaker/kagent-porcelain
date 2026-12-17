import { afterEach, describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { fireEvent, screen, within } from "@testing-library/react";
import { api } from "@/api/clients";
import { setApiTransport } from "@/api/transport";
import { BotLibraryMode } from "@/gen/workbench/v1/bots_pb";
import { LibraryEntryKind, LibraryEntrySchema, LibraryScope, LibraryVersionSchema, LibraryVersionStatus } from "@/gen/workbench/v1/library_pb";
import { BotDetailPage } from "@/pages/BotDetailPage";
import { LibraryEntryPage } from "@/pages/library/LibraryEntryPage";
import { renderMockPage, useMockWorld } from "@/test/render";
import { mayAddVersion, versionActions } from "./logic";

afterEach(() => setApiTransport(undefined));

describe("bot library (P1.26)", () => {
  it("offers use, not install, for a library bot, and no hand-written versions", () => {
    const entry = create(LibraryEntrySchema, { id: "e", kind: LibraryEntryKind.BOT, scope: LibraryScope.ORGANISATION, owner: { id: "u-ava" } });
    const published = create(LibraryVersionSchema, { status: LibraryVersionStatus.PUBLISHED });
    const viewer = { personId: "u-ava", platform: false, crewIds: ["crew_a"] };
    expect(versionActions(entry, published, viewer)).toMatchObject({ install: false, use: true });
    expect(mayAddVersion(entry, viewer)).toBe(false);
  });

  it("shows what a used bot follows, and pins and unpins it", async () => {
    useMockWorld();
    renderMockPage(<BotDetailPage />, "/bots/bot_fin_docs", "/bots/:botId");
    const card = within(await screen.findByRole("region", { name: "Library" }));
    expect(await card.findByText(/and follows new versions/)).toBeInTheDocument();
    fireEvent.change(await card.findByLabelText("Pin to a version"), { target: { value: "lib_docs_bot_v1" } });
    fireEvent.click(card.getByRole("button", { name: "Pin" }));
    expect(await card.findByText("pinned to 1.0.0")).toBeInTheDocument();
    expect(card.getByText(/the latest is 1.1.0/)).toBeInTheDocument();
    fireEvent.click(card.getByRole("button", { name: "Follow the latest" }));
    expect(await card.findByText(/and follows new versions/)).toBeInTheDocument();
    fireEvent.click(card.getByText("What changed in each version"));
    expect(card.getByText("Tools added: gitlab-mcp/gitlab_list_branches")).toBeInTheDocument();
  });

  it("publishes a crew's bot for review", async () => {
    useMockWorld();
    renderMockPage(<BotDetailPage />, "/bots/bot_fin_impl", "/bots/:botId");
    const card = within(await screen.findByRole("region", { name: "Library" }));
    fireEvent.click(await card.findByRole("button", { name: "Publish to the Library" }));
    const dialog = within(await screen.findByRole("dialog", { name: "Publish to the Library" }));
    fireEvent.click(dialog.getByRole("button", { name: "Send for review" }));
    expect(await card.findByText(/Version 1.0.0 is waiting on review/)).toBeInTheDocument();
  });

  it("copies a library bot into a crew as a draft that doesn't follow", async () => {
    useMockWorld();
    renderMockPage(<LibraryEntryPage />, "/library/lib_docs_bot", "/library/:entryId");
    expect(await screen.findAllByRole("button", { name: "Use in a crew" })).toHaveLength(2);
    expect(screen.queryByRole("button", { name: "Install into a crew" })).toBeNull();
    fireEvent.click(screen.getAllByRole("button", { name: "Use in a crew" })[0]!);
    const dialog = within(await screen.findByRole("dialog", { name: "Add docs-writer to a crew" }));
    fireEvent.click(dialog.getByRole("radio", { name: /Copy it in/ }));
    fireEvent.click(dialog.getByRole("button", { name: "Add as a draft" }));
    expect(await screen.findByText(/Added docs-writer as a draft/)).toBeInTheDocument();
    const bots = (await api.bots.listBots({})).bots.filter((b) => b.name.startsWith("docs-writer") && b.id !== "bot_fin_docs");
    expect(bots).toHaveLength(1);
    const { origin } = await api.bots.getBotLibraryOrigin({ botId: bots[0]!.id });
    expect(origin?.mode).toBe(BotLibraryMode.COPY);
  });
});
