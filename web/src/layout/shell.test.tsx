import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router";
import { beforeEach, describe, expect, it } from "vitest";
import { api } from "@/api/clients";
import { WorkspaceMode } from "@/gen/workbench/v1/preferences_pb";
import { AuthProvider } from "@/auth/AuthContext";
import { crewState } from "@/mock/crews";
import { applyPersona } from "@/mock/persona";
import { useMockWorld } from "@/test/render";
import { ToastProvider } from "@/ui/Toast";
import { AppShell } from "./AppShell";
import { panelPlace } from "./NotificationsBell";
import { Renamed, renamedPath } from "./Renamed";

function Where() {
  const l = useLocation();
  return <p data-testid="where">{l.pathname + l.search + l.hash}</p>;
}

function renderShell(path = "/") {
  return render(
    <AuthProvider>
      <ToastProvider>
        <MemoryRouter initialEntries={[path]}>
          <AppShell>
            <Routes>
              <Route path="/apps/*" element={<Renamed from="/apps" to="/made" />} />
              <Route path="/work/*" element={<Renamed from="/work" to="/board" />} />
              <Route path="/work-items/*" element={<Renamed from="/work-items" to="/inbox" />} />
              <Route path="*" element={<Where />} />
            </Routes>
          </AppShell>
        </MemoryRouter>
      </ToastProvider>
    </AuthProvider>,
  );
}

/** A requester who belongs to no crew. */
function useNoCrewWorld() {
  const world = useMockWorld();
  applyPersona(world, "requester");
  crewState(world).members.clear();
}

function groups() {
  const nav = screen.getByRole("navigation", { name: "Main" });
  return within(nav)
    .getAllByRole("list")
    .map((ul) => within(ul).getAllByRole("link").map((a) => a.textContent?.replace(/\d+, \d+ waiting for you$/, "")));
}

describe("the rail", () => {
  it("shows New goal, then three groups in the design's order", async () => {
    applyPersona(useMockWorld(), "platform");
    renderShell();
    expect(await screen.findByRole("link", { name: "Inbox" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "New goal" })).toHaveAttribute("href", "/");
    expect(groups()).toEqual([
      ["Approvals", "Made", "Board", "Inbox"],
      ["Bots", "Integrations", "Crews", "Library", "Lessons", "Schedules"],
      ["Activity", "Usage", "Editor and terminal", "Settings"],
    ]);
    expect(screen.queryByRole("link", { name: /Flows/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("banner")).not.toBeInTheDocument();
  });

  it("keeps notifications and sign-out at the bottom of the rail", async () => {
    applyPersona(useMockWorld(), "platform");
    renderShell();
    expect(await screen.findByRole("button", { name: /Notifications/ })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Sign out" })).toBeInTheDocument();
  });

  it("links to How Workbench works from its foot, which opens the steps on New goal again", async () => {
    applyPersona(useMockWorld(), "platform");
    window.localStorage.setItem("workbench.howItWorks", "hidden");
    renderShell("/board");
    await userEvent.click(await screen.findByRole("link", { name: "How Workbench works" }));
    expect(screen.getByTestId("where")).toHaveTextContent(/^\/$/);
    expect(window.localStorage.getItem("workbench.howItWorks")).toBe("shown");
    window.localStorage.removeItem("workbench.howItWorks");
  });

  it("opens notifications over the page, not inside the rail, and closes on Escape or a click elsewhere", async () => {
    applyPersona(useMockWorld(), "platform");
    renderShell();
    const bell = await screen.findByRole("button", { name: /Notifications/ });
    await userEvent.click(bell);
    const panel = screen.getByRole("region", { name: "Notifications" });
    // The rail scrolls and would cut the panel to its own width.
    expect(panel.closest(".sidebar")).toBeNull();
    expect(panel.parentElement).toBe(document.body);
    expect(panel).toHaveFocus();
    expect(bell).toHaveAttribute("aria-expanded", "true");

    // A click inside the panel keeps it open.
    await userEvent.click(within(panel).getByText("Notifications"));
    expect(screen.getByRole("region", { name: "Notifications" })).toBeInTheDocument();

    await userEvent.keyboard("{Escape}");
    expect(screen.queryByRole("region", { name: "Notifications" })).toBeNull();
    expect(bell).toHaveFocus();

    await userEvent.click(bell);
    expect(screen.getByRole("region", { name: "Notifications" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("navigation", { name: "Main" }));
    expect(screen.queryByRole("region", { name: "Notifications" })).toBeNull();
  });

  it("places the panel beside the rail at full width, and under the bell on a phone", () => {
    const rect = (left: number, top: number, width: number, height: number) => new DOMRect(left, top, width, height);
    // Desktop: the bell sits at the foot of a 248px rail.
    const beside = panelPlace(rect(16, 740, 32, 32), rect(0, 0, 248, 800), { width: 1280, height: 800 });
    expect(beside).toEqual({ left: 256, bottom: 28, width: 380, maxHeight: 560 });
    // A short window: it never runs off the top.
    expect(panelPlace(rect(16, 340, 32, 32), rect(0, 0, 248, 400), { width: 1280, height: 400 }).maxHeight).toBe(280);
    // Phone: under the top bar's bell, inside the screen's edges.
    const below = panelPlace(rect(330, 10, 32, 32), undefined, { width: 375, height: 700 });
    expect(below).toEqual({ left: 12, top: 50, width: 351, maxHeight: 490 });
  });

  it("switches to the dark theme and back, and remembers it", async () => {
    applyPersona(useMockWorld(), "platform");
    window.localStorage.removeItem("workbench.theme");
    renderShell();
    const dark = await screen.findByRole("button", { name: "Dark theme" });
    expect(dark).toHaveAttribute("aria-pressed", "false");
    await userEvent.click(dark);
    expect(dark).toHaveAttribute("aria-pressed", "true");
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(window.localStorage.getItem("workbench.theme")).toBe("dark");
    await userEvent.click(dark);
    expect(document.documentElement.dataset.theme).toBeUndefined();
    expect(window.localStorage.getItem("workbench.theme")).toBe("light");
  });

  it("hides crew-only items from someone in no crew, even in Engineer mode", async () => {
    useNoCrewWorld();
    renderShell();
    await userEvent.click(await screen.findByRole("button", { name: "Engineer" }));
    await waitFor(() => expect(groups()[0]).toEqual(["Approvals", "Made", "Board"]));
    expect(groups()[1]).toEqual(["Bots", "Lessons", "Schedules"]);
    for (const name of ["Inbox", "Integrations", "Crews", "Library"]) {
      expect(screen.queryByRole("link", { name })).not.toBeInTheDocument();
    }
  });
});

describe("crew and mode (P2.22)", () => {
  beforeEach(() => window.localStorage.clear());

  function NavTo({ to }: { to: string }) {
    const navigate = useNavigate();
    return (
      <button type="button" onClick={() => navigate(to)}>
        go {to}
      </button>
    );
  }

  function renderWithLinks(path = "/") {
    return render(
      <AuthProvider>
        <ToastProvider>
          <MemoryRouter initialEntries={[path]}>
            <AppShell>
              <NavTo to="/board" />
              <NavTo to="/approvals" />
              <NavTo to="/bots" />
              <Where />
            </AppShell>
          </MemoryRouter>
        </ToastProvider>
      </AuthProvider>,
    );
  }

  it("starts someone in no crew in Maker mode, which leaves engineer pages out of the rail", async () => {
    useNoCrewWorld();
    renderWithLinks();
    await waitFor(() => expect(screen.getByRole("button", { name: "Maker" })).toHaveAttribute("aria-pressed", "true"));
    await waitFor(() => expect(groups()).toEqual([["Approvals", "Made", "Board"], ["Activity", "Settings"]]));
    expect(screen.queryByRole("combobox", { name: "Crew you're working in" })).not.toBeInTheDocument();
  });

  it("keeps the crew and mode while moving across screens, and saves them", async () => {
    const world = useMockWorld();
    applyPersona(world, "platform");
    renderWithLinks();
    const crew = await screen.findByRole("combobox", { name: "Crew you're working in" });
    await waitFor(() => expect(within(crew).getAllByRole("option").length).toBeGreaterThan(1));
    const second = within(crew).getAllByRole("option")[1]!.getAttribute("value")!;
    await userEvent.selectOptions(crew, second);
    await userEvent.click(screen.getByRole("button", { name: "Maker" }));

    for (const to of ["/board", "/approvals", "/bots"]) {
      await userEvent.click(screen.getByRole("button", { name: `go ${to}` }));
      expect(screen.getByTestId("where")).toHaveTextContent(to);
      expect(screen.getByRole("combobox", { name: "Crew you're working in" })).toHaveValue(second);
      expect(screen.getByRole("button", { name: "Maker" })).toHaveAttribute("aria-pressed", "true");
    }
    expect(JSON.parse(window.localStorage.getItem("workbench.workspace")!)).toEqual({ crewId: second, mode: "maker" });
    await waitFor(async () => {
      const p = (await api.preferences.getWorkspacePreference({})).preference!;
      expect(p.crewId).toBe(second);
      expect(p.mode).toBe(WorkspaceMode.MAKER);
    });
  });

  it("labels the crew picker and says what the crew and each mode are for", async () => {
    applyPersona(useMockWorld(), "platform");
    renderWithLinks();
    const crew = await screen.findByRole("combobox", { name: "Crew you're working in" });
    // "Crew" is drawn; the rest of the name is for screen readers.
    expect(screen.getByText("Crew", { selector: "label" })).toBeInTheDocument();
    expect(crew).toHaveAccessibleDescription("The team whose bots, budget and approvers you're using.");
    const hint = "Maker: make apps, reports and connectors. Engineer: also run the bots, crews and integrations behind them.";
    expect(screen.getByRole("button", { name: "Maker" })).toHaveAccessibleDescription(hint);
    expect(screen.getByRole("button", { name: "Engineer" })).toHaveAccessibleDescription(hint);
  });

  it("hides engineer pages in Maker mode without blocking them", async () => {
    applyPersona(useMockWorld(), "platform");
    renderWithLinks("/bots");
    await userEvent.click(await screen.findByRole("button", { name: "Maker" }));
    expect(screen.queryByRole("link", { name: "Bots" })).not.toBeInTheDocument();
    // The page itself still opens: mode is a view choice, roles decide access.
    expect(screen.getByTestId("where")).toHaveTextContent("/bots");
  });

  it("takes the choice saved on the server, from another device", async () => {
    applyPersona(useMockWorld(), "platform");
    await api.preferences.updateWorkspacePreference({ preference: { crewId: "", mode: WorkspaceMode.MAKER } });
    renderWithLinks();
    await waitFor(() => expect(screen.getByRole("button", { name: "Maker" })).toHaveAttribute("aria-pressed", "true"));
  });
});

describe("renamed screens", () => {
  it.each([
    ["/apps", "/made"],
    ["/apps/app_lunch", "/made/app_lunch"],
    ["/work?goal=g1", "/board?goal=g1"],
    ["/work-items", "/inbox"],
    ["/work-items/wi_44#triage", "/inbox/wi_44#triage"],
    ["/work-items?integration=i1&source=gitlab", "/inbox?integration=i1&source=gitlab"],
  ])("sends %s to %s", async (from, to) => {
    applyPersona(useMockWorld(), "platform");
    renderShell(from);
    expect(await screen.findByTestId("where")).toHaveTextContent(to);
  });

  it("swaps only a whole path segment", () => {
    expect(renamedPath("/work-items/7", "/work", "/board")).toBe("/board");
    expect(renamedPath("/work/7", "/work", "/board")).toBe("/board/7");
  });
});
