/** The Activity screen's surface pills and column (P5.12). */
import { afterEach, describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { setApiTransport } from "@/api/transport";
import { api } from "@/api/clients";
import { SURFACES, canonicalSurface, surfaceLabel } from "@/audit/surfaces";
import { renderMockPage, useMockWorld } from "@/test/render";
import { AuditPage } from "./AuditPage";

afterEach(() => setApiTransport(undefined));

describe("surfaces", () => {
  it("names each surface as the screen shows it", () => {
    expect(SURFACES.map((s) => s.label)).toEqual(["Web", "Mobile", "Teams", "/mcp", "wb", "Webhook", "Schedule", "Handoff", "System"]);
    expect(surfaceLabel("mcp")).toBe("/mcp");
    expect(surfaceLabel("something-new")).toBe("something-new");
  });

  it("maps older labels onto them", () => {
    expect(["web", "", "agent", "approval", "workbench"].map(canonicalSurface)).toEqual(["web", "web", "web", "web", "web"]);
    expect(["cli", "wb", "/mcp", "ios", "android", "Teams"].map(canonicalSurface)).toEqual(["wb", "wb", "mcp", "mobile", "mobile", "teams"]);
    expect(["gitlab", "jira", "bot"].map(canonicalSurface)).toEqual(["webhook", "webhook", "system"]);
  });
});

describe("the Activity screen", () => {
  const rows = () => screen.getAllByRole("listitem");
  const surfacesShown = () => rows().map((li) => li.querySelector(".audit-surface")?.textContent?.replace("Started from: ", ""));

  it("shows each event's surface, and filters by a surface pill", async () => {
    useMockWorld();
    const user = userEvent.setup();
    renderMockPage(<AuditPage />, "/audit");
    const pills = await screen.findByRole("group", { name: "Started from" });
    expect(within(pills).getAllByRole("button").map((b) => b.textContent)).toEqual(["All", ...SURFACES.map((s) => s.label)]);
    expect(within(pills).getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "true");

    await screen.findByText("Approved deleting 1,204 test rows");
    const all = surfacesShown();
    for (const label of ["Web", "Teams", "/mcp", "wb", "Webhook", "Schedule", "Handoff"]) expect(all).toContain(label);
    // Every row names one of the surfaces, whatever label it was recorded under.
    for (const s of all) expect(SURFACES.map((x) => x.label)).toContain(s);

    await user.click(within(pills).getByRole("button", { name: "/mcp" }));
    await waitFor(() => expect(surfacesShown()).toEqual(["/mcp"]));
    expect(screen.getByText(/called list_work_items/)).toBeInTheDocument();

    await user.click(within(pills).getByRole("button", { name: "Mobile" }));
    expect(await screen.findByText(/Nothing came from Mobile/)).toBeInTheDocument();

    await user.click(within(pills).getByRole("button", { name: "All" }));
    await waitFor(() => expect(rows().length).toBe(all.length));
  });

  it("asks the server for the surface, so paging stays right", async () => {
    useMockWorld();
    const { events } = await api.audit.listAuditEvents({ surfaces: ["handoff", "schedule"] });
    expect(events.map((e) => e.surface).sort()).toEqual(["handoff", "schedule"]);
    const everything = await api.audit.listAuditEvents({});
    expect(everything.events.length).toBeGreaterThan(events.length);
  });
});
