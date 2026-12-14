/**
 * ReportCard (P3.6): a report the Analyst ran, as a card. It shows the
 * chart (with its table one click away), says where the figures were read
 * from, and offers the two things a report can become: a weekly send and
 * a dashboard. The buttons only send an action to the Analyst, which
 * schedules the report or hands it to the App builder itself.
 */
import { useState } from "react";
import { Database } from "lucide-react";
import { Button } from "@/ui/Button";
import { friendlyError } from "@/api/errors";
import { ChartView, type CellFormat, type ChartSeries } from "./DataViews";

export const REPORT_ACTIONS = [
  { name: "send_every_monday", label: "Send every Monday", done: "Asked for every Monday" },
  { name: "make_dashboard", label: "Make it a dashboard", done: "Asked for a dashboard" },
] as const;

export type ReportAction = (typeof REPORT_ACTIONS)[number]["name"];

export function ReportCardView({
  title,
  source,
  question,
  kind,
  labels,
  series,
  format,
  emptyText,
  onAction,
}: {
  title: string;
  source: string;
  question?: string;
  kind: "bar" | "line";
  labels: string[];
  series: ChartSeries[];
  format: CellFormat;
  emptyText?: string;
  onAction: (name: ReportAction) => Promise<void>;
}) {
  const [busy, setBusy] = useState<ReportAction>();
  const [sent, setSent] = useState<ReportAction[]>([]);
  const [error, setError] = useState<string>();
  const press = async (name: ReportAction) => {
    setBusy(name);
    setError(undefined);
    try {
      await onAction(name);
      setSent((s) => [...s, name]);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(undefined);
    }
  };
  return (
    <section className="a2-report card" aria-label={`Report: ${title}`}>
      {question && <p className="muted small a2-report-question">{question}</p>}
      <ChartView title={title} kind={kind} labels={labels} series={series} format={format} emptyText={emptyText} />
      <p className="a2-report-source muted small">
        <Database size={14} aria-hidden /> Read-only query of {source}
      </p>
      <div className="a2-report-actions">
        {REPORT_ACTIONS.map((a) => (
          <Button key={a.name} variant="secondary" size="sm" busy={busy === a.name} disabled={sent.includes(a.name) || (busy !== undefined && busy !== a.name)} onClick={() => void press(a.name)}>
            {sent.includes(a.name) ? `${a.done} ✓` : a.label}
          </Button>
        ))}
      </div>
      {error && (
        <p className="a2-error" role="alert">
          {error}
        </p>
      )}
    </section>
  );
}
