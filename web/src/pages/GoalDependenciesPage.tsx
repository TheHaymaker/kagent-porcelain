import { GitFork } from "lucide-react";
import { Link, useParams } from "react-router";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import type { GoalMaintainer } from "@/gen/workbench/v1/graph_pb";
import { fullTime, toDate, weekdayTime } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { Card } from "@/ui/Card";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, ErrorBanner, ErrorState, Skeleton } from "@/ui/States";
import { GoalDependencyGraph } from "@/ui/graph/GoalDependencyGraph";
import { ButtonLink } from "@/ui/Button";
import { RelativeTime } from "@/ui/RelativeTime";
import { describeCron } from "./SchedulesPage";

const OUTCOME: Record<string, { label: string; tone: "success" | "danger" | "info" }> = {
  succeeded: { label: "Succeeded", tone: "success" },
  failed: { label: "Failed", tone: "danger" },
  running: { label: "Running", tone: "info" },
};

/** How far the maintainer goes on its own, in words (T5-11). */
const AUTONOMY_WORDS: Record<string, string> = {
  suggest: "Report only: it opens no branch and no merge request.",
  draft: "It may open draft merge requests on its own branch.",
  ready: "It may open merge requests and mark them ready once checks pass.",
};

/**
 * The crew's Dependency maintainer and its schedule (P1.22): what it is
 * for, when it next runs and how its last run went. It works for the whole
 * crew, not this goal, so it says so and points to the crew (T5-10).
 */
function Maintainer({ maintainer: m, crewId, crewName }: { maintainer: GoalMaintainer; crewId: string; crewName: string }) {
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
            <span title={fullTime(next)}>Next run · {weekdayTime(next)}</span>
          </Badge>
        ) : (
          <Badge tone="neutral">{m.status === "active" ? (m.cron ? describeCron(m.cron) : "No schedule") : `Not running: the bot is ${m.status}`}</Badge>
        )}
      </div>
      {m.goal && <p className="muted">{m.goal}</p>}
      <p className="small">
        {AUTONOMY_WORDS[m.autonomy || "suggest"] ?? AUTONOMY_WORDS.suggest}{" "}
        {last ? (
          <>
            Last run <RelativeTime at={last.finishedAt ?? last.startedAt} />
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
      <p className="small muted">
        It keeps packages up to date for the whole crew, not only this goal.
        {crewId && (
          <>
            {" "}
            <Link to={`/crews/${crewId}`}>See {crewName || "the crew"}</Link>
          </>
        )}
      </p>
    </Card>
  );
}

/**
 * What this goal needs (P6.6, T5-10), under Board › goal: what the goal
 * hands over, what each part waits for and who has to approve it, and a
 * pointer to the crew's Dependency maintainer.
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
          { label: "What this goal needs" },
        ]}
      />
      <PageHeader
        title="What this goal needs"
        description="What this goal hands over, what each part waits for, and who has to approve it."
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
          {g.maintainer && (
            <section className="section" aria-label="Dependency maintainer">
              <Maintainer maintainer={g.maintainer} crewId={goal?.crewId ?? ""} crewName={g.crewName} />
            </section>
          )}
        </>
      )}
    </div>
  );
}
