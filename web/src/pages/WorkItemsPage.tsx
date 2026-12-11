import { useState } from "react";
import { Link, useSearchParams } from "react-router";
import { Ban, FlaskConical, Inbox, Play, X } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { abilities } from "@/auth/roles";
import { BotStatus } from "@/gen/workbench/v1/bots_pb";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import { WorkItemAction } from "@/gen/workbench/v1/ingest_pb";
import { fullTime, relativeTime } from "@/lib/format";
import { SampleItemDialog } from "@/pages/integrations/SampleItemDialog";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { Field, Select } from "@/ui/Field";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, ErrorBanner, Skeleton } from "@/ui/States";
import { capitalize, sourceLabel, WORK_ITEM_SOURCES, WORK_ITEM_STATUSES, workItemStatusTone } from "@/work/logic";
import { SESSIONS_AT_A_TIME } from "./workItemParts";

/** Work that arrived on its own (tickets, CI events, alerts, Teams mentions) and where it went. */
export function WorkItemsPage() {
  const [search, setSearch] = useSearchParams();
  const source = search.get("source") ?? "";
  const status = search.get("status") ?? "";
  const crew = search.get("crew") ?? "";
  const bot = search.get("bot") ?? "";
  const integration = search.get("integration") ?? "";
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
  const items = useRpc(
    async (signal) =>
      (await api.workItems.listWorkItems({ source, status, crewId: crew, bot, integrationId: integration, page: { pageSize: 100 } }, { signal })).items,
    [source, status, crew, bot, integration],
    { pollMs: 30000 },
  );
  const ig = useRpc(async (signal) => (await api.integrations.getIntegration({ id: integration }, { signal })).integration, [integration], {
    enabled: !!integration,
  });
  const [sampleOpen, setSampleOpen] = useState(false);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [bulkBot, setBulkBot] = useState("");
  const [busy, setBusy] = useState<string>();
  const [notice, setNotice] = useState<{ tone: "success" | "danger" | "info"; text: string }>();
  const crewName = (id: string) => crews.data?.find((c) => c.id === id)?.name ?? id;
  const botId = (name: string) => bots.data?.find((b) => b.name === name)?.id;
  // Bulk actions are for the crew's maintainers and platform engineers (ADR 0021 decision 7).
  const maintains = (crewId: string) => platform || (!!crewId && crews.data?.find((c) => c.id === crewId)?.callerRole === CrewRole.MAINTAINER);
  const selectable = (items.data ?? []).filter((w) => maintains(w.crewId));
  const chosen = selectable.filter((w) => selected.has(w.id));
  const chosenCrews = new Set(chosen.map((w) => w.crewId));
  const bulkBots = (bots.data ?? []).filter((b) => b.status === BotStatus.ACTIVE && chosenCrews.has(b.crewId));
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
      if (!window.confirm(question(pre.count))) return;
      const r = await apply(pre.count);
      setNotice({ tone: "success", text: done(r) });
      setSelected(new Set());
      items.reload();
    } catch (err) {
      setNotice({ tone: "danger", text: friendlyError(err) });
    } finally {
      setBusy(undefined);
    }
  };
  const plural = (n: number) => `${n} ${n === 1 ? "item" : "items"}`;
  const slots = `At most ${SESSIONS_AT_A_TIME} sessions run at a time per integration; the rest wait for a free slot.`;
  const problems = (r: { problems: { message: string }[] }) => (r.problems.length ? ` ${r.problems.length} could not: ${r.problems[0]!.message}.` : "");
  const bulkStart = () => {
    const req = { ids: chosen.map((w) => w.id), action: WorkItemAction.START, bot: bulkBot };
    return confirmThen(
      "start",
      () => api.workItems.bulkWorkItems({ ...req, confirmCount: 0 }),
      (n) => `Start ${bulkBot || "each item's default bot"} on ${plural(n)}? ${slots}`,
      (n) => api.workItems.bulkWorkItems({ ...req, confirmCount: n }),
      (r) => `${plural(r.queued)} queued to start.${problems(r)}`,
    );
  };
  const bulkIgnore = () => {
    const reason = window.prompt(`Why ignore ${chosen.length === 1 ? "this item" : `these ${chosen.length} items`}? Kept with each item.`)?.trim();
    if (!reason) return;
    const req = { ids: chosen.map((w) => w.id), action: WorkItemAction.IGNORE, reason };
    return confirmThen(
      "ignore",
      () => api.workItems.bulkWorkItems({ ...req, confirmCount: 0 }),
      (n) => `Ignore ${plural(n)} in Workbench? The issues stay open at their source.`,
      (n) => api.workItems.bulkWorkItems({ ...req, confirmCount: n }),
      (r) => `${plural(r.done)} ignored.${problems(r)}`,
    );
  };
  const startWaiting = () =>
    confirmThen(
      "waiting",
      () => api.workItems.startWaitingWorkItems({ integrationId: integration, confirmCount: 0 }),
      (n) => `Start ${ig.data?.defaultBot || "the default bot"} on ${n === 1 ? "the 1 waiting item" : `all ${n} waiting items`} from ${ig.data?.name ?? "this integration"}? ${slots}`,
      (n) => api.workItems.startWaitingWorkItems({ integrationId: integration, confirmCount: n }),
      (r) => `${plural(r.queued)} queued to start, ${SESSIONS_AT_A_TIME} at a time.${problems(r)}`,
    );

  return (
    <div className="page">
      <PageHeader
        title="Work items"
        description="Tickets, pipeline events, alerts and Teams mentions as they arrived, how the routing rules sent each one, and the session it started."
        actions={
          <Button icon={<FlaskConical size={16} />} onClick={() => setSampleOpen(true)}>
            Send a sample item
          </Button>
        }
      />
      <SampleItemDialog
        open={sampleOpen}
        onClose={() => {
          setSampleOpen(false);
          items.reload();
        }}
      />
      {integration && (
        <div className="banner banner-info" role="region" aria-label="Integration filter">
          <div>
            <p>
              Work from integration <Link to={`/integrations/${integration}`}>{ig.data?.name ?? integration}</Link>.
            </p>
            <Button variant="ghost" size="sm" onClick={() => set("integration", "")}>
              Show every integration
            </Button>
          </div>
          {ig.data && maintains(ig.data.crewId) && (
            <Button size="sm" icon={<Play size={16} />} busy={busy === "waiting"} disabled={!ig.data.defaultBot} onClick={() => void startWaiting()}
              title={ig.data.defaultBot ? undefined : "Choose a default bot for the integration first."}>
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
      {chosen.length > 0 && (
        <div className="filters" role="region" aria-label="Bulk actions">
          <strong>{chosen.length} selected</strong>
          <Field label="Bot">
            {(id) => (
              <Select id={id} value={bulkBot} onChange={(e) => setBulkBot(e.target.value)}>
                <option value="">Each item's default bot</option>
                {bulkBots.map((b) => (
                  <option key={b.id} value={b.name}>
                    {b.name}
                  </option>
                ))}
              </Select>
            )}
          </Field>
          <Button variant="primary" size="sm" icon={<Play size={16} />} busy={busy === "start"} onClick={() => void bulkStart()}>
            Start selected
          </Button>
          <Button size="sm" icon={<Ban size={16} />} busy={busy === "ignore"} onClick={() => void bulkIgnore()}>
            Ignore selected
          </Button>
          <Button variant="ghost" size="sm" icon={<X size={16} />} onClick={() => setSelected(new Set())}>
            Clear
          </Button>
        </div>
      )}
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
                  {capitalize(s)}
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
      </div>
      {items.error && <ErrorBanner message={items.error} onRetry={items.reload} />}
      {items.loading && !items.data && <Skeleton lines={6} />}
      {items.data && items.data.length === 0 && (
        <EmptyState icon={<Inbox size={22} />} title="No work items match">
          Try another filter. Items show up here as soon as a source sends them. To try the path without a real source, use <strong>Send a sample item</strong>,
          or <strong>Send a sample event</strong> on an integration's page.
        </EmptyState>
      )}
      {items.data && items.data.length > 0 && (
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                {selectable.length > 0 && (
                  <th scope="col">
                    <span className="sr-only">Select</span>
                  </th>
                )}
                <th scope="col">Arrived</th>
                <th scope="col">What</th>
                <th scope="col">Status</th>
                <th scope="col">Crew</th>
                <th scope="col">Bot</th>
                <th scope="col">Session</th>
              </tr>
            </thead>
            <tbody>
              {items.data.map((w) => {
                const id = botId(w.bot);
                return (
                  <tr key={w.id}>
                    {selectable.length > 0 && (
                      <td>
                        {maintains(w.crewId) && (
                          <input type="checkbox" aria-label={`Select ${w.title || w.externalId}`} checked={selected.has(w.id)} onChange={() => toggle(w.id)} />
                        )}
                      </td>
                    )}
                    <td title={fullTime(w.receivedAt)}>{relativeTime(w.receivedAt)}</td>
                    <td>
                      <Link to={`/work-items/${w.id}`} className="table-title">
                        {w.title || w.externalId}
                      </Link>
                      <span className="muted small table-sub">
                        {sourceLabel(w.source)} {w.kind}
                        {w.state && ` · ${w.state}`}
                        {w.project && ` · ${w.project}`}
                      </span>
                    </td>
                    <td>
                      <Badge tone={workItemStatusTone(w.status)}>{w.startQueued ? "Waiting for a slot" : capitalize(w.status)}</Badge>
                    </td>
                    <td>{w.crewId ? crewName(w.crewId) : <span className="muted">—</span>}</td>
                    <td>{w.bot ? id ? <Link to={`/bots/${id}`}>{w.bot}</Link> : w.bot : <span className="muted">—</span>}</td>
                    <td>{w.sessionId ? <Link to={`/c/${w.sessionId}`}>Open</Link> : <span className="muted">—</span>}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
