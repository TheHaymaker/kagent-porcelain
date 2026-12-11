import { useMemo, useState } from "react";
import { Link, useParams } from "react-router";
import { ArrowLeft, Archive, Download, Pause, Pencil, Play, ShieldAlert } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { abilities } from "@/auth/roles";
import { ApprovalState, InboxView } from "@/gen/workbench/v1/approvals_pb";
import { BotStatus, type Bot, type GetBotResponse } from "@/gen/workbench/v1/bots_pb";
import { ReadinessKind } from "@/gen/workbench/v1/readiness_pb";
import { ReadinessPanel } from "@/readiness/ReadinessPanel";
import { describeWorkSource, grantsOf, toolOptions, type Grant } from "@/bots/logic";
import { ToolPicker } from "@/bots/ToolPicker";
import { fullTime, money, personName, relativeTime } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import { JsonView } from "@/ui/JsonView";
import { EmptyState, ErrorBanner, Loading } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import {
  BOT_STATUS_LABEL,
  BOT_STATUS_TONE,
  capitalize,
  everyLabel,
  formatToolGrants,
  isBotChangeFor,
  parseToolGrants,
  RUN_OUTCOME_LABEL,
  RUN_OUTCOME_TONE,
  RUN_TRIGGER_LABEL,
} from "@/work/logic";
import { describeCron } from "./SchedulesPage";

export function BotDetailPage() {
  const { botId = "" } = useParams();
  const { me } = useAuth();
  const toast = useToast();
  const loaded = useRpc(async (signal) => api.bots.getBot({ id: botId }, { signal }), [botId], { pollMs: 20000 });
  const runs = useRpc(async (signal) => (await api.bots.listBotRuns({ botId, page: { pageSize: 50 } }, { signal })).runs, [botId], { pollMs: 20000 });
  const crews = useRpc(async (signal) => (await api.crews.listCrews({}, { signal })).crews, []);
  const changes = useRpc(
    async (signal) =>
      (await api.approvals.listInbox({ view: InboxView.UNSPECIFIED, page: { pageSize: 200 } }, { signal })).approvals.filter(
        (a) => a.state === ApprovalState.PENDING && a.calls.some((c) => isBotChangeFor(c, botId)),
      ),
    [botId],
    { pollMs: 30000 },
  );
  const [busy, setBusy] = useState<string>();
  const [editOpen, setEditOpen] = useState(false);

  if (loaded.error && !loaded.data) return <div className="page"><ErrorBanner message={loaded.error} onRetry={loaded.reload} /></div>;
  if (!loaded.data?.bot) return <div className="page"><Loading label="Loading bot" /></div>;
  const b = loaded.data.bot;
  const sources = loaded.data.takesWorkFrom;
  const setBot = (next: Bot) => loaded.setData({ ...loaded.data, bot: next } as GetBotResponse);
  const spec = b.spec;
  const canManage = abilities(me).platform || (!!me?.person?.id && b.owner?.id === me.person.id);
  const retired = b.status === BotStatus.RETIRED;
  const crewName = crews.data?.find((c) => c.id === b.crewId)?.name ?? b.crewId;
  const totalCents = (runs.data ?? []).reduce((s, r) => s + r.costCents, 0n);

  const act = async (what: string, fn: () => Promise<{ bot?: Bot }>, done: string) => {
    setBusy(what);
    try {
      const res = await fn();
      if (res.bot) setBot(res.bot);
      toast(done, "success");
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(undefined);
    }
  };

  const exportBot = async () => {
    setBusy("export");
    try {
      const { document } = await api.bots.exportBot({ id: b.id });
      download(`${b.name}.bot.yaml`, document);
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(undefined);
    }
  };

  return (
    <div className="page app-detail">
      <Link to="/bots" className="back-link">
        <ArrowLeft size={16} aria-hidden /> All bots
      </Link>
      <header className="page-header">
        <div className="app-detail-title">
          <span className="app-icon app-icon-lg" aria-hidden>
            {(spec?.displayName || b.name).slice(0, 1).toUpperCase()}
          </span>
          <div>
            <h1>{spec?.displayName || b.name}</h1>
            <p className="page-desc">
              <code>{b.name}</code> · {crewName ? `${crewName} crew` : "no crew"} · owned by {personName(b.owner)}
            </p>
          </div>
        </div>
        <div className="page-actions">
          <Badge tone={BOT_STATUS_TONE[b.status]}>{BOT_STATUS_LABEL[b.status]}</Badge>
          {canManage && !retired && (
            <>
              <Button icon={<Pencil size={16} />} onClick={() => setEditOpen(true)}>
                Edit
              </Button>
              {b.status === BotStatus.ACTIVE ? (
                <Button icon={<Pause size={16} />} busy={busy === "pause"} onClick={() => void act("pause", () => api.bots.pauseBot({ id: b.id }), "Paused. It won't start new work.")}>
                  Pause
                </Button>
              ) : (
                <Button
                  variant="primary"
                  icon={<Play size={16} />}
                  busy={busy === "resume"}
                  onClick={() => void act("resume", () => api.bots.resumeBot({ id: b.id }), b.status === BotStatus.DRAFT ? "Activated." : "Resumed.")}
                >
                  {b.status === BotStatus.DRAFT ? "Activate" : "Resume"}
                </Button>
              )}
              <Button
                variant="ghost"
                icon={<Archive size={16} />}
                busy={busy === "retire"}
                onClick={() => {
                  if (window.confirm(`Retire ${b.name}? This is final: its schedules stop and the name becomes free for a new bot.`))
                    void act("retire", () => api.bots.retireBot({ id: b.id }), "Retired.");
                }}
              >
                Retire
              </Button>
            </>
          )}
          <Button variant="ghost" icon={<Download size={16} />} busy={busy === "export"} onClick={() => void exportBot()}>
            Export
          </Button>
        </div>
      </header>

      {!retired && <ReadinessPanel kind={ReadinessKind.BOT} id={b.id} here={`/bots/${b.id}`} />}

      {changes.data && changes.data.length > 0 && (
        <section aria-labelledby="changes-title" className="section">
          <h2 id="changes-title">Changes it asked for</h2>
          <ul className="stack">
            {changes.data.map((a) => (
              <li key={a.id} className="approval-waiting">
                <ShieldAlert size={18} aria-hidden />
                <div>
                  <p>
                    <strong>{a.hint || "The bot asked to change its own definition."}</strong>
                  </p>
                  <p className="small muted">
                    Asked {relativeTime(a.createdAt)} · {a.callerMayDecide ? "you can decide it" : "waiting on an approver"} ·{" "}
                    <Link to={`/approvals/${a.id}`}>Review the request</Link>
                  </p>
                </div>
              </li>
            ))}
          </ul>
        </section>
      )}

      <div className="detail-grid">
        <section aria-labelledby="goal-title" className="section">
          <h2 id="goal-title">What it's for</h2>
          <p className="bot-goal">{spec?.goal || <span className="muted">No goal set.</span>}</p>
          <dl className="kv">
            <div>
              <dt>Agent</dt>
              <dd>
                <code>{spec?.agent || "—"}</code>
              </dd>
            </div>
            <div>
              <dt>Model</dt>
              <dd>{spec?.model || "Agent default"}</dd>
            </div>
            <div>
              <dt>Remembers</dt>
              <dd>{memoryLabel(spec?.memoryScope ?? "")}</dd>
            </div>
            <div>
              <dt>Version</dt>
              <dd>
                {b.version}
                {b.lastChangeAt && <span className="muted small"> · changed {relativeTime(b.lastChangeAt)}</span>}
              </dd>
            </div>
          </dl>
        </section>
        <section aria-labelledby="wake-title" className="section">
          <h2 id="wake-title">What wakes it</h2>
          <div>
            <p className="detail-label">Takes work from</p>
            {sources.length ? (
              <ul className="takes-work-from" aria-label="Takes work from">
                {sources.map((w) => (
                  <li key={`${w.kind}/${w.id}`} className="small">
                    {w.kind === "integration" ? <Link to={`/integrations/${w.id}`}>{describeWorkSource(w)}</Link> : describeWorkSource(w)}
                  </li>
                ))}
              </ul>
            ) : (
              <p className="muted small">No integration or routing rule sends it work. Make it an integration's default bot, or name it in a routing rule.</p>
            )}
          </div>
          <div>
            <p className="detail-label">Schedules</p>
            {spec?.schedules.length ? (
              <ul className="list compact">
                {spec.schedules.map((s) => (
                  <li key={s.name} className="list-row static">
                    <div className="list-main">
                      <span className="list-title">{s.name}</span>
                      <span className="list-sub">
                        {describeCron(s.cron)}
                        {s.timeZone && ` (${s.timeZone})`} · {s.prompt}
                      </span>
                    </div>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="muted small">No schedules.</p>
            )}
          </div>
          <div>
            <p className="detail-label">Heartbeat</p>
            {spec?.heartbeat ? (
              <>
                <p className="small">
                  Checks <code>{spec.heartbeat.watcher}</code> {everyLabel(Number(spec.heartbeat.interval?.seconds ?? 0n))} and starts a session only when something
                  changed. Last checked {b.lastHeartbeatAt ? relativeTime(b.lastHeartbeatAt) : "never"}.
                </p>
                {spec.heartbeat.config && Object.keys(spec.heartbeat.config).length > 0 && (
                  <details>
                    <summary className="small">Watcher settings</summary>
                    <JsonView value={spec.heartbeat.config} />
                  </details>
                )}
              </>
            ) : (
              <p className="muted small">No heartbeat.</p>
            )}
          </div>
        </section>
      </div>

      <div className="detail-grid">
        <section aria-labelledby="tools-title" className="section">
          <h2 id="tools-title">Tools it may use</h2>
          {spec?.toolGrants.length ? (
            <ul className="grant-list">
              {spec.toolGrants.map((g) => (
                <li key={g.server}>
                  <p className="grant-server">{g.server}</p>
                  <ul className="chips">
                    {g.tools.map((t) => (
                      <li key={t} className="chip chip-static">
                        <code>{t}</code>
                      </li>
                    ))}
                  </ul>
                </li>
              ))}
            </ul>
          ) : (
            <p className="muted">No tools granted.</p>
          )}
          <p className="small muted">No bot may merge, approve, deploy, change access or delete, whatever is listed here.</p>
        </section>
        <section aria-labelledby="ms-title" className="section">
          <h2 id="ms-title">Milestones</h2>
          {spec?.milestones.length ? (
            <ul className="list compact">
              {spec.milestones.map((m) => (
                <li key={m.id} className="list-row static">
                  <div className="list-main">
                    <span className="list-title">{m.title}</span>
                    {m.note && <span className="list-sub">{m.note}</span>}
                  </div>
                  <Badge tone={m.status === "done" ? "success" : "info"}>{capitalize(m.status || "open")}</Badge>
                </li>
              ))}
            </ul>
          ) : (
            <p className="muted">No milestones.</p>
          )}
          {spec?.lessons.length ? <p className="small muted">Works under {spec.lessons.length === 1 ? "1 lesson" : `${spec.lessons.length} lessons`}.</p> : null}
        </section>
      </div>

      <section aria-labelledby="runs-title" className="section">
        <div className="section-head">
          <h2 id="runs-title">Run history</h2>
          {runs.data && runs.data.length > 0 && <span className="muted small">{money(totalCents)} across these runs</span>}
        </div>
        {runs.error && <ErrorBanner message={runs.error} onRetry={runs.reload} />}
        {runs.data && runs.data.length === 0 && <EmptyState title="No runs yet">Runs appear here when work, a schedule or the heartbeat wakes the bot.</EmptyState>}
        {runs.data && runs.data.length > 0 && (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th scope="col">Started</th>
                  <th scope="col">Woken by</th>
                  <th scope="col">What happened</th>
                  <th scope="col">Outcome</th>
                  <th scope="col" className="num">
                    Cost
                  </th>
                  <th scope="col">Session</th>
                </tr>
              </thead>
              <tbody>
                {runs.data.map((r) => (
                  <tr key={r.id}>
                    <td title={fullTime(r.startedAt)}>{relativeTime(r.startedAt)}</td>
                    <td>
                      {RUN_TRIGGER_LABEL[r.trigger]}
                      {r.triggerRef && <span className="muted small table-sub">{r.triggerRef}</span>}
                    </td>
                    <td>{r.summary || <span className="muted">—</span>}</td>
                    <td>
                      <Badge tone={RUN_OUTCOME_TONE[r.outcome]}>{RUN_OUTCOME_LABEL[r.outcome]}</Badge>
                    </td>
                    <td className="num">{money(r.costCents)}</td>
                    <td>{r.sessionId ? <Link to={`/c/${r.sessionId}`}>Open</Link> : <span className="muted">—</span>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {canManage && editOpen && <EditBotDialog open={editOpen} onClose={() => setEditOpen(false)} bot={b} onSaved={setBot} />}
    </div>
  );
}

function memoryLabel(scope: string): string {
  switch (scope) {
    case "bot":
      return "Its own memory";
    case "crew":
      return "The crew's memory";
    case "none":
      return "Nothing between runs";
    default:
      return scope || "—";
  }
}

/** Saves text as a file through a temporary link. */
function download(name: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: "application/yaml" }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function EditBotDialog({ open, onClose, bot, onSaved }: { open: boolean; onClose: () => void; bot: Bot; onSaved: (bot: Bot) => void }) {
  const toast = useToast();
  const spec = bot.spec;
  const [displayName, setDisplayName] = useState(spec?.displayName ?? "");
  const [goal, setGoal] = useState(spec?.goal ?? "");
  const [model, setModel] = useState(spec?.model ?? "");
  const [memory, setMemory] = useState(spec?.memoryScope ?? "bot");
  const [grantsText, setGrantsText] = useState(formatToolGrants(spec?.toolGrants ?? []));
  const [added, setAdded] = useState<Grant[]>([]);
  const [selected, setSelected] = useState<Set<string>>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  // The picker offers the crew's grants; without them (the crew cannot be
  // read) the tools are edited as text, as before.
  const crew = useRpc(async (signal) => (await api.crews.getCrew({ id: bot.crewId }, { signal })).grants, [bot.crewId], { enabled: !!bot.crewId });
  const autonomyMap = useRpc(async (signal) => (await api.bots.listBotTemplates({}, { signal })).toolAutonomy, []);
  const current = useMemo(() => (spec?.toolGrants ?? []).map((g) => ({ server: g.server, tools: [...g.tools] })), [spec]);
  const options = useMemo(
    () => (crew.data && autonomyMap.data ? toolOptions(crew.data, [...current, ...added], autonomyMap.data) : undefined),
    [crew.data, autonomyMap.data, current, added],
  );
  const picked = selected ?? (options ? allTools(current) : undefined);
  const autonomy = spec?.autonomy || "suggest";

  const save = async () => {
    const nextGrants = options && picked ? grantsOf(options, picked) : parseToolGrants(grantsText);
    const paths: string[] = [];
    if (displayName !== spec?.displayName) paths.push("display_name");
    if (goal !== spec?.goal) paths.push("goal");
    if (model !== spec?.model) paths.push("model");
    if (memory !== spec?.memoryScope) paths.push("memory_scope");
    if (formatToolGrants(nextGrants) !== formatToolGrants(spec?.toolGrants ?? [])) paths.push("tool_grants");
    if (paths.length === 0) {
      onClose();
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      const res = await api.bots.updateBot({
        id: bot.id,
        version: bot.version,
        spec: { displayName, goal, model, memoryScope: memory, toolGrants: nextGrants },
        updateMask: { paths },
      });
      if (res.bot) onSaved(res.bot);
      toast("Saved. The change is in the audit trail.", "success");
      onClose();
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
      title={`Edit ${bot.name}`}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} onClick={() => void save()}>
            Save
          </Button>
        </>
      }
    >
      {error && <ErrorBanner message={error} />}
      <Field label="Name people see">{(id) => <TextInput id={id} value={displayName} onChange={(e) => setDisplayName(e.target.value)} />}</Field>
      <Field label="Goal">{(id) => <TextArea id={id} rows={3} value={goal} onChange={(e) => setGoal(e.target.value)} />}</Field>
      <div className="form-row">
        <Field label="Model" hint="Empty uses the agent's default.">
          {(id, hintId) => <TextInput id={id} value={model} onChange={(e) => setModel(e.target.value)} aria-describedby={hintId} />}
        </Field>
        <Field label="Remembers">
          {(id) => (
            <Select id={id} value={memory} onChange={(e) => setMemory(e.target.value)}>
              <option value="bot">Its own memory</option>
              <option value="crew">The crew's memory</option>
              <option value="none">Nothing between runs</option>
            </Select>
          )}
        </Field>
      </div>
      {options && picked ? (
        <ToolPicker
          options={options}
          selected={picked}
          onChange={setSelected}
          autonomy={autonomy}
          onAddTool={(server, tool) => {
            setAdded((a) => [...a, { server, tools: [tool] }]);
            setSelected(new Set(picked).add(`${server}/${tool}`));
          }}
        />
      ) : (
        <Field label="Tools" hint="One MCP server per line: server: tool_a, tool_b. Merge, approve, deploy, access and delete tools are refused.">
          {(id, hintId) => (
            <TextArea id={id} rows={4} value={grantsText} onChange={(e) => setGrantsText(e.target.value)} aria-describedby={hintId} className="mono" spellCheck={false} />
          )}
        </Field>
      )}
      <p className="small muted">Which work it takes comes from the integrations and routing rules that name it, not from here.</p>
    </Dialog>
  );
}

/** Every tool of some grants, as picker keys. */
function allTools(grants: readonly Grant[]): Set<string> {
  return new Set(grants.flatMap((g) => g.tools.map((t) => `${g.server}/${t}`)));
}
