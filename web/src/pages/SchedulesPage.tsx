import { useState } from "react";
import { CalendarClock, Pause, Play, Plus, Search, Trash2, Zap } from "lucide-react";
import { Link, useNavigate } from "react-router";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc, type RpcState } from "@/api/useRpc";
import { useMyId } from "@/auth/AuthContext";
import { agentRef, config } from "@/config";
import type { Bot } from "@/gen/workbench/v1/bots_pb";
import { fullTime, newRequestId } from "@/lib/format";
import { executionOutcome, filterJobs, handovers, JOB_FILTERS, JOB_KIND_LABEL, jobCounts, jobName, jobRunner, jobState, toJobs, writesHandovers, type Job, type JobFilter } from "@/schedules/logic";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { ConfirmDialog } from "@/ui/ConfirmDialog";
import { Dialog } from "@/ui/Dialog";
import { Expandable } from "@/ui/Expandable";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import { FilterPills } from "@/ui/FilterPills";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, ErrorBanner, ErrorState, Skeleton, States } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { RelativeTime } from "@/ui/RelativeTime";

const FREQUENCIES = [
  { value: "daily", label: "Every day" },
  { value: "weekdays", label: "Every weekday" },
  { value: "weekly", label: "Every week" },
  { value: "monthly", label: "On the 1st of every month" },
];
const DAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];

/** Plain-language choices become a cron expression; the server owns scheduling. */
export function toCron(frequency: string, time: string, weekday: number): string {
  const [h = "9", m = "0"] = time.split(":");
  const hour = Number(h);
  const minute = Number(m);
  switch (frequency) {
    case "weekdays":
      return `${minute} ${hour} * * 1-5`;
    case "weekly":
      return `${minute} ${hour} * * ${weekday}`;
    case "monthly":
      return `${minute} ${hour} 1 * *`;
    default:
      return `${minute} ${hour} * * *`;
  }
}

export function describeCron(cron: string): string {
  const parts = cron.trim().split(/\s+/);
  if (parts.length !== 5) return cron;
  const [minute, hour, dom, , dow] = parts as [string, string, string, string, string];
  if (!/^\d+$/.test(minute) || !/^\d+$/.test(hour)) return cron;
  const at = `${hour.padStart(2, "0")}:${minute.padStart(2, "0")}`;
  if (dom === "1" && dow === "*") return `On the 1st of every month at ${at}`;
  if (dow === "1-5") return `Every weekday at ${at}`;
  if (/^\d$/.test(dow)) return `Every ${DAYS[Number(dow)]} at ${at}`;
  if (dom === "*" && dow === "*") return `Every day at ${at}`;
  return cron;
}

export function SchedulesPage() {
  const runs = useRpc(async (signal) => (await api.schedules.listScheduledRuns({}, { signal })).scheduledRuns, []);
  // A bot's schedules are mirrored here (ADR 0010) and changed on the bot.
  const bots = useRpc(async (signal) => (await api.bots.listBots({ page: { pageSize: 200 } }, { signal })).bots, []);
  // Scheduled reports (P3.2) are saved queries behind some of the runs.
  const reports = useRpc(async (signal) => (await api.scheduleChanges.listReportSchedules({}, { signal })).reportSchedules, []);
  const [open, setOpen] = useState(false);
  const [filter, setFilter] = useState<JobFilter>("all");
  const [query, setQuery] = useState("");
  const reload = () => {
    runs.reload();
    reports.reload();
  };
  return (
    <div className="page">
      <PageHeader
        title="Schedules & on-call"
        description="Reports and bot runs that happen on a rhythm, and the On-call investigator's shift handovers."
        actions={
          <Button variant="primary" icon={<Plus size={16} />} onClick={() => setOpen(true)}>
            New schedule
          </Button>
        }
      />
      <section aria-labelledby="recurring-jobs">
        <h2 id="recurring-jobs">Recurring jobs</h2>
        <States
          rpc={runs}
          loading={<Skeleton shape="cards" count={3} label="Loading schedules" />}
          errorTitle="Schedules didn't load"
          isEmpty={(items) => items.length === 0}
          empty={
            <EmptyState icon={<CalendarClock size={22} />} title="No schedules yet">
              Ask the Concierge for a report “every Monday”, or set a bot to run weekly from its page. Recurring jobs show here with their next run.
            </EmptyState>
          }
        >
          {(items) => {
            const jobs = toJobs(items, reports.data ?? [], bots.data ?? []);
            const counts = jobCounts(jobs);
            const shown = filterJobs(jobs, filter, query);
            return (
              <>
                <div className="toolbar">
                  <FilterPills label="Kind of job" options={JOB_FILTERS.map((f) => ({ ...f, count: counts[f.id] }))} value={filter} onChange={setFilter} />
                  <div className="search">
                    <Search size={16} aria-hidden />
                    <label htmlFor="job-search" className="sr-only">
                      Search recurring jobs
                    </label>
                    <input id="job-search" className="input" type="search" placeholder="Search recurring jobs" value={query} onChange={(e) => setQuery(e.target.value)} />
                  </div>
                </div>
                {shown.length === 0 ? (
                  <EmptyState
                    title="No jobs match"
                    action={
                      <Button
                        size="sm"
                        onClick={() => {
                          setFilter("all");
                          setQuery("");
                        }}
                      >
                        Clear filters
                      </Button>
                    }
                  >
                    Try another word or filter.
                  </EmptyState>
                ) : (
                  <ul className="stack schedule-list">
                    {shown.map((job) => (
                      <li key={job.run.id}>
                        <JobRow job={job} onChange={reload} />
                      </li>
                    ))}
                  </ul>
                )}
              </>
            );
          }}
        </States>
      </section>
      <Handovers bots={bots} />
      <CreateSchedule open={open} onClose={() => setOpen(false)} onCreated={reload} />
    </div>
  );
}

function JobRow({ job, onChange }: { job: Job; onChange: () => void }) {
  const { run, bot, report } = job;
  const [busy, setBusy] = useState<string>();
  const [expanded, setExpanded] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const toast = useToast();
  const navigate = useNavigate();
  const myId = useMyId();
  const name = jobName(job);
  const paused = run.config?.paused ?? false;
  const state = jobState(job);
  const runner = jobRunner(job);
  // The last run is read only once someone opens the row.
  const last = useRpc(
    async (signal) => (await api.schedules.listScheduledRunExecutions({ scheduledRunId: run.id, page: { limit: 1 } }, { signal })).executions[0] ?? null,
    [run.id],
    { enabled: expanded },
  );
  const act = async (what: string, fn: () => Promise<unknown>) => {
    setBusy(what);
    try {
      await fn();
      onChange();
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(undefined);
    }
  };
  return (
    <article className="card schedule" aria-label={name}>
      <div className="schedule-main">
        <div className="schedule-head">
          <h3>{name}</h3>
          <Badge tone="neutral">{JOB_KIND_LABEL[job.kind]}</Badge>
          <Badge tone={state.tone}>{state.label}</Badge>
        </div>
        <p className="muted small">
          {describeCron(run.config?.schedule ?? "")}
          {run.config?.timeZone && ` (${run.config.timeZone})`}
          {runner && ` · ${runner}`}
        </p>
        {state.reason && <p className="small">{state.reason}</p>}
        <Expandable summary="Details" open={expanded} onToggle={setExpanded}>
          <dl className="schedule-details">
            <dt>Does</dt>
            <dd>{report ? report.question || `Sends the report “${report.title}”` : run.config?.prompt}</dd>
            {report?.source && (
              <>
                <dt>Reads</dt>
                <dd>
                  <code>{report.source}</code>, read-only
                </dd>
              </>
            )}
            <dt>Next run</dt>
            <dd>{paused ? "Paused" : run.nextExecutionTime ? fullTime(run.nextExecutionTime) : "Not scheduled yet"}</dd>
            <dt>Last run</dt>
            <dd>
              {last.error ? (
                <>
                  Couldn't read the last run.{" "}
                  <Button variant="ghost" size="sm" onClick={last.reload}>
                    Try again
                  </Button>
                </>
              ) : last.data === undefined ? (
                "Checking…"
              ) : last.data === null ? (
                "Hasn't run yet"
              ) : (
                <>
                  {fullTime(last.data.createdAt)} · {executionOutcome(last.data)}
                  {last.data.sessionId && (
                    <>
                      {" · "}
                      <Link to={`/c/${last.data.sessionId}`}>Open what it sent</Link>
                    </>
                  )}
                </>
              )}
            </dd>
            <dt>Owner</dt>
            <dd>
              {bot ? (
                <>
                  Bot <Link to={`/bots/${bot.id}`}>{bot.name}</Link>: pause, change or retire it there.
                </>
              ) : run.creator === myId ? (
                "You"
              ) : (
                run.creator
              )}
            </dd>
          </dl>
          <div className="schedule-actions">
            {!bot && (
              <Button
                size="sm"
                icon={paused ? <Play size={16} /> : <Pause size={16} />}
                busy={busy === "pause"}
                onClick={() =>
                  void act("pause", () => api.scheduleChanges.updateSchedule({ scheduleId: run.id, updateMask: ["paused"], config: { paused: !paused } }))
                }
              >
                {paused ? "Resume schedule" : "Pause schedule"}
              </Button>
            )}
            <Button
              size="sm"
              variant="ghost"
              icon={<Zap size={16} />}
              busy={busy === "run"}
              onClick={() =>
                void act("run", async () => {
                  const r = await api.schedules.triggerScheduledRun({ scheduledRunId: run.id, requestId: newRequestId() });
                  toast("Started a run now.", "success");
                  if (r.execution?.sessionId) navigate(`/c/${r.execution.sessionId}`);
                })
              }
            >
              Run now
            </Button>
            {!bot && (
              <Button size="sm" variant="ghost" icon={<Trash2 size={16} />} busy={busy === "delete"} onClick={() => setDeleting(true)}>
                Delete schedule
              </Button>
            )}
          </div>
        </Expandable>
      </div>
      {deleting && (
        <ConfirmDialog
          open
          title={`Delete “${name}”?`}
          confirmLabel="Delete schedule"
          tone="danger"
          onCancel={() => setDeleting(false)}
          onConfirm={async () => {
            // The dialog stays up, busy, until the delete is done.
            await act("delete", () => api.scheduleChanges.deleteSchedule({ scheduleId: run.id }));
            setDeleting(false);
          }}
        >
          It won't run again{report ? ", and the saved report goes with it" : ""}. What it already sent stays.
        </ConfirmDialog>
      )}
    </article>
  );
}

/** The latest shift handovers from each bot that writes them (the On-call investigator's milestones titled "Handover ..."). */
function Handovers({ bots }: { bots: RpcState<Bot[]> }) {
  const writers = (bots.data ?? []).filter(writesHandovers);
  if (bots.error) {
    return (
      <section aria-labelledby="handovers" className="handovers">
        <h2 id="handovers">On-call handovers</h2>
        <ErrorState title="Couldn't load the latest handover" message="The On-call investigator's summary didn't arrive. Alerts still reach the on-call person directly." onRetry={bots.reload} />
      </section>
    );
  }
  if (writers.length === 0) return null;
  return (
    <section aria-labelledby="handovers" className="handovers">
      <h2 id="handovers">On-call handovers</h2>
      <ul className="stack">
        {writers.map((bot) => {
          const notes = handovers(bot);
          const times = bot.spec?.schedules.filter((s) => /handover/i.test(s.name)).map((s) => describeCron(s.cron)) ?? [];
          return (
            <li key={bot.id}>
              <article className="card handover" aria-label={`${bot.spec?.displayName || bot.name} handovers`}>
                <div className="schedule-head">
                  <h3>
                    <Link to={`/bots/${bot.id}`}>{bot.spec?.displayName || bot.name}</Link> · Latest handover
                  </h3>
                </div>
                <p className="muted small">Read-only investigation · {times.join(" · ") || "shift summaries"}</p>
                {notes.length === 0 ? (
                  <p className="small">No handover written yet. The next one appears here after its shift.</p>
                ) : (
                  <ol className="handover-notes">
                    {notes.map((m) => (
                      <li key={m.id}>
                        <strong>{m.title}</strong> <span className="muted small"><RelativeTime at={m.updatedAt} /></span>
                        <p>{m.note || "No notes were written for this shift."}</p>
                      </li>
                    ))}
                  </ol>
                )}
              </article>
            </li>
          );
        })}
      </ul>
    </section>
  );
}

function CreateSchedule({ open, onClose, onCreated }: { open: boolean; onClose: () => void; onCreated: () => void }) {
  const [name, setName] = useState("");
  const [prompt, setPrompt] = useState("");
  const [frequency, setFrequency] = useState("weekly");
  const [time, setTime] = useState("09:00");
  const [weekday, setWeekday] = useState(1);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const timeZone = Intl.DateTimeFormat().resolvedOptions().timeZone;

  const create = async () => {
    if (!prompt.trim()) {
      setError("Tell the builder what to do each time.");
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      const agent = agentRef(config().defaultAgent);
      await api.scheduleChanges.createSchedule({
        agent: `${agent.namespace}/${agent.name}`,
        config: { name: name.trim() || prompt.trim().slice(0, 60), cron: toCron(frequency, time, weekday), timeZone, prompt: prompt.trim(), paused: false },
      });
      onCreated();
      onClose();
      setName("");
      setPrompt("");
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
      title="New schedule"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} onClick={() => void create()}>
            Create schedule
          </Button>
        </>
      }
    >
      {error && <ErrorBanner message={error} />}
      <Field label="What should the builder do each time?">
        {(id) => <TextArea id={id} rows={3} value={prompt} onChange={(e) => setPrompt(e.target.value)} placeholder="e.g. Email me a list of invoices that are more than 7 days overdue." />}
      </Field>
      <Field label="Name (optional)">{(id) => <TextInput id={id} value={name} onChange={(e) => setName(e.target.value)} />}</Field>
      <div className="form-row">
        <Field label="How often">
          {(id) => (
            <Select id={id} value={frequency} onChange={(e) => setFrequency(e.target.value)}>
              {FREQUENCIES.map((f) => (
                <option key={f.value} value={f.value}>
                  {f.label}
                </option>
              ))}
            </Select>
          )}
        </Field>
        {frequency === "weekly" && (
          <Field label="On">
            {(id) => (
              <Select id={id} value={weekday} onChange={(e) => setWeekday(Number(e.target.value))}>
                {DAYS.map((d, i) => (
                  <option key={d} value={i}>
                    {d}
                  </option>
                ))}
              </Select>
            )}
          </Field>
        )}
        <Field label="At" hint={timeZone}>
          {(id, hintId) => <TextInput id={id} type="time" value={time} onChange={(e) => setTime(e.target.value)} aria-describedby={hintId} />}
        </Field>
      </div>
    </Dialog>
  );
}
