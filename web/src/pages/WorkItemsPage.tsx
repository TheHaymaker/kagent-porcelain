import { useState } from "react";
import { Link, useSearchParams } from "react-router";
import { FlaskConical, Inbox } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { fullTime, relativeTime } from "@/lib/format";
import { SampleItemDialog } from "@/pages/integrations/SampleItemDialog";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { Field, Select } from "@/ui/Field";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, ErrorBanner, Skeleton } from "@/ui/States";
import { capitalize, sourceLabel, WORK_ITEM_SOURCES, WORK_ITEM_STATUSES, workItemStatusTone } from "@/work/logic";

/** Work that arrived on its own (tickets, CI events, alerts, Teams mentions) and where it went. */
export function WorkItemsPage() {
  const [search, setSearch] = useSearchParams();
  const source = search.get("source") ?? "";
  const status = search.get("status") ?? "";
  const crew = search.get("crew") ?? "";
  const bot = search.get("bot") ?? "";
  const set = (key: string, value: string) => {
    const next = new URLSearchParams(search);
    if (value) next.set(key, value);
    else next.delete(key);
    setSearch(next, { replace: true });
  };
  const crews = useRpc(async (signal) => (await api.crews.listCrews({}, { signal })).crews, []);
  const bots = useRpc(async (signal) => (await api.bots.listBots({ page: { pageSize: 200 } }, { signal })).bots, []);
  const items = useRpc(
    async (signal) => (await api.workItems.listWorkItems({ source, status, crewId: crew, bot, page: { pageSize: 100 } }, { signal })).items,
    [source, status, crew, bot],
    { pollMs: 30000 },
  );
  const [sampleOpen, setSampleOpen] = useState(false);
  const crewName = (id: string) => crews.data?.find((c) => c.id === id)?.name ?? id;
  const botId = (name: string) => bots.data?.find((b) => b.name === name)?.id;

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
                      <Badge tone={workItemStatusTone(w.status)}>{capitalize(w.status)}</Badge>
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
