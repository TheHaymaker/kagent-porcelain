/**
 * A goal followed in chat (plan item P2.15, design
 * `goal_in_chat_with_board.html`): the conversation's header names the
 * goal, shows how far along it is and links to the Board, and "This goal's
 * board" sits above the chat with one lane card per deliverable: its
 * state, its checks and what it waits for. Everything is read live from
 * the work ledger (WorkService.WatchBoard), so "How's it going?" is
 * answered from the board, never from what an agent says.
 */
import { useMemo } from "react";
import { Link } from "react-router";
import { CheckCircle2, CircleAlert, CircleDashed, Hourglass, KanbanSquare, ListChecks, LoaderCircle } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { waitingOn } from "@/approvals/logic";
import { askWhatHappened, useAsk } from "@/conversation/composer";
import { TaskError } from "@/work/TaskError";
import { goalProgress, laneChecks, laneState, type GoalProgress, type LaneStateKey, type LaneWait } from "@/conversation/goal";
import { ApprovalState } from "@/gen/workbench/v1/approvals_pb";
import { useWorkspace } from "@/layout/Workspace";
import { TaskStatus, type Goal, type WorkTask } from "@/gen/workbench/v1/work_pb";
import { Badge } from "@/ui/Badge";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { Button, ButtonLink } from "@/ui/Button";
import { DELIVERABLE_LABEL, deliverableLanes } from "@/work/deliverables";
import { StaleNotice } from "@/work/StaleNotice";
import { useBoard, type BoardState } from "@/work/useBoard";
import "./goalchat.css";

export interface ChatGoal {
  goalId: string;
  goal: Goal | undefined;
  tasks: WorkTask[];
  progress: GoalProgress;
  board: BoardState;
  /** Where the goal lives on the Board. */
  link: string;
}

/** The goal a conversation follows, live from the board. `goalId` empty: none. */
export function useChatGoal(goalId: string): ChatGoal | undefined {
  const board = useBoard({ goalId }, goalId !== "");
  return useMemo(() => {
    if (!goalId) return undefined;
    const goal = board.board?.goals.find((g) => g.id === goalId);
    const tasks = (board.board?.columns.flatMap((c) => c.tasks) ?? []).filter((t) => t.goalId === goalId);
    return { goalId, goal, tasks, progress: goalProgress(goal, tasks), board, link: `/board?goal=${encodeURIComponent(goalId)}` };
  }, [goalId, board]);
}

/** The trail above the title: Board › this goal. */
export function GoalCrumbs({ goal }: { goal: ChatGoal }) {
  return <Breadcrumbs items={[{ label: "Board", to: "/board" }, { label: goal.goal?.title || "This goal" }]} />;
}

/** The progress chip and the way to the Board, beside the conversation's title. */
export function GoalHeaderStatus({ goal }: { goal: ChatGoal }) {
  return (
    <>
      {goal.goal && (
        <span className="goal-progress">
          <Badge tone={goal.progress.tone}>{goal.progress.label}</Badge>
        </span>
      )}
      <ButtonLink to={goal.link} variant="ghost" size="sm" className="goal-open">
        <KanbanSquare size={16} aria-hidden />
        Open the board
      </ButtonLink>
    </>
  );
}

const STATE_ICON: Record<LaneStateKey, typeof CheckCircle2> = {
  done: CheckCircle2,
  attention: CircleAlert,
  waiting: Hourglass,
  checking: ListChecks,
  doing: LoaderCircle,
  queued: Hourglass,
  ready: CircleDashed,
};

/**
 * Approvals the goal's running sessions wait on. A session the person
 * cannot read has none to show: the lane then says it is in progress.
 */
function useLaneWaits(tasks: readonly WorkTask[]): LaneWait[] {
  const sessions = tasks
    .filter((t) => t.sessionId && (t.status === TaskStatus.RUNNING || t.status === TaskStatus.AWAITING_VERIFICATION))
    .map((t) => t.sessionId)
    .sort();
  const key = sessions.join(",");
  const rpc = useRpc(
    async (signal) => {
      const out: LaneWait[] = [];
      for (const sessionId of sessions) {
        try {
          const { approvals } = await api.approvals.listSessionApprovals({ sessionId }, { signal });
          const pending = approvals.find((a) => a.state === ApprovalState.PENDING);
          if (pending) out.push({ sessionId, on: waitingOn(pending), approvalId: pending.id });
        } catch {
          // Not this person's session to read.
        }
      }
      return out;
    },
    [key],
    { enabled: sessions.length > 0, pollMs: 10000 },
  );
  return sessions.length > 0 ? (rpc.data ?? []) : [];
}

/** "This goal's board": one lane card per deliverable, above the chat. */
export function GoalBoard({ goal }: { goal: ChatGoal }) {
  const lanes = deliverableLanes(goal.tasks).filter((l) => l.deliverable);
  const waits = useLaneWaits(goal.tasks);
  const { board, error, loading, reconnect } = goal.board;
  // The task's own error is for engineers; a maker gets the way to ask about it.
  const engineer = useWorkspace().mode === "engineer";
  const ask = useAsk();
  const crewBoard = goal.goal?.crewId ? `/board?crew=${encodeURIComponent(goal.goal.crewId)}` : "/board";

  return (
    <section className="goal-board" aria-labelledby="goal-board-title">
      <div className="goal-board-head">
        <div>
          <h2 id="goal-board-title">This goal's board</h2>
          <p className="muted small">
            {lanes.length > 0
              ? "What this goal makes. A part counts as done only after a separate check passes, such as tests or a reviewer."
              : "This goal only. A part counts as done only after a separate check passes, such as tests or a reviewer."}
          </p>
        </div>
        <Link to={crewBoard} className="small goal-board-all">
          See all goals
        </Link>
      </div>
      <StaleNotice state={goal.board} />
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
      {board && lanes.length === 0 && (
        <p className="muted small">
          {goal.progress.total > 0 ? (
            <>
              {goal.progress.done} of {goal.progress.total} steps done. <Link to={goal.link}>Open the board</Link> to see each step.
            </>
          ) : (
            "No steps planned yet."
          )}
        </p>
      )}
      {lanes.length > 0 && (
        <ol className="goal-lanes" aria-label="Deliverables">
          {lanes.map((lane) => {
            const d = lane.deliverable!;
            const state = laneState(lane, goal.tasks, waits);
            const checks = laneChecks(lane);
            const wait = state.waitingTask ? waits.find((w) => w.sessionId === state.waitingTask!.sessionId) : undefined;
            const Icon = STATE_ICON[state.key];
            return (
              <li key={lane.id} className={`goal-lane goal-lane-${state.key}`} aria-label={`${DELIVERABLE_LABEL[d.deliverable]}: ${d.title}, ${state.label}`}>
                <div className="goal-lane-chips">
                  <Badge tone="neutral">{DELIVERABLE_LABEL[d.deliverable]}</Badge>
                  <Badge tone={state.tone}>{state.label}</Badge>
                </div>
                <h3>{d.title}</h3>
                {state.key === "attention" ? (
                  <TaskError error={state.error ?? ""} showRaw={engineer} fallback={state.detail} />
                ) : (
                  <p className="muted small goal-lane-detail">{state.detail}</p>
                )}
                {state.key === "attention" && (
                  <>
                    {ask && (
                      <Button variant="link" size="sm" onClick={() => ask(askWhatHappened(d.title))}>
                        Ask the builder what happened
                      </Button>
                    )}
                  </>
                )}
                <div className="goal-lane-foot">
                  <span className={`small goal-lane-checks${checks && checks.passed === checks.total ? " all-passed" : ""}`}>
                    {wait ? <Link to={`/approvals/${wait.approvalId}`}>See the approval</Link> : (checks?.label ?? "No checks yet")}
                  </span>
                  <Icon size={18} aria-hidden className="goal-lane-icon" />
                </div>
              </li>
            );
          })}
        </ol>
      )}
    </section>
  );
}
