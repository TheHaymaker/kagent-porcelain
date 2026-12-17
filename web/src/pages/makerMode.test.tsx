/** Maker mode reads in plain words: no event codes, tool names or crew settings (review plan U2-2). */
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import type { ToolActivity } from "@/conversation/state";
import { WorkspaceProvider } from "@/layout/Workspace";
import { renderMockPage, useMockWorld } from "@/test/render";
import { ActivityPanel } from "./conversation/ActivityPanel";
import { AuditPage } from "./AuditPage";
import { SettingsPage } from "./SettingsPage";

function workIn(mode: "maker" | "engineer") {
  window.localStorage.setItem("workbench.workspace", JSON.stringify({ mode }));
}

beforeEach(() => window.localStorage.removeItem("workbench.workspace"));
afterEach(cleanup);

describe("Maker mode", () => {
  it("keeps the Activity sentence and leaves out the event code", async () => {
    useMockWorld();
    workIn("maker");
    renderMockPage(
      <WorkspaceProvider>
        <AuditPage />
      </WorkspaceProvider>,
      "/audit",
    );
    await screen.findByText("Approved deleting 1,204 test rows");
    expect(document.querySelector(".audit-type")).toBeNull();
    // The technical places an act can start from are left out of the filter.
    const pills = screen.getByRole("group", { name: "Started from" });
    expect(within(pills).queryByRole("button", { name: "/mcp" })).toBeNull();
    expect(within(pills).getByRole("button", { name: "Web" })).toBeInTheDocument();
  });

  it("shows the event code in Engineer mode", async () => {
    useMockWorld();
    workIn("engineer");
    renderMockPage(
      <WorkspaceProvider>
        <AuditPage />
      </WorkspaceProvider>,
      "/audit",
    );
    await screen.findByText("Approved deleting 1,204 test rows");
    expect(document.querySelector(".audit-type")).not.toBeNull();
  });

  it("keeps Settings to the person's own choices", async () => {
    useMockWorld();
    workIn("maker");
    renderMockPage(
      <WorkspaceProvider>
        <SettingsPage />
      </WorkspaceProvider>,
      "/settings",
    );
    expect(await screen.findByRole("heading", { name: "You" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: /^Crew:/ })).toBeNull();
  });

  it("reads each step in plain words, with the details kept underneath", () => {
    const tools: ToolActivity[] = [
      { id: "t1", name: "read_file", args: { path: "src/pages/Home.tsx" }, status: "done", at: "2026-12-15T01:00:00Z" } as ToolActivity,
      { id: "t2", name: "bash", args: { command: "npm test" }, status: "running", at: "2026-12-15T01:01:00Z" } as ToolActivity,
    ];
    render(<ActivityPanel tools={tools} plain />);
    expect(screen.getByText("Looked at Home.tsx")).toBeInTheDocument();
    expect(screen.getByText("Working on the app")).toBeInTheDocument();
    expect(screen.queryByText("src/pages/Home.tsx")).toBeNull();
    expect(screen.getByText("Technical details: Read file")).toBeInTheDocument();
  });
});
