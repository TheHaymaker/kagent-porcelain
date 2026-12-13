import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { AppWindow, ExternalLink, GitBranch, Link2, Plug, Search } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { LinkProjectDialog } from "@/apps/LinkProjectDialog";
import { AppOrigin, EnvironmentName, type App } from "@/gen/workbench/v1/apps_pb";
import { LibraryEntryKind, type LibraryEntry } from "@/gen/workbench/v1/library_pb";
import { VERSION_STATUS_LABEL, VERSION_STATUS_TONE, whoMayUse } from "@/library/logic";
import { APP_STATUS_LABEL, APP_STATUS_TONE, money, personName, relativeTime, safeHttpsUrl } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, ErrorBanner, Skeleton, States } from "@/ui/States";
import { Tabs } from "@/ui/Tabs";
import { useToast } from "@/ui/Toast";

export function AppsPage() {
  const [scope, setScope] = useState<"mine" | "all">("mine");
  const [query, setQuery] = useState("");
  const [linking, setLinking] = useState(false);
  const navigate = useNavigate();
  const toast = useToast();
  const apps = useRpc(
    async (signal) => (await api.apps.listApps({ mine: scope === "mine", query: query.trim() }, { signal })).apps,
    [scope, query],
  );
  return (
    <div className="page">
      <PageHeader
        title="Apps"
        description="Everything Workbench has built, where it runs, and what it costs; and the projects your crews have linked."
        actions={
          <Button icon={<Link2 size={16} />} onClick={() => setLinking(true)}>
            Link a project
          </Button>
        }
      />
      <div className="toolbar">
        <Tabs
          label="Which apps"
          idPrefix="apps"
          value={scope}
          onChange={setScope}
          items={[
            { key: "mine", label: "My apps" },
            { key: "all", label: "All apps" },
          ]}
        />
        <div className="search">
          <Search size={16} aria-hidden />
          <label htmlFor="app-search" className="sr-only">
            Search apps
          </label>
          <input id="app-search" className="input" type="search" placeholder="Search apps" value={query} onChange={(e) => setQuery(e.target.value)} />
        </div>
      </div>
      <div id="apps-panel" role="tabpanel" aria-labelledby={`apps-tab-${scope}`}>
        <States
          rpc={apps}
          loading={<Skeleton shape="cards" count={4} label="Loading apps" />}
          errorTitle="Apps didn't load"
          isEmpty={(list) => list.length === 0}
          empty={
            <EmptyState icon={<AppWindow size={22} />} title={query ? "No apps match" : "No apps yet"}>
              {query ? "Try a different search." : "Start a conversation on the home page to build one."}
            </EmptyState>
          }
        >
          {(list) => (
            <ul className="card-grid">
              {list.map((app) => (
                <li key={app.id}>
                  <AppTile app={app} />
                </li>
              ))}
            </ul>
          )}
        </States>
      </div>
      <MyConnectors query={scope === "mine" ? query.trim() : ""} hidden={scope !== "mine"} />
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
  const { me } = useAuth();
  const myId = me?.person?.id ?? "";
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

function AppTile({ app }: { app: App }) {
  const preview = safeHttpsUrl(app.environments.find((e) => e.name === EnvironmentName.PREVIEW)?.url);
  const production = safeHttpsUrl(app.environments.find((e) => e.name === EnvironmentName.PRODUCTION)?.url);
  if (app.origin === AppOrigin.LINKED) return <LinkedAppTile app={app} />;
  return (
    <article className="card app-tile">
      <div className="app-tile-head">
        <span className="app-icon" aria-hidden>
          {app.name.slice(0, 1).toUpperCase()}
        </span>
        <div className="app-tile-title">
          <h2>
            <Link to={`/apps/${app.id}`} className="stretched">
              {app.name}
            </Link>
          </h2>
          <span className="muted small">
            {personName(app.owner)} · updated {relativeTime(app.updatedAt)}
          </span>
        </div>
        <Badge tone={APP_STATUS_TONE[app.status]}>{APP_STATUS_LABEL[app.status]}</Badge>
      </div>
      {app.description && <p className="app-tile-desc">{app.description}</p>}
      <dl className="kv kv-row">
        <div>
          <dt>Cost this month</dt>
          <dd>{money(app.costCentsMtd)}</dd>
        </div>
        {app.pendingApprovalId && (
          <div>
            <dt>Production</dt>
            <dd>
              <Badge tone="info">Waiting for approval</Badge>
            </dd>
          </div>
        )}
      </dl>
      <div className="app-tile-links">
        {preview && (
          <a href={preview} target="_blank" rel="noopener noreferrer" className="lift">
            Preview <ExternalLink size={14} aria-hidden />
            <span className="sr-only"> (opens in a new tab)</span>
          </a>
        )}
        {production && (
          <a href={production} target="_blank" rel="noopener noreferrer" className="lift">
            Production <ExternalLink size={14} aria-hidden />
            <span className="sr-only"> (opens in a new tab)</span>
          </a>
        )}
        {!preview && !production && <span className="muted small">Not deployed yet</span>}
      </div>
    </article>
  );
}

/** A linked project: its crew and contact, its inbox, and its repository. Workbench doesn't deploy it. */
function LinkedAppTile({ app }: { app: App }) {
  const repository = safeHttpsUrl(app.repositoryUrl);
  return (
    <article className="card app-tile">
      <div className="app-tile-head">
        <span className="app-icon" aria-hidden>
          {app.name.slice(0, 1).toUpperCase()}
        </span>
        <div className="app-tile-title">
          <h2>
            <Link to={`/made/${app.id}`} className="stretched">
              {app.name}
            </Link>
          </h2>
          <span className="muted small">
            {app.crewName || "A crew"} · contact {personName(app.owner)}
          </span>
        </div>
        <Badge tone="info">Linked repo</Badge>
      </div>
      {app.description && <p className="app-tile-desc">{app.description}</p>}
      <dl className="kv kv-row">
        <div>
          <dt>Inbox</dt>
          <dd>{app.workItemCount === 1 ? "1 item" : `${app.workItemCount} items`}</dd>
        </div>
        <div>
          <dt>Linked</dt>
          <dd>{relativeTime(app.createdAt)}</dd>
        </div>
      </dl>
      <div className="app-tile-links">
        {repository && (
          <a href={repository} target="_blank" rel="noopener noreferrer" className="lift">
            <GitBranch size={14} aria-hidden /> Repository <ExternalLink size={14} aria-hidden />
            <span className="sr-only"> (opens in a new tab)</span>
          </a>
        )}
      </div>
    </article>
  );
}
