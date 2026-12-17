import { lazy, Suspense } from "react";
import { Plus, Workflow } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { FleetNodeKind } from "@/gen/workbench/v1/graph_pb";
import { EmptyState, ErrorBanner, Skeleton } from "@/ui/States";
import { Button, ButtonLink } from "@/ui/Button";

const FleetGraphCanvas = lazy(() => import("@/ui/graph/FleetGraphCanvas"));

/**
 * How work reaches this crew (P5.11, T5-28): how work reaches the crew's
 * bots and what they do with it, read-only, with the last week's counts on
 * each route. Built from GetFleetGraph (P5.10); a node opens its own page.
 * With no flow yet, it offers Add integration and New bot when the page
 * passes them.
 */
export function CrewFlow({ crewId, onAddIntegration, onNewBot }: { crewId: string; onAddIntegration?: () => void; onNewBot?: () => void }) {
  const graph = useRpc(async (signal) => api.fleetGraph.getFleetGraph({ crewId }, { signal }), [crewId], { pollMs: 60000 });
  const g = graph.data;
  const empty = g && !g.nodes.some((n) => n.kind !== FleetNodeKind.CREW);

  return (
    <section aria-labelledby="flow-title" className="section">
      <div className="section-head">
        <h2 id="flow-title">How work reaches this crew</h2>
        <ButtonLink to={`/crews/${crewId}/workflows`} variant="ghost" size="sm">
          <Workflow size={16} aria-hidden />
          <span>Workflows</span>
        </ButtonLink>
      </div>
      <p className="muted small">
        Where the crew's work comes in, the rules that route it, the bots that take it and what they write back. Counts are work items from the last{" "}
        {g?.windowDays || 7} days, as the Inbox shows them. Select a source or a bot to open it.
      </p>
      {graph.error && <ErrorBanner message={graph.error} onRetry={graph.reload} />}
      {graph.loading && !g && <Skeleton lines={4} />}
      {empty && (
        <EmptyState
          icon={<Workflow size={22} />}
          title="No work flows to this crew yet"
          action={
            (onAddIntegration || onNewBot) && (
              <div className="lesson-actions">
                {onAddIntegration && (
                  <Button variant="primary" icon={<Plus size={16} />} onClick={onAddIntegration}>
                    Add integration
                  </Button>
                )}
                {onNewBot && (
                  <Button icon={<Plus size={16} />} onClick={onNewBot}>
                    New bot
                  </Button>
                )}
              </div>
            )
          }
        >
          Connect an integration and give the crew a bot, and the route from one to the other shows here.
        </EmptyState>
      )}
      {g && !empty && (
        <Suspense fallback={<Skeleton lines={4} label="Drawing the graph" />}>
          <FleetGraphCanvas graph={g} label="The crew's routing and control flow" />
        </Suspense>
      )}
    </section>
  );
}
