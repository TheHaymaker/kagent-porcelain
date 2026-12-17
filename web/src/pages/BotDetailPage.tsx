import { useMemo, useState } from "react";
import { Link, useParams } from "react-router";
import { Archive, Download, Pause, Pencil, Play, ShieldAlert } from "lucide-react";
import { timestampMs } from "@bufbuild/protobuf/wkt";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { abilities } from "@/auth/roles";
import { ApprovalState, InboxView } from "@/gen/workbench/v1/approvals_pb";
import { BotStatus, type Bot, type BotRun, type BotSkillStatus, type GetBotResponse, type ListBotModelsResponse } from "@/gen/workbench/v1/bots_pb";
import { CrewRole, type Crew } from "@/gen/workbench/v1/crews_pb";
import { LibraryEntryKind, LibraryScope } from "@/gen/workbench/v1/library_pb";
import { LimitSubject } from "@/gen/workbench/v1/usage_pb";
import { ReadinessKind } from "@/gen/workbench/v1/readiness_pb";
import { ReadinessPanel } from "@/readiness/ReadinessPanel";
import { BotLibraryCard } from "@/library/BotLibrary";
import { AUTONOMY_TITLE, DEFAULT_CEILING, describeWorkSource, DIAL, dialChange, grantsOf, rank, templateOf, toolOptions, type Autonomy, type Grant } from "@/bots/logic";
import { ToolPicker } from "@/bots/ToolPicker";
import { MakeDefaultBot } from "@/bots/MakeDefaultBot";
import { fullTime, money, personName, relativeTime } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import { JsonView } from "@/ui/JsonView";
import { Meter } from "@/ui/Meter";
import { RadioTiles } from "@/ui/RadioTiles";
import { DetailPending, EmptyState, ErrorBanner } from "@/ui/States";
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
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { useConfirm } from "@/ui/useConfirm";
import { RelativeTime } from "@/ui/RelativeTime";
import { BOTS_NEVER, NONE } from "@/lib/words";

/** The bot detail screen (ADR 0021, P1.16): the dial, where its work comes from, what it did and what it costs. */
export function BotDetailPage() {
  const { botId = "" } = useParams();
  const { me } = useAuth();
  const toast = useToast();
  const confirm = useConfirm();
  const loaded = useRpc(async (signal) => api.bots.getBot({ id: botId }, { signal }), [botId], { pollMs: 20000 });
  const runs = useRpc(async (signal) => (await api.bots.listBotRuns({ botId, page: { pageSize: 50 } }, { signal })).runs, [botId], { pollMs: 20000 });
  const crews = useRpc(async (signal) => (await api.crews.listCrews({}, { signal })).crews, []);
  const templates = useRpc(async (signal) => api.bots.listBotTemplates({}, { signal }), []);
  const models = useRpc(async (signal) => api.bots.listBotModels({}, { signal }), []);
  const crewId = loaded.data?.bot?.crewId ?? "";
  const crewBots = useRpc(async (signal) => (await api.bots.listBots({ crewId, page: { pageSize: 200 } }, { signal })).bots, [crewId], { enabled: !!crewId });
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

  if (!loaded.data?.bot) return <DetailPending crumbs={[{ label: "Bots", to: "/bots" }, { label: "Bot" }]} what="bot" error={loaded.error} onRetry={loaded.reload} />;
  const b = loaded.data.bot;
  const sources = loaded.data.takesWorkFrom;
  const setBot = (next: Bot) => loaded.setData({ ...loaded.data, bot: next } as GetBotResponse);
  const spec = b.spec;
  const canManage = abilities(me).platform || (!!me?.person?.id && b.owner?.id === me.person.id);
  const retired = b.status === BotStatus.RETIRED;
  const crew = crews.data?.find((c) => c.id === b.crewId);
  const crewName = crew?.name ?? b.crewId;
  // Who hands it work: the crew's active Triage (only Triage hands off, decision 12).
  const handsOn = (crewBots.data ?? []).filter((x) => x.id !== b.id && x.status === BotStatus.ACTIVE && x.spec?.handoff);
  const template = templateOf(b, templates.data?.templates ?? []);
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
      <Breadcrumbs items={[{ label: "Bots", to: "/bots" }, b.crewId ? { label: crewName, to: `/crews/${b.crewId}` } : { label: "No crew" }, { label: spec?.displayName || b.name }]} />
      <header className="page-header">
        <div>
          <h1>{spec?.displayName || b.name}</h1>
          <p className="page-desc">{spec?.goal || "No job set."}</p>
          <p className="small muted">
            <code>{b.name}</code> · owned by {personName(b.owner)}
          </p>
        </div>
        <div className="page-actions">
          <Badge tone={BOT_STATUS_TONE[b.status]}>
            {BOT_STATUS_LABEL[b.status]}
            {template && ` · from the ${template.spec?.displayName || template.name} template`}
          </Badge>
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
                  onClick={() => void act("resume", () => api.bots.resumeBot({ id: b.id }), b.status === BotStatus.DRAFT ? "Turned on." : "Resumed.")}
                >
                  {b.status === BotStatus.DRAFT ? "Turn on" : "Resume"}
                </Button>
              )}
              <Button
                variant="ghost"
                icon={<Archive size={16} />}
                busy={busy === "retire"}
                onClick={async () => {
                  const yes = await confirm(`Retire ${b.name}? This is final: its schedules stop and the name becomes free for a new bot.`, {
                    confirmLabel: "Retire bot",
                    tone: "danger",
                  });
                  if (yes) void act("retire", () => api.bots.retireBot({ id: b.id }), "Retired.");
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
                    Asked <RelativeTime at={a.createdAt} /> · {a.callerMayDecide ? "you can decide it" : "waiting on an approver"} ·{" "}
                    <Link to={`/approvals/${a.id}`}>Review the request</Link>
                  </p>
                </div>
              </li>
            ))}
          </ul>
        </section>
      )}

      <div className="bot-columns">
        <div className="bot-main">
          <AutonomyCard
            bot={b}
            canChange={canManage && !retired}
            toolAutonomy={templates.data?.toolAutonomy}
            templateGrants={template?.spec?.toolGrants.map((g) => ({ server: g.server, tools: [...g.tools] }))}
            onSaved={setBot}
          />

          <section aria-labelledby="takes-title" className="card bot-card">
            <h2 id="takes-title">Takes work from</h2>
            <ul className="takes-work-from" aria-label="Takes work from">
              {sources.map((w) => (
                <li key={`${w.kind}/${w.id}`}>
                  {w.kind === "integration" ? <Link to={`/integrations/${w.id}`}>{describeWorkSource(w)}</Link> : describeWorkSource(w)}
                </li>
              ))}
              {handsOn.map((t) => (
                <li key={t.id}>
                  Handoffs from <Link to={`/bots/${t.id}`}>{t.spec?.displayName || t.name}</Link>
                </li>
              ))}
              <li>Anyone on the crew pressing Start with bot on an item in the Inbox</li>
            </ul>
            {sources.length === 0 && handsOn.length === 0 && (
              <>
                <p className="small muted">Nothing sends this bot work yet.</p>
                {b.status === BotStatus.ACTIVE ? (
                  <MakeDefaultBot bot={b} onDone={loaded.reload} />
                ) : (
                  !retired && <p className="small muted">Turn it on first. Only a bot that's on can be an integration's default bot.</p>
                )}
              </>
            )}
            <p className="small muted">
              {spec?.handoff
                ? "It hands each item to one bot of the crew, once, with a one-line reason. If no bot fits, the item waits for a person with the reason."
                : "It can't hand work on. If it's stuck, the item waits for a person with the reason."}
            </p>
            {(spec?.schedules.length || spec?.heartbeat) && (
              <div className="stack">
                {spec.schedules.map((s) => (
                  <p key={s.name} className="small">
                    Schedule <strong>{s.name}</strong>: {describeCron(s.cron)}
                    {s.timeZone && ` (${s.timeZone})`} · {s.prompt}
                  </p>
                ))}
                {spec.heartbeat && (
                  <div className="small">
                    <p>
                      Checks <code>{spec.heartbeat.watcher}</code> {everyLabel(Number(spec.heartbeat.interval?.seconds ?? 0n))}, and only starts work when something
                      changed. Last checked {b.lastHeartbeatAt ? relativeTime(b.lastHeartbeatAt) : "never"}.
                    </p>
                    {spec.heartbeat.config && Object.keys(spec.heartbeat.config).length > 0 && (
                      <details>
                        <summary className="small">Watcher settings</summary>
                        <JsonView value={spec.heartbeat.config} />
                      </details>
                    )}
                  </div>
                )}
              </div>
            )}
          </section>

          <section aria-labelledby="recent-title" className="card bot-card">
            <h2 id="recent-title">Recent work</h2>
            {runs.error && <ErrorBanner message={runs.error} onRetry={runs.reload} />}
            {runs.data && runs.data.length === 0 && <p className="muted small">No runs yet. They appear here when work, a schedule or a check wakes it.</p>}
            {runs.data && runs.data.length > 0 && (
              <ul className="recent-work" aria-label="Recent work">
                {runs.data.slice(0, 5).map((r) => (
                  <li key={r.id}>
                    <span>
                      {r.summary || RUN_TRIGGER_LABEL[r.trigger]}
                      <span className="muted small">
                        {" · "}
                        <span title={fullTime(r.startedAt)}><RelativeTime at={r.startedAt} /></span>
                        {r.sessionId && (
                          <>
                            {" · "}
                            <Link to={`/c/${r.sessionId}`}>Open conversation</Link>
                          </>
                        )}
                      </span>
                    </span>
                    <Badge tone={RUN_OUTCOME_TONE[r.outcome]}>{RUN_OUTCOME_LABEL[r.outcome]}</Badge>
                  </li>
                ))}
              </ul>
            )}
          </section>
        </div>

        <aside className="bot-side" aria-label="About this bot">
          <SpendCard
            bot={b}
            runs={runs.data}
            crew={crew}
            model={spec?.model || agentDefaultLabel(models.data?.defaultModel)}
            canSetCap={abilities(me).platform || crew?.callerRole === CrewRole.MAINTAINER}
          />
          <BotLibraryCard bot={b} canManage={abilities(me).platform || crew?.callerRole === CrewRole.MAINTAINER} onBot={setBot} />
          <SkillsCard bot={b} statuses={loaded.data?.skills ?? []} canChange={canManage && !retired} onChanged={loaded.reload} />
          <section aria-labelledby="tools-title" className="card bot-card">
            <h2 id="tools-title">Tools granted</h2>
            {spec?.toolGrants.length ? (
              <ul className="tool-lines">
                {spec.toolGrants.map((g) => (
                  <li key={g.server}>
                    <strong>{g.server}</strong>: {g.tools.map((t, i) => (
                      <span key={t}>
                        {i > 0 && ", "}
                        <code>{t}</code>
                      </span>
                    ))}
                  </li>
                ))}
              </ul>
            ) : (
              <p className="small">No tools granted.</p>
            )}
            <p className="small muted">{BOTS_NEVER}</p>
          </section>
        </aside>
      </div>

      <div className="detail-grid">
        <section aria-labelledby="goal-title" className="section">
          <h2 id="goal-title">How it runs</h2>
          <dl className="kv">
            <div>
              <dt>Runs on</dt>
              <dd>
                <code>{spec?.agent || NONE}</code>
                <span className="field-hint">The agent program that does the thinking. Bots made from the same template share one.</span>
              </dd>
            </div>
            <div>
              <dt>Model</dt>
              <dd>{spec?.model || agentDefaultLabel(models.data?.defaultModel)}</dd>
            </div>
            <div>
              <dt>Remembers</dt>
              <dd>{memoryLabel(spec?.memoryScope ?? "")}</dd>
            </div>
            <div>
              <dt>Version</dt>
              <dd>
                {b.version}
                {b.lastChangeAt && <span className="muted small"> · changed <RelativeTime at={b.lastChangeAt} /></span>}
              </dd>
            </div>
          </dl>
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
        </section>
      </div>

      <section aria-labelledby="runs-title" className="section">
        <div className="section-head">
          <h2 id="runs-title">Run history</h2>
          {runs.data && runs.data.length > 0 && <span className="muted small">{money(totalCents)} across these runs</span>}
        </div>
        {runs.data && runs.data.length === 0 && <EmptyState title="No runs yet">Runs appear here when work, a schedule or a check wakes the bot.</EmptyState>}
        {runs.data && runs.data.length > 0 && (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th scope="col">Started</th>
                  <th scope="col">Woken by</th>
                  <th scope="col">What happened</th>
                  <th scope="col">Result</th>
                  <th scope="col" className="num">
                    Cost
                  </th>
                  <th scope="col">Conversation</th>
                </tr>
              </thead>
              <tbody>
                {runs.data.map((r) => (
                  <tr key={r.id}>
                    <td title={fullTime(r.startedAt)}><RelativeTime at={r.startedAt} /></td>
                    <td>
                      {RUN_TRIGGER_LABEL[r.trigger]}
                      {r.triggerRef && <span className="muted small table-sub">{r.triggerRef}</span>}
                    </td>
                    <td>{r.summary || <span className="muted">{NONE}</span>}</td>
                    <td>
                      <Badge tone={RUN_OUTCOME_TONE[r.outcome]}>{RUN_OUTCOME_LABEL[r.outcome]}</Badge>
                    </td>
                    <td className="num">{money(r.costCents)}</td>
                    <td>{r.sessionId ? <Link to={`/c/${r.sessionId}`}>Open</Link> : <span className="muted">{NONE}</span>}</td>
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

const LEVEL_TITLE = AUTONOMY_TITLE;

/**
 * "How far it goes on its own": the dial as three tiles, within the crew's
 * ceiling. Moving it also changes the tools, as the Tools picker does, and
 * says what will be added or removed before anything is saved.
 */
function AutonomyCard({
  bot,
  canChange,
  toolAutonomy,
  templateGrants,
  onSaved,
}: {
  bot: Bot;
  canChange: boolean;
  toolAutonomy?: Record<string, string>;
  templateGrants?: Grant[];
  onSaved: (bot: Bot) => void;
}) {
  const toast = useToast();
  const crew = useRpc(
    async (signal) => {
      const [ceiling, detail] = await Promise.all([
        api.crews.getCrewPolicyCeiling({ crewId: bot.crewId }, { signal }).then((r) => r.ceiling?.maxAutonomy ?? "", () => ""),
        api.crews.getCrew({ id: bot.crewId }, { signal }).then((r) => r.grants, () => undefined),
      ]);
      return { ceiling, grants: detail };
    },
    [bot.crewId],
    { enabled: !!bot.crewId },
  );
  const current = (rank(bot.spec?.autonomy ?? "") < 0 ? "suggest" : bot.spec?.autonomy || "suggest") as Autonomy;
  const [picked, setPicked] = useState<Autonomy>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const ceiling = (crew.data?.ceiling || DEFAULT_CEILING) as Autonomy;
  const level = picked ?? current;
  const grants = useMemo(() => (bot.spec?.toolGrants ?? []).map((g) => ({ server: g.server, tools: [...g.tools] })), [bot.spec]);
  const change = useMemo(
    () => (picked && picked !== current && toolAutonomy ? dialChange(grants, current, picked, toolAutonomy, crew.data?.grants, templateGrants) : undefined),
    [picked, current, toolAutonomy, grants, crew.data, templateGrants],
  );

  const save = async () => {
    if (!change) return;
    setBusy(true);
    setError(undefined);
    const toolsChange = change.added.length > 0 || change.removed.length > 0;
    try {
      const res = await api.bots.updateBot({
        id: bot.id,
        version: bot.version,
        spec: { autonomy: change.level, toolGrants: change.grants },
        updateMask: { paths: toolsChange ? ["autonomy", "tool_grants"] : ["autonomy"] },
      });
      if (res.bot) onSaved(res.bot);
      setPicked(undefined);
      toast(`Now ${LEVEL_TITLE[change.level]}. You can see the change in Activity.`, "success");
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section aria-labelledby="dial-title" className="card bot-card">
      <div className="bot-card-head">
        <h2 id="dial-title">How far it goes on its own</h2>
        <span className="muted small">
          This crew allows up to {LEVEL_TITLE[ceiling]}. A maintainer can change it on the <Link to={`/crews/${bot.crewId}#bot-limits-title`}>crew page</Link>.
        </span>
      </div>
      <RadioTiles
        label="Autonomy"
        value={level}
        onChange={(l) => {
          setError(undefined);
          setPicked(l === current ? undefined : l);
        }}
        readOnly={!canChange}
        tiles={DIAL.map((d) => ({
          id: d.id,
          title: d.title,
          description: d.description,
          disabledReason: rank(d.id) > rank(ceiling) ? "Above the most this crew lets a bot do. A crew maintainer can raise it." : undefined,
        }))}
      />
      {change && (
        <div className="dial-diff" role="region" aria-label="What changes">
          <p>
            <strong>
              From {LEVEL_TITLE[current]} to {LEVEL_TITLE[change.level]}.
            </strong>{" "}
            {change.added.length === 0 && change.removed.length === 0 && "Its tools stay as they are."}
          </p>
          {change.added.length > 0 && (
            <div>
              <p className="small">Adds these tools:</p>
              <ul aria-label="Tools added">
                {change.added.map((k) => (
                  <li key={k} className="tag-chip">
                    + {k}
                  </li>
                ))}
              </ul>
            </div>
          )}
          {change.removed.length > 0 && (
            <div>
              <p className="small">Removes these tools, which need a higher level:</p>
              <ul aria-label="Tools removed">
                {change.removed.map((k) => (
                  <li key={k} className="tag-chip">
                    − {k}
                  </li>
                ))}
              </ul>
            </div>
          )}
          {error && <ErrorBanner message={error} />}
          <div className="row-actions">
            <Button variant="primary" size="sm" busy={busy} onClick={() => void save()}>
              Save
            </Button>
            <Button variant="ghost" size="sm" onClick={() => setPicked(undefined)}>
              Cancel
            </Button>
          </div>
        </div>
      )}
      <p className="muted small">{BOTS_NEVER}</p>
      {!canChange && <p className="muted small">Only the bot's owner or a platform engineer can move it.</p>}
    </section>
  );
}

/** The first day of this month, local time. */
function monthStart(now = new Date()): number {
  return new Date(now.getFullYear(), now.getMonth(), 1).getTime();
}

/** Dollars typed into the cap field, as cents; undefined when not a sum of money. */
export function parseCapCents(text: string): bigint | undefined {
  const t = text.trim().replace(/^\$/, "");
  if (t === "") return 0n;
  if (!/^\d+(\.\d{1,2})?$/.test(t)) return undefined;
  const [whole, frac = ""] = t.split(".");
  return BigInt(whole!) * 100n + BigInt(frac.padEnd(2, "0"));
}

/**
 * Spend this month, against the bot's own cap (P0.13) and its crew's budget.
 * At its cap the bot starts nothing more and its items wait saying "bot cap
 * reached"; the crew's maintainers set the cap. Without a cap, the bot's own
 * number is the cost of its runs this month. The model it runs on sits
 * beside the spend (P1.21): the model is most of what a run costs.
 */
function SpendCard({ bot, runs, crew, model, canSetCap }: { bot: Bot; runs?: BotRun[]; crew?: Crew; model: string; canSetCap: boolean }) {
  const toast = useToast();
  const limits = useRpc(async (signal) => (await api.usage.listLimits({}, { signal })).limits, [bot.id], { pollMs: 60000 });
  const cap = limits.data?.find((l) => l.subject === LimitSubject.BOT && l.subjectId === bot.id);
  const [open, setOpen] = useState(false);
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const from = monthStart();
  const fromRuns = (runs ?? []).filter((r) => r.startedAt && timestampMs(r.startedAt) >= from).reduce((s, r) => s + r.costCents, 0n);
  const budget = crew?.monthlyBudgetCents ?? 0n;
  const spent = crew?.spentCentsMtd ?? 0n;
  const atCap = !!cap && cap.spentCentsMtd >= cap.monthlyCents;
  const cents = parseCapCents(text);
  const save = async () => {
    if (cents === undefined) return;
    setBusy(true);
    try {
      await api.usage.setLimit({ limit: { subject: LimitSubject.BOT, subjectId: bot.id, monthlyCents: cents } });
      toast(cents === 0n ? `Removed ${bot.name}'s cap` : `${bot.name}'s cap is now ${money(cents)} a month`, "success");
      setOpen(false);
      limits.reload();
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(false);
    }
  };
  const openEditor = () => {
    setText(cap ? (Number(cap.monthlyCents) / 100).toFixed(2) : "");
    setOpen(true);
  };
  return (
    <section aria-labelledby="spend-title" className="card bot-card">
      <h2 id="spend-title">Spend this month</h2>
      <p className="small muted">Runs on {model}</p>
      {cap ? (
        <>
          <p className="spend">
            {money(cap.spentCentsMtd)} <span className="muted">of its {money(cap.monthlyCents)} cap</span>
          </p>
          <Meter value={Number(cap.spentCentsMtd)} max={Number(cap.monthlyCents)} label={`${bot.name} cap used`} />
          {atCap && (
            <p className="small" role="status">
              <Badge tone="warning">Bot cap reached</Badge> It starts nothing more this month; its items wait until the cap is raised.
            </p>
          )}
        </>
      ) : (
        <p className="spend">
          {runs ? money(fromRuns) : "…"} <span className="muted">from its runs · no cap of its own</span>
        </p>
      )}
      {canSetCap && (
        <Button variant="ghost" onClick={openEditor}>
          {cap ? "Change cap" : "Set a cap"}
        </Button>
      )}
      {crew &&
        (budget > 0n ? (
          <>
            <Meter value={Number(spent)} max={Number(budget)} label={`${crew.name} crew budget used`} />
            <p className="small">
              {crew.name} budget, shared by all its bots and members: {money(spent)} of {money(budget)}
            </p>
          </>
        ) : (
          <p className="small">{crew.name} has no monthly budget set.</p>
        ))}
      <p className="muted small">Counted at the model gateway. At the limit it stops and the item says so.</p>
      {open && (
        <Dialog
          open
          onClose={() => setOpen(false)}
          title={`Monthly cap for ${bot.name}`}
          footer={
            <>
              <Button variant="ghost" onClick={() => setOpen(false)}>
                Cancel
              </Button>
              <Button variant="primary" busy={busy} disabled={cents === undefined} onClick={() => void save()}>
                Save
              </Button>
            </>
          }
        >
          <Field label="Cap in dollars a month" hint="At its cap the bot starts nothing more. Leave empty, or 0, for no cap.">
            {(id, hintId) => (
              <TextInput id={id} aria-describedby={hintId} inputMode="decimal" value={text} data-autofocus onChange={(e) => setText(e.target.value)} />
            )}
          </Field>
          {cents === undefined && (
            <p className="field-hint" role="alert">
              Type an amount such as 5 or 2.50.
            </p>
          )}
        </Dialog>
      )}
    </section>
  );
}

/** The Library skills it is pinned to (ADR 0010), and the lessons it works under. */
function SkillsCard({ bot, statuses, canChange, onChanged }: { bot: Bot; statuses: BotSkillStatus[]; canChange: boolean; onChanged: () => void }) {
  const toast = useToast();
  const lessons = bot.spec?.lessons ?? [];
  const pins = bot.spec?.skills ?? [];
  const loaded = useRpc(
    async (signal) =>
      Promise.all(lessons.map((id) => api.lessons.getLesson({ id }, { signal }).then((r) => ({ id, text: r.lesson?.text ?? id }), () => ({ id, text: id })))),
    [lessons.join(",")],
    { enabled: lessons.length > 0 },
  );
  const shown = loaded.data ?? lessons.map((id) => ({ id, text: id }));
  const [adding, setAdding] = useState(false);
  const [picked, setPicked] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const offered = useRpc(
    async (signal) => (await api.library.listLibraryEntries({ kind: LibraryEntryKind.SKILL, publishedOnly: true, query: "" }, { signal })).entries,
    [bot.crewId],
    { enabled: adding },
  );
  // Skills this crew may use: the organisation's, and its own.
  const choices = (offered.data ?? []).filter(
    (e) => !!e.latestPublished && !pins.some((p) => p.entry === e.id) && (e.scope === LibraryScope.ORGANISATION || (e.scope === LibraryScope.CREW && e.scopeId === bot.crewId)),
  );

  const save = async (next: { entry: string; version: string; digest: string }[], done: string) => {
    setBusy(true);
    setError(undefined);
    try {
      await api.bots.updateBot({ id: bot.id, version: bot.version, spec: { skills: next }, updateMask: { paths: ["skills"] } });
      setAdding(false);
      setPicked("");
      onChanged();
      toast(`${done} The change is in the audit trail.`, "success");
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  // Pins that stay keep their digest, so a changed version is refused.
  const kept = (except: string) => pins.filter((p) => p.entry !== except).map((p) => ({ entry: p.entry, version: p.version, digest: p.digest }));
  const moveTo = (entry: string, version: string, name: string) =>
    save(
      pins.map((p) => (p.entry === entry ? { entry, version, digest: "" } : { entry: p.entry, version: p.version, digest: p.digest })),
      `Moved ${name} to ${version}.`,
    );
  const remove = (entry: string, name: string) => save(kept(entry), `Took ${name} off.`);
  const add = () => {
    const e = choices.find((c) => c.id === picked);
    if (!e?.latestPublished) return;
    void save([...kept(e.id), { entry: e.id, version: e.latestPublished.semver, digest: "" }], `Added ${e.name} ${e.latestPublished.semver}.`);
  };

  return (
    <section aria-labelledby="skills-title" className="card bot-card">
      <h2 id="skills-title">Skills it uses</h2>
      {pins.length > 0 ? (
        <ul className="stack" aria-label="Library skills">
          {pins.map((p) => {
            const st = statuses.find((s) => s.entry === p.entry);
            const name = p.name || st?.name || p.entry;
            return (
              <li key={p.entry} className="small">
                <Link to={`/library/${p.entry}`}>
                  <strong>{name}</strong>
                </Link>{" "}
                <Badge tone="neutral">{p.version}</Badge>
                {st?.problem && (
                  <p className="field-hint" role="alert">
                    It no longer loads: {st.problem}. Its agent keeps the version it has until this is fixed.
                  </p>
                )}
                {st?.newerVersion && (
                  <p className="muted">
                    Version {st.newerVersion} is published.{" "}
                    {canChange && (
                      <Button size="sm" variant="ghost" disabled={busy} onClick={() => void moveTo(p.entry, st.newerVersion, name)}>
                        Move to {st.newerVersion}
                      </Button>
                    )}
                  </p>
                )}
                {canChange && (
                  <Button size="sm" variant="ghost" disabled={busy} onClick={() => void remove(p.entry, name)} aria-label={`Take ${name} off`}>
                    Take off
                  </Button>
                )}
              </li>
            );
          })}
        </ul>
      ) : (
        <p className="small">
          No Library skills pinned. Skills that come with its agent are in the <Link to="/library">Library</Link>.
        </p>
      )}
      {canChange && !adding && pins.length < 8 && (
        <Button size="sm" disabled={busy} onClick={() => setAdding(true)}>
          Add a skill
        </Button>
      )}
      {adding && (
        <div className="stack">
          {offered.error && <ErrorBanner message={offered.error} onRetry={offered.reload} />}
          <Field label="Published skill" hint="It is pinned at its newest published version; newer versions wait until someone moves it.">
            {(id, hintId) => (
              <Select id={id} value={picked} onChange={(e) => setPicked(e.target.value)} aria-describedby={hintId} disabled={!offered.data}>
                <option value="">{offered.data ? (choices.length ? "Choose a skill" : "No other published skills") : "Loading…"}</option>
                {choices.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name} {c.latestPublished?.semver}
                  </option>
                ))}
              </Select>
            )}
          </Field>
          <div className="row">
            <Button size="sm" variant="primary" disabled={!picked || busy} onClick={add}>
              Pin it
            </Button>
            <Button size="sm" variant="ghost" disabled={busy} onClick={() => setAdding(false)}>
              Cancel
            </Button>
          </div>
        </div>
      )}
      {error && (
        <p className="field-hint" role="alert">
          {error}
        </p>
      )}
      <p className="muted small">A skill is guidance in its prompt: it gives no tool and changes none of its rules.</p>
      <h3 className="small">Lessons it follows</h3>
      {shown.length > 0 ? (
        <ul className="chips" aria-label="Lessons it follows">
          {shown.map((l) => (
            <li key={l.id}>
              <Link className="tag-chip" to="/lessons" title={l.text}>
                {l.text.length > 42 ? `${l.text.slice(0, 40).trimEnd()}…` : l.text}
              </Link>
            </li>
          ))}
        </ul>
      ) : (
        <p className="small">No lessons yet.</p>
      )}
      <p className="muted small">Lessons come from review comments on the crew's merge requests.</p>
    </section>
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
      return scope || NONE;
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
  const models = useRpc(async (signal) => api.bots.listBotModels({ crewId: bot.crewId }, { signal }), [bot.crewId]);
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
      toast("Saved. You can see the change in Activity.", "success");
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
      <Field label="Job" hint="The one job this bot does, in a sentence or two.">{(id) => <TextArea id={id} rows={3} value={goal} onChange={(e) => setGoal(e.target.value)} />}</Field>
      <div className="form-row">
        <ModelField value={model} onChange={setModel} models={models.data} error={models.error} loading={models.loading} />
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
        <Field label="Tools" hint={`One connector per line: connector: tool_a, tool_b. ${BOTS_NEVER}`}>
          {(id, hintId) => (
            <TextArea id={id} rows={4} value={grantsText} onChange={(e) => setGrantsText(e.target.value)} aria-describedby={hintId} className="mono" spellCheck={false} />
          )}
        </Field>
      )}
      <p className="small muted">Which work it takes comes from the integrations and routing rules that name it, not from here.</p>
    </Dialog>
  );
}

/** What an empty model means: the agent's default, named when the server says which it is. */
function agentDefaultLabel(defaultModel?: string): string {
  return defaultModel ? `Agent default (${defaultModel})` : "Agent default";
}

/**
 * A bot's model: one the model gateway serves, or empty for the agent's
 * default. A model the gateway does not list stays selected so saving
 * keeps it. Without the gateway's list the model is typed, as before.
 */
export function ModelField({
  value,
  onChange,
  models,
  error,
  loading,
}: {
  value: string;
  onChange: (model: string) => void;
  models?: ListBotModelsResponse;
  error?: string;
  loading?: boolean;
}) {
  const names = models?.models.map((m) => m.name) ?? [];
  const unavailable = error ? "The gateway's models could not be loaded." : models?.unavailableReason ? `Models can't be listed: ${models.unavailableReason}.` : undefined;
  if (unavailable || (!loading && names.length === 0)) {
    return (
      <Field label="Model" hint={<>Empty uses the agent's default. <span className="muted">{unavailable ?? "Models can't be listed."}</span></>}>
        {(id, hintId) => <TextInput id={id} value={value} onChange={(e) => onChange(e.target.value)} aria-describedby={hintId} />}
      </Field>
    );
  }
  return (
    <Field label="Model" hint="Models the model gateway serves and the bot's crew allows.">
      {(id, hintId) => (
        <Select id={id} value={value} onChange={(e) => onChange(e.target.value)} aria-describedby={hintId} disabled={loading && names.length === 0}>
          <option value="">{agentDefaultLabel(models?.defaultModel)}</option>
          {value && !names.includes(value) && <option value={value}>{loading ? value : `${value} (not served by the gateway)`}</option>}
          {names.map((n) => (
            <option key={n} value={n}>
              {n}
            </option>
          ))}
        </Select>
      )}
    </Field>
  );
}

/** Every tool of some grants, as picker keys. */
function allTools(grants: readonly Grant[]): Set<string> {
  return new Set(grants.flatMap((g) => g.tools.map((t) => `${g.server}/${t}`)));
}
