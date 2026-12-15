/**
 * New goal on the Board (ADR 0020 section 9): a form over CreateGoal, so a
 * goal for an app, a crew or the person alone starts without a chat. The
 * server applies the permissions; the form only offers what it would allow.
 */
import { useEffect, useMemo, useState, type FormEvent } from "react";
import { Link } from "react-router";
import { api } from "@/api/clients";
import { friendlyError, isBuilderNotSetUp } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { abilities } from "@/auth/roles";
import type { App } from "@/gen/workbench/v1/apps_pb";
import type { Crew } from "@/gen/workbench/v1/crews_pb";
import type { Goal } from "@/gen/workbench/v1/work_pb";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import { RadioTiles, type Tile } from "@/ui/RadioTiles";
import { ErrorBanner } from "@/ui/States";
import { assignableBots, defaultGoalFor, goalForChoices, goalProblem, goalRequest, type GoalPlan } from "./newGoal";
import type { BoardScope } from "./useBoard";

export function NewGoalDialog({
  open,
  onClose,
  onCreated,
  scope,
  apps,
  crews,
  from,
}: {
  open: boolean;
  onClose: () => void;
  onCreated: (goal: Goal) => void;
  /** The board the form was opened from; its app or crew is prefilled. */
  scope: BoardScope;
  apps: App[];
  crews: Crew[];
  /** The work item the goal is planned from (P5.3): its title and text are prefilled, and the goal links back to it. */
  from?: { workItemId: string; title: string; description: string };
}) {
  const { me } = useAuth();
  const choices = useMemo(() => goalForChoices(apps, crews, me?.person?.id, abilities(me).platform), [apps, crews, me]);
  const [title, setTitle] = useState("");
  const [description, setDescription] = useState("");
  const [goalFor, setGoalFor] = useState("");
  const [plan, setPlan] = useState<GoalPlan>("builder");
  const [bot, setBot] = useState("");
  const [autoStart, setAutoStart] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [tried, setTried] = useState(false);
  // Learnt from the server's answer, and kept while the page is open, so the
  // next opening doesn't offer a plan that can't be made.
  const [builderOff, setBuilderOff] = useState(false);

  const fromTitle = from?.title ?? "";
  const fromDescription = from?.description ?? "";
  // Each opening starts a fresh form, for the board or work item it was opened from.
  const prefill = defaultGoalFor(scope, choices);
  useEffect(() => {
    if (!open) return;
    setTitle(fromTitle);
    setDescription(fromDescription);
    setGoalFor(prefill);
    setPlan(builderOff ? "empty" : "builder");
    setBot("");
    setAutoStart(false);
    setError(undefined);
    setTried(false);
    // builderOff only picks the first choice of the next opening.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, prefill, fromTitle, fromDescription]);

  const crewId = choices.find((c) => c.value === goalFor)?.crewId ?? "";
  const bots = useRpc(async (signal) => (await api.bots.listBots({ crewId, page: { pageSize: 200 } }, { signal })).bots, [crewId], { enabled: open && !!crewId });
  const crewBots = useMemo(() => assignableBots(bots.data ?? [], crewId), [bots.data, crewId]);
  const noBots = !crewId ? "Choose one of your crews first" : !bots.loading && bots.data && crewBots.length === 0 ? "This crew has no active bots" : undefined;
  // A bot task only makes sense while its crew and bot can still be chosen.
  useEffect(() => {
    if (plan === "bot" && noBots) setPlan(builderOff ? "empty" : "builder");
  }, [plan, noBots, builderOff]);
  useEffect(() => {
    if (!crewBots.some((b) => b.name === bot)) setBot(crewBots[0]?.name ?? "");
  }, [crewBots, bot]);

  const tiles: Tile<GoalPlan>[] = [
    { id: "builder", title: "Plan it first", description: "A planner writes a short plan and asks you to approve it on this board. Then agents build, test, review and check each part." },
    { id: "bot", title: "One task for a bot", description: "One of the crew's active bots takes the goal as a single task, and you sign it off.", disabledReason: noBots },
    { id: "empty", title: "Start empty", description: "Only the goal, with no tasks yet. Its board then lets you add tasks or plan them in chat." },
  ];
  // Once the server has said the builder isn't set up, its tile says so and can't be chosen.
  const offered = tiles.map((t) => (t.id === "builder" && builderOff ? { ...t, disabledReason: "Not set up in this Workbench yet" } : t));

  const draft = { title, description, goalFor, crewId, plan, bot, autoStart, sourceWorkItemId: from?.workItemId };
  const problem = goalProblem(draft);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setTried(true);
    if (problem || busy) return;
    setBusy(true);
    setError(undefined);
    try {
      const { goal } = await api.work.createGoal(goalRequest(draft));
      if (goal) onCreated(goal);
    } catch (err) {
      if (isBuilderNotSetUp(err)) {
        setBuilderOff(true);
        if (plan === "builder") setPlan("empty");
        setError("Planning with the builder isn't set up in this Workbench yet. Choose another way to start, or ask a platform engineer to set it up.");
      } else setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={from ? "Plan as a goal" : "Add a goal"}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" type="submit" form="new-goal-form" busy={busy}>
            Create goal
          </Button>
        </>
      }
    >
      <form id="new-goal-form" className="stack" onSubmit={(e) => void submit(e)} noValidate>
        {error && <ErrorBanner message={error} />}
        {!from && (
          <p className="small muted">
            Rather talk it through?{" "}
            <Link to="/" onClick={onClose}>
              Start in chat
            </Link>
          </p>
        )}
        <Field label="Title">{(id) => <TextInput id={id} value={title} onChange={(e) => setTitle(e.target.value)} maxLength={200} required data-autofocus />}</Field>
        <Field label="What should be done" hint="What you want, who it is for and how you will know it is done.">
          {(id, hintId) => <TextArea id={id} aria-describedby={hintId} rows={4} value={description} onChange={(e) => setDescription(e.target.value)} />}
        </Field>
        {from && <p className="small muted">The goal links back to the work item, and the item shows the goal's progress.</p>}
        <Field label="For" hint="Your own apps and the crews you belong to. A crew's bots take its goal's tasks.">
          {(id, hintId) => (
            <Select id={id} aria-describedby={hintId} value={goalFor} onChange={(e) => setGoalFor(e.target.value)}>
              {choices.map((c) => (
                <option key={c.value} value={c.value}>
                  {c.label}
                </option>
              ))}
            </Select>
          )}
        </Field>
        <RadioTiles label="How it starts" tiles={offered} value={plan} onChange={setPlan} />
        {plan === "bot" && (
          <Field label="Bot">
            {(id) => (
              <Select id={id} value={bot} onChange={(e) => setBot(e.target.value)}>
                {crewBots.map((b) => (
                  <option key={b.id} value={b.name}>
                    {b.name}
                  </option>
                ))}
              </Select>
            )}
          </Field>
        )}
        {bots.error && <ErrorBanner message={bots.error} onRetry={bots.reload} />}
        {plan !== "empty" && (
          <div>
            <label className="radio">
              <input type="checkbox" checked={autoStart} onChange={(e) => setAutoStart(e.target.checked)} /> Start tasks as soon as they are ready
            </label>
            <p className="field-hint">Otherwise you press Start on the board. A running task spends budget.</p>
          </div>
        )}
        {tried && problem && (
          <p className="field-hint" role="alert">
            {problem}
          </p>
        )}
      </form>
    </Dialog>
  );
}
