import { describe, expect, it } from "vitest";
import { fireEvent, screen, within } from "@testing-library/react";
import { renderWithRouter } from "@/test/render";
import { A2uiSurface } from "./Renderer";
import { formatCell, MAX_AXIS_LABELS, niceTicks, TABLE_PREVIEW_ROWS } from "./DataViews";
import { SurfaceStore } from "./store";

function surface(components: object[], dataModel?: unknown) {
  const store = new SurfaceStore();
  store.apply([
    { createSurface: { surfaceId: "s", catalogId: "https://workbench.dev/catalogs/workbench/v1/catalog.json" } },
    { updateComponents: { surfaceId: "s", components } },
    ...(dataModel !== undefined ? [{ updateDataModel: { surfaceId: "s", path: "/", value: dataModel } }] : []),
  ]);
  return store;
}

const cols = [
  { key: "id", label: "Ticket" },
  { key: "cost", label: "Cost", format: "cents" },
];

describe("Table", () => {
  it("draws rows from a binding, formatted per column, and as text only", () => {
    const store = surface([{ id: "root", component: "Table", title: "Oldest", columns: cols, rows: { path: "/rows" } }], {
      rows: [
        { id: "<b>SUP-1</b>", cost: 1234 },
        { id: "SUP-2", cost: 5, extra: "ignored" },
      ],
    });
    const { container } = renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
    const table = screen.getByRole("table");
    expect(within(table).getAllByRole("columnheader").map((h) => h.textContent)).toEqual(["Ticket", "Cost"]);
    expect(within(table).getByText("<b>SUP-1</b>")).toBeInTheDocument();
    expect(container.querySelector("tbody b")).toBeNull();
    expect(within(table).getByText("$12.34")).toBeInTheDocument();
    expect(screen.queryByText("ignored")).toBeNull();
  });

  it("says so when a table is empty", () => {
    const store = surface([
      { id: "root", component: "Column", children: ["a", "b"] },
      { id: "a", component: "Table", columns: cols, rows: [], emptyText: "No open tickets." },
      { id: "b", component: "Table", columns: cols, rows: { path: "/missing" } },
    ]);
    renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
    expect(screen.queryByRole("table")).toBeNull();
    expect(screen.getByText("No open tickets.")).toBeInTheDocument();
    expect(screen.getByText("Nothing to show yet.")).toBeInTheDocument();
  });

  it("shows the first rows of a long table and the rest on Show all", () => {
    const rows = Array.from({ length: 45 }, (_, i) => ({ id: `T-${i}`, cost: i }));
    const store = surface([{ id: "root", component: "Table", columns: cols, rows }]);
    renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
    expect(screen.getAllByRole("row")).toHaveLength(TABLE_PREVIEW_ROWS + 1);
    fireEvent.click(screen.getByRole("button", { name: "Show all 45 rows" }));
    expect(screen.getAllByRole("row")).toHaveLength(46);
    expect(screen.getByText("T-44")).toBeInTheDocument();
  });
});

describe("Chart", () => {
  const twoSeries = {
    id: "root",
    component: "Chart",
    title: "Tickets",
    kind: "bar",
    labels: ["Mon", "Tue", "Wed"],
    series: [
      { name: "Opened", values: [12, 9, 15] },
      { name: "Closed", values: [8, 11, 13] },
    ],
  };

  it("draws bars with a legend for two series, and the figures as a table", () => {
    const store = surface([twoSeries]);
    renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
    expect(screen.getByRole("img", { name: /Tickets: bar chart of Opened, Closed over 3 points/ })).toBeInTheDocument();
    expect(screen.getAllByTestId("bar")).toHaveLength(6);
    expect(within(screen.getByRole("list", { name: "Series" })).getAllByRole("listitem").map((l) => l.textContent)).toEqual(["Opened", "Closed"]);
    fireEvent.click(screen.getByRole("button", { name: "Show as table" }));
    expect(screen.queryByRole("img")).toBeNull();
    const table = screen.getByRole("table");
    expect(within(table).getAllByRole("row")[2]?.textContent).toBe("Tue911");
    expect(screen.getByRole("button", { name: "Show as chart" })).toHaveAttribute("aria-pressed", "true");
  });

  it("has no legend for one series", () => {
    const store = surface([{ ...twoSeries, series: [twoSeries.series[0]] }]);
    renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
    expect(screen.queryByRole("list", { name: "Series" })).toBeNull();
  });

  it("reads labels and values from bindings and re-renders on updates", () => {
    const store = surface(
      [{ id: "root", component: "Chart", kind: "line", labels: { path: "/days" }, series: [{ name: "Spend", values: { path: "/spend" } }], format: "cents" }],
      { days: ["1", "2", "3"], spend: [100, null, 300] },
    );
    renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
    // A missing value breaks the line rather than drawing it at zero.
    expect(screen.getAllByTestId("line")).toHaveLength(2);
    fireEvent.click(screen.getByRole("button", { name: "Show as table" }));
    expect(screen.getByText("$3.00")).toBeInTheDocument();
  });

  it("keeps a long chart readable: thinned axis labels, every figure in the table", () => {
    const labels = Array.from({ length: 120 }, (_, i) => `Day ${i + 1}`);
    const values = labels.map((_, i) => (i * 37) % 101);
    const store = surface([{ id: "root", component: "Chart", title: "Daily runs", kind: "line", labels, series: [{ name: "Runs", values }] }]);
    const { container } = renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
    expect(screen.getAllByTestId("x-label").length).toBeLessThanOrEqual(MAX_AXIS_LABELS);
    expect(container.querySelectorAll("circle")).toHaveLength(0);
    expect(container.querySelector("polyline")?.getAttribute("points")?.split(" ")).toHaveLength(120);
    fireEvent.click(screen.getByRole("button", { name: "Show as table" }));
    fireEvent.click(screen.getByRole("button", { name: "Show all 120 rows" }));
    expect(screen.getAllByRole("row")).toHaveLength(121);
  });

  it("shows the empty text when there is nothing to plot", () => {
    const store = surface([{ id: "root", component: "Chart", kind: "bar", labels: [], series: [], emptyText: "No runs yet." }]);
    renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
    expect(screen.getByText("No runs yet.")).toBeInTheDocument();
    expect(screen.queryByRole("img")).toBeNull();
  });

  it("shows the hovered point's values", () => {
    const store = surface([twoSeries]);
    const { container } = renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
    fireEvent.mouseEnter(container.querySelectorAll(".a2-hits rect")[1] as Element);
    expect(screen.getByText("Tue: Opened 9, Closed 11")).toBeInTheDocument();
  });
});

describe("helpers", () => {
  it("formats cells and ignores objects", () => {
    expect(formatCell(1234, "cents")).toBe("$12.34");
    expect(formatCell(12.5, "percent")).toBe("12.5%");
    expect(formatCell({ x: 1 }, "text")).toBe("");
    expect(formatCell("n/a", "number")).toBe("n/a");
  });

  it("picks round ticks that include zero", () => {
    expect(niceTicks(3, 97)).toEqual([0, 25, 50, 75, 100]);
    expect(niceTicks(-40, 60)).toContain(0);
    expect(niceTicks(0, 0)).toContain(0);
  });
});
