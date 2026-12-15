import { useState } from "react";
import { Link } from "react-router";
import { PauseCircle } from "lucide-react";
import { Code, ConnectError } from "@connectrpc/connect";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import type { CrewBudget, WaitingWork } from "@/gen/workbench/v1/usage_pb";
import { money, shortDate, monthName } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { ConfirmDialog } from "@/ui/ConfirmDialog";
import { Field, TextInput } from "@/ui/Field";
import { Meter } from "@/ui/Meter";
import { EmptyState, Skeleton, States } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { useUndoToast } from "@/ui/UndoToast";
import { maintainerLabel, parseDollars, surfaceLabel } from "./logic";

const resetsOn = (b: CrewBudget) => (b.resetsAt ? shortDate(b.resetsAt) : "the 1st");

/**
 * The active crew's budget on the Usage screen (P0.12, usage_crew_budgets):
 * the crew, maker and bot-cap cards, what a used-up budget holds with Raise
 * budget or Ask a maintainer, spend per bot, and this month's spend by
 * conversation.
 */
export function CrewBudgetSection({ crewId }: { crewId: string }) {
  const budget = useRpc(async (signal) => (await api.usage.getCrewBudget({ crewId }, { signal })).budget, [crewId], { pollMs: 60000 });
  const sessions = useRpc(async (signal) => (await api.usage.listUsageSessions({ crewId }, { signal })).sessions, [crewId], { pollMs: 60000 });
  const [dialog, setDialog] = useState<"raise" | "change" | undefined>();
  return (
    <States rpc={budget} loading={<Skeleton shape="cards" count={3} label="Loading the crew's budget" />} errorTitle="The crew's budget didn't load">
      {(b) =>
        b && (
          <>
            {b.usedUp && <UsedUpBanner budget={b} onRaise={() => setDialog("raise")} />}
            <section className="section" aria-labelledby="crew-budget-title">
              <h2 id="crew-budget-title">{b.crewName}</h2>
              <BudgetCards budget={b} onChange={() => setDialog("change")} />
            </section>
            <BotBars budget={b} />
            <section className="section" aria-labelledby="sessions-title">
              <h2 id="sessions-title">Spend this month, by conversation</h2>
              <States rpc={sessions} loading={<Skeleton lines={3} label="Loading conversations" />} errorTitle="Conversations didn't load">
                {(rows) =>
                  rows.length === 0 ? (
                    b.spentCentsMtd > 0n ? (
                      <EmptyState title="No conversations to list">
                        {b.crewName} spent {money(b.spentCentsMtd)} this month, but those model calls didn&rsquo;t say which conversation made them, so none are
                        listed here.
                      </EmptyState>
                    ) : (
                      <EmptyState title="No usage yet">
                        This crew hasn&rsquo;t made any model calls this month. When a goal or a bot runs, its spend shows up here within a minute.
                      </EmptyState>
                    )
                  ) : (
                    <>
                      <div className="table-wrap">
                        <table className="table" aria-label={`${b.crewName} spend by conversation`}>
                          <thead>
                            <tr>
                              <th scope="col">Conversation</th>
                              <th scope="col">Who</th>
                              <th scope="col">Started from</th>
                              <th scope="col" className="num">
                                Cost
                              </th>
                            </tr>
                          </thead>
                          <tbody>
                            {rows.map((r) => (
                              <tr key={r.sessionId}>
                                <td>
                                  <ConversationTitle sessionId={r.sessionId} />
                                </td>
                                <td>{r.actorKind === "bot" ? <Link to={`/bots/${r.actorId}`}>{r.actorName}</Link> : r.actorName}</td>
                                <td>{surfaceLabel(r.surface)}</td>
                                <td className="num">{money(r.costCents)}</td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                      <Unmatched cents={b.spentCentsMtd - rows.reduce((sum, r) => sum + r.costCents, 0n)} what="conversation" />
                    </>
                  )
                }
              </States>
            </section>
            {b.canChange && (
              <CrewBudgetDialog
                budget={b}
                mode={dialog ?? "change"}
                open={dialog !== undefined}
                onClose={() => setDialog(undefined)}
                onChanged={(next) => {
                  budget.setData(next);
                  sessions.reload();
                }}
              />
            )}
          </>
        )
      }
    </States>
  );
}

/**
 * A conversation's title, linked to it. Someone else's conversation may be
 * private, or removed, so it then says so instead of showing its ID.
 */
function ConversationTitle({ sessionId }: { sessionId: string }) {
  const convo = useRpc(
    async (signal) => {
      try {
        return (await api.sessions.getSession({ sessionId }, { signal })).session?.name || "Untitled conversation";
      } catch (err) {
        if (err instanceof ConnectError && (err.code === Code.NotFound || err.code === Code.PermissionDenied)) return null;
        throw err;
      }
    },
    [sessionId],
  );
  if (convo.data === null) return <span className="muted">A conversation you can&rsquo;t open</span>;
  return <Link to={`/c/${encodeURIComponent(sessionId)}`}>{convo.data ?? "Conversation"}</Link>;
}

function UsedUpBanner({ budget: b, onRaise }: { budget: CrewBudget; onRaise: () => void }) {
  const paused = b.bots.filter((x) => x.paused);
  const goals = groupWaiting(b.waiting);
  const who = b.maintainers.map(maintainerLabel).join(", ") || "none listed";
  return (
    <section className="banner banner-warning used-up" aria-label={`${b.crewName} used its monthly budget`}>
      <PauseCircle size={20} aria-hidden />
      <div>
        <h2>{b.crewName} used its monthly budget</h2>
        <p>
          The crew spent {money(b.spentCentsMtd)} of {money(b.monthlyCents)} for {monthName()}. Bots stopped at the limit and nothing ran past it. The
          budget resets on {resetsOn(b)}.
        </p>
        <p>
          <strong>Paused bots · {paused.length}</strong>
          {paused.length > 0 && <>: {paused.map((x) => x.botName).join(", ")}</>}
        </p>
        <p>
          <strong>Paused goals and items · {goals.length}</strong>
          {goals.length > 0 && <>: {goals.join(", ")}</>}
        </p>
        <p className="small">Who can raise it: a crew maintainer ({who}). Raising it starts the paused work again right away.</p>
        {b.canChange ? (
          <Button variant="primary" onClick={onRaise}>
            Raise budget
          </Button>
        ) : (
          <p className="small">
            Not a maintainer? <Link to={`/crews/${b.crewId}`}>Ask a maintainer</Link> to raise it.
          </p>
        )}
      </div>
    </section>
  );
}

/** Each held goal once, and each held work item, by title. */
function groupWaiting(waiting: WaitingWork[]): string[] {
  const out: string[] = [];
  const goals = new Set<string>();
  for (const w of waiting) {
    if (w.kind === "task") {
      if (goals.has(w.goalId)) continue;
      goals.add(w.goalId);
      out.push(w.goalTitle);
    } else {
      out.push(w.title);
    }
  }
  return out;
}

function BudgetCards({ budget: b, onChange }: { budget: CrewBudget; onChange: () => void }) {
  const paused = b.bots.filter((x) => x.paused).length;
  return (
    <div className="stat-grid">
      <div className="card stat">
        <p className="stat-label">
          {b.crewName} · {monthName()}
        </p>
        <p className="stat-value">
          {money(b.spentCentsMtd)} {b.monthlyCents > 0n && <span className="muted stat-of">/ {money(b.monthlyCents)}</span>}
        </p>
        {b.monthlyCents > 0n ? (
          <>
            <Meter value={Number(b.spentCentsMtd)} max={Number(b.monthlyCents)} label={`${b.crewName} budget used`} />
            <p className="muted small">{b.usedUp ? `Budget used · resets ${resetsOn(b)}` : `${money(b.monthlyCents - b.spentCentsMtd)} left · resets ${resetsOn(b)}`}</p>
          </>
        ) : (
          <p className="muted small">No crew budget is set.</p>
        )}
        {b.canChange && (
          <Button size="sm" onClick={onChange}>
            Change budget
          </Button>
        )}
      </div>
      <div className="card stat">
        <p className="stat-label">Your spend in this crew</p>
        <p className="stat-value">
          {money(b.mySpentCentsMtd)} {b.makerBudgetCents > 0n && <span className="muted stat-of">/ {money(b.makerBudgetCents)}</span>}
        </p>
        {b.makerBudgetCents > 0n ? (
          <Meter value={Number(b.mySpentCentsMtd)} max={Number(b.makerBudgetCents)} label="Your limit used" />
        ) : (
          <p className="muted small">No limit: the crew sets none for each person.</p>
        )}
      </div>
      <div className="card stat">
        <p className="stat-label">Active bot caps</p>
        <p className="stat-value">{paused} paused</p>
        <p className="muted small">
          {b.usedUp
            ? `Crew budget reached · waiting for ${resetsOn(b)} or a raise`
            : paused === 0
              ? `All ${b.bots.length} bots within their caps`
              : `${paused} at their own cap`}
        </p>
      </div>
    </div>
  );
}

function BotBars({ budget: b }: { budget: CrewBudget }) {
  if (b.bots.length === 0) return null;
  return (
    <section className="section" aria-labelledby="per-bot-title">
      <h2 id="per-bot-title">Spend per bot · {b.crewName}</h2>
      <p className="muted small">Monthly cap enforced per bot.</p>
      <ul className="breakdown card" aria-label={`Spend per bot in ${b.crewName}`}>
        {b.bots.map((x) => {
          const max = Number(x.capCents > 0n ? x.capCents : b.monthlyCents > 0n ? b.monthlyCents : x.spentCentsMtd || 1n);
          return (
            <li key={x.botId}>
              <span className="breakdown-label">
                <Link to={`/bots/${x.botId}`}>{x.botName}</Link> {x.paused && <Badge tone="warning">Paused</Badge>}
              </span>
              <span className="breakdown-track" aria-hidden>
                <span className="breakdown-fill" style={{ width: `${Math.min(100, (Number(x.spentCentsMtd) / Math.max(1, max)) * 100)}%` }} />
              </span>
              <span className="breakdown-value">
                {money(x.spentCentsMtd)}
                {x.capCents > 0n && <span className="muted"> / {money(x.capCents)}</span>}
              </span>
            </li>
          );
        })}
      </ul>
      <Unmatched cents={b.spentCentsMtd - b.bots.reduce((sum, x) => sum + x.spentCentsMtd, 0n)} what="bot" />
    </section>
  );
}

/**
 * The part of the crew's spend the rows above don't account for. The crew
 * total counts every call made with the crew's gateway key; a call is
 * matched to a bot or a conversation only when the gateway report says
 * which one made it, and kagent's runtime doesn't say. Shown so the rows
 * and the total visibly add up instead of disagreeing.
 */
function Unmatched({ cents, what }: { cents: bigint; what: "bot" | "conversation" }) {
  if (cents <= 0n) return null;
  return (
    <p className="muted small">
      {money(cents)} of the crew&rsquo;s spend isn&rsquo;t matched to a {what}: those model calls didn&rsquo;t say which {what} made them. The crew total
      above includes it.
    </p>
  );
}

/**
 * Changes the crew's monthly budget, with a reason and Undo. From the
 * used-up banner it raises; from the crew card it raises or lowers. A cut
 * below this month's spend pauses the crew's bots and new work at once.
 * The crew's own page uses it too (T5-32), so the rule and the words are
 * the same on both pages: a crew maintainer or a platform engineer, with a
 * reason.
 */
export function CrewBudgetDialog({
  budget: b,
  mode,
  open,
  onClose,
  onChanged,
}: {
  budget: CrewBudget;
  mode: "raise" | "change";
  open: boolean;
  onClose: () => void;
  onChanged: (b: CrewBudget) => void;
}) {
  const toast = useToast();
  const undoable = useUndoToast();
  const [text, setText] = useState("");
  const cents = parseDollars(text);
  const lowering = cents !== undefined && b.monthlyCents > 0n && cents < b.monthlyCents;
  const pauses = lowering && cents <= b.spentCentsMtd;
  const save = async (reason: string) => {
    if (cents === undefined || cents <= 0n) throw new Error("Type an amount above $0, such as 200 or 250.50.");
    if (cents === b.monthlyCents) throw new Error(`The budget is already ${money(b.monthlyCents)}.`);
    if (mode === "raise" && cents < b.monthlyCents) throw new Error(`The new budget must be higher than ${money(b.monthlyCents)}.`);
    let res;
    try {
      res = await api.usage.changeCrewBudget({ crewId: b.crewId, monthlyCents: cents, reason });
    } catch (err) {
      throw new Error(friendlyError(err), { cause: err });
    }
    if (res.budget) onChanged(res.budget);
    setText("");
    onClose();
    const what = lowering ? `Budget lowered to ${money(cents)}${pauses ? " · the crew's bots and new work are paused" : ""}` : `Budget raised to ${money(cents)}`;
    const resumed = res.resumed > 0 ? ` · ${res.resumed} started again` : "";
    undoable(`${what}${resumed}`, {
      onUndo: () =>
        void api.usage.undoCrewBudgetChange({ crewId: b.crewId, changeId: res.changeId }).then(
          (u) => {
            if (u.budget) onChanged(u.budget);
            toast(`Budget back to ${money(b.monthlyCents)}.${lowering ? "" : " Work that already started goes on."}`, "info");
          },
          (err) => toast(friendlyError(err), "danger"),
        ),
    });
  };
  return (
    <ConfirmDialog
      open={open}
      title={mode === "raise" ? "Raise the monthly budget" : "Change the monthly budget"}
      confirmLabel={mode === "raise" ? "Raise budget" : lowering ? "Lower budget" : "Change budget"}
      tone={lowering ? "danger" : "primary"}
      reason="required"
      reasonHint="Saved to Activity with your name."
      onConfirm={save}
      onCancel={() => {
        setText("");
        onClose();
      }}
    >
      <p className="muted small">A crew maintainer or a platform engineer can change it. Bots stop when the crew reaches it.</p>
      <Field label="New monthly budget (USD)" hint={`Now ${money(b.monthlyCents)}, ${money(b.spentCentsMtd)} spent. ${mode === "raise" ? "Must be higher." : "Raise or lower it."}`}>
        {(id, hintId) => <TextInput id={id} aria-describedby={hintId} inputMode="decimal" value={text} data-autofocus onChange={(e) => setText(e.target.value)} />}
      </Field>
      {pauses && (
        <p className="small" role="status">
          This is at or below the {money(b.spentCentsMtd)} the crew has spent this month: its bots and new work pause as soon as you save. Runs already going finish.
        </p>
      )}
    </ConfirmDialog>
  );
}
