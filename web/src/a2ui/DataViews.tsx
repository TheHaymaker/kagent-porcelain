/**
 * Table and Chart, the catalogue's two data components (plan item P2.7).
 * Both read literals or data-model bindings, draw every value as text, and
 * keep the same figures one click away as a table, so a chart never carries
 * meaning by colour alone.
 */
import { useId, useState } from "react";
import { money } from "@/lib/format";
import { Button } from "@/ui/Button";
import "./a2ui.css";

export type CellFormat = "text" | "number" | "cents" | "percent" | "date";

export interface TableColumn {
  key: string;
  label: string;
  format: CellFormat;
}

export interface ChartSeries {
  name: string;
  values: (number | undefined)[];
}

/** Rows a table shows before its Show all button. */
export const TABLE_PREVIEW_ROWS = 10;
/** At most this many x-axis labels are drawn; the rest are in the table. */
export const MAX_AXIS_LABELS = 8;

const FORMATS: readonly CellFormat[] = ["text", "number", "cents", "percent", "date"];

function asNumber(value: unknown): number | undefined {
  if (typeof value === "number" && Number.isFinite(value)) return value;
  if (typeof value === "string" && value.trim() !== "" && Number.isFinite(Number(value))) return Number(value);
  return undefined;
}

/** Formats one value as text. Objects and arrays show nothing. */
export function formatCell(value: unknown, format: CellFormat = "text"): string {
  if (value === null || value === undefined) return "";
  if (typeof value === "object") return "";
  if (format === "number" || format === "cents" || format === "percent") {
    const n = asNumber(value);
    if (n === undefined) return String(value);
    if (format === "cents") return money(n);
    const text = n.toLocaleString(undefined, { maximumFractionDigits: 2 });
    return format === "percent" ? `${text}%` : text;
  }
  if (format === "date" && (typeof value === "string" || typeof value === "number")) {
    const date = new Date(value);
    if (!Number.isNaN(date.getTime())) return date.toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" });
  }
  return String(value);
}

/** Reads the catalogue's column list, dropping malformed entries. */
export function readColumns(raw: unknown): TableColumn[] {
  if (!Array.isArray(raw)) return [];
  const out: TableColumn[] = [];
  for (const c of raw.slice(0, 12)) {
    if (!c || typeof c !== "object") continue;
    const { key, label, format } = c as Record<string, unknown>;
    if (typeof key !== "string" || key === "") continue;
    out.push({
      key,
      label: typeof label === "string" ? label : key,
      format: typeof format === "string" && (FORMATS as readonly string[]).includes(format) ? (format as CellFormat) : "text",
    });
  }
  return out;
}

/** Reads rows that are plain objects; anything else is dropped. */
export function readRows(raw: unknown): Record<string, unknown>[] {
  if (!Array.isArray(raw)) return [];
  return raw.slice(0, 200).filter((r): r is Record<string, unknown> => !!r && typeof r === "object" && !Array.isArray(r));
}

const isNumeric = (f: CellFormat) => f === "number" || f === "cents" || f === "percent";

function DataTable({ columns, rows, caption }: { columns: TableColumn[]; rows: string[][]; caption: string }) {
  const [all, setAll] = useState(false);
  const shown = all ? rows : rows.slice(0, TABLE_PREVIEW_ROWS);
  return (
    <>
      <div className="table-wrap a2-table-wrap" role="region" aria-label={caption} tabIndex={0}>
        <table className="table a2-table">
          <caption className="sr-only">{caption}</caption>
          <thead>
            <tr>
              {columns.map((c, i) => (
                <th key={i} scope="col" className={isNumeric(c.format) ? "num" : undefined}>
                  {c.label}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {shown.map((row, r) => (
              <tr key={r}>
                {columns.map((c, i) => (
                  <td key={i} className={isNumeric(c.format) ? "num" : undefined}>
                    {row[i]}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {rows.length > TABLE_PREVIEW_ROWS && (
        <Button variant="ghost" size="sm" onClick={() => setAll(!all)} aria-expanded={all}>
          {all ? "Show fewer" : `Show all ${rows.length} rows`}
        </Button>
      )}
    </>
  );
}

export function TableView({ title, columns, rows, emptyText }: { title: string; columns: TableColumn[]; rows: Record<string, unknown>[]; emptyText?: string }) {
  const cells = rows.map((r) => columns.map((c) => formatCell(r[c.key], c.format)));
  return (
    <div className="a2-data">
      {title && <p className="a2-data-title">{title}</p>}
      {columns.length === 0 || rows.length === 0 ? (
        <p className="a2-data-empty">{emptyText || "Nothing to show yet."}</p>
      ) : (
        <DataTable columns={columns} rows={cells} caption={title || "Table"} />
      )}
    </div>
  );
}

/** Reads series, keeping at most six (the catalogue's limit) and finite numbers only. */
export function readSeries(raw: unknown, resolve: (v: unknown) => unknown): ChartSeries[] {
  const list = resolve(raw);
  if (!Array.isArray(list)) return [];
  const out: ChartSeries[] = [];
  for (const s of list.slice(0, 6)) {
    if (!s || typeof s !== "object") continue;
    const { name, values } = s as Record<string, unknown>;
    const vals = resolve(values);
    out.push({
      name: typeof name === "string" && name ? name : `Series ${out.length + 1}`,
      values: Array.isArray(vals) ? vals.slice(0, 120).map(asNumber) : [],
    });
  }
  return out;
}

/** Up to five round tick values covering [lo, hi], always including zero. */
export function niceTicks(lo: number, hi: number): number[] {
  const min = Math.min(0, lo);
  let max = Math.max(0, hi);
  if (max === min) max = min + 1;
  const raw = (max - min) / 4;
  const mag = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 2.5, 5, 10].map((m) => m * mag).find((s) => s >= raw) ?? raw;
  const ticks: number[] = [];
  for (let t = Math.floor(min / step) * step; t < max + step / 2; t += step) ticks.push(Number(t.toPrecision(12)));
  return ticks;
}

/** A bar whose far end is rounded and whose base sits square on the baseline. */
function barPath(x: number, base: number, end: number, w: number): string {
  const h = Math.abs(end - base);
  const r = Math.min(4, w / 2, h);
  const up = end <= base;
  const y0 = base;
  const y1 = end;
  const s = up ? 1 : -1;
  return [
    `M${x},${y0}`,
    `V${y1 + s * r}`,
    `Q${x},${y1} ${x + r},${y1}`,
    `H${x + w - r}`,
    `Q${x + w},${y1} ${x + w},${y1 + s * r}`,
    `V${y0}`,
    "Z",
  ].join(" ");
}

const W = 640;
const H = 240;
const PAD = { top: 12, right: 8, bottom: 28, left: 56 };

export function ChartView({
  title,
  kind,
  labels,
  series,
  format,
  emptyText,
}: {
  title: string;
  kind: "bar" | "line";
  labels: string[];
  series: ChartSeries[];
  format: CellFormat;
  emptyText?: string;
}) {
  const [asTable, setAsTable] = useState(false);
  const [hover, setHover] = useState<number>();
  const id = useId();
  const n = labels.length;
  const values = series.flatMap((s) => s.values.slice(0, n)).filter((v): v is number => v !== undefined);
  const name = title || "Chart";
  if (n === 0 || values.length === 0) {
    return (
      <div className="a2-data">
        {title && <p className="a2-data-title">{title}</p>}
        <p className="a2-data-empty">{emptyText || "Nothing to show yet."}</p>
      </div>
    );
  }
  const ticks = niceTicks(Math.min(...values), Math.max(...values));
  const lo = ticks[0] ?? 0;
  const hi = ticks[ticks.length - 1] ?? 1;
  const plotW = W - PAD.left - PAD.right;
  const plotH = H - PAD.top - PAD.bottom;
  const y = (v: number) => PAD.top + plotH - ((v - lo) / (hi - lo)) * plotH;
  const band = plotW / n;
  const cx = (i: number) => PAD.left + band * (i + 0.5);
  const labelStep = Math.ceil(n / MAX_AXIS_LABELS);
  const base = y(0);

  const columns: TableColumn[] = [{ key: "label", label: "", format: "text" }, ...series.map((s, i) => ({ key: String(i), label: s.name, format }))];
  const rows = labels.map((l, i) => [l, ...series.map((s) => formatCell(s.values[i], format))]);

  return (
    <div className="a2-data a2-chart">
      <div className="a2-data-head">
        {title && <p className="a2-data-title" id={`${id}-title`}>{title}</p>}
        <Button variant="ghost" size="sm" aria-pressed={asTable} onClick={() => setAsTable(!asTable)}>
          {asTable ? "Show as chart" : "Show as table"}
        </Button>
      </div>
      {series.length > 1 && (
        <ul className="a2-legend" aria-label="Series">
          {series.map((s, i) => (
            <li key={i}>
              <span className={`a2-swatch a2-series-${i + 1}`} aria-hidden />
              {s.name}
            </li>
          ))}
        </ul>
      )}
      {asTable ? (
        <DataTable columns={columns} rows={rows} caption={name} />
      ) : (
        <>
          <p className="a2-chart-readout" aria-live="polite">
            {hover !== undefined
              ? `${labels[hover]}: ${series.map((s) => `${series.length > 1 ? `${s.name} ` : ""}${formatCell(s.values[hover], format) || "no value"}`).join(", ")}`
              : " "}
          </p>
          <svg
            className="a2-chart-svg"
            viewBox={`0 0 ${W} ${H}`}
            role="img"
            aria-label={`${name}: ${kind === "bar" ? "bar" : "line"} chart of ${series.map((s) => s.name).join(", ")} over ${n} ${n === 1 ? "point" : "points"}. Show as table for the figures.`}
            onMouseLeave={() => setHover(undefined)}
          >
            <g className="a2-grid">
              {ticks.map((t) => (
                <g key={t}>
                  <line x1={PAD.left} x2={W - PAD.right} y1={y(t)} y2={y(t)} className={t === 0 ? "a2-baseline" : undefined} />
                  <text x={PAD.left - 6} y={y(t)} dy="0.32em" textAnchor="end">
                    {formatCell(t, format)}
                  </text>
                </g>
              ))}
            </g>
            <g className="a2-axis-x">
              {labels.map((l, i) =>
                i % labelStep === 0 ? (
                  <text key={i} x={cx(i)} y={H - PAD.bottom + 16} textAnchor="middle" data-testid="x-label">
                    {l.length > 12 ? `${l.slice(0, 11)}…` : l}
                  </text>
                ) : null,
              )}
            </g>
            {hover !== undefined && <rect className="a2-hover-band" x={PAD.left + band * hover} y={PAD.top} width={band} height={plotH} />}
            {kind === "bar"
              ? series.map((s, si) => {
                  const inner = Math.min(band * 0.8, series.length * 34);
                  const w = Math.max(1, inner / series.length - (series.length > 1 ? 2 : 0));
                  return (
                    <g key={si} className={`a2-series-${si + 1}`}>
                      {labels.map((_, i) => {
                        const v = s.values[i];
                        if (v === undefined || v === 0) return null;
                        const x = cx(i) - inner / 2 + si * (inner / series.length);
                        return <path key={i} d={barPath(x, base, y(v), w)} className="a2-bar" data-testid="bar" />;
                      })}
                    </g>
                  );
                })
              : series.map((s, si) => {
                  const segments: string[][] = [];
                  let current: string[] = [];
                  labels.forEach((_, i) => {
                    const v = s.values[i];
                    if (v === undefined) {
                      segments.push(current);
                      current = [];
                    } else current.push(`${cx(i)},${y(v)}`);
                  });
                  segments.push(current);
                  return (
                    <g key={si} className={`a2-series-${si + 1}`}>
                      {segments
                        .filter((p) => p.length > 0)
                        .map((p, k) => (
                          <polyline key={k} points={p.join(" ")} className="a2-line" data-testid="line" />
                        ))}
                      {n <= 30 &&
                        labels.map((_, i) =>
                          s.values[i] === undefined ? null : (
                            <circle key={i} cx={cx(i)} cy={y(s.values[i] as number)} r={4} className="a2-point" />
                          ),
                        )}
                    </g>
                  );
                })}
            <g className="a2-hits">
              {labels.map((_, i) => (
                <rect key={i} x={PAD.left + band * i} y={PAD.top} width={band} height={plotH} onMouseEnter={() => setHover(i)} />
              ))}
            </g>
          </svg>
        </>
      )}
    </div>
  );
}
