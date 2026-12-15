import { useState, type ReactNode } from "react";
import { Link, useParams, useSearchParams } from "react-router";
import { ExternalLink, GitBranch, MessageSquare, Rocket } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useMyId } from "@/auth/AuthContext";
import { ApprovalPanel } from "@/approvals/ApprovalPanel";
import { AppInbox } from "@/apps/AppInbox";
import { RoutingSection } from "@/apps/RoutingSection";
import { AppOrigin, AppStatus, EnvironmentName } from "@/gen/workbench/v1/apps_pb";
import { APP_STATUS_LABEL, APP_STATUS_TONE, ENV_LABEL, fullTime, money, personName, safeHttpsUrl } from "@/lib/format";
import { useConversationOpens } from "@/apps/useConversationOpens";
import { AppThumbnail } from "@/preview/AppThumbnail";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, TextArea } from "@/ui/Field";
import { DetailPending, EmptyState, ErrorBanner } from "@/ui/States";
import { TabPanel, Tabs } from "@/ui/Tabs";
import { useToast } from "@/ui/Toast";
import { WorkBoard } from "@/work/Board";
import { useWorkspace } from "@/layout/Workspace";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { RelativeTime } from "@/ui/RelativeTime";
import { NONE } from "@/lib/words";

export function AppDetailPage() {
  const { appId = "" } = useParams();
  const toast = useToast();
  const app = useRpc(async (signal) => (await api.apps.getApp({ id: appId }, { signal })).app, [appId], { pollMs: 15000 });
  const deployments = useRpc(async (signal) => (await api.apps.listDeployments({ appId }, { signal })).deployments, [appId]);
  const myId = useMyId();
  // Maker mode leaves out version hashes and template ids (T4-2).
  const maker = useWorkspace().mode === "maker";
  const sessionId = app.data?.sessionId ?? "";
  const conversation = { data: useConversationOpens(sessionId) };
  const [askOpen, setAskOpen] = useState(false);
  const [search, setSearch] = useSearchParams();
  const workTab: "board" | "inbox" = search.get("tab") === "inbox" ? "inbox" : "board";
  const setWorkTab = (tab: "board" | "inbox") => setSearch(tab === "inbox" ? { tab } : {}, { replace: true });
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();

  if (!app.data) return <DetailPending crumbs={[{ label: "Made", to: "/made" }, { label: "App" }]} what="app" error={app.error} onRetry={app.reload} />;
  const a = app.data;
  const preview = a.environments.find((e) => e.name === EnvironmentName.PREVIEW);
  // A linked project is not deployed by Workbench (ADR 0021 decision 10).
  const linked = a.origin === AppOrigin.LINKED;
  const canRequest = !linked && !!preview && !a.pendingApprovalId && a.status !== AppStatus.ARCHIVED;

  const request = async () => {
    setBusy(true);
    setError(undefined);
    try {
      await api.apps.requestPromotion({ appId: a.id, note: note.trim() });
      setAskOpen(false);
      setNote("");
      toast("Sent. We'll tell you when it's approved.", "success");
      app.reload();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="page app-detail">
      <Breadcrumbs items={[{ label: "Made", to: "/made" }, { label: a.name }]} />
      <header className="page-header">
        <div className="app-detail-title">
          <span className="app-icon app-icon-lg" aria-hidden>
            {a.name.slice(0, 1).toUpperCase()}
          </span>
          <div>
            <h1>{a.name}</h1>
            <p className="page-desc">{a.description}</p>
          </div>
        </div>
        <div className="page-actions">
          {linked && a.status !== AppStatus.ARCHIVED ? (
            <Badge tone="info">Linked repo</Badge>
          ) : (
            <Badge tone={APP_STATUS_TONE[a.status]}>{APP_STATUS_LABEL[a.status]}</Badge>
          )}
          {canRequest && (
            <Button variant="primary" icon={<Rocket size={16} />} onClick={() => setAskOpen(true)}>
              Ask to go live
            </Button>
          )}
        </div>
      </header>

      {a.pendingApprovalId && (
        <section aria-labelledby="pending-title" className="section">
          <h2 id="pending-title">Request to go live</h2>
          <ApprovalPanel approvalId={a.pendingApprovalId} variant="detail" onSettled={() => app.reload()} />
        </section>
      )}

      <div className="detail-grid">
        {linked ? (
          <section aria-labelledby="envs-title" className="section">
            <h2 id="envs-title">Linked project</h2>
            <p>
              This is an existing project that {a.crewName ? <Link to={`/crews/${a.crewId}`}>{a.crewName}</Link> : "a crew"} linked. Its issues arrive in
              the Inbox and its goals are on the board below. Workbench doesn't deploy it: the project's own pipeline does.
            </p>
            <p>
              <Link to="?tab=inbox" className="lift">
                {a.workItemCount === 1 ? "1 item" : `${a.workItemCount} items`} in the Inbox
              </Link>
            </p>
          </section>
        ) : (
          <section aria-labelledby="envs-title" className="section">
            <h2 id="envs-title">Where it runs</h2>
            <p className="muted">The test version is for you and your approvers to try. The live version is the one its users open. Changes go to the test version first.</p>
            {a.environments.length === 0 && <EmptyState title="No test version yet">The builder puts one up once the app works.</EmptyState>}
            <AppThumbnail app={a} live size="lg" />
            <ul className="env-list">
              {a.environments.map((env) => {
                const url = safeHttpsUrl(env.url);
                return (
                  <li key={env.name} className="card env">
                    <div className="env-head">
                      <Badge tone={env.name === EnvironmentName.PRODUCTION ? "success" : "info"}>{ENV_LABEL[env.name]}</Badge>
                      <span className="muted small">updated <RelativeTime at={env.updatedAt} /></span>
                    </div>
                    {url && (
                      <a href={url} target="_blank" rel="noopener noreferrer" className="env-url">
                        {url.replace(/^https:\/\//, "").replace(/\/$/, "")} <ExternalLink size={14} aria-hidden />
                        <span className="sr-only"> (opens in a new tab)</span>
                      </a>
                    )}
                    {!maker && <p className="muted small">Version {env.revision}</p>}
                  </li>
                );
              })}
            </ul>
          </section>
        )}
        <section aria-labelledby="about-title" className="section">
          <h2 id="about-title">About</h2>
          <dl className="kv">
            {linked && (
              <div>
                <dt>Crew</dt>
                <dd>{a.crewName || NONE}</dd>
              </div>
            )}
            <div>
              <dt>{linked ? "Contact" : "Owner"}</dt>
              <dd>{personName(a.owner)}</dd>
            </div>
            <div>
              <dt>Cost this month</dt>
              <dd>{money(a.costCentsMtd)}</dd>
            </div>
            {!linked && !maker && (
              <div>
                <dt>Started from</dt>
                <dd>{a.scaffold || NONE}</dd>
              </div>
            )}
            <div>
              <dt>{linked ? "Linked" : "Created"}</dt>
              <dd>{fullTime(a.createdAt)}</dd>
            </div>
          </dl>
          <div className="link-row">
            {a.sessionId && conversation.data !== false && (
              <Link to={`/c/${a.sessionId}`} className="lift">
                <MessageSquare size={16} aria-hidden /> Open the conversation
              </Link>
            )}
            {safeHttpsUrl(a.repositoryUrl) && (
              <a href={safeHttpsUrl(a.repositoryUrl)} target="_blank" rel="noopener noreferrer" className="lift">
                <GitBranch size={16} aria-hidden /> Source code
                <span className="sr-only"> (opens in a new tab)</span>
              </a>
            )}
          </div>
          {a.sessionId && conversation.data === false && (
            <p className="muted small">
              {a.owner?.id && a.owner.id !== myId
                ? `The conversation that built this app is private to ${personName(a.owner)}, or has been removed.`
                : "The conversation that built this app has been removed."}
            </p>
          )}
        </section>
      </div>

      {linked && (
        <Tabs
          label="Work on this project"
          idPrefix="app-work"
          value={workTab}
          onChange={setWorkTab}
          items={[
            { key: "board", label: "Board" },
            { key: "inbox", label: "Inbox", count: Number(a.workItemCount) },
          ]}
        />
      )}
      {linked && workTab === "inbox" ? (
        <TabPanel idPrefix="app-work" value="inbox">
          <section className="section" aria-label="Inbox">
            <AppInbox appId={a.id} appName={a.name} />
          </section>
        </TabPanel>
      ) : (
        <Panel tabs={linked}>
          <section aria-labelledby="work-title" className="section">
            <div className="section-head">
              <h2 id="work-title">Work</h2>
              <Link to={`/board?app=${a.id}`} className="small">
                Open the full board
              </Link>
            </div>
            <WorkBoard
              scope={{ appId: a.id }}
              compact
              emptyHint={
                linked
                  ? "When the crew sets a goal for this project, each task and its check shows up here."
                  : "When the builder plans changes to this app, each task and its check shows up here."
              }
            />
          </section>
        </Panel>
      )}

      {linked && <RoutingSection appId={a.id} />}

      {!linked && (
        <section aria-labelledby="deploys-title" className="section">
          <h2 id="deploys-title">History</h2>
          {deployments.error && <ErrorBanner message={deployments.error} onRetry={deployments.reload} />}
          {deployments.data && deployments.data.length === 0 && <p className="muted">No test version yet.</p>}
          {deployments.data && deployments.data.length > 0 && (
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    <th scope="col">When</th>
                    <th scope="col">Where</th>
                    {!maker && <th scope="col">Version</th>}
                    <th scope="col">By</th>
                    <th scope="col">Approval</th>
                  </tr>
                </thead>
                <tbody>
                  {deployments.data.map((d) => (
                    <tr key={d.id}>
                      <td>{fullTime(d.createdAt)}</td>
                      <td>
                        <Badge tone={d.environment === EnvironmentName.PRODUCTION ? "success" : "info"}>{HISTORY_LABEL[d.environment]}</Badge>
                      </td>
                      {!maker && (
                        <td>
                          <code>{d.revision}</code>
                        </td>
                      )}
                      <td>{personName(d.deployedBy)}</td>
                      <td>{d.approvalId ? <Link to={`/approvals/${d.approvalId}`}>View</Link> : <span className="muted">{NONE}</span>}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      )}

      <Dialog
        open={askOpen}
        onClose={() => setAskOpen(false)}
        title="Ask to go live"
        footer={
          <>
            <Button variant="ghost" onClick={() => setAskOpen(false)}>
              Cancel
            </Button>
            <Button variant="primary" busy={busy} onClick={() => void request()}>
              Send request
            </Button>
          </>
        }
      >
        <p>This asks an approver to make the version you're testing now available to its users. You'll get a message when they decide.</p>
        {error && <ErrorBanner message={error} />}
        <Field label="Note for the approver (optional)">
          {(id) => <TextArea id={id} rows={3} value={note} onChange={(e) => setNote(e.target.value)} placeholder="e.g. Finance team has tested it this week." />}
        </Field>
      </Dialog>
    </div>
  );
}

/** History names a deployment by where it went: the test version or the live app. */
const HISTORY_LABEL: Record<EnvironmentName, string> = {
  [EnvironmentName.UNSPECIFIED]: "Test version",
  [EnvironmentName.PREVIEW]: "Test version",
  [EnvironmentName.PRODUCTION]: "Live",
};

/** The board is a tab's panel on a linked project's page, and a plain section on a built app's. */
function Panel({ tabs, children }: { tabs: boolean; children: ReactNode }) {
  return tabs ? (
    <TabPanel idPrefix="app-work" value="board">
      {children}
    </TabPanel>
  ) : (
    <>{children}</>
  );
}
