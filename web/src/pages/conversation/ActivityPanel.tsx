import { CheckCircle2, ChevronDown, CircleSlash, Clock, Loader2, XCircle } from "lucide-react";
import type { ToolActivity } from "@/conversation/state";
import { argSummary, CATEGORY_LABEL, humanToolName, plainStepText, STEP_STATUS_LABEL, stepLabel, toolCategory } from "@/lib/tools";
import { JsonView } from "@/ui/JsonView";
import { EmptyState } from "@/ui/States";
import { RelativeTime } from "@/ui/RelativeTime";


export function StatusIcon({ status }: { status: ToolActivity["status"] }) {
  if (status === "running") return <Loader2 size={16} className="spin tone-info" aria-label="Running" />;
  if (status === "waiting") return <Clock size={16} className="tone-warning" aria-label="Waiting for approval" />;
  if (status === "done") return <CheckCircle2 size={16} className="tone-success" aria-label="Done" />;
  if (status === "failed") return <XCircle size={16} className="tone-danger" aria-label="Failed" />;
  return <CircleSlash size={16} className="muted" aria-label="Not run" />;
}

/**
 * Everything the agent did, with what it read and saved, newest last. With
 * `plain` (Maker mode) each step reads in plain words and its tool name,
 * paths and arguments wait under Technical details.
 */
export function ActivityPanel({ tools, plain = false }: { tools: ToolActivity[]; plain?: boolean }) {
  // Only finished steps count as "1 deployed"; the rest count by where
  // they stand ("1 waiting for approval").
  const counts = new Map<string, number>();
  for (const t of tools) {
    const key = t.status === "done" ? CATEGORY_LABEL[toolCategory(t.name)] : STEP_STATUS_LABEL[t.status];
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  return (
    <div className="activity">
      {tools.length === 0 ? (
        <EmptyState title="Nothing yet">Each thing the builder does shows here as it happens.</EmptyState>
      ) : (
        <>
          <ul className="activity-summary" aria-label="Summary">
            {[...counts.entries()].map(([label, n]) => (
              <li key={label}>
                <strong>{n}</strong> {label.toLowerCase()}
              </li>
            ))}
          </ul>
          <ol className="activity-list">
            {tools.map((tool) => {
              const summary = argSummary(tool.args);
              const cat = toolCategory(tool.name);
              return (
                <li key={tool.id} className={`activity-item status-${tool.status}`}>
                  <details>
                    <summary>
                      <StatusIcon status={tool.status} />
                      <span className="activity-text">
                        {plain ? (
                          <span className="activity-title">{plainStepText(tool.name, tool.args, tool.status)}</span>
                        ) : (
                          <span className="activity-title">
                            <span className={`cat cat-${tool.status === "done" ? cat : tool.status}`}>{stepLabel(tool.name, tool.status)}</span> {humanToolName(tool.name)}
                          </span>
                        )}
                        {summary && !plain && <code className="activity-arg">{summary}</code>}
                      </span>
                      <span className="sr-only">, {STEP_STATUS_LABEL[tool.status]}</span>
                      <span className="activity-time"><RelativeTime at={tool.at} /></span>
                      <ChevronDown size={16} className="chev" aria-hidden />
                    </summary>
                    <div className="activity-detail">
                      {plain && <p className="detail-label">Technical details: {humanToolName(tool.name)}</p>}
                      <p className="detail-label">Sent</p>
                      <JsonView value={tool.args ?? {}} label="Arguments" />
                      {tool.result !== undefined && (
                        <>
                          <p className="detail-label">Got back</p>
                          <JsonView value={tool.result} label="Result" />
                        </>
                      )}
                    </div>
                  </details>
                </li>
              );
            })}
          </ol>
        </>
      )}
    </div>
  );
}
