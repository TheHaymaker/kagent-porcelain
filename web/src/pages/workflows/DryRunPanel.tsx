/**
 * A dry run of the drawing (P5.5's dry run, for a workflow): choose one of
 * the crew's recent items and see whether this workflow would take it and
 * the steps the work would pass, which light up on the canvas. Nothing is
 * routed, recorded or started.
 */
import { useEffect, useState } from "react";
import { FlaskConical } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import type { WorkItem } from "@/gen/workbench/v1/ingest_pb";
import { nodeName, type WorkflowGraph } from "@/library/workflow";
import { Button } from "@/ui/Button";
import { ErrorBanner } from "@/ui/States";
import { traceRun, type DryRunTrace } from "@/ui/graph/workflowEdit";

const itemName = (w: WorkItem): string => w.title || `${w.kind.replace("_", " ")} ${w.externalId}`;

export function DryRunPanel({ crewId, graph, onTrace }: { crewId: string; graph: WorkflowGraph; onTrace: (path: ReadonlySet<string> | undefined) => void }) {
  const items = useRpc(async (signal) => (await api.workItems.listWorkItems({ crewId, page: { pageSize: 20 } }, { signal })).items, [crewId]);
  const [picked, setPicked] = useState("");
  const [trace, setTrace] = useState<DryRunTrace>();
  const [today, setToday] = useState("");
  const [busy, setBusy] = useState(false);
  const source = graph.nodes.find((n) => n.kind === "source");
  const trigger = source?.trigger?.source ?? "";
  const needsItem = !!source && trigger !== "schedule" && trigger !== "manual";
  const list = items.data ?? [];
  const id = picked || list[0]?.id || "";

  // The drawing changed: the last trace is no longer about it.
  useEffect(() => {
    setTrace(undefined);
    setToday("");
  }, [graph]);
  useEffect(() => () => onTrace(undefined), [onTrace]);

  const run = async () => {
    const item = needsItem ? list.find((w) => w.id === id) : undefined;
    const result = traceRun(graph, item && { source: item.source, title: itemName(item), labels: item.labels, component: item.component, project: item.project, pipeline: item.pipeline, alertName: item.alertName });
    setTrace(result);
    onTrace(result.takes ? new Set(result.path) : undefined);
    setToday("");
    if (!item) return;
    setBusy(true);
    try {
      const now = await api.workItems.dryRunRouting({ workItemId: item.id });
      const d = now.decision;
      setToday(
        d?.outcome === "routed"
          ? `Under today's routing rules it goes to ${now.target?.botDisplayName || d.bot}${now.fileRule ? ` by the rule ${now.fileRule}` : ""}.`
          : d?.outcome === "ignored"
            ? "Under today's routing rules it is ignored."
            : "Under today's routing rules no bot takes it: it waits in the Inbox.",
      );
    } catch (err) {
      setToday(`Today's routing for it couldn't be read: ${friendlyError(err)}`);
    } finally {
      setBusy(false);
    }
  };

  const names = new Map(graph.nodes.map((n) => [n.id, nodeName(n)]));
  return (
    <section aria-labelledby="wf-dry-run-title" className="card wf-dry-run">
      <h2 id="wf-dry-run-title">Dry run</h2>
      <p className="muted small">Try the drawing on one item. Nothing is routed, recorded or started.</p>
      {needsItem && items.error && !items.data && <ErrorBanner message={items.error} onRetry={items.reload} />}
      <div className="row-actions">
        {needsItem &&
          (list.length === 0 ? (
            <p className="small muted">{items.loading ? "Loading items…" : "The crew has no items yet. Send a sample item from an integration's page to try one."}</p>
          ) : (
            <>
              <label className="small" htmlFor="wf-dry-run-item">
                Sample item
              </label>
              <select
                id="wf-dry-run-item"
                className="input select"
                value={id}
                onChange={(e) => {
                  setPicked(e.target.value);
                  setTrace(undefined);
                  onTrace(undefined);
                }}
              >
                {list.map((w) => (
                  <option key={w.id} value={w.id}>
                    {itemName(w)}
                  </option>
                ))}
              </select>
            </>
          ))}
        <Button size="sm" icon={<FlaskConical size={16} />} busy={busy} disabled={needsItem && !id} onClick={() => void run()}>
          Run the dry run
        </Button>
      </div>
      {trace && (
        <div role="status" className="wf-trace">
          <p>
            <strong>{trace.takes ? "This workflow would take it." : "This workflow would not take it."}</strong> {trace.why}
          </p>
          {trace.takes && (
            <>
              <p className="small">The work would pass:</p>
              <ol className="wf-trace-path">
                {trace.path.map((nodeId) => (
                  <li key={nodeId}>{names.get(nodeId)}</li>
                ))}
              </ol>
            </>
          )}
          {trace.notes.map((n) => (
            <p key={n} className="muted small">
              {n}
            </p>
          ))}
          {today && <p className="muted small">{today}</p>}
        </div>
      )}
    </section>
  );
}
