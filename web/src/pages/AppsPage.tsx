import { useState, type ReactNode } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { AppWindow, BarChart3, ExternalLink, GitBranch, Link2, Plug, Search } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { AskEngineerCard } from "@/apps/AskEngineerCard";
import { LinkProjectDialog } from "@/apps/LinkProjectDialog";
import { changeTarget, filterMade, filterReports, MADE_FILTERS, MADE_TYPE_LABEL, madeCounts, madeStatus, madeType, withReports, type MadeFilter } from "@/apps/made";
import { useConversationOpens } from "@/apps/useConversationOpens";
import { useMyId } from "@/auth/AuthContext";
import { useWorkspace } from "@/layout/Workspace";
import { AppOrigin, EnvironmentName, type App } from "@/gen/workbench/v1/apps_pb";
import { LibraryEntryKind, type LibraryEntry } from "@/gen/workbench/v1/library_pb";
import type { ReportSchedule } from "@/gen/workbench/v1/schedules_pb";
import { VERSION_STATUS_LABEL, VERSION_STATUS_TONE, whoMayUse } from "@/library/logic";
import { AppThumbnail, previewHosts } from "@/preview/AppThumbnail";
import { PreviewPanel } from "@/preview/PreviewPanel";
import { money, personName, relativeTime, safeHttpsUrl } from "@/lib/format";
import { describeCron } from "@/pages/SchedulesPage";
import { Badge } from "@/ui/Badge";
import { Button, ButtonLink } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { FilterPills } from "@/ui/FilterPills";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, ErrorBanner, Skeleton, States } from "@/ui/States";
import { Tabs } from "@/ui/Tabs";
import { useToast } from "@/ui/Toast";
import { RelativeTime } from "@/ui/RelativeTime";
import { NONE } from "@/lib/words";

const EMPTY_FILTER: Record<Exclude<MadeFilter, "all">, string> = {
  app: "Nothing made yet.",
  report: "No reports yet. Start a new goal and ask a question about your data.",
  connector: "Connectors made in Workbench will be listed here. None are yet.",
  linked: "No linked repositories here. Link a project to bring one in.",
};

/** Made (P2.12): everything a person or their crews made: apps in one table, then your reports (P3.6) and connectors. */
export function AppsPage() {
  const [scope, setScope] = useState<"mine" | "all">("mine");
  // The type filter lives in the address (?type=linked), so a filtered Made can be linked to.
  const [search, setSearch] = useSearchParams();
  const filter = MADE_FILTERS.find((f) => f.id === search.get("type"))?.id ?? "all";
  const setFilter = (id: MadeFilter) => setSearch(id === "all" ? {} : { type: id }, { replace: true });
  const [query, setQuery] = useState("");
  const [linking, setLinking] = useState(false);
  const navigate = useNavigate();
  const toast = useToast();
  const myId = useMyId();
  // Maker mode hides linking projects and the Library, which makers can't open (T4-3).
  const maker = useWorkspace().mode === "maker";
  const apps = useRpc(
    async (signal) => (await api.apps.listApps({ mine: scope === "mine", query: query.trim() }, { signal })).apps,
    [scope, query],
  );
  // Reports are a person's own, so they are listed under Mine only.
  const reports = useRpc(async (signal) => (await api.scheduleChanges.listReportSchedules({}, { signal })).reportSchedules, []);
  const myReports = scope === "mine" ? filterReports(reports.data ?? [], query) : [];
  // Thumbnails are drawn through the preview proxy. With one preview host
  // for every app a browser shows one app at a time, so one is picked.
  const hosts = previewHosts();
  const thumbs = hosts !== "none";
  const [shown, setShown] = useState<string>();
  // Preview opens the same panel the conversation has, here on the page.
  const [previewing, setPreviewing] = useState<App>();
  const counts = apps.data ? withReports(madeCounts(apps.data), myReports.length) : undefined;
  return (
    <div className="page">
      <PageHeader
        title="Made"
        description={
          maker ? (
            "Everything you and your crews made with Workbench."
          ) : (
            <>
              What you and your crews made with Workbench, and the repositories your crews linked. Things shared for everyone to reuse are in the <Link to="/library">Library</Link>.
            </>
          )
        }
        actions={
          maker ? undefined : (
            <Button icon={<Link2 size={16} />} onClick={() => setLinking(true)}>
              Link a project
            </Button>
          )
        }
      />
      <div className="toolbar">
        <Tabs
          label="Whose"
          idPrefix="apps"
          value={scope}
          onChange={setScope}
          items={[
            { key: "mine", label: "Mine" },
            { key: "all", label: "Everyone's" },
          ]}
        />
        <div className="search">
          <Search size={16} aria-hidden />
          <label htmlFor="app-search" className="sr-only">
            Search Made
          </label>
          <input id="app-search" className="input" type="search" placeholder="Search Made" value={query} onChange={(e) => setQuery(e.target.value)} />
        </div>
      </div>
      <FilterPills label="Type" options={MADE_FILTERS.map((f) => ({ ...f, count: counts?.[f.id] }))} value={filter} onChange={setFilter} />
      <div id="apps-panel" role="tabpanel" aria-labelledby={`apps-tab-${scope}`} className="made-panel">
        <States
          rpc={apps}
          loading={<Skeleton shape="rows" count={4} label="Loading apps" />}
          errorTitle="Apps didn't load"
          isEmpty={(list) => list.length === 0}
          empty={
            <EmptyState icon={<AppWindow size={22} />} title={query ? "No apps match" : "Nothing made yet"} action={query ? undefined : <NewGoalButton />}>
              {query ? "Try a different search." : undefined}
            </EmptyState>
          }
        >
          {(list) => {
            const rows = filterMade(list, filter);
            if (rows.length === 0 && filter === "report" && myReports.length > 0) return null;
            if (rows.length === 0 && filter !== "all") {
              return (
                <EmptyState
                  icon={<AppWindow size={22} />}
                  title={`No ${MADE_FILTERS.find((f) => f.id === filter)!.label.toLowerCase()}`}
                  action={filter === "app" || filter === "report" ? <NewGoalButton /> : undefined}
                >
                  {EMPTY_FILTER[filter]}
                </EmptyState>
              );
            }
            return (
              <div className="card table-wrap">
                <table className="table made-table">
                  <caption className="sr-only">Made</caption>
                  <thead>
                    <tr>
                      <th scope="col">Type</th>
                      {thumbs && <th scope="col">Test version</th>}
                      <th scope="col">Name and owner</th>
                      <th scope="col">Status</th>
                      <th scope="col">Cost this month</th>
                      <th scope="col">
                        <span className="sr-only">Actions</span>
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((app) => (
                      <MadeRow key={app.id} app={app} myId={myId} thumbs={thumbs} live={hosts === "per-app" || shown === app.id}
                        onShow={() => setShown(app.id)}
                        onPreview={
                          thumbs
                            ? () => {
                                setShown(app.id);
                                setPreviewing(app);
                              }
                            : undefined
                        }
                      />
                    ))}
                  </tbody>
                </table>
                {hosts === "shared" && rows.some((a) => a.environments.some((e) => e.name === EnvironmentName.PREVIEW && e.url)) && (
                  <p className="muted small made-thumb-note">Previews show one at a time here. Showing one replaces the last.</p>
                )}
              </div>
            );
          }}
        </States>
      </div>
      {scope === "mine" && (filter === "all" || filter === "report") && <MyReports reports={myReports} error={reports.error} onRetry={reports.reload} />}
      <MyConnectors query={scope === "mine" ? query.trim() : ""} hidden={scope !== "mine"} />
      {apps.data && (
        <AskEngineerCard
          apps={apps.data}
          myId={myId}
          onAsked={(h, app) => {
            toast(`${app.name} is in ${h.crewName}'s Inbox.`, "success");
            apps.reload();
          }}
        />
      )}
      {previewing && (
        <Dialog open onClose={() => setPreviewing(undefined)} title={`Test version · ${previewing.name}`} variant="drawer">
          <PreviewPanel app={previewing} />
        </Dialog>
      )}
      <LinkProjectDialog
        open={linking}
        onClose={() => setLinking(false)}
        onLinked={(app) => {
          setLinking(false);
          toast(`${app.name} is linked.`, "success");
          void navigate(`/made/${app.id}`);
        }}
      />
    </div>
  );
}

/** The connectors the viewer made (P4.7): Made lists them beside apps, and each opens its Library listing. */
function MyConnectors({ query, hidden }: { query: string; hidden: boolean }) {
  const myId = useMyId() ?? "";
  const list = useRpc(
    async (signal) => (await api.library.listLibraryEntries({ kind: LibraryEntryKind.MCP_SERVER, query }, { signal })).entries.filter((e) => e.owner?.id === myId),
    [query, myId],
  );
  if (hidden || (!list.error && !list.data?.length)) return null;
  return (
    <section aria-labelledby="made-connectors" className="section made-connectors">
      <h2 id="made-connectors">Connectors</h2>
      <p className="muted small">Tools you made that let bots reach other systems.</p>
      {list.error ? (
        <ErrorBanner message={list.error} onRetry={list.reload} />
      ) : (
        <ul className="card-grid">
          {list.data?.map((e) => (
            <li key={e.id}>
              <ConnectorTile entry={e} />
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function MyReports({ reports, error, onRetry }: { reports: ReportSchedule[]; error?: string; onRetry: () => void }) {
  if (!error && reports.length === 0) return null;
  return (
    <section aria-labelledby="made-reports" className="section made-reports">
      <h2 id="made-reports">Reports</h2>
      <p className="muted small">Questions the Analyst answers for you on a schedule, each from one saved read-only query. To pause or change one, open it.</p>
      {error ? (
        <ErrorBanner message={error} onRetry={onRetry} />
      ) : (
        <ul className="card-grid">
          {reports.map((r) => (
            <li key={r.id}>
              <article className="card app-tile">
                <div className="app-tile-head">
                  <span className="app-icon" aria-hidden>
                    <BarChart3 size={18} />
                  </span>
                  <div className="app-tile-title">
                    <h3>
                      <Link to="/schedules" className="stretched">
                        {r.title}
                      </Link>
                    </h3>
                    <span className="muted small">Report · {describeCron(r.cron)}</span>
                  </div>
                  {r.holdReason ? <Badge tone="warning">Waiting</Badge> : <Badge tone="success">Scheduled</Badge>}
                </div>
                {(r.holdReason || r.question) && <p className="muted small">{r.holdReason || r.question}</p>}
                {r.source && <p className="muted small">Reads from {r.source}. Changes nothing.</p>}
              </article>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function ConnectorTile({ entry }: { entry: LibraryEntry }) {
  const latest = entry.latestPublished;
  return (
    <article className="card app-tile">
      <div className="app-tile-head">
        <span className={`app-icon kind-icon kind-${entry.kind}`} aria-hidden>
          <Plug size={18} />
        </span>
        <div className="app-tile-title">
          <h3>
            <Link to={`/library/${entry.id}`} className="stretched">
              {entry.name}
            </Link>
          </h3>
          <span className="muted small">Connector · updated <RelativeTime at={entry.updatedAt} /></span>
        </div>
        {latest ? (
          <Badge tone={VERSION_STATUS_TONE[latest.status]}>
            {VERSION_STATUS_LABEL[latest.status]} {latest.semver}
          </Badge>
        ) : (
          <Badge>Not published yet</Badge>
        )}
      </div>
      {entry.description && <p className="app-tile-desc">{entry.description}</p>}
      <p className="muted small">For: {whoMayUse(entry.scope).label}</p>
    </article>
  );
}

function MadeRow({
  app,
  myId,
  thumbs,
  live,
  onShow,
  onPreview,
}: {
  app: App;
  myId: string | undefined;
  thumbs: boolean;
  live: boolean;
  onShow: () => void;
  /** Opens the preview panel on the page; without it (no preview proxy) Preview opens the test version in a new tab. */
  onPreview?: () => void;
}) {
  const linked = app.origin === AppOrigin.LINKED;
  const status = madeStatus(app);
  // The conversation that built it may be gone; then the app's own page says so.
  const target = changeTarget(app, myId);
  const inConversation = !!target?.startsWith("/c/");
  const opens = useConversationOpens(inConversation ? app.sessionId : "");
  const change = inConversation && opens === false ? `/made/${app.id}` : target;
  const preview = safeHttpsUrl(app.environments.find((e) => e.name === EnvironmentName.PREVIEW)?.url);
  const production = safeHttpsUrl(app.environments.find((e) => e.name === EnvironmentName.PRODUCTION)?.url);
  const repository = linked ? safeHttpsUrl(app.repositoryUrl) : undefined;
  return (
    <tr>
      <td>
        <span className={`type-chip type-chip-${madeType(app)}`}>{MADE_TYPE_LABEL[madeType(app)]}</span>
      </td>
      {thumbs && (
        <td className="made-thumb">
          <AppThumbnail app={app} live={live} onShow={onShow} />
        </td>
      )}
      <th scope="row" className="made-name">
        <Link to={`/made/${app.id}`}>{app.name}</Link>
        <span className="muted small">
          {linked ? `${app.crewName || "A crew"} · contact ${personName(app.owner)}` : `${personName(app.owner)} · updated ${relativeTime(app.updatedAt)}`}
        </span>
      </th>
      <td>
        <Badge tone={status.tone}>{status.label}</Badge>
        {status.reason && <span className="muted small made-reason">{status.reason}</span>}
        {app.latestHandoff && (
          <span className="muted small made-reason">
            {app.latestHandoff.waiting ? "Waiting in" : "Asked"} {app.latestHandoff.crewName || "a crew"}
            {app.latestHandoff.waiting ? "'s Inbox" : ""} · <RelativeTime at={app.latestHandoff.askedAt} />
          </span>
        )}
      </td>
      <td>{linked ? <span className="muted">{NONE}</span> : money(app.costCentsMtd)}</td>
      <td className="made-actions">
        {preview &&
          (onPreview ? (
            <Button variant="link" onClick={onPreview} aria-label={`Preview ${app.name}`}>
              Preview
            </Button>
          ) : (
            <Out href={preview}>Preview</Out>
          ))}
        {production && <Out href={production}>Live</Out>}
        {repository && (
          <Out href={repository}>
            <GitBranch size={14} aria-hidden /> Repository
          </Out>
        )}
        {change && (
          <ButtonLink to={change} aria-label={`Change something in ${app.name}`} variant="secondary" size="sm">
            Change something
          </ButtonLink>
        )}
      </td>
    </tr>
  );
}

/** New goal starts where the rail's New goal does: a conversation on the home page. */
function NewGoalButton() {
  return (
    <ButtonLink to="/" variant="primary" size="sm">
      New goal
    </ButtonLink>
  );
}

function Out({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a href={href} target="_blank" rel="noopener noreferrer">
      {children} <ExternalLink size={14} aria-hidden />
      <span className="sr-only"> (opens in a new tab)</span>
    </a>
  );
}
