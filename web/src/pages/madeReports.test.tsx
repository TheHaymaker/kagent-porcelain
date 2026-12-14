import { afterEach, describe, expect, it } from "vitest";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { create } from "@bufbuild/protobuf";
import { createRouterTransport } from "@connectrpc/connect";
import { setApiTransport } from "@/api/transport";
import { filterReports, madeCounts, withReports } from "@/apps/made";
import { ReportScheduleSchema, ScheduleService } from "@/gen/workbench/v1/schedules_pb";
import { createMockTransport } from "@/mock/transport";
import { renderMockPage, useMockWorld } from "@/test/render";
import { AppsPage } from "./AppsPage";

afterEach(() => setApiTransport(undefined));

const REPORTS = [
  create(ReportScheduleSchema, { id: "rep_1", title: "Overdue invoices by customer", question: "Who owes us the most?", source: "finance.invoices", cron: "0 8 * * 1", scheduleId: "sr_1" }),
  create(ReportScheduleSchema, { id: "rep_2", title: "Tickets closed per week", source: "support.tickets", cron: "0 8 * * 1", holdReason: "Waiting for a data owner to approve finance.invoices." }),
];

describe("reports on Made (P3.6)", () => {
  it("counts reports with the rest and searches their title, question and source", () => {
    const counts = withReports(madeCounts([]), 2);
    expect(counts.all).toBe(2);
    expect(counts.report).toBe(2);
    expect(filterReports(REPORTS, "owes").map((r) => r.id)).toEqual(["rep_1"]);
    expect(filterReports(REPORTS, "SUPPORT.").map((r) => r.id)).toEqual(["rep_2"]);
    expect(filterReports(REPORTS, " ")).toHaveLength(2);
  });

  it("lists a person's scheduled reports and shows only them under the Reports pill", async () => {
    // The mock world serves everything but the reports, which come from here.
    const world = useMockWorld();
    const reports = createRouterTransport((r) => r.service(ScheduleService, { listReportSchedules: async () => ({ reportSchedules: REPORTS }) }));
    const rest = createMockTransport(world);
    setApiTransport({
      unary: (method, ...args) => (method.name === "ListReportSchedules" ? reports : rest).unary(method, ...args),
      stream: (...args) => rest.stream(...args),
    });
    renderMockPage(<AppsPage />, "/apps");
    const section = await screen.findByRole("region", { name: "Reports" });
    expect(within(section).getByRole("link", { name: "Overdue invoices by customer" })).toHaveAttribute("href", "/schedules");
    expect(within(section).getByText("Waiting for a data owner to approve finance.invoices.")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: /^Reports/ }));
    expect(screen.queryByText("No reports")).not.toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Reports" })).toBeInTheDocument();
    expect(screen.queryByRole("table", { name: "Made" })).not.toBeInTheDocument();
  });
});
