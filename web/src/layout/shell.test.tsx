import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { describe, expect, it } from "vitest";
import { AuthProvider } from "@/auth/AuthContext";
import { applyPersona } from "@/mock/persona";
import { useMockWorld } from "@/test/render";
import { ToastProvider } from "@/ui/Toast";
import { AppShell } from "./AppShell";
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

function groups() {
  const nav = screen.getByRole("navigation", { name: "Main" });
  return within(nav)
    .getAllByRole("list")
    .map((ul) => within(ul).getAllByRole("link").map((a) => a.textContent?.replace(/\d+$/, "")));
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
      ["Activity", "Usage", "Settings"],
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

  it("hides crew-only items from someone in no crew", async () => {
    // The mock requester is in no crew.
    applyPersona(useMockWorld(), "requester");
    renderShell();
    await waitFor(() => expect(groups()[0]).toEqual(["Approvals", "Made", "Board"]));
    expect(groups()[1]).toEqual(["Bots", "Lessons", "Schedules"]);
    for (const name of ["Inbox", "Integrations", "Crews", "Library"]) {
      expect(screen.queryByRole("link", { name })).not.toBeInTheDocument();
    }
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
