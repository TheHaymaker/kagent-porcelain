import { useState, type ReactNode } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { AppWindow, ExternalLink, GitBranch, Link2, Plug, Search } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { AskEngineerCard } from "@/apps/AskEngineerCard";
import { LinkProjectDialog } from "@/apps/LinkProjectDialog";
import { changeTarget, filterMade, MADE_FILTERS, MADE_TYPE_LABEL, madeCounts, madeStatus, madeType, type MadeFilter } from "@/apps/made";
import { useMyId } from "@/auth/AuthContext";
import { AppOrigin, EnvironmentName, type App } from "@/gen/workbench/v1/apps_pb";
import { LibraryEntryKind, type LibraryEntry } from "@/gen/workbench/v1/library_pb";
import { VERSION_STATUS_LABEL, VERSION_STATUS_TONE, whoMayUse } from "@/library/logic";
import { money, personName, relativeTime, safeHttpsUrl } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { FilterPills } from "@/ui/FilterPills";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, ErrorBanner, Skeleton, States } from "@/ui/States";
import { Tabs } from "@/ui/Tabs";
import { useToast } from "@/ui/Toast";

const EMPTY_FILTER: Record<Exclude<MadeFilter, "all">, string> = {
  app: "Nothing here is an app Workbench built.",
  report: "Reports made in Workbench will be listed here. None are yet.",
  connector: "Connectors made in Workbench will be listed here. None are yet.",
  linked: "No linked repositories here. Link a project to bring one in.",
};

/** Made (P2.12): everything a person or their crews made, in one table. Apps only for now. */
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
  const apps = useRpc(
    async (signal) => (await api.apps.listApps({ mine: scope === "mine", query: query.trim() }, { signal })).apps,
    [scope, query],
  );
  const counts = apps.data ? madeCounts(apps.data) : undefined;
  return (
    <div className="page">
      <PageHeader
        title="Made"
        description={
          <>
            What you and your crews made with Workbench, and the repositories your crews linked. Things shared for everyone to reuse are in the <Link to="/library">Library</Link>.
          </>
        }
        actions={
          <Button icon={<Link2 size={16} />} onClick={() => setLinking(true)}>
            Link a project
          </Button>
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
            <EmptyState icon={<AppWindow size={22} />} title={query ? "No apps match" : "No apps yet"}>
              {query ? "Try a different search." : "Start a conversation on the home page to build one."}
            </EmptyState>
          }
        >
          {(list) => {
            const rows = filterMade(list, filter);
            if (rows.length === 0 && filter !== "all") {
              return (
                <EmptyState icon={<AppWindow size={22} />} title={`No ${MADE_FILTERS.find((f) => f.id === filter)!.label.toLowerCase()}`}>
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
                      <th scope="col">Name and users</th>
                      <th scope="col">Status</th>
                      <th scope="col">Cost this month</th>
                      <th scope="col">
                        <span className="sr-only">Actions</span>
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((app) => (
                      <MadeRow key={app.id} app={app} myId={myId} />
                    ))}
                  </tbody>
                </table>
              </div>
            );
          }}
        </States>
      </div>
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
      <p className="muted small">Tools you made for agents to reach other systems. Each one's Library listing shows its tests, its secret and who may use it.</p>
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
          <span className="muted small">Connector · updated {relativeTime(entry.updatedAt)}</span>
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

function MadeRow({ app, myId }: { app: App; myId: string | undefined }) {
  const linked = app.origin === AppOrigin.LINKED;
  const status = madeStatus(app);
  const change = changeTarget(app, myId);
  const preview = safeHttpsUrl(app.environments.find((e) => e.name === EnvironmentName.PREVIEW)?.url);
  const production = safeHttpsUrl(app.environments.find((e) => e.name === EnvironmentName.PRODUCTION)?.url);
  const repository = linked ? safeHttpsUrl(app.repositoryUrl) : undefined;
  return (
    <tr>
      <td>
        <span className={`type-chip type-chip-${madeType(app)}`}>{MADE_TYPE_LABEL[madeType(app)]}</span>
      </td>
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
            {app.latestHandoff.waiting ? "'s Inbox" : ""} · {relativeTime(app.latestHandoff.askedAt)}
          </span>
        )}
      </td>
      <td>{linked ? <span className="muted">—</span> : money(app.costCentsMtd)}</td>
      <td className="made-actions">
        {preview && <Out href={preview}>Preview</Out>}
        {production && <Out href={production}>Production</Out>}
        {repository && (
          <Out href={repository}>
            <GitBranch size={14} aria-hidden /> Repository
          </Out>
        )}
        {change && (
          <Link to={change} className="btn btn-secondary btn-sm" aria-label={`Change something in ${app.name}`}>
            Change something
          </Link>
        )}
      </td>
    </tr>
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
