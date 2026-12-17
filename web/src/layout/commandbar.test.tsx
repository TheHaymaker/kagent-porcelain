import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { beforeEach, describe, expect, it } from "vitest";
import { AuthProvider } from "@/auth/AuthContext";
import { applyPersona } from "@/mock/persona";
import { useMockWorld } from "@/test/render";
import { ToastProvider } from "@/ui/Toast";
import { AppShell } from "./AppShell";
import { isSearchShortcut } from "./CommandBar";

function Where() {
  const l = useLocation();
  return <p data-testid="where">{l.pathname + l.search}</p>;
}

function renderShell() {
  return render(
    <AuthProvider>
      <ToastProvider>
        <MemoryRouter initialEntries={["/"]}>
          <AppShell>
            <Routes>
              <Route path="*" element={<Where />} />
            </Routes>
          </AppShell>
        </MemoryRouter>
      </ToastProvider>
    </AuthProvider>,
  );
}

function workIn(crewId: string, mode: "maker" | "engineer") {
  window.localStorage.setItem("workbench.workspace", JSON.stringify({ crewId, mode }));
}

async function openWithShortcut(user: ReturnType<typeof userEvent.setup>) {
  await screen.findByRole("link", { name: "Bots" });
  await user.keyboard("{Control>}k{/Control}");
  return screen.findByRole("combobox", { name: /Search pages/ });
}

const results = () => screen.queryByRole("listbox", { name: "Results" });
const rows = () => (results() ? within(results()!).getAllByRole("option") : []);
const options = () => rows().map((o) => o.querySelector(".palette-title")?.textContent);

describe("search and Cmd+K", () => {
  beforeEach(() => window.localStorage.clear());

  it("knows Ctrl+K and Cmd+K, and nothing else", () => {
    const k = { key: "k", metaKey: false, ctrlKey: false, altKey: false, shiftKey: false };
    expect(isSearchShortcut({ ...k, ctrlKey: true })).toBe(true);
    expect(isSearchShortcut({ ...k, metaKey: true })).toBe(true);
    expect(isSearchShortcut({ ...k, key: "K", metaKey: true })).toBe(true);
    expect(isSearchShortcut(k)).toBe(false);
    expect(isSearchShortcut({ ...k, ctrlKey: true, shiftKey: true })).toBe(false);
  });

  it("opens from the shortcut, says which crew it searches, and Esc closes it", async () => {
    applyPersona(useMockWorld(), "platform");
    workIn("crew_payments", "engineer");
    const user = userEvent.setup();
    renderShell();
    const input = await openWithShortcut(user);
    await waitFor(() => expect(input).toHaveFocus());
    expect(await screen.findByText("Payments", { selector: ".palette-scope strong" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("combobox", { name: /Search pages/ })).not.toBeInTheDocument());
  });

  it("finds pages and the crew's bots, and arrows and Enter open one", async () => {
    applyPersona(useMockWorld(), "platform");
    workIn("crew_payments", "engineer");
    const user = userEvent.setup();
    renderShell();
    await openWithShortcut(user);
    await user.keyboard("watch");
    await waitFor(() => expect(options()).toContain("CI watcher"));
    expect(screen.getByText("Bots", { selector: ".palette-group" })).toBeInTheDocument();

    await user.clear(screen.getByRole("combobox", { name: /Search pages/ }));
    await user.keyboard("bo");
    await waitFor(() => expect(options()).toContain("Bots"));
    expect(options()[0]).toBe("Board");
    expect(rows()[0]).toHaveAttribute("aria-selected", "true");
    await user.keyboard("{ArrowUp}");
    expect(rows().at(-1)).toHaveAttribute("aria-selected", "true");
    await user.keyboard("{ArrowDown}");
    expect(rows()[0]).toHaveAttribute("aria-selected", "true");
    for (let i = 0; i < options().indexOf("Bots"); i++) await user.keyboard("{ArrowDown}");
    expect(rows()[options().indexOf("Bots")]).toHaveAttribute("aria-selected", "true");
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("where")).toHaveTextContent("/bots");
    expect(screen.queryByRole("combobox", { name: /Search pages/ })).not.toBeInTheDocument();
  });

  it("says when nothing matches", async () => {
    applyPersona(useMockWorld(), "platform");
    workIn("crew_payments", "engineer");
    const user = userEvent.setup();
    renderShell();
    await openWithShortcut(user);
    await user.keyboard("zzqx");
    expect(await screen.findByText("Nothing matches “zzqx”.")).toBeInTheDocument();
    expect(results()).not.toBeInTheDocument();
  });

  it("leaves out bots and engineer pages in Maker mode", async () => {
    applyPersona(useMockWorld(), "platform");
    workIn("crew_payments", "maker");
    const user = userEvent.setup();
    renderShell();
    await screen.findByRole("link", { name: "Board" });
    await user.click(within(screen.getByRole("complementary")).getByRole("button", { name: "Search" }));
    await user.keyboard("watch");
    expect(await screen.findByText("Nothing matches “watch”.")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: /Search pages/ })).toHaveAttribute("placeholder", "Search conversations, things you made, goals");
    await user.clear(screen.getByRole("combobox", { name: /Search pages/ }));
    await user.keyboard("bo");
    // The Board page and things the person made; no Bots page, which Maker mode leaves out.
    await waitFor(() => expect(options()).toContain("inventory-dashboard"));
    expect(options()[0]).toBe("Board");
    expect(options()).not.toContain("Bots");
    expect(screen.getByText(/in Maker mode/)).toBeInTheDocument();
  });

  it("finds the person's own conversations and the things they made", async () => {
    useMockWorld();
    workIn("crew_payments", "maker");
    const user = userEvent.setup();
    renderShell();
    await screen.findByRole("link", { name: "Board" });
    await user.keyboard("{Control>}k{/Control}");
    await screen.findByRole("combobox", { name: /Search pages/ });
    await user.keyboard("lunch");
    await waitFor(() => expect(options()).toEqual(expect.arrayContaining(["Team lunch poll", "lunch-poll"])));
    const conversation = options().indexOf("Team lunch poll");
    for (let i = 0; i < conversation; i++) await user.keyboard("{ArrowDown}");
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("where")).toHaveTextContent(/^\/c\//);
  });
});
