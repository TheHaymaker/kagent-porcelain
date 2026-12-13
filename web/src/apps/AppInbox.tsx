import { useState } from "react";
import { Link } from "react-router";
import { Inbox } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import type { WorkItem } from "@/gen/workbench/v1/ingest_pb";
import { fullTime, relativeTime, type Tone } from "@/lib/format";
import { MergeRequestLine } from "@/pages/workItemParts";
import { Badge } from "@/ui/Badge";
import { FilterPills } from "@/ui/FilterPills";
import { EmptyState, Skeleton, States } from "@/ui/States";
import { INBOX_FILTERS, inboxState, matchesFilter, stateLabel, type InboxFilter, type InboxState } from "@/work/inbox";
import { sourceLabel } from "@/work/logic";

const STATE_TONE: Record<InboxState, Tone> = { bot: "accent", person: "warning", ignored: "neutral", routing: "info" };

/** How many items of an app's Inbox one page asks for. */
export const APP_INBOX_PAGE = 100;

/**
 * An app's Inbox (P5.2): the work its integrations brought in, newest
 * first, and who has each item. Starting, assigning and ignoring stay on
 * the Inbox page and the item's own page, which each row links to.
 */
export function AppInbox({ appId, appName }: { appId: string; appName: string }) {
  const [filter, setFilter] = useState<InboxFilter>("all");
  const items = useRpc(async (signal) => (await api.apps.listAppWorkItems({ appId, page: { pageSize: APP_INBOX_PAGE } }, { signal })).items, [appId]);
  const count = (f: InboxFilter) => items.data?.filter((w) => matchesFilter(w, f)).length;
  const integrationId = items.data?.find((w) => w.integrationId)?.integrationId;
  return (
    <>
      <div className="app-inbox-bar">
        <FilterPills label="Who has it" options={INBOX_FILTERS.map((f) => ({ ...f, count: count(f.id) }))} value={filter} onChange={setFilter} />
        {integrationId && (
          <Link to={`/inbox?integration=${integrationId}`} className="small">
            Open in the Inbox
          </Link>
        )}
      </div>
      <States
        rpc={items}
        loading={<Skeleton shape="rows" count={3} label="Loading the app's Inbox" />}
        errorTitle="The app's Inbox didn't load"
        isEmpty={(list) => list.length === 0}
        empty={
          <EmptyState icon={<Inbox size={22} />} title="Nothing in the Inbox yet">
            Issues, merge requests and pipeline events from {appName}'s repository show up here as they arrive. You only see the work of crews you belong to.
          </EmptyState>
        }
      >
        {(list) => {
          const rows = list.filter((w) => matchesFilter(w, filter));
          if (rows.length === 0) return <p className="muted">Nothing here matches that filter.</p>;
          return (
            <>
              <ul className="inbox-list app-inbox" aria-label={`Work items for ${appName}`}>
                {rows.map((w) => (
                  <Row key={w.id} w={w} />
                ))}
              </ul>
              {list.length >= APP_INBOX_PAGE && integrationId && (
                <p className="small muted">
                  Showing the newest {APP_INBOX_PAGE}. <Link to={`/inbox?integration=${integrationId}`}>See them all in the Inbox</Link>.
                </p>
              )}
            </>
          );
        }}
      </States>
    </>
  );
}

function Row({ w }: { w: WorkItem }) {
  const state = inboxState(w);
  return (
    <li className="inbox-item">
      <span aria-hidden />
      <div className="inbox-main">
        <div className="inbox-title">
          <Link to={`/inbox/${w.id}`}>{w.title || w.externalId}</Link>
        </div>
        <p className="inbox-reason">
          <span title={fullTime(w.receivedAt)}>{`${sourceLabel(w.source)} ${w.kind} · arrived ${relativeTime(w.receivedAt)}`}</span>
        </p>
        {w.mergeRequest && <MergeRequestLine mr={w.mergeRequest} />}
      </div>
      <div className="inbox-side">
        <Badge tone={STATE_TONE[state]}>{stateLabel(w, (bot) => bot)}</Badge>
        {state === "bot" && w.sessionId && (
          <Link to={`/c/${w.sessionId}`} className="small">
            Session
          </Link>
        )}
      </div>
    </li>
  );
}
