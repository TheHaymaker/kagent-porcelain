import { describe, expect, it } from "vitest";
import { render, screen, within } from "@testing-library/react";
import type { ToolActivity } from "@/conversation/state";
import { ActivityPanel } from "./ActivityPanel";

const at = "2026-12-15T20:11:00Z";
const steps: ToolActivity[] = [
  { id: "1", name: "write_file", args: { path: "src/App.tsx" }, status: "done", at },
  { id: "2", name: "deploy_preview", args: { app: "office-locations-hours" }, status: "waiting", at },
];

// Walkthrough: a test deploy waiting for its approval read "Deployed" in
// Steps and "1 deployed" in the summary.
describe("ActivityPanel", () => {
  it("does not call a deploy that waits for approval deployed", () => {
    render(<ActivityPanel tools={steps} />);
    const summary = screen.getByRole("list", { name: "Summary" });
    expect(within(summary).getByText(/waiting for approval/)).toBeInTheDocument();
    expect(within(summary).queryByText(/deployed/)).toBeNull();
    expect(within(summary).getByText(/saved/)).toBeInTheDocument();
    expect(screen.queryByText("Deployed")).toBeNull();
    expect(screen.getAllByText("Waiting for approval").length).toBeGreaterThan(0);
  });

  it("says the same in plain words", () => {
    render(<ActivityPanel tools={steps} plain />);
    expect(screen.getByText("Waiting for approval: putting the new version live")).toBeInTheDocument();
    expect(screen.queryByText("Put the new version live")).toBeNull();
  });

  it("calls a finished deploy deployed", () => {
    render(<ActivityPanel tools={[{ ...steps[1]!, status: "done" }]} />);
    expect(screen.getByText("Deployed")).toBeInTheDocument();
    expect(within(screen.getByRole("list", { name: "Summary" })).getByText(/deployed/)).toBeInTheDocument();
  });
});
