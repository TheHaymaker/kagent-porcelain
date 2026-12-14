import { describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { renderWithRouter } from "@/test/render";
import { A2uiSurface, type ActionEvent } from "./Renderer";
import { SurfaceStore } from "./store";

function card(props: Record<string, unknown>, sendAction?: (e: ActionEvent) => Promise<void>) {
  const store = new SurfaceStore();
  store.apply([
    { createSurface: { surfaceId: "s", catalogId: "https://workbench.dev/catalogs/workbench/v1/catalog.json" } },
    { updateComponents: { surfaceId: "s", components: [{ id: "root", component: "ReportCard", ...props }] } },
  ]);
  return renderWithRouter(<A2uiSurface store={store} surfaceId="s" sendAction={sendAction} />);
}

const report = {
  title: "Overdue invoices by customer",
  source: "finance.invoices",
  question: "Who owes us the most?",
  kind: "bar",
  labels: ["Acme", "Globex"],
  series: [{ name: "Overdue", values: [120000, 45000] }],
  format: "cents",
};

describe("ReportCard", () => {
  it("shows the chart, its table and where the figures come from", () => {
    card(report);
    expect(screen.getByRole("region", { name: "Report: Overdue invoices by customer" })).toBeInTheDocument();
    expect(screen.getByText("Who owes us the most?")).toBeInTheDocument();
    expect(screen.getByText(/Read-only query of finance\.invoices/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Show as table/ }));
    expect(screen.getByRole("table")).toBeInTheDocument();
    expect(screen.getByText("Acme")).toBeInTheDocument();
  });

  it("sends the weekly action once and says so", async () => {
    const sendAction = vi.fn(async () => {});
    card(report, sendAction);
    fireEvent.click(screen.getByRole("button", { name: "Send every Monday" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Asked for every Monday ✓" })).toBeDisabled());
    expect(sendAction).toHaveBeenCalledWith({
      surfaceId: "s",
      name: "send_every_monday",
      sourceComponentId: "root",
      context: { title: "Overdue invoices by customer", source: "finance.invoices" },
    });
    expect(screen.getByRole("button", { name: "Make it a dashboard" })).toBeEnabled();
  });

  it("sends the dashboard action", async () => {
    const sendAction = vi.fn(async () => {});
    card(report, sendAction);
    fireEvent.click(screen.getByRole("button", { name: "Make it a dashboard" }));
    await waitFor(() => expect(sendAction).toHaveBeenCalledWith(expect.objectContaining({ name: "make_dashboard" })));
  });

  it("says why when the action does not reach the Analyst, and can be pressed again", async () => {
    const sendAction = vi.fn(async () => {
      throw new Error("offline");
    });
    card(report, sendAction);
    fireEvent.click(screen.getByRole("button", { name: "Send every Monday" }));
    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Send every Monday" })).toBeEnabled();
  });

  it("falls back when the source is missing", () => {
    card({ ...report, source: "" });
    expect(screen.getByRole("note")).toHaveTextContent("missing where its figures come from");
  });
});
