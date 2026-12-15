import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { applyPersona } from "@/mock/persona";
import { LibraryEntryPage } from "@/pages/library/LibraryEntryPage";
import { LibraryPage } from "@/pages/library/LibraryPage";
import { WorkPage } from "@/pages/WorkPage";
import { renderMockPage, renderWithRouter, useMockWorld } from "@/test/render";
import { Breadcrumbs } from "./Breadcrumbs";

function trail() {
  return within(screen.getByRole("navigation", { name: "Breadcrumb" }));
}

describe("Breadcrumbs", () => {
  it("links every crumb but the last, which is the current page", () => {
    renderWithRouter(<Breadcrumbs items={[{ label: "Board", to: "/board" }, { label: "Weekly summary", to: "/board?goal=g" }, { label: "Dependencies" }]} />);
    expect(trail().getByRole("link", { name: "Board" })).toHaveAttribute("href", "/board");
    expect(trail().getByRole("link", { name: "Weekly summary" })).toHaveAttribute("href", "/board?goal=g");
    expect(trail().getByText("Dependencies")).toHaveAttribute("aria-current", "page");
    expect(trail().getAllByRole("listitem").filter((li) => li.getAttribute("aria-hidden") !== "true")).toHaveLength(3);
  });
});

describe("board naming", () => {
  it("calls the crew-wide page Board, with no trail", async () => {
    applyPersona(useMockWorld(), "platform");
    renderMockPage(<WorkPage />, "/board?crew=crew_payments", "/board");
    expect(await screen.findByRole("heading", { level: 1, name: "Board" })).toBeInTheDocument();
    expect(screen.queryByRole("navigation", { name: "Breadcrumb" })).not.toBeInTheDocument();
  });

  it("heads one goal's page with the goal's own title, under Board › goal", async () => {
    applyPersona(useMockWorld(), "platform");
    renderMockPage(<WorkPage />, "/board?goal=goal_invoice_summary", "/board");
    expect(await screen.findByRole("heading", { level: 1, name: "Weekly overdue summary for invoice-reminders" })).toBeInTheDocument();
    expect(trail().getByRole("link", { name: "Board" })).toHaveAttribute("href", "/board");
    expect(trail().getByText("Weekly overdue summary for invoice-reminders")).toHaveAttribute("aria-current", "page");
  });
});

describe("Library trail", () => {
  it("is Library › Connectors › connector", async () => {
    useMockWorld();
    renderMockPage(<LibraryEntryPage />, "/library/lib_jira_mcp", "/library/:entryId");
    expect(await screen.findByRole("heading", { level: 1, name: "jira-mcp" })).toBeInTheDocument();
    expect(trail().getByRole("link", { name: "Library" })).toHaveAttribute("href", "/library");
    const section = trail().getByRole("link", { name: "Connectors" });
    expect(trail().getByText("jira-mcp")).toHaveAttribute("aria-current", "page");
    // The section link opens the Library on that kind.
    renderMockPage(<LibraryPage />, section.getAttribute("href")!, "/library");
    expect(await screen.findByRole("tab", { name: "Connectors" })).toHaveAttribute("aria-selected", "true");
  });
});
