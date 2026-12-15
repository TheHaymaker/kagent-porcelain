/**
 * The Board card (plan item P2.6): a goal's board inline in chat. The agent
 * names the goal; its steps, lanes and checks come live from
 * WorkService.WatchBoard, as on the Board page, so the card never shows what
 * the agent claims rather than what the ledger records.
 */
import { Link as RouterLink } from "react-router";
import { CheckCircle2, CircleDashed } from "lucide-react";
import { GoalStatus } from "@/gen/workbench/v1/work_pb";
import { taskHelper } from "@/conversation/goal";
import { checkCounts, GOAL_STATUS_LABEL, GOAL_STATUS_TONE, goalLanes } from "@/work/logic";
import { useBoard } from "@/work/useBoard";
import { Badge } from "@/ui/Badge";
import { StaleNotice } from "@/work/StaleNotice";
import { Button } from "@/ui/Button";
import { Meter } from "@/ui/Meter";
import { askWhatHappened, useAsk } from "@/conversation/composer";
import { useWorkspace } from "@/layout/Workspace";
import "./board.css";

export function BoardCardView({ goalId, title }: { goalId: string; title: string }) {
  const live = useBoard({ goalId });
  const { board, error, loading, reconnect } = live;
  const goal = board?.goals.find((g) => g.id === goalId);
  const tasks = board?.columns.flatMap((c) => c.tasks) ?? [];
  const lanes = goalLanes(tasks, goalId);
  const steps = lanes.reduce((n, l) => n + l.tasks.length, 0);
  const done = lanes.find((l) => l.key === "done")?.tasks.length ?? 0;
  const name = goal?.title || title || "This goal";
  const link = `/board?goal=${encodeURIComponent(goalId)}`;
  // The step's own error is for engineers; a maker gets the way to ask about it.
  const engineer = useWorkspace().mode === "engineer";
  // Only a conversation that takes a message can be asked; elsewhere the
  // step's own conversation is where to look.
  const ask = useAsk();

  return (
    <section className="a2-board" aria-label={`Board: ${name}`}>
      <div className="a2-board-head">
        <RouterLink to={link} className="a2-board-name">
          {name}
        </RouterLink>
        {goal && goal.status !== GoalStatus.OPEN && <Badge tone={GOAL_STATUS_TONE[goal.status]}>{GOAL_STATUS_LABEL[goal.status]}</Badge>}
        <RouterLink to={link} className="a2-link a2-board-open">
          Open the board
        </RouterLink>
      </div>
      {steps > 0 && (
        <div className="a2-board-progress">
          <Meter value={done} max={steps} label={`${done} of ${steps} steps done`} tone="accent" />
          <span className="muted small">
            {done} of {steps} steps done
          </span>
        </div>
      )}
      <StaleNotice state={live} />
      {board && steps === 0 && <p className="muted small">No steps planned yet.</p>}
      {steps > 0 && (
        <div className="a2-lanes" role="list" aria-label="Lanes">
          {lanes.map((lane) => (
            <section key={lane.key} role="listitem" className={`a2-lane a2-lane-${lane.key}`} aria-label={`${lane.label}: ${lane.tasks.length}`}>
              <h3 className="a2-lane-head">
                <span>{lane.label}</span>
                <span className="board-count">{lane.tasks.length}</span>
              </h3>
              <ul className="a2-lane-steps">
                {lane.tasks.map((t) => {
                  const checks = checkCounts(t);
                  return (
                    <li key={t.id} className="a2-step">
                      <span className="a2-step-title">{t.title}</span>
                      <span className="muted small">{taskHelper(t)}</span>
                      {checks.total > 0 && (
                        <span className={`a2-step-checks small${checks.passed === checks.total ? " all-passed" : ""}`}>
                          <CheckCircle2 size={12} aria-hidden /> {checks.passed} of {checks.total} {checks.total === 1 ? "check" : "checks"} passed
                        </span>
                      )}
                      {lane.key === "attention" && (
                        <>
                          <span className="a2-error small">This part stopped before it finished.</span>
                          {engineer && t.lastError && <span className="muted small">{t.lastError}</span>}
                          {ask ? (
                            <Button variant="link" size="sm" onClick={() => ask(askWhatHappened(t.title))}>
                              Ask the builder what happened
                            </Button>
                          ) : (
                            t.sessionId && (
                              <RouterLink to={`/c/${encodeURIComponent(t.sessionId)}`} className="a2-link small">
                                Open its conversation
                              </RouterLink>
                            )
                          )}
                        </>
                      )}
                    </li>
                  );
                })}
              </ul>
            </section>
          ))}
        </div>
      )}
      {!board && error && (
        <p className="muted small">
          The board didn't load. {error}{" "}
          <Button variant="ghost" size="sm" onClick={reconnect}>
            Try again
          </Button>
        </p>
      )}
      {!board && !error && loading && (
        <p className="muted small">
          <CircleDashed size={14} aria-hidden /> Loading the board…
        </p>
      )}
    </section>
  );
}
