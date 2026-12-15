import { GitFork } from "lucide-react";
import { Link, useParams } from "react-router";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import type { GoalMaintainer } from "@/gen/workbench/v1/graph_pb";
import { fullTime, relativeTime, toDate } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { Card } from "@/ui/Card";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, ErrorBanner, ErrorState, Skeleton } from "@/ui/States";
import { GoalDependencyGraph } from "@/ui/graph/GoalDependencyGraph";
import { ButtonLink } from "@/ui/Button";

/** "Mon 06:17", in the reader's own time zone. */
function shortTime(d: Date): string {
  return d.toLocaleString(undefined, { weekday: "short", hour: "2-digit", minute: "2-digit" });
}

const OUTCOME: Record<string, { label: string; tone: "success" | "danger" | "info" }> = {
  succeeded: { label: "Succeeded", tone: "success" },
  failed: { label: "Failed", tone: "danger" },
  running: { label: "Running", tone: "info" },
};

/**
 * The crew's Dependency maintainer and its schedule (P1.22): what it is
 * for, when it next runs and how its last run went.
 */
function Maintainer({ maintainer: m }: { maintainer: GoalMaintainer }) {
  const next = toDate(m.nextRun);
  const last = m.lastRun;
  const outcome = last ? OUTCOME[last.outcome] : undefined;
  return (
    <Card className="dep-maintainer">
      <div className="dep-maintainer-head">
        <h2 id="dep-maintainer-title">
          {m.name}
          {m.schedule && ` · ${m.schedule} run`}
        </h2>
        {next ? (
          <Badge tone="info">
            <span title={fullTime(next)}>Next run · {shortTime(next)}</span>
          </Badge>
        ) : (
          <Badge tone="neutral">{m.status === "active" ? (m.cron ? `Schedule · ${m.cron}` : "No schedule") : `Not running · the bot is ${m.status}`}</Badge>
        )}
      </div>
      {m.goal && <p className="muted">{m.goal}</p>}
      <p className="small">
        {m.autonomy === "suggest" ? "Report only: it opens no branch and no merge request." : `Works at the ${m.autonomy} level.`}{" "}
        {last ? (
          <>
            Last run {relativeTime(last.finishedAt ?? last.startedAt)}
            {outcome && (
              <>
                {" "}
                <Badge tone={outcome.tone}>{outcome.label}</Badge>
              </>
            )}
            {last.summary && <> {last.summary}</>}
            {last.sessionId && (
              <>
                {" · "}
                <Link to={`/c/${last.sessionId}`}>Open the run</Link>
              </>
            )}
          </>
        ) : (
          "It has not run on this schedule yet."
        )}
        {" · "}
        <Link to={`/bots/${m.botId}`}>Open the bot</Link>
      </p>
    </Card>
  );
}

/**
 * Goal dependency graph (P6.6), under Board › goal › Dependencies: what
 * the goal's deliverables need and what they unblock, and the crew's
 * Dependency maintainer.
 */
export function GoalDependenciesPage() {
  const { goalId = "" } = useParams();
  const graph = useRpc(async (signal) => api.fleetGraph.getGoalGraph({ goalId }, { signal }), [goalId], { pollMs: 30000 });
  const g = graph.data;
  const goal = g?.goal;
  const board = `/board?goal=${encodeURIComponent(goalId)}`;

  return (
    <div className="page page-wide">
      <Breadcrumbs
        items={[
          { label: g?.crewName ? `Board (${g.crewName})` : "Board", to: goal?.crewId ? `/board?crew=${encodeURIComponent(goal.crewId)}` : "/board" },
          { label: goal?.title ?? "Goal", to: board },
          { label: "Dependencies" },
        ]}
      />
      <PageHeader
        title="Dependency graph"
        description="How this goal's deliverables, the connectors and packages behind them, and the people who have to say yes depend on each other."
        actions={goal && <Badge tone="neutral">Goal · {goal.title}</Badge>}
      />
      {graph.error && (g ? <ErrorBanner message={graph.error} onRetry={graph.reload} /> : <ErrorState title="The graph didn't load" message={graph.error} onRetry={graph.reload} />)}
      {graph.loading && !g && <Skeleton shape="cards" count={4} label="Loading the dependency graph" />}
      {g && (
        <>
          <section className="section" aria-labelledby="dep-graph-title">
            <h2 id="dep-graph-title">What blocks what</h2>
            {g.nodes.length === 0 ? (
              <EmptyState icon={<GitFork size={22} />} title="This goal has no deliverables yet" action={<ButtonLink to={board} variant="secondary">Open the goal's board</ButtonLink>}>
                The graph draws the apps, reports, connectors and changes a goal hands over. When the plan names one, it shows here with what it waits for.
              </EmptyState>
            ) : (
              <GoalDependencyGraph nodes={g.nodes} edges={g.edges} labelledBy="dep-graph-title" />
            )}
          </section>
          <section className="section" aria-label="Dependency maintainer">
            {g.maintainer ? (
              <Maintainer maintainer={g.maintainer} />
            ) : (
              <Card className="dep-maintainer">
                <h2>Dependency maintainer</h2>
                <p className="muted">
                  {goal?.crewId
                    ? "Nothing to show: this goal's crew has no Dependency maintainer, or its bots are not yours to see."
                    : "This goal belongs to no crew, so no crew's Dependency maintainer is shown for it."}
                </p>
              </Card>
            )}
          </section>
        </>
      )}
    </div>
  );
}
