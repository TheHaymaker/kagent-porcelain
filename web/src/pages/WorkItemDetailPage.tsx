import { useState } from "react";
import { Link, useParams } from "react-router";
import { ExternalLink, MessageSquare, RotateCcw } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { abilities } from "@/auth/roles";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import { fullTime, personName, safeHttpsUrl } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { JsonView } from "@/ui/JsonView";
import { DetailPending, ErrorBanner } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { ItemGoals } from "@/work/ItemGoals";
import { capitalize, sourceLabel } from "@/work/logic";
import { INBOX_STATE_TONE, inboxState, stateLabel } from "@/work/inbox";
import { botLabel, handoffState, STATE_LABEL, STATE_TONE } from "@/conversation/handoff";
import type { WorkItemSession } from "@/gen/workbench/v1/ingest_pb";
import { MergeRequestLine, WhyWaiting, WorkItemActions } from "./workItemParts";
import { ReviewPanelSection } from "./ReviewPanelSection";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { useConfirm } from "@/ui/useConfirm";
import { RelativeTime } from "@/ui/RelativeTime";
import { NONE } from "@/lib/words";

export function WorkItemDetailPage() {
  const { itemId = "" } = useParams();
  const { me } = useAuth();
  const toast = useToast();
  const confirm = useConfirm();
  const { platform } = abilities(me);
  const got = useRpc(async (signal) => api.workItems.getWorkItem({ id: itemId }, { signal }), [itemId], { pollMs: 15000 });
  const crews = useRpc(async (signal) => (await api.crews.listCrews({}, { signal })).crews, []);
  const bots = useRpc(async (signal) => (await api.bots.listBots({ page: { pageSize: 200 } }, { signal })).bots, []);
  const integrationId = got.data?.item?.integrationId ?? "";
  const integration = useRpc(
    async (signal) => (integrationId ? (await api.integrations.getIntegration({ id: integrationId }, { signal })).integration : undefined),
    [integrationId],
    { enabled: !!integrationId },
  );
  const [busy, setBusy] = useState(false);

  if (!got.data?.item) return <DetailPending crumbs={[{ label: "Inbox", to: "/inbox" }, { label: "Item" }]} what="item" error={got.error} onRetry={got.reload} />;
  const w = got.data.item;
  const decisions = [...got.data.decisions].sort((a, b) => Number(b.decidedAt?.seconds ?? 0n) - Number(a.decidedAt?.seconds ?? 0n));
  const crewName = crews.data?.find((c) => c.id === w.crewId)?.name ?? w.crewId;
  const botId = (name: string) => bots.data?.find((b) => b.name === name)?.id;
  const botName = (name: string) => (name ? bots.data?.find((b) => b.name === name)?.spec?.displayName || name : "a bot");
  const links = w.links.map((l) => safeHttpsUrl(l)).filter((l): l is string => !!l);
  // Any member of the item's crew may act on it, and platform engineers (ADR 0021 decision 7).
  const role = crews.data?.find((c) => c.id === w.crewId)?.callerRole ?? CrewRole.UNSPECIFIED;
  const canAct = platform || role !== CrewRole.UNSPECIFIED;
  const ig = integration.data;
  const defaultBot = ig && ig.crewId === w.crewId ? ig.defaultBot : "";
  const acted = (message: string) => {
    toast(message, "success");
    got.reload();
  };

  const replay = async () => {
    const yes = await confirm("Replay this item? Workbench routes it again under the current rules and starts its bot, whatever happened to it before.", {
      confirmLabel: "Replay",
    });
    if (!yes) return;
    setBusy(true);
    try {
      await api.workItems.replayWorkItem({ id: w.id });
      toast("Replayed. The new routing decision is below.", "success");
      got.reload();
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="page app-detail">
      <Breadcrumbs items={[{ label: "Inbox", to: "/inbox" }, { label: w.title || w.externalId }]} />
      <header className="page-header">
        <div>
          <p className="muted small">
            {sourceLabel(w.source)} {w.kind} · <code>{w.externalId}</code>
          </p>
          <h1>{w.title || w.externalId}</h1>
          <p className="page-desc">
            Arrived <RelativeTime at={w.receivedAt} />
            {w.reporter && ` from ${w.reporter}`}
            {w.directedBy && ` · directed by ${personName(w.directedBy)}`}
          </p>
        </div>
        <div className="page-actions">
          {/* The list's words, so an item reads the same in both places. */}
          <Badge tone={INBOX_STATE_TONE[inboxState(w)]}>{stateLabel(w, botName)}</Badge>
          {canAct && w.status === "ignored" && bots.data && <WorkItemActions item={w} bots={bots.data} defaultBot={defaultBot} onDone={acted} />}
          {platform && (
            <Button icon={<RotateCcw size={16} />} busy={busy} onClick={() => void replay()}>
              Replay
            </Button>
          )}
        </div>
      </header>

      <WhyWaiting
        item={w}
        decision={decisions[0]}
        integration={ig}
        bots={bots.data ?? []}
        crewName={crews.data?.find((c) => c.id === decisions[0]?.crewId)?.name}
        onCreated={() => {
          got.reload();
          crews.reload();
          bots.reload();
        }}
      />
      {w.lastError && w.status !== "failed" && w.status !== "routed" && <ErrorBanner message={w.lastError} />}
      {canAct && w.status !== "ignored" && bots.data && <WorkItemActions key={`${w.status}:${defaultBot}`} item={w} bots={bots.data} defaultBot={defaultBot} onDone={acted} />}

      <div className="detail-grid">
        <section aria-labelledby="wi-about" className="section">
          <h2 id="wi-about">What arrived</h2>
          {w.body && <p className="wi-body">{w.body}</p>}
          <dl className="kv">
            {w.state && (
              <div>
                <dt>State at the source</dt>
                <dd>{w.state}</dd>
              </div>
            )}
            {w.project && (
              <div>
                <dt>Project</dt>
                <dd>{w.project}</dd>
              </div>
            )}
            {w.pipeline && (
              <div>
                <dt>Pipeline</dt>
                <dd>{w.pipeline}</dd>
              </div>
            )}
            {w.alertName && (
              <div>
                <dt>Alert</dt>
                <dd>{w.alertName}</dd>
              </div>
            )}
            {w.component && (
              <div>
                <dt>Component</dt>
                <dd>{w.component}</dd>
              </div>
            )}
            {w.mergeRequest && (
              <div>
                <dt>Merge request</dt>
                <dd>
                  <MergeRequestLine mr={w.mergeRequest} />
                </dd>
              </div>
            )}
            <div>
              <dt>Attempts</dt>
              <dd>{w.attempts}</dd>
            </div>
          </dl>
          {w.labels.length > 0 && (
            <ul className="chips" aria-label="Labels">
              {w.labels.map((l) => (
                <li key={l} className="chip chip-static">
                  {l}
                </li>
              ))}
            </ul>
          )}
          {links.length > 0 && (
            <div className="link-row">
              {links.map((l) => (
                <a key={l} href={l} target="_blank" rel="noopener noreferrer" className="lift">
                  <ExternalLink size={14} aria-hidden /> {l.replace(/^https:\/\//, "").split("/").slice(0, 3).join("/")}
                  <span className="sr-only"> (opens in a new tab)</span>
                </a>
              ))}
            </div>
          )}
        </section>
        <section aria-labelledby="wi-where" className="section">
          <h2 id="wi-where">Where it went</h2>
          <dl className="kv">
            <div>
              <dt>Crew</dt>
              <dd>{crewName || NONE}</dd>
            </div>
            <div>
              <dt>Bot</dt>
              <dd>{w.bot ? botId(w.bot) ? <Link to={`/bots/${botId(w.bot)}`}>{w.bot}</Link> : w.bot : NONE}</dd>
            </div>
            {w.integrationId && (
              <div>
                <dt>Integration</dt>
                <dd>
                  <Link to={`/integrations/${w.integrationId}`}>{ig?.name ?? w.integrationId}</Link> ·{" "}
                  <Link to={`/inbox?integration=${w.integrationId}`}>its items</Link>
                </dd>
              </div>
            )}
            <div>
              <dt>Last update</dt>
              <dd><RelativeTime at={w.updatedAt} /></dd>
            </div>
          </dl>
          {w.sessionId ? (
            <Link to={`/c/${w.sessionId}`} className="lift">
              <MessageSquare size={16} aria-hidden /> Open the session it started
            </Link>
          ) : (
            <p className="muted small">No session started.</p>
          )}
        </section>
      </div>

      <ItemGoals item={w} appId={ig?.appId || undefined} crews={crews.data ?? []} />

      {got.data.sessions.length > 0 && (
        <section aria-labelledby="wi-sessions" className="section">
          <h2 id="wi-sessions">Sessions</h2>
          <p className="muted small">The bot sessions that worked on it, oldest first.</p>
          <SessionChain sessions={got.data.sessions} />
        </section>
      )}

      {(w.kind === "merge_request" || w.kind === "comment") && <ReviewPanelSection itemId={w.id} />}

      <section aria-labelledby="wi-decisions" className="section">
        <h2 id="wi-decisions">Routing decisions</h2>
        {decisions.length === 0 && <p className="muted">Not routed yet.</p>}
        <ol className="audit-list">
          {decisions.map((d) => (
            <li key={d.id} className="audit-item">
              <span className="audit-dot" aria-hidden />
              <div className="audit-body">
                <p className="audit-summary">
                  {d.outcome === "routed" ? `Routed to ${d.bot || "a bot"}` : capitalize(d.outcome || "decided")}
                  {d.replay && (
                    <>
                      {" "}
                      <Badge tone="info">Replay</Badge>
                    </>
                  )}
                </p>
                {d.reason && <p className="small">{d.reason}</p>}
                <p className="muted small">
                  {d.rule ? (
                    <>
                      Rule <code>{d.rule}</code>
                    </>
                  ) : (
                    "No rule matched"
                  )}
                  {d.crewId && ` · ${crews.data?.find((c) => c.id === d.crewId)?.name ?? d.crewId}`} · rules <code>{d.rulesVersion}</code> · {fullTime(d.decidedAt)}
                </p>
              </div>
            </li>
          ))}
        </ol>
      </section>

      {got.data.rawPayload && (
        <section aria-labelledby="wi-raw" className="section">
          <details>
            <summary>
              <h2 id="wi-raw" className="inline-h">
                Payload as received
              </h2>
            </summary>
            <JsonView value={prettyJson(got.data.rawPayload)} label="Payload as received" />
          </details>
        </section>
      )}
    </div>
  );
}

/** The item's chain of bot sessions, oldest first, with the handoffs between them. */
export function SessionChain({ sessions }: { sessions: WorkItemSession[] }) {
  return (
    <ol className="chain-list" aria-label="Sessions, oldest first">
      {sessions.map((s, i) => {
        const bot = botLabel(s.bot, s.botDisplayName);
        const state = handoffState(s.state);
        return (
          <li key={s.sessionId || `${s.bot}-${i}`} className="chain-item">
            {s.handedOver && (
              <p className="muted small">
                Handed over by {botLabel(s.handedOver.fromBot, s.handedOver.fromBotDisplayName)} · {fullTime(s.handedOver.at)}
                {s.handedOver.note && `: ${s.handedOver.note}`}
              </p>
            )}
            <p>
              {s.sessionId ? <Link to={`/c/${s.sessionId}`}>{bot} session</Link> : <strong>{bot}</strong>}{" "}
              <Badge tone={STATE_TONE[state]}>{STATE_LABEL[state]}</Badge>
            </p>
            <p className="muted small">
              {state === "could_not_start" ? `Tried ${fullTime(s.startedAt)}` : `Started ${fullTime(s.startedAt)}`}
              {s.error && ` · ${s.error}`}
            </p>
            {s.next?.leftForPerson && (
              <p className="small">
                Left for a person{s.next.note && `: ${s.next.note}`}
              </p>
            )}
          </li>
        );
      })}
    </ol>
  );
}

function prettyJson(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text), null, 2);
  } catch {
    return text;
  }
}
