import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { Ban } from "lucide-react";
import { Link } from "react-router";
import type { GoalEdge, GoalNode } from "@/gen/workbench/v1/graph_pb";
import { edgeOnTrace, kindLabel, nodeAriaLabel, nodeLink, nodeTone, onTrace, tiers, TIERS, trace, traceStatus } from "@/work/dependencies";
import "./goalGraph.css";

interface Rect {
  left: number;
  right: number;
  top: number;
  bottom: number;
  cx: number;
  cy: number;
}

/**
 * The path of each edge, from where the steps really are: left to right
 * between columns, bending round a step in a column it skips; straight
 * down, or round the right-hand side, when the columns are stacked on a
 * narrow screen.
 */
export function edgePaths(edges: readonly GoalEdge[], rects: Readonly<Record<string, Rect>>): Record<string, string> {
  const out: Record<string, string> = {};
  const ids = Object.keys(rects);
  let sideOffset = 0;
  for (const e of edges) {
    const a = rects[e.from];
    const b = rects[e.to];
    if (!a || !b) continue;
    const others = ids.filter((id) => id !== e.from && id !== e.to).flatMap((id) => rects[id] ?? []);
    if (b.left >= a.right - 4) {
      const x1 = a.right;
      const y1 = a.cy;
      const x2 = b.left - 1;
      const y2 = b.cy;
      const obstacles = others.filter((r) => r.left > x1 && r.right < x2 && r.top < Math.max(y1, y2) + 8 && r.bottom > Math.min(y1, y2) - 8);
      if (obstacles.length > 0) {
        const top = Math.min(...obstacles.map((r) => r.top));
        const bottom = Math.max(...obstacles.map((r) => r.bottom));
        const mid = (y1 + y2) / 2;
        const ym = Math.abs(mid - top) < Math.abs(bottom - mid) ? top - 14 : bottom + 14;
        const xm = (Math.min(...obstacles.map((r) => r.left)) + Math.max(...obstacles.map((r) => r.right))) / 2;
        const q = Math.max(16, (xm - x1) / 2);
        out[e.id] = `M${x1},${y1} C${x1 + q},${y1} ${xm - q},${ym} ${xm},${ym} S${x2 - Math.max(16, (x2 - xm) / 2)},${y2} ${x2},${y2}`;
      } else {
        const dx = Math.max(16, (x2 - x1) / 2);
        out[e.id] = `M${x1},${y1} C${x1 + dx},${y1} ${x2 - dx},${y2} ${x2},${y2}`;
      }
      continue;
    }
    const between = others.some((r) => r.left < a.right && a.left < r.right && r.top >= a.bottom - 1 && r.bottom <= b.top + 1);
    if (!between && b.top >= a.bottom) {
      const vx = (Math.max(a.left, b.left) + Math.min(a.right, b.right)) / 2;
      out[e.id] = `M${vx},${a.bottom} L${vx},${b.top - 1}`;
    } else {
      sideOffset += 6;
      const sx = Math.max(a.right, b.right) + 8 + sideOffset;
      out[e.id] = `M${a.right},${a.cy} C${sx},${a.cy} ${sx},${b.cy} ${b.right + 1},${b.cy}`;
    }
  }
  return out;
}

const ARROW = "M0,0 L8,4 L0,8 z";

function LegendLine({ className }: { className: string }) {
  return (
    <svg width="32" height="10" viewBox="0 0 32 10" aria-hidden focusable="false" className={className}>
      <line x1="1" y1="5" x2="25" y2="5" />
      <path d="M24,1 L31,5 L24,9 z" />
    </svg>
  );
}

/**
 * A goal's dependency graph (P6.6): sources and packages, connectors,
 * deliverables and human gates in four columns, with an arrow from each
 * step to what it unblocks. Hovering or focusing a step traces what it
 * needs and what it unblocks; selecting it keeps the path shown and says
 * where the step can be opened. Every step is a button, and its name for
 * a screen reader says what it needs and unblocks, so nothing is told by
 * the arrows or their colour alone.
 */
export function GoalDependencyGraph({ nodes, edges, labelledBy }: { nodes: GoalNode[]; edges: GoalEdge[]; labelledBy: string }) {
  const uid = useId();
  const statusId = `${uid}-status`;
  const marker = (tone: string) => `${uid}-arrow-${tone}`;
  const [hovered, setHovered] = useState<string>();
  const [pinned, setPinned] = useState<string>();
  const [paths, setPaths] = useState<Record<string, string>>({});
  const [size, setSize] = useState({ width: 0, height: 0 });
  const graphRef = useRef<HTMLDivElement>(null);
  const nodeRefs = useRef(new Map<string, HTMLButtonElement>());

  // Only edges whose ends are both drawn.
  const drawn = useMemo(() => {
    const have = new Set(nodes.map((n) => n.id));
    return edges.filter((e) => have.has(e.from) && have.has(e.to));
  }, [nodes, edges]);
  const columns = useMemo(() => tiers(nodes, drawn), [nodes, drawn]);
  const focusId = [hovered, pinned].find((id) => id && nodes.some((n) => n.id === id));
  const tracing = useMemo(() => (focusId ? trace(focusId, drawn) : undefined), [focusId, drawn]);
  const selected = nodes.find((n) => n.id === pinned);

  const measure = useCallback(() => {
    const graph = graphRef.current;
    if (!graph) return;
    const base = graph.getBoundingClientRect();
    const rects: Record<string, Rect> = {};
    nodeRefs.current.forEach((el, id) => {
      const r = el.getBoundingClientRect();
      rects[id] = {
        left: r.left - base.left,
        right: r.right - base.left,
        top: r.top - base.top,
        bottom: r.bottom - base.top,
        cx: (r.left + r.right) / 2 - base.left,
        cy: (r.top + r.bottom) / 2 - base.top,
      };
    });
    setSize((s) => (s.width === base.width && s.height === base.height ? s : { width: base.width, height: base.height }));
    const next = edgePaths(drawn, rects);
    setPaths((prev) => (JSON.stringify(prev) === JSON.stringify(next) ? prev : next));
  }, [drawn]);

  useLayoutEffect(measure, [measure, columns]);
  useEffect(() => {
    let frame = 0;
    const schedule = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(measure);
    };
    window.addEventListener("resize", schedule);
    const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(schedule);
    if (observer && graphRef.current) {
      observer.observe(graphRef.current);
      nodeRefs.current.forEach((el) => observer.observe(el));
    }
    // Fonts arriving change every step's size.
    void document.fonts?.ready?.then(schedule);
    return () => {
      cancelAnimationFrame(frame);
      window.removeEventListener("resize", schedule);
      observer?.disconnect();
    };
  }, [measure, columns]);

  const onKeyDown = (ev: KeyboardEvent) => {
    if (ev.key === "Escape" && pinned) setPinned(undefined);
  };
  const link = selected && nodeLink(selected);

  return (
    <div className="dep">
      <p id={statusId} className="muted small dep-status" aria-live="polite">
        {traceStatus(tracing, nodes, Boolean(pinned))}
      </p>
      {/* The steps are a group of buttons; Escape, bubbling up from one, clears the pinned path. */}
      {/* eslint-disable-next-line jsx-a11y/no-noninteractive-element-interactions */}
      <div className="dep-graph" ref={graphRef} role="group" aria-labelledby={labelledBy} aria-describedby={statusId} onKeyDown={onKeyDown}>
        <svg className="dep-edges" width={size.width} height={size.height} viewBox={`0 0 ${size.width} ${size.height}`} aria-hidden focusable="false">
          <defs>
            {["default", "blocked", "active"].map((tone) => (
              <marker key={tone} id={marker(tone)} className={`dep-arrow-${tone}`} viewBox="0 0 8 8" refX="7" refY="4" markerWidth="8" markerHeight="8" markerUnits="userSpaceOnUse" orient="auto-start-reverse">
                <path d={ARROW} />
              </marker>
            ))}
          </defs>
          {drawn.map((e) => {
            const on = edgeOnTrace(tracing, e);
            const tone = on && !e.blocked ? "active" : e.blocked ? "blocked" : "default";
            const cls = ["dep-edge", `dep-edge-${tone}`, e.optional && "dep-edge-optional", on && "dep-edge-traced", tracing && !on && "dep-edge-dim"];
            return <path key={e.id} data-edge={e.id} d={paths[e.id] ?? ""} fill="none" className={cls.filter(Boolean).join(" ")} markerEnd={`url(#${marker(tone)})`} />;
          })}
        </svg>
        <div className="dep-columns">
          {TIERS.map((tier, i) => (
            <div className="dep-column" key={tier.title}>
              <span className="dep-column-title">{tier.title}</span>
              {(columns[i] ?? []).length === 0 && <p className="muted small dep-column-empty">{tier.empty}</p>}
              {(columns[i] ?? []).map((n) => (
                <button
                  key={n.id}
                  type="button"
                  ref={(el) => {
                    if (el) nodeRefs.current.set(n.id, el);
                    else nodeRefs.current.delete(n.id);
                  }}
                  data-node={n.id}
                  className={["dep-node", n.blocked && "dep-node-blocked", !onTrace(tracing, n.id) && "dep-node-dim", pinned === n.id && "dep-node-pinned"].filter(Boolean).join(" ")}
                  aria-pressed={pinned === n.id}
                  aria-label={nodeAriaLabel(n, nodes, drawn)}
                  onMouseEnter={() => setHovered(n.id)}
                  onMouseLeave={() => setHovered((h) => (h === n.id ? undefined : h))}
                  onFocus={() => setHovered(n.id)}
                  onBlur={() => setHovered((h) => (h === n.id ? undefined : h))}
                  onClick={() => setPinned((p) => (p === n.id ? undefined : n.id))}
                >
                  <span className="dep-node-head">
                    <span className="dep-node-kind">{kindLabel(n)}</span>
                    {n.status && (
                      <span className={`badge badge-${nodeTone(n)}`}>
                        {n.blocked && <Ban size={12} aria-hidden />}
                        {n.status}
                      </span>
                    )}
                  </span>
                  <span className="dep-node-label">{n.label}</span>
                  {n.detail && <span className="dep-node-detail">{n.detail}</span>}
                </button>
              ))}
            </div>
          ))}
        </div>
      </div>
      <ul className="dep-legend" aria-label="Legend">
        <li>
          <LegendLine className="dep-legend-default" />
          Needed by (arrow points to what it unblocks)
        </li>
        <li>
          <LegendLine className="dep-legend-default dep-legend-optional" />
          Optional (a bot may use it)
        </li>
        <li>
          <LegendLine className="dep-legend-blocked" />
          Holding up a blocked step
        </li>
        <li>
          <LegendLine className="dep-legend-active" />
          Path you are tracing
        </li>
      </ul>
      {selected && (
        <p className="dep-selected small" data-testid="dep-selected">
          <strong>
            {kindLabel(selected)}: {selected.label}
          </strong>
          {selected.status && <> · {selected.status}</>}
          {selected.detail && <> · {selected.detail}</>}
          {link && (
            <>
              {" · "}
              {link.external ? (
                <a href={link.to} target="_blank" rel="noreferrer">
                  {link.label}
                </a>
              ) : (
                <Link to={link.to}>{link.label}</Link>
              )}
            </>
          )}
        </p>
      )}
    </div>
  );
}

export default GoalDependencyGraph;
