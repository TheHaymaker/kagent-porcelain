import { useState } from "react";
import { Check, Link2, Trash2, Users } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { fullTime } from "@/lib/format";
import { Button } from "@/ui/Button";
import { CopyButton } from "@/ui/CopyButton";
import { Dialog } from "@/ui/Dialog";
import { ErrorBanner, Skeleton } from "@/ui/States";
import { useToast } from "@/ui/Toast";

const WEEK_SECONDS = 7n * 24n * 3600n;

/** The link a share token opens; ConversationPage stores the token for the A2A client. */
export function shareLink(sessionId: string, token: string): string {
  return `${window.location.origin}/c/${sessionId}?share=${encodeURIComponent(token)}`;
}

export function ShareDialog({ sessionId, open, onClose, canShareWithCrew = false }: { sessionId: string; open: boolean; onClose: () => void; canShareWithCrew?: boolean }) {
  const toast = useToast();
  const shares = useRpc(async (signal) => (await api.sessions.listSessionShares({ sessionId }, { signal })).shares, [sessionId], {
    enabled: open,
  });
  const [link, setLink] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();

  const create = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const response = await api.sessions.createSessionShare({ sessionId, ttl: { seconds: WEEK_SECONDS, nanos: 0 } });
      setLink(shareLink(sessionId, response.token));
      shares.reload();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog open={open} onClose={onClose} title="Share this conversation">
      <p className="muted">
        Anyone signed in to Workbench with the link can read this conversation for 7 days. They can't send messages or approve anything.
      </p>
      {error && <ErrorBanner message={error} />}
      {link ? (
        <div className="share-link">
          <input className="input" readOnly value={link} aria-label="Share link" onFocus={(e) => e.currentTarget.select()} />
          <CopyButton text={link} />
        </div>
      ) : (
        <Button variant="primary" icon={<Link2 size={16} />} busy={busy} onClick={() => void create()}>
          Create link
        </Button>
      )}
      {canShareWithCrew && <CrewShare sessionId={sessionId} open={open} />}
      <h3 className="subhead">Active links</h3>
      {shares.loading && <Skeleton lines={2} />}
      {shares.error && <ErrorBanner message={shares.error} onRetry={shares.reload} />}
      {shares.data && shares.data.length === 0 && <p className="muted small">No links yet.</p>}
      <ul className="list compact">
        {shares.data?.map((share) => (
          <li key={share.id} className="list-row static">
            <Link2 size={16} className="muted" aria-hidden />
            <span className="list-main">
              <span className="list-title">Link created {fullTime(share.createdAt)}</span>
              <span className="list-sub">Expires {fullTime(share.expiresAt)}</span>
            </span>
            <Button
              size="sm"
              variant="ghost"
              icon={<Trash2 size={16} />}
              aria-label={`Revoke the link created ${fullTime(share.createdAt)}`}
              onClick={async () => {
                try {
                  await api.sessions.revokeSessionShare({ shareId: share.id });
                  toast("Link revoked. It no longer opens the conversation.", "success");
                  shares.reload();
                } catch (err) {
                  setError(friendlyError(err));
                }
              }}
            >
              Revoke
            </Button>
          </li>
        ))}
      </ul>
    </Dialog>
  );
}

const CREW_LINK_SECONDS = 30n * 24n * 3600n;

/**
 * Shares the conversation with a crew the person belongs to: every member can
 * then find it on the crew's page and send messages into it. Only the person
 * who started it may (the server checks). Reading it is separate: kagent keeps
 * a conversation to its creator, so members read it only through a read link
 * (a kagent share token) the creator includes. Without one they can send
 * messages but can't read the conversation.
 */
function CrewShare({ sessionId, open }: { sessionId: string; open: boolean }) {
  const crews = useRpc(async (signal) => (await api.crews.listCrews({ mine: true }, { signal })).crews, [], { enabled: open });
  const [withLink, setWithLink] = useState(true);
  if (!crews.data || crews.data.length === 0) return null;
  return (
    <section className="crew-share" aria-labelledby="crew-share-title">
      <h3 id="crew-share-title" className="subhead">
        Share with a crew
      </h3>
      <p className="muted small">
        Crew members find this conversation on the crew's page and can send messages into it. The agent still acts as you, and Activity records who sent
        each message.
      </p>
      <label className="radio">
        <input type="checkbox" checked={withLink} onChange={(e) => setWithLink(e.target.checked)} /> Also let members read it, with a read link that lasts 30 days
      </label>
      <p className="muted small">
        Without the link, members can send messages but can't read the conversation. When the link ends, stop sharing and share again to make a new one.
      </p>
      <ul className="list compact">
        {crews.data.map((crew) => (
          <CrewShareRow key={crew.id} crewId={crew.id} name={crew.name} sessionId={sessionId} withLink={withLink} />
        ))}
      </ul>
    </section>
  );
}

function CrewShareRow({ crewId, name, sessionId, withLink }: { crewId: string; name: string; sessionId: string; withLink: boolean }) {
  const shared = useRpc(async (signal) => (await api.crews.listCrewSessions({ crewId }, { signal })).sessions.some((s) => s.sessionId === sessionId), [crewId, sessionId]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const toggle = async () => {
    setBusy(true);
    setError(undefined);
    try {
      if (shared.data) {
        await api.crews.unshareSessionFromCrew({ crewId, sessionId });
      } else {
        const token = withLink ? (await api.sessions.createSessionShare({ sessionId, ttl: { seconds: CREW_LINK_SECONDS, nanos: 0 } })).token : "";
        await api.crews.shareSessionToCrew({ crewId, sessionId, shareToken: token });
      }
      shared.reload();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <li className="list-row static">
      <Users size={16} className="muted" aria-hidden />
      <span className="list-main">
        <span className="list-title">{name}</span>
        {error ? <span className="list-sub tone-danger">{error}</span> : shared.data && <span className="list-sub">Shared with the crew</span>}
      </span>
      {shared.data !== undefined && (
        <Button size="sm" variant={shared.data ? "ghost" : "secondary"} icon={shared.data ? undefined : <Check size={16} />} busy={busy} onClick={() => void toggle()}>
          {shared.data ? "Stop sharing" : "Share"}
        </Button>
      )}
    </li>
  );
}
