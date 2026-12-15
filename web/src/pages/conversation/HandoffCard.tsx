import { useState } from "react";
import { Link } from "react-router";
import { ArrowRight, CornerUpLeft, Forward, Inbox, UserRound } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { botLabel, handoffLive, handoffState, handoffTarget, inboxLink, STATE_LABEL, STATE_TONE } from "@/conversation/handoff";
import type { GetSessionHandoffsResponse, SessionHandoff } from "@/gen/workbench/v1/ingest_pb";
import { fullTime } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { RelativeTime } from "@/ui/RelativeTime";

/** How often the card looks again while the next session starts or runs. */
export const HANDOFF_POLL_MS = 5000;

/**
 * The work item handoffs around a session. While the next session is starting
 * or running, look again now and then (as the page does for its app).
 */
export function useSessionHandoffs(sessionId: string) {
  const [live, setLive] = useState(false);
  const got = useRpc<GetSessionHandoffsResponse | null>(
    async (signal) => {
      try {
        const res = await api.workItems.getSessionHandoffs({ sessionId }, { signal });
        setLive(handoffLive(res.next));
        return res;
      } catch (err) {
        // A conversation that is not a bot's, or an item the reader may not
        // see: no card.
        if (signal.aborted) throw err;
        setLive(false);
        return null;
      }
    },
    [sessionId],
    { enabled: !!sessionId, pollMs: live ? HANDOFF_POLL_MS : undefined },
  );
  return got.data ?? undefined;
}

/** "Handed to <Bot>": where this session's work item went, and how the next session is doing. */
export function HandedToCard({ handoff, workItemId }: { handoff: SessionHandoff; workItemId: string }) {
  const target = handoffTarget(handoff, workItemId);
  if (handoff.leftForPerson) {
    return (
      <section className="handoff-card" aria-label="Left for a person">
        <div className="handoff-head">
          <UserRound size={18} aria-hidden />
          <h2 className="handoff-title">Left for a person</h2>
        </div>
        {handoff.note && <p className="handoff-note">{handoff.note}</p>}
        <p className="muted small">
          {botLabel(handoff.fromBot, handoff.fromBotDisplayName)} left it <time title={fullTime(handoff.at)}><RelativeTime at={handoff.at} /></time>. The
          crew's maintainers were told.
        </p>
        <Link to={target.to} className="lift handoff-link">
          <Inbox size={16} aria-hidden /> {target.label}
        </Link>
      </section>
    );
  }
  const bot = botLabel(handoff.toBot, handoff.toBotDisplayName);
  const state = handoffState(handoff.toState);
  return (
    <section className="handoff-card" aria-label={`Handed to ${bot}`}>
      <div className="handoff-head">
        <Forward size={18} aria-hidden />
        <h2 className="handoff-title">Handed to {bot}</h2>
        <Badge tone={STATE_TONE[state]}>{STATE_LABEL[state]}</Badge>
      </div>
      {handoff.note && <p className="handoff-note">{handoff.note}</p>}
      <p className="muted small">
        Handed over <time title={fullTime(handoff.at)}><RelativeTime at={handoff.at} /></time>
      </p>
      {target.note && (
        <p className="small" role="status">
          {target.note}
          {state === "could_not_start" && handoff.toError && <span className="muted"> ({handoff.toError})</span>}
        </p>
      )}
      <Link to={target.to} className="lift handoff-link">
        {handoff.toSessionId ? <ArrowRight size={16} aria-hidden /> : <Inbox size={16} aria-hidden />} {target.label}
      </Link>
    </section>
  );
}

/** "Handed over by <Bot>": the session this one took the work item from. */
export function HandedOverCard({ handoff, workItemId }: { handoff: SessionHandoff; workItemId: string }) {
  const bot = botLabel(handoff.fromBot, handoff.fromBotDisplayName);
  return (
    <section className="handoff-card is-reverse" aria-label={`Handed over by ${bot}`}>
      <div className="handoff-head">
        <CornerUpLeft size={18} aria-hidden />
        <h2 className="handoff-title">Handed over by {bot}</h2>
      </div>
      {handoff.note && <p className="handoff-note">{handoff.note}</p>}
      <p className="muted small">
        <time title={fullTime(handoff.at)}><RelativeTime at={handoff.at} /></time>
        {" · "}
        <Link to={inboxLink(handoff.workItemId || workItemId)}>the work item</Link>
      </p>
      {handoff.fromSessionId && (
        <Link to={`/c/${handoff.fromSessionId}`} className="lift handoff-link">
          <CornerUpLeft size={16} aria-hidden /> Open {bot} session
        </Link>
      )}
    </section>
  );
}
