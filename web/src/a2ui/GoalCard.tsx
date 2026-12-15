/**
 * The Goal card (plan items P2.5 and P2.14): a goal on the work board, drawn
 * in chat from the server, never from the agent. It shows the goal in the
 * person's words, what it will make in order, who sees it, the data it
 * touches, whether an approval is needed and an estimated cost range, then
 * what stops its crew (readiness, ADR 0020) and a Start button. Start is
 * the confirmation (design decision 8): one click starts the goal's ready
 * tasks, with no dialog. Adjust goes back to the conversation.
 */
import { useState } from "react";
import { Link as RouterLink } from "react-router";
import { AlertTriangle, CircleDashed, Play } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { ReadinessKind, ReadinessStatus, type ReadinessCheck } from "@/gen/workbench/v1/readiness_pb";
import { DeliverableKind, GoalStatus, TaskStatus, type Goal, type WorkTask } from "@/gen/workbench/v1/work_pb";
import { isNotSetUp } from "@/integrations/logic";
import { GOAL_STATUS_LABEL, GOAL_STATUS_TONE, TASK_STATUS_LABEL, TASK_STATUS_TONE } from "@/work/logic";
import { DELIVERABLE_LABEL } from "@/work/deliverables";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { askInComposer } from "@/conversation/composerHint";
import { costRange, estimateWords, readGoalWords } from "./goalPlan";
import "./goal.css";

/** What Adjust puts in the message box, so the person knows what to type. */
const ADJUST_HINT = "Say what to change, for example: only my team should see it.";
/** Said beside Start, so pressing it is an informed choice. */
export const START_HINT = "Start begins the work now. You can stop it from the chat, and nothing goes live without an approval.";

/** The goal's own steps in order: check tasks are part of the step they check. */
export function goalSteps(tasks: readonly WorkTask[]): WorkTask[] {
  return tasks.filter((t) => !t.verifiesTaskId).sort((a, b) => a.position - b.position);
}

/** Whether nothing of the goal has run yet, so Start is still the person's to press. */
export function notStarted(tasks: readonly WorkTask[]): boolean {
  return tasks.every((t) => !t.sessionId && (t.status === TaskStatus.PENDING || t.status === TaskStatus.READY));
}

/** What the card offers: Start, why Start is blocked, or nothing. */
export function goalStart(goal: Goal, tasks: readonly WorkTask[], blockers: readonly ReadinessCheck[]): "start" | "blocked" | "none" {
  if (goal.status !== GoalStatus.OPEN || goal.autoStart) return "none";
  if (!notStarted(tasks) || !tasks.some((t) => t.status === TaskStatus.READY)) return "none";
  return blockers.length > 0 ? "blocked" : "start";
}

export function GoalCardView({ goalId, title, summary }: { goalId: string; title: string; summary: string }) {
  const goalRpc = useRpc(async (signal) => await api.work.getGoal({ id: goalId }, { signal }), [goalId], { pollMs: 15000 });
  const goal = goalRpc.data?.goal;
  const tasks = goalRpc.data?.tasks ?? [];
  const crewId = goal?.crewId ?? "";
  const readiness = useRpc(
    async (signal) => {
      try {
        return await api.readiness.getReadiness({ kind: ReadinessKind.CREW, id: crewId }, { signal });
      } catch (err) {
        // A server without readiness, or a crew the person can't see,
        // doesn't block Start: the server still refuses what it must.
        if (isNotSetUp(err)) return undefined;
        throw err;
      }
    },
    [crewId],
    { pollMs: 30000, enabled: crewId !== "" },
  );
  const blockers = (readiness.data?.checks ?? []).filter((c) => c.status === ReadinessStatus.NEEDS_YOU);
  // The cost range, from what goals like this cost. It is a help, not a
  // gate: without it (an older server, nothing to go on) the card says less.
  const estimate = useRpc(
    async (signal) => {
      try {
        return await api.estimates.getGoalEstimate({ goalId }, { signal });
      } catch {
        return undefined;
      }
    },
    [goalId],
  );
  const [state, setState] = useState<"idle" | "busy" | "started">("idle");
  const [error, setError] = useState<string>();

  const name = goal?.title || title || "A goal";
  const plan = readGoalWords(goal?.description || summary);
  const words = plan.words;
  const steps = goalSteps(tasks);
  const deliverables = steps.filter((t) => t.deliverable !== DeliverableKind.UNSPECIFIED);
  const offer = goal ? goalStart(goal, tasks, blockers) : "none";
  const fresh = goal?.status === GoalStatus.OPEN && notStarted(tasks);
  const cost = fresh ? estimateWords(estimate.data) : undefined;
  const costOf = new Map((estimate.data?.deliverables ?? []).map((d) => [d.taskId, d]));
  const adjust = () => askInComposer(ADJUST_HINT);
  const startHintId = `${goalId}-start-hint`;
  const showStartHint = offer === "start" && state === "idle";
  const board = `/board?goal=${encodeURIComponent(goalId)}`;

  async function start() {
    setState("busy");
    setError(undefined);
    try {
      for (const t of tasks.filter((x) => x.status === TaskStatus.READY && !x.sessionId)) {
        await api.work.startTask({ taskId: t.id });
      }
      setState("started");
      goalRpc.reload();
    } catch (err) {
      setError(friendlyError(err));
      setState("idle");
      goalRpc.reload();
    }
  }

  return (
    <div className="a2-goal">
      <div className="a2-goal-head">
        <div className="a2-goal-title">
          <span className="detail-label">Goal</span>
          <RouterLink to={board} className="a2-goal-name">
            {name}
          </RouterLink>
        </div>
        {goal &&
          (offer === "start" ? <Badge tone="success">Ready to start</Badge> : <Badge tone={GOAL_STATUS_TONE[goal.status]}>{GOAL_STATUS_LABEL[goal.status]}</Badge>)}
      </div>
      {words && (
        <div className="a2-goal-words">
          <p className="detail-label">In your words</p>
          <p>{words}</p>
        </div>
      )}
      {deliverables.length > 0 && (
        <div className="a2-goal-made">
          <p className="detail-label" id={`${goalId}-made`}>
            What I'll make, in this order
          </p>
          <ol className="a2-goal-deliverables" aria-labelledby={`${goalId}-made`}>
            {deliverables.map((t) => {
              const range = fresh ? costOf.get(t.id) : undefined;
              return (
                <li key={t.id}>
                  <Badge tone="neutral">{DELIVERABLE_LABEL[t.deliverable]}</Badge>
                  <span className="a2-goal-step">{t.title}</span>
                  {range && range.pastRuns > 0 && <span className="a2-goal-cost muted small">{costRange(range.lowCents, range.highCents)}</span>}
                  {!fresh && <Badge tone={TASK_STATUS_TONE[t.status]}>{TASK_STATUS_LABEL[t.status]}</Badge>}
                </li>
              );
            })}
          </ol>
        </div>
      )}
      {deliverables.length === 0 && steps.length > 0 && (
        <ol className="a2-goal-steps" aria-label="Steps">
          {steps.map((t) => (
            <li key={t.id}>
              <span className="a2-goal-step">{t.title}</span>
              <Badge tone={TASK_STATUS_TONE[t.status]}>{TASK_STATUS_LABEL[t.status]}</Badge>
            </li>
          ))}
        </ol>
      )}
      {(plan.whoSees || plan.data || plan.approval || cost) && (
        <dl className="a2-goal-facts">
          {plan.whoSees && (
            <div>
              <dt>Who sees it</dt>
              <dd>{plan.whoSees}</dd>
            </div>
          )}
          {plan.data && (
            <div>
              <dt>Data it touches</dt>
              <dd>{plan.data}</dd>
            </div>
          )}
          {plan.approval && (
            <div>
              <dt>Needs an approval</dt>
              <dd>{plan.approval}</dd>
            </div>
          )}
          {cost && (
            <div className="a2-goal-estimate">
              <dt>Estimated cost</dt>
              <dd>
                <strong>{cost.value}</strong>
                <span className="muted small">{cost.note}</span>
              </dd>
            </div>
          )}
        </dl>
      )}
      {blockers.length > 0 && goal?.status === GoalStatus.OPEN && (
        <div className="a2-goal-blockers" role="group" aria-label="What stops this goal">
          <p className="a2-goal-blockers-title">
            <AlertTriangle size={16} aria-hidden /> {blockers.length === 1 ? "1 thing stops this goal" : `${blockers.length} things stop this goal`}
          </p>
          <ul>
            {blockers.map((c, i) => (
              <li key={`${c.code}:${i}`}>
                <span>{c.message}</span>
                {c.fix?.label &&
                  (c.fix.link.startsWith("/") ? (
                    <RouterLink to={c.fix.link} className="a2-link">
                      {c.fix.label}
                    </RouterLink>
                  ) : (
                    <span className="muted small">{c.fix.label}</span>
                  ))}
              </li>
            ))}
          </ul>
        </div>
      )}
      <div className="a2-goal-actions">
        {(offer === "start" || offer === "blocked") && state !== "busy" && (
          <Button variant="secondary" onClick={adjust}>
            Adjust
          </Button>
        )}
        {(offer === "start" || offer === "blocked" || state === "busy") && (
          <Button
            variant="primary"
            icon={<Play size={14} />}
            busy={state === "busy"}
            disabled={offer === "blocked"}
            aria-describedby={showStartHint ? startHintId : undefined}
            onClick={() => void start()}
          >
            Start
          </Button>
        )}
        {showStartHint && (
          <span id={startHintId} className="a2-goal-start-hint muted small">
            {START_HINT}
          </span>
        )}
        {offer === "blocked" && <span className="muted small">Start once the above is fixed.</span>}
        {state === "started" && (
          <span className="small" role="status">
            Started. You'll see each part here as it's built and checked.
          </span>
        )}
        <RouterLink to={board} className="a2-link">
          Open on the board
        </RouterLink>
      </div>
      {error && (
        <p className="a2-error" role="alert">
          {error}
        </p>
      )}
      {goalRpc.error && !goal && <p className="muted small">Couldn't load the goal. {goalRpc.error}</p>}
      {!goal && !goalRpc.error && (
        <p className="muted small">
          <CircleDashed size={14} aria-hidden /> Loading the goal…
        </p>
      )}
    </div>
  );
}
