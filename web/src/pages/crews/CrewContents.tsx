import { Link } from "react-router";
import { Bot as BotIcon, KeyRound, Plug, Plus, Workflow } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import type { Crew, CrewToolGrant } from "@/gen/workbench/v1/crews_pb";
import { LibraryEntryKind } from "@/gen/workbench/v1/library_pb";
import { isNotSetUp } from "@/integrations/logic";
import { Badge } from "@/ui/Badge";
import { Button, ButtonLink } from "@/ui/Button";
import { ErrorBanner, Skeleton } from "@/ui/States";
import { BOT_STATUS_LABEL, BOT_STATUS_TONE } from "@/work/logic";
import { KindLabel, StatusBadge } from "../integrations/parts";

/**
 * "In this crew" (T5-7): the crew's bots, integrations, connectors and
 * secrets, each with the way to add one, so the crew page leads with what
 * the crew has rather than its infrastructure. The page owns the New bot
 * and Add integration dialogs; `refresh` changes when one of them adds
 * something.
 */
export function CrewContents({
  crew,
  grants,
  member,
  maintainer,
  refresh,
  onNewBot,
  onAddIntegration,
}: {
  crew: Crew;
  grants: CrewToolGrant[];
  member: boolean;
  maintainer: boolean;
  refresh: number;
  onNewBot: () => void;
  onAddIntegration: () => void;
}) {
  const open = !crew.archived;
  const bots = useRpc(async (signal) => (await api.bots.listBots({ crewId: crew.id, page: { pageSize: 200 } }, { signal })).bots, [crew.id, refresh]);
  const integrations = useRpc(
    async (signal) => {
      try {
        return { list: (await api.integrations.listIntegrations({ crewId: crew.id, page: { pageSize: 200 } }, { signal })).integrations, off: false };
      } catch (err) {
        if (isNotSetUp(err)) return { list: [], off: true };
        throw err;
      }
    },
    [crew.id, refresh],
  );
  const connectors = [...new Set(grants.map((g) => g.server))].sort();

  return (
    <section aria-labelledby="contents-title" className="section">
      <h2 id="contents-title">In this crew</h2>
      <div className="detail-grid crew-contents">
        <div className="card member-card">
          <div className="section-head">
            <h3 className="member-head">
              <BotIcon size={16} aria-hidden /> Bots
            </h3>
            {member && open && (
              <Button size="sm" icon={<Plus size={14} />} onClick={onNewBot}>
                New bot
              </Button>
            )}
          </div>
          {bots.error && !bots.data ? (
            <ErrorBanner message={bots.error} onRetry={bots.reload} />
          ) : !bots.data ? (
            <Skeleton shape="rows" count={2} label="Loading the crew's bots" />
          ) : bots.data.length === 0 ? (
            <p className="muted small">No bots yet. A bot is a helper with one job, like sorting new issues.</p>
          ) : (
            <ul className="list compact" aria-label="The crew's bots">
              {bots.data.map((b) => (
                <li key={b.id} className="list-row static">
                  <span className="list-main">
                    <Link to={`/bots/${b.id}`} className="list-title">
                      {b.name}
                    </Link>
                  </span>
                  <Badge tone={BOT_STATUS_TONE[b.status]}>{BOT_STATUS_LABEL[b.status]}</Badge>
                </li>
              ))}
            </ul>
          )}
        </div>

        <div className="card member-card">
          <div className="section-head">
            <h3 className="member-head">
              <Workflow size={16} aria-hidden /> Integrations
            </h3>
            {maintainer && open && !integrations.data?.off && (
              <Button size="sm" icon={<Plus size={14} />} onClick={onAddIntegration}>
                Add integration
              </Button>
            )}
          </div>
          {integrations.error && !integrations.data ? (
            <ErrorBanner message={integrations.error} onRetry={integrations.reload} />
          ) : !integrations.data ? (
            <Skeleton shape="rows" count={2} label="Loading the crew's integrations" />
          ) : integrations.data.off ? (
            <p className="muted small">Integrations aren't turned on here yet. Ask a platform engineer to turn them on.</p>
          ) : integrations.data.list.length === 0 ? (
            <p className="muted small">No integrations yet. An integration sends issues, pipelines or alerts to the crew's Inbox.</p>
          ) : (
            <ul className="list compact" aria-label="The crew's integrations">
              {integrations.data.list.map((i) => (
                <li key={i.id} className="list-row static">
                  <span className="list-main">
                    <Link to={`/integrations/${i.id}`} className="list-title">
                      {i.name}
                    </Link>
                    <span className="list-sub">
                      <KindLabel kind={i.kind} />
                    </span>
                  </span>
                  <StatusBadge status={i.status} />
                </li>
              ))}
            </ul>
          )}
        </div>

        <div className="card member-card">
          <div className="section-head">
            <h3 className="member-head">
              <Plug size={16} aria-hidden /> Connectors
            </h3>
            <ButtonLink size="sm" to={`/library?kind=${LibraryEntryKind.MCP_SERVER}`}>
              Browse the Library
            </ButtonLink>
          </div>
          {connectors.length === 0 ? (
            <p className="muted small">No connectors yet. A connector lets the crew's bots reach another system.</p>
          ) : (
            <ul className="list compact" aria-label="The crew's connectors">
              {connectors.map((server) => (
                <li key={server} className="list-row static">
                  <span className="list-main">
                    <code className="list-title">{server}</code>
                  </span>
                </li>
              ))}
            </ul>
          )}
          <p className="muted small">A platform engineer adds tools on the crew's page, under Tools the crew's bots may use.</p>
        </div>

        <div className="card member-card">
          <div className="section-head">
            <h3 className="member-head">
              <KeyRound size={16} aria-hidden /> Secrets
            </h3>
            {member && open && (
              <ButtonLink size="sm" to={`/crews/${crew.id}/secrets`}>
                Open secrets
              </ButtonLink>
            )}
          </div>
          <p className="muted small">Passwords and keys the crew's connectors use. Integration access tokens are kept on each integration's page.</p>
        </div>
      </div>
    </section>
  );
}
