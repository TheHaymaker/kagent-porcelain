/**
 * The work board (ADR 0008): a goal's, an app's or a crew's tasks in columns
 * by status, live over WatchBoard. A task is done only when its independent
 * check passes, so each card shows who is doing it, which check finishes it
 * and what that check found, with its evidence.
 */
import { useMemo, useState, type ReactNode } from "react";
import { Link } from "react-router";
import { Bot as BotIcon, CheckCircle2, Circle, Cpu, ExternalLink, Image, Link2, MessageSquare, Play, RotateCcw, ShieldCheck, Square, XCircle } from "lucide-react";
import type { JsonObject } from "@bufbuild/protobuf";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { abilities } from "@/auth/roles";
import { AssigneeKind, TaskStatus, VerificationKind, VerificationOutcome, type Board, type Check, type Goal, type WorkTask } from "@/gen/workbench/v1/work_pb";
import { fullTime, personName, relativeTime, safeHttpsUrl } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import { EmptyState, ErrorBanner, ErrorState, Skeleton } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import {
  actorLabel,
  assigneeLabel,
  CHECK_LABEL,
  checkLabel,
  COLUMNS,
  GOAL_STATUS_LABEL,
  GOAL_STATUS_TONE,
  OUTCOME_LABEL,
  readEvidence,
  TASK_STATUS_LABEL,
  TASK_STATUS_TONE,
  taskActions,
  type TaskActor,
} from "./logic";
import { DELIVERABLE_LABEL, deliverableLanes } from "./deliverables";
import { useBoard, type BoardScope, type BoardState } from "./useBoard";
import { StaleNotice } from "./StaleNotice";
import { useConfirm } from "@/ui/useConfirm";
import { InfoHint } from "@/ui/Tooltip";
import { AGENT_OR_BOT_HINT, boardColumns, COLUMN_HINT, phaseLabel } from "./logic";
import { GoalPlanner } from "./GoalPlanner";
import { TaskError } from "./TaskError";
import { retryLine, retryPending } from "./taskError";
import { mayAddTasks } from "./goalPlanner";

export function WorkBoard({ scope, compact = false, emptyHint }: { scope: BoardScope; compact?: boolean; emptyHint?: string }) {
  const live = useBoard(scope);
  const { board, error, loading, applyTask, reconnect } = live;
  const { me } = useAuth();
  const actor: TaskActor = { personId: me?.person?.id ?? "", platform: abilities(me).platform };
  const hasBots = !!board?.columns.some((c) => c.tasks.some((t) => t.assigneeKind === AssigneeKind.BOT));
  // Bot assignees are names; the bot screens are by ID.
  const bots = useRpc(async (signal) => (await api.bots.listBots({ page: { pageSize: 200 } }, { signal })).bots, [], { enabled: hasBots });
  const botIds = useMemo(() => new Map((bots.data ?? []).map((b) => [b.name, b.id])), [bots.data]);

  if (error && !board) return <ErrorState title="The board didn't load" message={error} onRetry={reconnect} />;
  if (loading && !board) return <Skeleton shape="cards" count={3} label="Loading the board" />;
  if (!board || board.goals.length === 0) {
    return (
      <EmptyState icon={<ShieldCheck size={22} />} title="No work here yet">
        {emptyHint ?? "Goals and their tasks show up here as soon as they are planned."}
      </EmptyState>
    );
  }
  // On one goal's own board, the people who may plan it can add to it here.
  const goal = scope.goalId && !compact ? board.goals.find((g) => g.id === scope.goalId) : undefined;
  const planner = goal && mayAddTasks(goal, actor) ? goal : undefined;
  return (
    <BoardView
      board={board}
      actor={actor}
      botIds={botIds}
      compact={compact}
      onTask={applyTask}
      live={live}
      planner={planner ? (hasTasks) => <GoalPlanner goal={planner} hasTasks={hasTasks} onTask={applyTask} /> : undefined}
    />
  );
}

/**
 * An app's board inside its conversation, where progress cards used to be:
 * the plan's tasks and their checks, live, with a link to the full board.
 */
export function AppBoardCard({ appId, appName, state }: { appId: string; appName: string; state: BoardState }) {
  const { me } = useAuth();
  if (!state.board || state.board.goals.length === 0) return null;
  const actor: TaskActor = { personId: me?.person?.id ?? "", platform: abilities(me).platform };
  return (
    <section className="board-card" aria-label={`Work on ${appName}`}>
      <div className="board-card-head">
        <h2 className="board-card-title">Work on {appName}</h2>
        <Link to={`/board?app=${appId}`} className="small">
          Full board
        </Link>
      </div>
      <BoardView board={state.board} actor={actor} compact onTask={state.applyTask} live={state} />
    </section>
  );
}

export function BoardView({
  board,
  actor,
  botIds = new Map(),
  compact = false,
  onTask,
  live,
  planner,
}: {
  board: Board;
  actor: TaskActor;
  botIds?: Map<string, string>;
  compact?: boolean;
  onTask: (task: WorkTask) => void;
  /** The watch behind the board, to say when it stopped updating. */
  live?: BoardState;
  /** Ways to add tasks, shown above the columns; told whether there are any yet. */
  planner?: (hasTasks: boolean) => ReactNode;
}) {
  const goals = useMemo(() => new Map(board.goals.map((g) => [g.id, g])), [board.goals]);
  const titles = useMemo(() => new Map(board.columns.flatMap((c) => c.tasks.map((t) => [t.id, t.title] as const))), [board.columns]);
  // Each column arrives in board order, and the lanes keep it.
  const all = useMemo(() => COLUMNS.flatMap((status) => board.columns.find((c) => c.status === status)?.tasks ?? []), [board.columns]);
  // One lane per deliverable (P2.3); none when no task is a deliverable.
  const lanes = useMemo(() => (compact ? [] : deliverableLanes(all)), [all, compact]);
  const total = all.length;
  const done = all.filter((t) => t.status === TaskStatus.DONE).length;
  return (
    <div className={`board ${compact ? "board-compact" : ""}`}>
      {live && <StaleNotice state={live} />}
      <ul className="goal-list" aria-label="Goals on this board">
        {board.goals.map((g) => (
          <GoalRow key={g.id} goal={g} />
        ))}
      </ul>
      <p className="small muted" aria-live="polite">
        {total === 0 ? "No tasks yet" : `${done} of ${total} tasks done`}
        {total > 0 && board.version && ` · last change ${relativeTime(board.version)}`}
      </p>
      {planner?.(total > 0)}
      {planner && total === 0 ? null : compact ? (
        <ul className="task-rows" aria-label="Tasks">
          {ATTENTION.flatMap((status) => board.columns.find((c) => c.status === status)?.tasks ?? []).map((t) => (
            <TaskRow key={t.id} task={t} goal={goals.get(t.goalId)} actor={actor} botId={botIds.get(t.assignee)} onTask={onTask} />
          ))}
        </ul>
      ) : lanes.length > 0 ? (
        lanes.map((lane) => (
          <section key={lane.id} className="board-lane" aria-labelledby={`lane-${lane.id}`}>
            <h3 id={`lane-${lane.id}`} className="board-lane-head">
              {lane.deliverable ? (
                <>
                  <Badge tone="info">{DELIVERABLE_LABEL[lane.deliverable.deliverable]}</Badge>
                  <span>{lane.deliverable.title}</span>
                  {board.goals.length > 1 && <span className="muted small">{goals.get(lane.deliverable.goalId)?.title}</span>}
                </>
              ) : (
                <span>Other tasks</span>
              )}
              <span className="muted small">
                {lane.done} of {lane.tasks.length} done
              </span>
            </h3>
            <BoardColumns id={lane.id} tasks={lane.tasks} board={board} goals={goals} titles={titles} actor={actor} botIds={botIds} onTask={onTask} />
          </section>
        ))
      ) : (
        <BoardColumns id="all" tasks={all} board={board} goals={goals} titles={titles} actor={actor} botIds={botIds} onTask={onTask} />
      )}
    </div>
  );
}

/** The status columns for a set of tasks: the whole board, or one deliverable's lane. */
function BoardColumns({
  id,
  tasks,
  board,
  goals,
  titles,
  actor,
  botIds,
  onTask,
}: {
  /** Makes the column headings' IDs unique when the board has several lanes. */
  id: string;
  tasks: WorkTask[];
  board: Board;
  goals: Map<string, Goal>;
  titles: Map<string, string>;
  actor: TaskActor;
  botIds: Map<string, string>;
  onTask: (task: WorkTask) => void;
}) {
  // Failed and Cancelled only show once something is in them.
  const columns = boardColumns(tasks);
  return (
    <div className="board-columns" role="list" aria-label="Tasks by status">
      {columns.map((col) => (
        <section
          key={col.status}
          className="board-column"
          role="listitem"
          aria-labelledby={`col-${id}-${col.status}`}
          aria-describedby={`col-${id}-${col.status}-hint`}
        >
          <h3 id={`col-${id}-${col.status}`} className="board-column-head">
            <span>{TASK_STATUS_LABEL[col.status]}</span>
            <span className="board-count">{col.tasks.length}</span>
          </h3>
          <p id={`col-${id}-${col.status}-hint`} className="board-column-hint small muted">
            {COLUMN_HINT[col.status]}
          </p>
          {col.tasks.length === 0 ? (
            <p className="board-empty small muted">None</p>
          ) : (
            <ul className="board-tasks">
              {col.tasks.map((t) => (
                <li key={t.id}>
                  <TaskCard
                    task={t}
                    goal={goals.get(t.goalId)}
                    showGoal={board.goals.length > 1}
                    verifiesTitle={t.verifiesTaskId ? titles.get(t.verifiesTaskId) : undefined}
                    actor={actor}
                    botId={botIds.get(t.assignee)}
                    onTask={onTask}
                  />
                </li>
              ))}
            </ul>
          )}
        </section>
      ))}
    </div>
  );
}

function GoalRow({ goal }: { goal: Goal }) {
  return (
    <li className="goal-row">
      <Badge tone={GOAL_STATUS_TONE[goal.status]}>{GOAL_STATUS_LABEL[goal.status]}</Badge>
      <span className="goal-title">{goal.title}</span>
      <span className="muted small">
        for {personName(goal.requester)}
        {goal.createdBy && goal.createdBy !== goal.requester?.id && ` · planned by ${actorLabel(goal.createdBy)}`}
      </span>
      {goal.sourceWorkItemId && (
        <Link to={`/inbox/${goal.sourceWorkItemId}`} className="small">
          Where it came from
        </Link>
      )}
    </li>
  );
}

export function TaskCard({
  task,
  goal,
  showGoal,
  verifiesTitle,
  actor,
  botId,
  onTask,
}: {
  task: WorkTask;
  goal: Goal | undefined;
  showGoal?: boolean;
  verifiesTitle?: string;
  actor: TaskActor;
  botId?: string;
  onTask: (task: WorkTask) => void;
}) {
  const outcome = task.verification?.outcome ?? VerificationOutcome.UNSPECIFIED;
  const checks = task.verification?.checks ?? [];
  const report = typeof task.report?.summary === "string" ? task.report.summary : "";

  return (
    <article className={`card task-card task-${TaskStatus[task.status].toLowerCase()}`} aria-labelledby={`task-${task.id}`}>
      <div className="task-head">
        {task.phase && <span className="task-phase">{phaseLabel(task.phase)}</span>}
        {task.attempts > 0 && (
          <span className="muted small task-attempts">
            Attempt {task.attempts}
            {task.maxAttempts > 0 && ` of ${task.maxAttempts}`}
          </span>
        )}
      </div>
      <h4 id={`task-${task.id}`} className="task-title">
        {task.title}
      </h4>
      {showGoal && goal && <p className="small muted">{goal.title}</p>}
      <p className="task-line small">
        <Assignee task={task} botId={botId} />
      </p>
      <p className="task-line small">
        <ShieldCheck size={14} aria-hidden />
        <span className="task-line-text">{verifiesTitle ? `${checkLabel(task.verificationKind, goal, actor.personId)} for “${verifiesTitle}”` : checkLabel(task.verificationKind, goal, actor.personId)}</span>
        {!task.verifiesTaskId && !retryPending(task) && <OutcomeBadge outcome={outcome} status={task.status} />}
      </p>
      {retryPending(task) && (
        <p className="small task-retry" role="status">
          {retryLine(task)}
        </p>
      )}
      {task.lastError && (task.status === TaskStatus.FAILED || task.status === TaskStatus.CANCELLED || retryPending(task)) && <TaskError error={task.lastError} />}
      {(checks.length > 0 || report || task.instructions) && (
        <details className="task-more">
          <summary className="small">Details{checks.length > 0 ? ` · ${checks.length === 1 ? "1 check" : `${checks.length} checks`}` : ""}</summary>
          {report && (
            <div className="task-section">
              <p className="detail-label">What it reported</p>
              <p className="small">{report}</p>
            </div>
          )}
          {checks.map((c, i) => (
            <CheckView key={i} check={c} />
          ))}
          {task.instructions && (
            <div className="task-section">
              <p className="detail-label">Instructions</p>
              <p className="small muted">{task.instructions}</p>
            </div>
          )}
        </details>
      )}
      <div className="task-foot">
        {task.sessionId && (
          <Link to={`/c/${task.sessionId}`} className="lift small">
            <MessageSquare size={14} aria-hidden /> Open conversation
          </Link>
        )}
        <TaskActionBar task={task} goal={goal} actor={actor} onTask={onTask} />
      </div>
    </article>
  );
}

function Assignee({ task, botId }: { task: WorkTask; botId?: string }) {
  const bot = task.assigneeKind === AssigneeKind.BOT;
  return (
    <>
      {bot ? <BotIcon size={14} aria-hidden /> : <Cpu size={14} aria-hidden />}
      <span className="sr-only">{bot ? "Bot:" : "Agent:"}</span>
      {bot && botId ? <Link to={`/bots/${botId}`}>{assigneeLabel(task)}</Link> : <span>{assigneeLabel(task)}</span>}
      <span className="muted">{bot ? "bot" : task.assignee ? "agent" : ""}</span>
      {(bot || task.assignee) && <InfoHint align="start" label="What agents and bots are" text={AGENT_OR_BOT_HINT} />}
    </>
  );
}

/** The buttons a task offers the viewer, and the check dialog behind Record check / Sign off. */
function TaskActionBar({
  task,
  goal,
  actor,
  onTask,
  withCancel = true,
}: {
  task: WorkTask;
  goal: Goal | undefined;
  actor: TaskActor;
  onTask: (task: WorkTask) => void;
  withCancel?: boolean;
}) {
  const toast = useToast();
  const confirm = useConfirm();
  const [busy, setBusy] = useState<string>();
  const [recordOpen, setRecordOpen] = useState(false);
  const actions = taskActions(task, goal, actor);

  const act = async (what: string, fn: () => Promise<{ task?: WorkTask }>, done: string) => {
    setBusy(what);
    try {
      const res = await fn();
      if (res.task) onTask(res.task);
      toast(done, "success");
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(undefined);
    }
  };

  if (!actions.start && !actions.record && !actions.retry && !(withCancel && actions.cancel)) return null;
  return (
    <div className="task-actions">
      {actions.start && (
        <Button size="sm" variant="primary" icon={<Play size={14} />} busy={busy === "start"} onClick={() => void act("start", () => api.work.startTask({ taskId: task.id }), "Started.")}>
          Start
        </Button>
      )}
      {actions.record && (
        <Button size="sm" variant={actions.record === "signoff" ? "primary" : "secondary"} icon={<ShieldCheck size={14} />} onClick={() => setRecordOpen(true)}>
          {actions.record === "signoff" ? "Sign off" : "Record check"}
        </Button>
      )}
      {actions.retry && (
        <Button size="sm" icon={<RotateCcw size={14} />} busy={busy === "retry"} onClick={() => void act("retry", () => api.work.retryTask({ taskId: task.id }), "It will run again.")}>
          Retry
        </Button>
      )}
      {withCancel && actions.cancel && (
        <Button
          size="sm"
          variant="ghost"
          icon={<Square size={14} />}
          busy={busy === "cancel"}
          aria-label={`Cancel “${task.title}”`}
          onClick={async () => {
            const yes = await confirm(`Cancel “${task.title}”?${task.status === TaskStatus.RUNNING ? " Its conversation stops." : ""}`, {
              confirmLabel: "Cancel task",
              cancelLabel: "Keep task",
              tone: "danger",
            });
            if (yes) void act("cancel", () => api.work.cancelTask({ taskId: task.id, reason: "Cancelled from the board" }), "Cancelled.");
          }}
        >
          Cancel
        </Button>
      )}
      {actions.record && (
        <RecordCheckDialog
          open={recordOpen}
          onClose={() => setRecordOpen(false)}
          task={task}
          mode={actions.record}
          onRecorded={(t) => {
            onTask(t);
            setRecordOpen(false);
          }}
        />
      )}
    </div>
  );
}

/** What needs the viewer first, in the compact list. */
const ATTENTION: TaskStatus[] = [
  TaskStatus.AWAITING_VERIFICATION,
  TaskStatus.FAILED,
  TaskStatus.READY,
  TaskStatus.RUNNING,
  TaskStatus.PENDING,
  TaskStatus.DONE,
  TaskStatus.CANCELLED,
];

/** One line per task, for the conversation and the app page; the full board has the columns. */
function TaskRow({ task, goal, actor, botId, onTask }: { task: WorkTask; goal: Goal | undefined; actor: TaskActor; botId?: string; onTask: (task: WorkTask) => void }) {
  const outcome = task.verification?.outcome ?? VerificationOutcome.UNSPECIFIED;
  return (
    <li className={`task-row task-${TaskStatus[task.status].toLowerCase()}`}>
      {retryPending(task) ? <Badge tone="warning">Will try again</Badge> : <Badge tone={TASK_STATUS_TONE[task.status]}>{TASK_STATUS_LABEL[task.status]}</Badge>}
      <div className="task-row-main">
        <span className="task-title">{task.title}</span>
        <span className="task-line small muted">
          <Assignee task={task} botId={botId} />
          <span aria-hidden>·</span>
          <span>{checkLabel(task.verificationKind, goal, actor.personId)}</span>
          {!task.verifiesTaskId && !retryPending(task) && outcome !== VerificationOutcome.UNSPECIFIED && <OutcomeBadge outcome={outcome} status={task.status} />}
        </span>
        {retryPending(task) && <span className="small task-retry">{retryLine(task)}</span>}
        {(task.status === TaskStatus.FAILED || retryPending(task)) && task.lastError && <TaskError error={task.lastError} />}
      </div>
      <div className="task-row-side">
        {task.sessionId && (
          <Link to={`/c/${task.sessionId}`} className="small" aria-label={`Open conversation for “${task.title}”`}>
            Session
          </Link>
        )}
        <TaskActionBar task={task} goal={goal} actor={actor} onTask={onTask} withCancel={false} />
      </div>
    </li>
  );
}

function OutcomeBadge({ outcome, status }: { outcome: VerificationOutcome; status: TaskStatus }) {
  if (outcome === VerificationOutcome.PASSED) return <Badge tone="success" icon={<CheckCircle2 size={12} aria-hidden />}>{OUTCOME_LABEL[outcome]}</Badge>;
  if (outcome === VerificationOutcome.FAILED) return <Badge tone="danger" icon={<XCircle size={12} aria-hidden />}>{OUTCOME_LABEL[outcome]}</Badge>;
  if (status === TaskStatus.AWAITING_VERIFICATION) return <Badge tone="warning" icon={<Circle size={12} aria-hidden />}>Waiting for the check</Badge>;
  return null;
}

export function CheckView({ check }: { check: Check }) {
  const ev = readEvidence(check.evidence);
  return (
    <div className={`task-section check ${check.passed ? "check-pass" : "check-fail"}`}>
      <p className="check-head small">
        {check.passed ? <CheckCircle2 size={14} aria-hidden className="tone-success" /> : <XCircle size={14} aria-hidden className="tone-danger" />}
        <strong>
          {CHECK_LABEL[check.kind]} {check.passed ? "passed" : "failed"}
        </strong>
      </p>
      <p className="small muted">{[check.recordedBy && actorLabel(check.recordedBy, true), check.at && fullTime(check.at)].filter(Boolean).join(" · ")}</p>
      {check.summary && <p className="small">{check.summary}</p>}
      {ev.buildId && (
        <p className="small muted">
          Build <code>{ev.buildId}</code>
        </p>
      )}
      {ev.steps.length > 0 && (
        <ul className="check-steps small">
          {ev.steps.map((s, i) => (
            <li key={i}>
              {s.result === "pass" ? <CheckCircle2 size={13} aria-hidden className="tone-success" /> : <XCircle size={13} aria-hidden className="tone-danger" />}
              <span>
                {s.step}
                {s.observed && <span className="muted">: {s.observed}</span>}
              </span>
            </li>
          ))}
        </ul>
      )}
      {ev.mustFix.length > 0 && (
        <div>
          <p className="detail-label">Must fix</p>
          <ul className="check-mustfix small">
            {ev.mustFix.map((m, i) => (
              <li key={i}>{m}</li>
            ))}
          </ul>
        </div>
      )}
      {ev.items.length > 0 && (
        <ul className="evidence-list small" aria-label="Evidence">
          {ev.items.map((item, i) => (
            <li key={i}>
              {item.kind === "screenshot" ? <Image size={13} aria-hidden /> : <Link2 size={13} aria-hidden />}
              <span className="evidence-text">
                {item.href ? (
                  <a href={item.href} target="_blank" rel="noopener noreferrer">
                    {item.caption} <ExternalLink size={12} aria-hidden />
                    <span className="sr-only"> (opens in a new tab)</span>
                  </a>
                ) : (
                  <span>{item.caption}</span>
                )}
                {item.ref && (
                  <code className="evidence-ref" title={item.ref}>
                    {item.ref.slice(0, 19)}…
                  </code>
                )}
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

const RECORD_KINDS = [VerificationKind.CHECKS, VerificationKind.REVIEWER, VerificationKind.VERIFIER, VerificationKind.NONE];

function RecordCheckDialog({
  open,
  onClose,
  task,
  mode,
  onRecorded,
}: {
  open: boolean;
  onClose: () => void;
  task: WorkTask;
  mode: "any" | "signoff";
  onRecorded: (task: WorkTask) => void;
}) {
  const toast = useToast();
  const [kind, setKind] = useState<VerificationKind>(mode === "signoff" ? VerificationKind.NONE : task.verificationKind || VerificationKind.CHECKS);
  const [passed, setPassed] = useState(true);
  const [summary, setSummary] = useState("");
  const [link, setLink] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();

  const save = async () => {
    if (link.trim() && !safeHttpsUrl(link.trim())) {
      setError("Evidence links must start with https://");
      return;
    }
    if (!passed && !summary.trim()) {
      setError("Say what doesn't work, so the next attempt can fix it.");
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      const evidence: JsonObject | undefined = link.trim() ? { links: [link.trim()] } : undefined;
      const res = await api.work.recordVerification({ taskId: task.id, kind, passed, summary: summary.trim(), evidence });
      if (res.task) onRecorded(res.task);
      toast(passed ? "Recorded: it passed." : "Recorded: it failed.", "success");
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={mode === "signoff" ? "Sign off this task" : "Record a check"}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} onClick={() => void save()}>
            {mode === "signoff" ? "Sign off" : "Record"}
          </Button>
        </>
      }
    >
      <p>
        <strong>{task.title}</strong>
      </p>
      {mode === "signoff" && <p className="muted small">No agent checks this task: it is done when you say it works.</p>}
      {error && <ErrorBanner message={error} />}
      {mode === "any" && (
        <Field label="Kind of check">
          {(id) => (
            <Select id={id} value={kind} onChange={(e) => setKind(Number(e.target.value) as VerificationKind)}>
              {RECORD_KINDS.map((k) => (
                <option key={k} value={k}>
                  {CHECK_LABEL[k]}
                </option>
              ))}
            </Select>
          )}
        </Field>
      )}
      <fieldset>
        <legend className="field-label">Result</legend>
        <label className="radio">
          <input type="radio" name="check-result" checked={passed} onChange={() => setPassed(true)} /> It works
        </label>
        <label className="radio">
          <input type="radio" name="check-result" checked={!passed} onChange={() => setPassed(false)} /> It doesn't work
        </label>
      </fieldset>
      <Field label={passed ? "Note (optional)" : "What doesn't work"}>
        {(id) => <TextArea id={id} rows={3} value={summary} onChange={(e) => setSummary(e.target.value)} />}
      </Field>
      {mode === "any" && (
        <Field label="Evidence link (optional)" hint="A build, pipeline or screenshot, https only.">
          {(id, hintId) => <TextInput id={id} value={link} onChange={(e) => setLink(e.target.value)} aria-describedby={hintId} placeholder="https://" />}
        </Field>
      )}
    </Dialog>
  );
}
