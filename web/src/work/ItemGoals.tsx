/**
 * A work item's goals (P5.3, ADR 0020 section 7): "Plan as a goal" opens the
 * New goal form with the item, its crew and its app prefilled, and the goals
 * planned from the item are listed with their progress and a link to each
 * one's board.
 */
import { useState } from "react";
import { Link } from "react-router";
import { LayoutGrid, Target } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import type { Crew } from "@/gen/workbench/v1/crews_pb";
import type { WorkItem } from "@/gen/workbench/v1/ingest_pb";
import { TaskStatus, type Goal, type WorkTask } from "@/gen/workbench/v1/work_pb";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { ErrorBanner } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { GOAL_STATUS_LABEL, GOAL_STATUS_TONE } from "./logic";
import { NewGoalDialog } from "./NewGoal";

/** "2 of 5 tasks done", or that the goal has no tasks yet. */
export function goalProgress(tasks: readonly WorkTask[]): string {
  if (tasks.length === 0) return "No tasks yet";
  const done = tasks.filter((t) => t.status === TaskStatus.DONE).length;
  return `${done} of ${tasks.length} ${tasks.length === 1 ? "task" : "tasks"} done`;
}

export function ItemGoals({ item, appId, crews }: { item: WorkItem; /** The linked app the item's integration feeds, if any. */ appId?: string; crews: Crew[] }) {
  const toast = useToast();
  const [planning, setPlanning] = useState(false);
  const goals = useRpc(
    async (signal) => {
      const { goals: list } = await api.work.listGoals({ sourceWorkItemId: item.id, page: { pageSize: 50 } }, { signal });
      // Each goal's tasks, for its progress; a goal that cannot be read still lists.
      return Promise.all(
        list.map(async (goal): Promise<{ goal: Goal; tasks: WorkTask[] | undefined }> => {
          try {
            return { goal, tasks: (await api.work.getGoal({ id: goal.id }, { signal })).tasks };
          } catch {
            return { goal, tasks: undefined };
          }
        }),
      );
    },
    [item.id],
    { pollMs: 15000 },
  );
  // Only fetched once the form is opened.
  const apps = useRpc(async (signal) => (await api.apps.listApps({}, { signal })).apps, [], { enabled: planning });
  const crewName = crews.find((c) => c.id === item.crewId)?.name;

  return (
    <section aria-labelledby="wi-goals" className="section">
      <div className="board-card-head">
        <h2 id="wi-goals">Goals from this item</h2>
        <Button icon={<Target size={16} />} onClick={() => setPlanning(true)}>
          Plan as a goal
        </Button>
      </div>
      <p className="muted small">For work that needs building: a goal splits it into tasks with independent checks, tracked on the Board. Starting a bot on the item does not make a goal.</p>
      {goals.error && <ErrorBanner message={goals.error} onRetry={goals.reload} />}
      {goals.data && goals.data.length === 0 && <p className="muted">No goal has been planned from this item.</p>}
      {goals.data && goals.data.length > 0 && (
        <ul className="goal-list" aria-label="Goals planned from this item">
          {goals.data.map(({ goal, tasks }) => (
            <li key={goal.id} className="goal-row">
              <Badge tone={GOAL_STATUS_TONE[goal.status]}>{GOAL_STATUS_LABEL[goal.status]}</Badge>
              <Link to={`/board?goal=${goal.id}`} className="goal-title">
                {goal.title}
              </Link>
              {tasks && <span className="muted small">{goalProgress(tasks)}</span>}
            </li>
          ))}
        </ul>
      )}
      <div className="link-row">
        {appId && (
          <Link to={`/board?app=${appId}`} className="lift">
            <LayoutGrid size={14} aria-hidden /> Board for this app
          </Link>
        )}
        {item.crewId && (
          <Link to={`/board?crew=${item.crewId}`} className="lift">
            <LayoutGrid size={14} aria-hidden /> Board for {crewName ?? "this crew"}
          </Link>
        )}
      </div>
      <NewGoalDialog
        open={planning}
        onClose={() => setPlanning(false)}
        onCreated={(goal) => {
          setPlanning(false);
          toast(`Goal “${goal.title}” created`, "success");
          goals.reload();
        }}
        scope={{ appId, crewId: item.crewId }}
        apps={apps.data ?? []}
        crews={crews}
        from={{ workItemId: item.id, title: item.title || item.externalId, description: item.body }}
      />
    </section>
  );
}
