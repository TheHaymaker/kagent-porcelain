import { useState } from "react";
import { Link, useSearchParams } from "react-router";
import { MessagesSquare, Plug, Plus } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { isPlatform } from "@/auth/roles";
import { WebhookMode } from "@/gen/workbench/v1/integrations_pb";
import { LibraryEntryKind } from "@/gen/workbench/v1/library_pb";
import { ReadinessKind } from "@/gen/workbench/v1/readiness_pb";
import { isNotSetUp, targetLabel } from "@/integrations/logic";
import { fullTime, relativeTime } from "@/lib/format";
import { ReadinessPanel } from "@/readiness/ReadinessPanel";
import { Button } from "@/ui/Button";
import { Field, Select } from "@/ui/Field";
import { PageHeader } from "@/ui/PageHeader";
import { PiecesGuide } from "@/ui/PiecesGuide";
import { EmptyState, Skeleton, States } from "@/ui/States";
import { AddIntegrationDialog, useManagedCrews } from "./AddIntegrationDialog";
import { KindLabel, StatusBadge } from "./parts";

/** Where Teams' setup steps live: registering an Azure Bot can't be done from Workbench (ADR 0017). */
export const TEAMS_SETUP_URL = "https://github.com/thehaymaker/kagent-porcelain/blob/main/docs/setup-checklist.md#8-teams-bot";

/** The page's answer when the deployment has no integrations configuration. */
export function NotSetUp() {
  return (
    <EmptyState icon={<Plug size={22} />} title="Integrations aren't turned on here yet">
      Ask a platform engineer to turn them on.
    </EmptyState>
  );
}

/** Jira projects, GitLab projects and alert sources connected from the app, and where their work goes. */
export function IntegrationsPage() {
  const { me } = useAuth();
  const platform = isPlatform(me);
  const [search, setSearch] = useSearchParams();
  const crew = search.get("crew") ?? "";
  // ?add=<url> opens Add integration on that address, as a Setup card in chat links here.
  const addUrl = search.get("add") ?? "";
  const [addOpen, setAddOpen] = useState(addUrl !== "");
  const crews = useRpc(async (signal) => (await api.crews.listCrews({}, { signal })).crews, []);
  const managed = useManagedCrews(platform);
  const list = useRpc(
    async (signal) => {
      try {
        return { integrations: (await api.integrations.listIntegrations({ crewId: crew, page: { pageSize: 200 } }, { signal })).integrations, notSetUp: false };
      } catch (err) {
        if (isNotSetUp(err)) return { integrations: [], notSetUp: true };
        throw err;
      }
    },
    [crew],
    { pollMs: 30000 },
  );
  const crewName = (id: string) => crews.data?.find((c) => c.id === id)?.name ?? id;
  const notSetUp = list.data?.notSetUp;
  const mayAdd = !notSetUp && (platform || (managed.data?.length ?? 0) > 0);

  return (
    <div className="page">
      <PageHeader
        title="Integrations"
        description={
          <>
            Jira projects, GitLab projects and alert sources that send work to a crew. Each has its own webhook address and secret. To let bots act in another
            system, add a connector from the <Link to={`/library?kind=${LibraryEntryKind.MCP_SERVER}`}>Library</Link>.
          </>
        }
        actions={
          mayAdd && (
            <Button variant="primary" icon={<Plus size={16} />} onClick={() => setAddOpen(true)}>
              Add integration
            </Button>
          )
        }
      />
      <PiecesGuide />
      {/* The routing rules file (deploy/routing/rules.yaml): crews and bots it names that do not exist, with Create (P1.24). */}
      <ReadinessPanel kind={ReadinessKind.ROUTING_RULES} id="" here="/integrations" />
      {notSetUp ? (
        <NotSetUp />
      ) : (
        <>
          {(crews.data?.length ?? 0) > 1 && (
            <div className="filters" role="search" aria-label="Filter integrations">
              <Field label="Crew">
                {(id) => (
                  <Select
                    id={id}
                    value={crew}
                    onChange={(e) => {
                      const next = new URLSearchParams(search);
                      if (e.target.value) next.set("crew", e.target.value);
                      else next.delete("crew");
                      setSearch(next, { replace: true });
                    }}
                  >
                    <option value="">All crews</option>
                    {crews.data?.map((c) => (
                      <option key={c.id} value={c.id}>
                        {c.name}
                      </option>
                    ))}
                  </Select>
                )}
              </Field>
            </div>
          )}
          <States
            rpc={list}
            loading={<Skeleton shape="rows" count={5} label="Loading integrations" />}
            errorTitle="Integrations didn't load"
            isEmpty={(d) => d.integrations.length === 0}
            empty={
              <EmptyState
                icon={<Plug size={22} />}
                title={crew ? "No integrations for this crew" : "No integrations yet"}
                action={
                  mayAdd && (
                    <Button icon={<Plus size={16} />} onClick={() => setAddOpen(true)}>
                      Add integration
                    </Button>
                  )
                }
              >
                Connect a Jira project, a GitLab project or an alert source, and its tickets, pipelines and alerts arrive as work items for a crew's bots. Paste the
                project's address and Workbench does the rest, or shows you what to paste where.
              </EmptyState>
            }
          >
            {(d) => (
              <div className="table-wrap">
                <table className="table">
                  <thead>
                    <tr>
                      <th scope="col">Integration</th>
                      <th scope="col">Status</th>
                      <th scope="col">Crew</th>
                      <th scope="col">Last delivery</th>
                      <th scope="col">Webhook</th>
                    </tr>
                  </thead>
                  <tbody>
                    {d.integrations.map((i) => (
                      <tr key={i.id}>
                        <td>
                          <Link to={`/integrations/${i.id}`} className="table-title">
                            {i.name}
                          </Link>
                          <span className="muted small table-sub">
                            <KindLabel kind={i.kind} />
                            {i.target && ` · ${targetLabel(i)}`}
                          </span>
                        </td>
                        <td>
                          <StatusBadge status={i.status} />
                          {i.statusDetail && <span className="muted small table-sub integration-detail">{i.statusDetail}</span>}
                        </td>
                        <td>
                          {i.crewId ? crewName(i.crewId) : <span className="muted">No crew</span>}
                          {i.defaultBot && <span className="muted small table-sub">Default bot {i.defaultBot}</span>}
                        </td>
                        <td title={fullTime(i.lastDeliveryAt)}>{i.lastDeliveryAt ? relativeTime(i.lastDeliveryAt) : <span className="muted">None yet</span>}</td>
                        <td>{i.webhookMode === WebhookMode.AUTOMATIC ? "Added automatically" : "Manual"}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </States>
          <aside className="card teams-card" aria-labelledby="teams-title">
            <span className="app-icon" aria-hidden>
              <MessagesSquare size={18} />
            </span>
            <div>
              <h2 id="teams-title">Microsoft Teams</h2>
              <p className="small muted">
                Teams can't be connected from here: registering the Azure Bot and uploading the Teams app are done in Azure and the Teams admin centre.
              </p>
              <a href={TEAMS_SETUP_URL} target="_blank" rel="noreferrer">
                Teams setup steps
              </a>
            </div>
          </aside>
        </>
      )}
      <AddIntegrationDialog
        open={addOpen && mayAdd}
        onClose={() => {
          setAddOpen(false);
          if (addUrl) {
            const next = new URLSearchParams(search);
            next.delete("add");
            setSearch(next, { replace: true });
          }
        }}
        platform={platform}
        onAdded={list.reload}
        crewId={addUrl ? crew || undefined : undefined}
        url={addUrl || undefined}
      />
    </div>
  );
}
