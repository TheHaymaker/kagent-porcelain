import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router";
import { FlaskConical, Inbox, Play } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { abilities } from "@/auth/roles";
import { BotStatus, type Bot } from "@/gen/workbench/v1/bots_pb";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import { WorkItemAction, type RoutingDecision, type WorkItem } from "@/gen/workbench/v1/ingest_pb";
import type { Integration } from "@/gen/workbench/v1/integrations_pb";
import { fullTime, relativeTime, type Tone } from "@/lib/format";
import { SampleItemDialog } from "@/pages/integrations/SampleItemDialog";
import { Badge } from "@/ui/Badge";
import { Button, ButtonLink } from "@/ui/Button";
import { Field, Select } from "@/ui/Field";
import { FilterPills } from "@/ui/FilterPills";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, Skeleton, States } from "@/ui/States";
import {
  decidingBot,
  handoffComment,
  INBOX_FILTERS,
  inboxCounts,
  inboxState,
  latestDecisions,
  latestHandoffs,
  matchesFilter,
  progressOf,
  reasonLine,
  stateLabel,
  triageTarget,
  WORK_ITEM_STATUS_LABEL,
  type InboxFilter,
  type InboxState,
} from "@/work/inbox";
import { capitalize, IGNORED_MESSAGE, nothingChanges, sourceLabel, UNDONE_MESSAGE, WORK_ITEM_SOURCES, WORK_ITEM_STATUSES } from "@/work/logic";
import { MergeRequestLine, SESSIONS_AT_A_TIME } from "./workItemParts";
import { useAskReason, useConfirm } from "@/ui/useConfirm";

const STATE_TONE: Record<InboxState, Tone> = { bot: "accent", person: "warning", ignored: "neutral", routing: "info" };

/**
 * The Inbox (ADR 0021, P1.15): work that arrived on its own (issues,
 * pipeline events, alerts, Teams mentions), who has each item, or why it
 * waits. The route stays /work-items until the nav rename (P2.13).
 */
export function WorkItemsPage() {
  const [search, setSearch] = useSearchParams();
  const source = search.get("source") ?? "";
  const status = search.get("status") ?? "";
  const crew = search.get("crew") ?? "";
  const bot = search.get("bot") ?? "";
  const integration = search.get("integration") ?? "";
  const show = (INBOX_FILTERS.find((f) => f.id === search.get("show"))?.id ?? "all") as InboxFilter;
  const { me } = useAuth();
  const { platform } = abilities(me);
  const set = (key: string, value: string) => {
    const next = new URLSearchParams(search);
    if (value) next.set(key, value);
    else next.delete(key);
    setSearch(next, { replace: true });
  };
  const crews = useRpc(async (signal) => (await api.crews.listCrews({}, { signal })).crews, []);
  const bots = useRpc(async (signal) => (await api.bots.listBots({ page: { pageSize: 200 } }, { signal })).bots, []);
  const integrations = useRpc(async (signal) => (await api.integrations.listIntegrations({ page: { pageSize: 200 } }, { signal })).integrations, []);
  // The list and the routing decisions that give each row its reason line: the
  // list itself carries no reason.
  const listed = useRpc(
    async (signal) => {
      const [items, decisions] = await Promise.all([
        api.workItems.listWorkItems({ source, status, crewId: crew, bot, integrationId: integration, page: { pageSize: 100 } }, { signal }),
        api.workItems.listRoutingDecisions({ crewId: crew, page: { pageSize: 200 } }, { signal }).catch(() => ({ decisions: [] as RoutingDecision[] })),
      ]);
      return { items: items.items, decisions: decisions.decisions };
    },
    [source, status, crew, bot, integration],
    { pollMs: 30000 },
  );
  const items = listed.data?.items;
  const ig = integrations.data?.find((i) => i.id === integration);
  const allBots = useMemo(() => bots.data ?? [], [bots.data]);
  // What each bot that has an item says it did: its runs, matched to items.
  const workingBots = useMemo(
    () => [...new Set((items ?? []).filter((w) => inboxState(w) === "bot").map((w) => allBots.find((b) => b.name === w.bot && b.crewId === w.crewId)?.id).filter((id): id is string => !!id))].sort(),
    [items, allBots],
  );
  const runs = useRpc(
    async (signal) => (await Promise.all(workingBots.map((botId) => api.bots.listBotRuns({ botId, page: { pageSize: 50 } }, { signal }).then((r) => r.runs, () => [])))).flat(),
    [workingBots.join(",")],
    { enabled: workingBots.length > 0 },
  );
  const [sampleOpen, setSampleOpen] = useState(false);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [busy, setBusy] = useState<string>();
  const [notice, setNotice] = useState<{ tone: "success" | "danger" | "info"; text: string }>();
  const confirm = useConfirm();
  const askReason = useAskReason();

  const crewName = (id: string) => crews.data?.find((c) => c.id === id)?.name ?? id;
  const botOf = (name: string, crewId: string) => allBots.find((b) => b.name === name && b.crewId === crewId) ?? allBots.find((b) => b.name === name);
  const label = (name: string) => (name ? allBots.find((b) => b.name === name)?.spec?.displayName || name : "a bot");
  const role = (crewId: string) => crews.data?.find((c) => c.id === crewId)?.callerRole ?? CrewRole.UNSPECIFIED;
  // Any member of the item's crew acts on one item; its maintainers in bulk;
  // platform engineers both (ADR 0021 decision 7).
  const member = (crewId: string) => platform || (!!crewId && role(crewId) !== CrewRole.UNSPECIFIED);
  const maintains = (crewId: string) => platform || (!!crewId && role(crewId) === CrewRole.MAINTAINER);

  const latest = useMemo(() => latestDecisions(listed.data?.decisions ?? []), [listed.data]);
  const handoffs = useMemo(() => latestHandoffs(listed.data?.decisions ?? []), [listed.data]);
  const counts = useMemo(() => inboxCounts(items ?? [], allBots), [items, allBots]);
  const shown = (items ?? []).filter((w) => matchesFilter(w, show));
  // The crew's name on each row only when the list spans crews.
  const manyCrews = new Set((items ?? []).map((w) => w.crewId)).size > 1;
  const selectable = (items ?? []).filter((w) => maintains(w.crewId));
  const chosen = selectable.filter((w) => selected.has(w.id));
  const target = triageTarget(chosen, allBots);
  const toggle = (id: string) =>
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });

  /** Count first, then the person's confirmation of that count (ADR 0021 decision 8). */
  const confirmThen = async <R extends { count: number }>(
    what: string,
    preview: () => Promise<R>,
    question: (count: number) => string,
    confirmLabel: string,
    apply: (count: number) => Promise<R>,
    done: (r: R) => string,
  ) => {
    setBusy(what);
    setNotice(undefined);
    try {
      const pre = await preview();
      if (pre.count === 0) {
        setNotice({ tone: "info", text: "Nothing to do: no item matches." });
        return;
      }
      if (!(await confirm(question(pre.count), { confirmLabel }))) return;
      const r = await apply(pre.count);
      setNotice({ tone: "success", text: done(r) });
      setSelected(new Set());
      listed.reload();
    } catch (err) {
      setNotice({ tone: "danger", text: friendlyError(err) });
    } finally {
      setBusy(undefined);
    }
  };
  const plural = (n: number) => `${n} ${n === 1 ? "item" : "items"}`;
  const slots = `At most ${SESSIONS_AT_A_TIME} sessions run at a time per integration; the rest wait for a free slot.`;
  const problems = (r: { problems: { message: string }[] }) => (r.problems.length ? ` ${r.problems.length} could not: ${r.problems[0]!.message}.` : "");
  const sendToTriage = () => {
    if (!target) return;
    const req = { ids: chosen.map((w) => w.id), action: WorkItemAction.START, bot: target.bot };
    return confirmThen(
      "triage",
      () => api.workItems.bulkWorkItems({ ...req, confirmCount: 0 }),
      (n) => `Send ${plural(n)} to ${target.label}? ${slots}`,
      "Send",
      (n) => api.workItems.bulkWorkItems({ ...req, confirmCount: n }),
      (r) => `${plural(r.queued)} sent to ${target.label}, ${SESSIONS_AT_A_TIME} at a time.${problems(r)}`,
    );
  };
  const bulkIgnore = async () => {
    const reason = (
      await askReason(`Ignore ${chosen.length === 1 ? "this item" : `these ${chosen.length} items`}? ${nothingChanges(chosen.map((w) => w.source))}`, {
        confirmLabel: "Next",
        reasonLabel: "Why ignore?",
        reasonHint: "Saved with each item.",
      })
    )?.trim();
    if (!reason) return;
    const req = { ids: chosen.map((w) => w.id), action: WorkItemAction.IGNORE, reason };
    return confirmThen(
      "ignore",
      () => api.workItems.bulkWorkItems({ ...req, confirmCount: 0 }),
      (n) => `Ignore ${plural(n)} in Workbench? ${nothingChanges(chosen.map((w) => w.source))}`,
      "Ignore",
      (n) => api.workItems.bulkWorkItems({ ...req, confirmCount: n }),
      (r) => `${plural(r.done)} ignored.${problems(r)}`,
    );
  };
  const startWaiting = () =>
    confirmThen(
      "waiting",
      () => api.workItems.startWaitingWorkItems({ integrationId: integration, confirmCount: 0 }),
      (n) => `Start ${ig?.defaultBot || "the default bot"} on ${n === 1 ? "the 1 waiting item" : `all ${n} waiting items`} from ${ig?.name ?? "this integration"}? ${slots}`,
      "Start",
      (n) => api.workItems.startWaitingWorkItems({ integrationId: integration, confirmCount: n }),
      (r) => `${plural(r.queued)} queued to start, ${SESSIONS_AT_A_TIME} at a time.${problems(r)}`,
    );
  /** One item, one call; the row says what happened in the notice. */
  const act = async (what: string, call: () => Promise<unknown>, message: string) => {
    setBusy(what);
    setNotice(undefined);
    try {
      await call();
      setNotice({ tone: "success", text: message });
      listed.reload();
    } catch (err) {
      setNotice({ tone: "danger", text: friendlyError(err) });
    } finally {
      setBusy(undefined);
    }
  };
  const ignoreOne = async (w: WorkItem) => {
    const reason = (
      await askReason(`Ignore “${w.title || w.externalId}”? ${nothingChanges([w.source])}`, {
        confirmLabel: "Ignore",
        reasonLabel: "Why ignore?",
        reasonHint: "Saved with the item.",
      })
    )?.trim();
    if (reason) void act(`ignore:${w.id}`, () => api.workItems.ignoreWorkItem({ id: w.id, reason }), IGNORED_MESSAGE);
  };

  // The newest handoff in view, for the preview of Triage's comment.
  const previewOf = (items ?? [])
    .map((w) => ({ w, h: handoffs.get(w.id) }))
    .filter((x): x is { w: WorkItem; h: RoutingDecision } => !!x.h)
    .sort((a, b) => Number(b.h.decidedAt?.seconds ?? 0n) - Number(a.h.decidedAt?.seconds ?? 0n))[0];

  const filtersSet = !!(source || status || crew || bot);
  // Nothing narrows the list: an empty Inbox then means nothing has arrived.
  const unfiltered = !filtersSet && !integration;
  const clearFilters = () => {
    const next = new URLSearchParams(search);
    for (const key of ["source", "status", "crew", "bot", "integration", "show"]) next.delete(key);
    setSearch(next, { replace: true });
  };
  return (
    <div className="page">
      <PageHeader
        title="Inbox"
        description={`${ig ? `Work from ${ig.name}.` : "Work that arrives from your connected tools: issues, merge requests, alerts and Teams mentions."} Each one shows who has it, or why it's waiting.`}
        actions={
          <>
            {/* The same crew's board when the Inbox is filtered to one (P5.3). */}
            <ButtonLink to={crew ? `/board?crew=${crew}` : "/board"} variant="secondary">
              Board
            </ButtonLink>
            {/* The New goal page comes in phase 2; until then a goal starts in a new chat. */}
            <ButtonLink to="/" variant="primary">
              New goal
            </ButtonLink>
          </>
        }
      />
      <SampleItemDialog
        open={sampleOpen}
        onClose={() => {
          setSampleOpen(false);
          listed.reload();
        }}
      />
      {integration && (
        <div className="banner banner-info" role="region" aria-label="Integration filter">
          <div>
            <p>
              Work from integration <Link to={`/integrations/${integration}`}>{ig?.name ?? integration}</Link>.
            </p>
            <Button variant="ghost" size="sm" onClick={() => set("integration", "")}>
              Show every integration
            </Button>
          </div>
          {ig && maintains(ig.crewId) && (
            <Button
              size="sm"
              icon={<Play size={16} />}
              busy={busy === "waiting"}
              disabled={!ig.defaultBot}
              onClick={() => void startWaiting()}
              title={ig.defaultBot ? undefined : "Choose a default bot for the integration first."}
            >
              Start all waiting items from this integration
            </Button>
          )}
        </div>
      )}
      {notice && (
        <div className={`banner banner-${notice.tone}`} role="status">
          <span>{notice.text}</span>
        </div>
      )}

      <section aria-label="Counts" className="stat-cards">
        <StatCard label="With a bot" value={counts.bot} />
        <StatCard label="Waiting for a person" value={counts.person} tone="warning" />
        <StatCard
          label="Draft MRs to review"
          value={counts.draftMrs}
          title="Open draft merge requests on the items shown, each counted once: bots open drafts only, and a person marks them ready."
        />
        <StatCard label="Ignored" value={counts.ignored} />
      </section>

      <div className="card inbox-card">
        <div className="inbox-bar">
          <FilterPills
            label="Show"
            value={show}
            onChange={(f) => set("show", f === "all" ? "" : f)}
            options={INBOX_FILTERS.map((f) => ({ ...f, count: f.id === "all" ? undefined : f.id === "bot" ? counts.bot : f.id === "person" ? counts.person : counts.ignored }))}
          />
          {selectable.length > 0 && (
            <div className="bulk-bar" role="region" aria-label="Bulk actions">
              <span className="muted small">{chosen.length} selected</span>
              <Button
                size="sm"
                busy={busy === "triage"}
                disabled={!target}
                title={chosen.length && !target ? "The chosen items' crews have no Triage bot, and not every item has an integration with a default bot." : undefined}
                onClick={() => void sendToTriage()}
              >
                Send to Triage
              </Button>
              <Button size="sm" busy={busy === "ignore"} disabled={chosen.length === 0} onClick={() => void bulkIgnore()}>
                Ignore
              </Button>
              {chosen.length > 0 && (
                <Button variant="ghost" size="sm" onClick={() => setSelected(new Set())}>
                  Clear
                </Button>
              )}
            </div>
          )}
        </div>
        <details className="inbox-more" open={filtersSet || undefined}>
          <summary className="small muted">More filters</summary>
          <div className="filters" role="search" aria-label="Filter work items">
            <Field label="Source">
              {(id) => (
                <Select id={id} value={source} onChange={(e) => set("source", e.target.value)}>
                  <option value="">Every source</option>
                  {WORK_ITEM_SOURCES.map((s) => (
                    <option key={s} value={s}>
                      {sourceLabel(s)}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
            <Field label="Status">
              {(id) => (
                <Select id={id} value={status} onChange={(e) => set("status", e.target.value)}>
                  <option value="">Any status</option>
                  {WORK_ITEM_STATUSES.map((s) => (
                    <option key={s} value={s}>
                      {WORK_ITEM_STATUS_LABEL[s] ?? capitalize(s)}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
            <Field label="Crew">
              {(id) => (
                <Select id={id} value={crew} onChange={(e) => set("crew", e.target.value)}>
                  <option value="">All crews</option>
                  {crews.data?.map((c) => (
                    <option key={c.id} value={c.id}>
                      {c.name}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
            <Field label="Bot">
              {(id) => (
                <Select id={id} value={bot} onChange={(e) => set("bot", e.target.value)}>
                  <option value="">Any bot</option>
                  {bots.data?.map((b) => (
                    <option key={b.id} value={b.name}>
                      {b.name}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
            <Button variant="ghost" icon={<FlaskConical size={16} />} onClick={() => setSampleOpen(true)} className="filters-check">
              Send a sample item
            </Button>
          </div>
        </details>
        {/* Filters change what is shown without a reload, so emptiness is of the shown rows. */}
        <States
          rpc={listed}
          loading={<Skeleton shape="rows" count={6} label="Loading work items" />}
          errorTitle="The Inbox didn't load"
          isEmpty={() => shown.length === 0}
          empty={
            items?.length ? (
              <EmptyState icon={<Inbox size={22} />} title="Nothing here">
                No item is in this state. Choose All to see the rest.
              </EmptyState>
            ) : unfiltered ? (
              <EmptyState
                icon={<Inbox size={22} />}
                title="Nothing has arrived yet"
                action={
                  <div className="empty-actions">
                    <ButtonLink to="/integrations" variant="primary">
                      Connect GitLab or Jira
                    </ButtonLink>
                    <Button variant="secondary" icon={<FlaskConical size={16} />} onClick={() => setSampleOpen(true)}>
                      Send a sample item
                    </Button>
                  </div>
                }
              >
                The Inbox collects issues, merge requests, alerts and Teams mentions from tools you connect.
              </EmptyState>
            ) : (
              <EmptyState
                icon={<Inbox size={22} />}
                title="No items match these filters"
                action={
                  <Button variant="secondary" onClick={clearFilters}>
                    Clear filters
                  </Button>
                }
              >
                Items show up here as soon as a tool you connect sends them.
              </EmptyState>
            )
          }
        >
          {() => (
            <ul className="inbox-list" aria-label="Work items">
              {shown.map((w) => (
                <InboxRow
                  key={w.id}
                  item={w}
                  reason={reasonLine(w, latest.get(w.id), handoffs.get(w.id), label)}
                  label={label}
                  selectable={maintains(w.crewId)}
                  selected={selected.has(w.id)}
                  onToggle={() => toggle(w.id)}
                  member={member(w.crewId)}
                  rowBot={rowBot(w, integrations.data ?? [], allBots)}
                  progress={progressOf(w, runs.data ?? [])?.summary}
                  botId={botOf(w.bot, w.crewId)?.id}
                  crewName={manyCrews && w.crewId ? crewName(w.crewId) : ""}
                  busy={busy}
                  onStart={(name) => void act(`start:${w.id}`, () => api.workItems.startWorkItem({ id: w.id, bot: name }), `${label(name)} started on “${w.title || w.externalId}”.`)}
                  onAssign={(name) => void act(`assign:${w.id}`, () => api.workItems.assignWorkItem({ id: w.id, bot: name }), `Assigned to ${label(name)}; start it when you are ready.`)}
                  onIgnore={() => void ignoreOne(w)}
                  onUndo={() => void act(`undo:${w.id}`, () => api.workItems.undoIgnoreWorkItem({ id: w.id }), UNDONE_MESSAGE)}
                />
              ))}
            </ul>
          )}
        </States>
      </div>

      <TriageCommentPreview
        item={previewOf?.w}
        handoff={previewOf?.h}
        label={label}
        integration={previewOf ? integrations.data?.find((i) => i.id === previewOf.w.integrationId) : undefined}
      />
    </div>
  );
}

function StatCard({ label, value, tone, title }: { label: string; value: number; tone?: "warning"; title?: string }) {
  return (
    <div className="card stat-card" title={title}>
      <span className="stat-label">{label}</span>
      <span className={`stat-value${tone && value > 0 ? ` tone-${tone}` : ""}`}>{value}</span>
    </div>
  );
}

/**
 * The bot a row's Start and Assign use: the bot it is assigned to, else its
 * integration's default bot, else the crew's Triage; each only when active in
 * the item's crew.
 */
function rowBot(w: WorkItem, integrations: readonly Integration[], bots: readonly Bot[]): string | undefined {
  const active = (name: string) => bots.some((b) => b.name === name && b.crewId === w.crewId && b.status === BotStatus.ACTIVE);
  if (w.bot && active(w.bot)) return w.bot;
  const ig = integrations.find((i) => i.id === w.integrationId);
  if (ig?.defaultBot && ig.crewId === w.crewId && active(ig.defaultBot)) return ig.defaultBot;
  return bots.find((b) => b.crewId === w.crewId && b.status === BotStatus.ACTIVE && (b.spec?.handoff || b.name === "triage"))?.name;
}

/** "#41" for an issue number, the key for a Jira issue; nothing where the title already says it. */
function itemRef(w: WorkItem): string {
  if (w.kind !== "issue") return "";
  return /^\d+$/.test(w.externalId) ? `#${w.externalId}` : w.externalId;
}

/** A run's summary without the item's own number and title in front. */
function progressText(w: WorkItem, summary: string): string {
  const ref = itemRef(w);
  if (ref && summary.startsWith(`${ref} `)) {
    const rest = summary.slice(ref.length + 1);
    const cut = w.title && rest.startsWith(w.title) ? rest.slice(w.title.length).replace(/^[:\s·-]+/, "") : rest;
    return capitalize(cut);
  }
  return summary;
}

function InboxRow({
  item: w,
  reason,
  label,
  selectable,
  selected,
  onToggle,
  member,
  rowBot,
  progress,
  botId,
  crewName,
  busy,
  onStart,
  onAssign,
  onIgnore,
  onUndo,
}: {
  item: WorkItem;
  reason: string;
  label: (bot: string) => string;
  selectable: boolean;
  selected: boolean;
  onToggle: () => void;
  member: boolean;
  rowBot?: string;
  progress?: string;
  botId?: string;
  crewName: string;
  busy?: string;
  onStart: (bot: string) => void;
  onAssign: (bot: string) => void;
  onIgnore: () => void;
  onUndo: () => void;
}) {
  const state = inboxState(w);
  const ref = itemRef(w);
  const name = w.title || w.externalId;
  return (
    <li className={`inbox-item${selected ? " is-selected" : ""}`}>
      {selectable ? <input type="checkbox" aria-label={`Select ${name}`} checked={selected} onChange={onToggle} /> : <span aria-hidden />}
      <div className="inbox-main">
        <div className="inbox-title">
          {ref && <span className="muted">{ref} </span>}
          <Link to={`/inbox/${w.id}`}>{name}</Link>
        </div>
        <p className="inbox-reason">{reason || <span title={fullTime(w.receivedAt)}>{`${sourceLabel(w.source)} ${w.kind} · arrived ${relativeTime(w.receivedAt)}`}</span>}</p>
        {w.mergeRequest && <MergeRequestLine mr={w.mergeRequest} />}
        {crewName && <p className="small muted">{crewName}</p>}
      </div>
      <div className="inbox-side">
        <Badge tone={STATE_TONE[state]}>{botId && state === "bot" ? <Link to={`/bots/${botId}`}>{stateLabel(w, label)}</Link> : stateLabel(w, label)}</Badge>
        {state === "bot" &&
          (w.startQueued ? (
            <span className="inbox-progress">Waiting for a free slot</span>
          ) : (
            <span className="inbox-progress">
              {progress ? progressText(w, progress) : "Working on it"}
              {w.sessionId && (
                <>
                  {" · "}
                  <Link to={`/c/${w.sessionId}`}>Open conversation</Link>
                </>
              )}
            </span>
          ))}
        {state === "person" && member && (
          <div className="row-actions">
            {rowBot ? (
              <>
                <Button size="sm" variant="primary" busy={busy === `start:${w.id}`} title={`Starts ${label(rowBot)}`} onClick={() => onStart(rowBot)}>
                  Start
                </Button>
                <Button size="sm" busy={busy === `assign:${w.id}`} title={`Assigns it to ${label(rowBot)} without starting`} onClick={() => onAssign(rowBot)}>
                  Assign
                </Button>
              </>
            ) : (
              <>
                {/* No obvious bot: the item's page offers every active bot of the crew, to start or assign. */}
                <ButtonLink to={`/inbox/${w.id}`} variant="primary" size="sm">
                  Choose a bot
                </ButtonLink>
              </>
            )}
            <Button size="sm" busy={busy === `ignore:${w.id}`} onClick={onIgnore}>
              Ignore
            </Button>
          </div>
        )}
        {state === "ignored" && member && (
          <Button variant="link" className="small" busy={busy === `undo:${w.id}`} onClick={onUndo}>
            Undo
          </Button>
        )}
      </div>
    </li>
  );
}

/**
 * What engineers see on the issue when Triage hands it on (ADR 0021
 * decision 15), from the newest handoff in view.
 */
function TriageCommentPreview({
  item,
  handoff,
  label,
  integration,
}: {
  item?: WorkItem;
  handoff?: RoutingDecision;
  label: (bot: string) => string;
  integration?: Integration;
}) {
  const from = handoff ? label(decidingBot(handoff)) : "Triage";
  const off = integration && !integration.handoffComments;
  return (
    <section className="card comment-preview" aria-labelledby="triage-comment">
      <h2 id="triage-comment" className="eyebrow">
        {item ? `What engineers see on ${sourceLabel(item.source)} issue ${itemRef(item) || item.externalId}` : "What engineers see on the issue"}
      </h2>
      <div className="comment-body">
        <span className="comment-avatar" aria-hidden>
          {from.slice(0, 1).toUpperCase()}
        </span>
        {handoff ? (
          <p>{handoffComment(from, label(handoff.bot), handoff.reason)}</p>
        ) : (
          <p className="muted">
            Triage hasn't handed anything on here yet. Each handoff posts one short comment on the issue: who has it, why, and that anyone on the crew can take it
            back from this Inbox.
          </p>
        )}
      </div>
      {off && <p className="small muted">Handoff comments are off for {integration.name}, so this one was not posted.</p>}
    </section>
  );
}
