/** An app's link to the conversation that built it, which may not open. */
import { afterEach, describe, expect, it } from "vitest";
import { screen } from "@testing-library/react";
import { setApiTransport } from "@/api/transport";
import { DANA, makeApp } from "@/mock/world";
import { renderMockPage, useMockWorld } from "@/test/render";
import { AppDetailPage } from "./AppDetailPage";

afterEach(() => setApiTransport(undefined));

function renderApp(id: string) {
  renderMockPage(<AppDetailPage />, `/apps/${id}`, "/apps/:appId");
}

describe("the app's build conversation", () => {
  it("links to the conversation when it opens", async () => {
    const world = useMockWorld();
    const session = world.addSession("Build gift list");
    world.apps.set("app_gift", makeApp({ id: "app_gift", name: "gift-list", sessionId: session.id }));
    renderApp("app_gift");
    expect(await screen.findByRole("link", { name: /Open the conversation/ })).toHaveAttribute("href", `/c/${session.id}`);
  });

  it("says the conversation was removed instead of linking to a dead end", async () => {
    const world = useMockWorld();
    world.apps.set("app_gift", makeApp({ id: "app_gift", name: "gift-list", sessionId: "01a23871-8fb5-763a-9122-46c2b3c306d0" }));
    renderApp("app_gift");
    expect(await screen.findByText("The conversation that built this app has been removed.")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Open the conversation/ })).toBeNull();
  });

  it("explains that someone else's conversation may be private to them", async () => {
    const world = useMockWorld();
    world.apps.set("app_gift", makeApp({ id: "app_gift", name: "gift-list", owner: DANA, sessionId: "gone" }));
    renderApp("app_gift");
    expect(await screen.findByText(/private to Dana Lee, or has been removed/)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Open the conversation/ })).toBeNull();
  });
});
