/**
 * Adding work on a goal's own board. A goal started empty used to show
 * empty columns with no way forward; now it says how tasks come about and
 * offers both ways, inline: "Plan it in chat", where the chat agent (the
 * Concierge) shapes the plan with the person and puts its tasks on this
 * goal, and "Add a task", for a person who already knows the step. Nothing
 * starts until Start is pressed, unless the goal starts tasks by itself.
 */
import { useMemo, useState, type FormEvent } from "react";
import { useNavigate } from "react-router";
import { MessageSquarePlus, Plus } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { agentRef, config } from "@/config";
import type { Goal, WorkTask } from "@/gen/workbench/v1/work_pb";
import { newRequestId } from "@/lib/format";
import { queueFirstMessage } from "@/pages/conversation/firstMessage";
import { Button } from "@/ui/Button";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import { ErrorBanner } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { addTaskRequest, assigneeChoices, plannerPrompt, taskProblem } from "./goalPlanner";

export function GoalPlanner({ goal, hasTasks, onTask }: { goal: Goal; hasTasks: boolean; onTask: (task: WorkTask) => void }) {
  // An empty goal opens on the explanation; one with tasks keeps it to two buttons.
  const [open, setOpen] = useState<"none" | "chat" | "task">(hasTasks ? "none" : "chat");
  return (
    <section className="goal-planner" aria-labelledby={`plan-${goal.id}`}>
      <div className="goal-planner-head">
        <h3 id={`plan-${goal.id}`} className="goal-planner-title">
          {hasTasks ? "Add to this goal" : "No tasks yet"}
        </h3>
        <div className="row-actions">
          <Button size="sm" variant={open === "chat" ? "primary" : "secondary"} icon={<MessageSquarePlus size={14} />} aria-expanded={open === "chat"} onClick={() => setOpen(open === "chat" ? "none" : "chat")}>
            Plan it in chat
          </Button>
          <Button size="sm" variant={open === "task" ? "primary" : "secondary"} icon={<Plus size={14} />} aria-expanded={open === "task"} onClick={() => setOpen(open === "task" ? "none" : "task")}>
            Add a task
          </Button>
        </div>
      </div>
      {!hasTasks && (
        <p className="small muted">
          A goal gets its tasks from a plan. Plan it in chat and the Concierge asks you a few questions, then puts each task here with who does it and
          what checks it. Or add a task yourself if you already know the step. {goal.autoStart ? "This goal starts ready tasks by itself." : "Nothing starts until you press Start."}
        </p>
      )}
      {open === "chat" && <PlanInChat goal={goal} hasTasks={hasTasks} />}
      {open === "task" && <AddTaskForm goal={goal} onTask={onTask} onDone={() => setOpen("none")} />}
    </section>
  );
}

function PlanInChat({ goal, hasTasks }: { goal: Goal; hasTasks: boolean }) {
  const navigate = useNavigate();
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const agent = config().defaultAgent;

  const start = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setBusy(true);
    setError(undefined);
    try {
      const title = `Plan: ${goal.title}`;
      const res = await api.sessions.createSession({ agent: agentRef(agent), requestId: newRequestId(), name: title.length > 60 ? `${title.slice(0, 57)}…` : title });
      const id = res.session?.id;
      if (!id) throw new Error("The conversation couldn't be started.");
      queueFirstMessage(id, plannerPrompt(goal, note, hasTasks));
      navigate(`/c/${id}`);
    } catch (err) {
      setError(friendlyError(err));
      setBusy(false);
    }
  };

  return (
    <form className="goal-planner-form" onSubmit={(e) => void start(e)}>
      {error && <ErrorBanner message={error} />}
      <Field label="Anything the plan should know? (optional)" hint="The goal's title and description go with it. The chat opens with this message sent.">
        {(id, hintId) => <TextArea id={id} aria-describedby={hintId} rows={2} value={note} onChange={(e) => setNote(e.target.value)} placeholder="For example: start with population by county" />}
      </Field>
      <div className="row-actions">
        <Button type="submit" variant="primary" busy={busy} icon={<MessageSquarePlus size={14} />} disabled={!agent}>
          Open the chat
        </Button>
        {!agent && <span className="small muted">No chat agent is set up on this Workbench.</span>}
      </div>
    </form>
  );
}

function AddTaskForm({ goal, onTask, onDone }: { goal: Goal; onTask: (task: WorkTask) => void; onDone: () => void }) {
  const toast = useToast();
  const bots = useRpc(async (signal) => (await api.bots.listBots({ crewId: goal.crewId, page: { pageSize: 200 } }, { signal })).bots, [goal.crewId], { enabled: !!goal.crewId });
  const choices = useMemo(() => assigneeChoices(config().defaultAgent, goal, bots.data ?? []), [goal, bots.data]);
  const [title, setTitle] = useState("");
  const [instructions, setInstructions] = useState("");
  const [picked, setPicked] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [tried, setTried] = useState(false);
  // The first choice until one is picked, so the list never sends nothing.
  const assignee = choices.some((c) => c.value === picked) ? picked : (choices[0]?.value ?? "");
  const draft = { title, instructions, assignee };
  const problem = taskProblem(draft);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    if (problem || busy) return;
    setBusy(true);
    setError(undefined);
    try {
      const res = await api.work.addTasks(addTaskRequest(goal.id, draft));
      res.tasks.forEach(onTask);
      toast(goal.autoStart ? "Task added. It starts when it is ready." : "Task added. Press Start on it when you're ready.", "success");
      onDone();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <form className="goal-planner-form" onSubmit={(e) => void submit(e)} noValidate>
      {error && <ErrorBanner message={error} />}
      <Field label="Task">
        {(id) => <TextInput id={id} value={title} onChange={(e) => setTitle(e.target.value)} maxLength={200} required data-autofocus placeholder="For example: Build the Census data connector" />}
      </Field>
      <Field label="What to do" hint="What the step is, what should come back, and anything it must not touch.">
        {(id, hintId) => <TextArea id={id} aria-describedby={hintId} rows={3} value={instructions} onChange={(e) => setInstructions(e.target.value)} />}
      </Field>
      <Field label="Who does it" hint={choices.find((c) => c.value === assignee)?.hint}>
        {(id, hintId) => (
          <Select id={id} aria-describedby={hintId} value={assignee} onChange={(e) => setPicked(e.target.value)} disabled={choices.length === 0}>
            {choices.map((c) => (
              <option key={c.value} value={c.value}>
                {c.label}
              </option>
            ))}
          </Select>
        )}
      </Field>
      {bots.error && <ErrorBanner message={bots.error} onRetry={bots.reload} />}
      <p className="small muted">
        You sign it off here when it works. For a plan with tests, a reviewer or the Verifier, plan it in chat.
      </p>
      {tried && problem && (
        <p className="field-hint" role="alert">
          {problem}
        </p>
      )}
      <div className="row-actions">
        <Button type="submit" variant="primary" busy={busy}>
          Add task
        </Button>
        <Button variant="ghost" onClick={onDone}>
          Cancel
        </Button>
      </div>
    </form>
  );
}
