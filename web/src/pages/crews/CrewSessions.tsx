import { useState } from "react";
import { Link } from "react-router";
import { MessageSquare, Navigation, Unlink } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import type { Crew, CrewSession } from "@/gen/workbench/v1/crews_pb";
import { personName } from "@/lib/format";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, TextArea } from "@/ui/Field";
import { EmptyState, ErrorBanner, Skeleton } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { RelativeTime } from "@/ui/RelativeTime";

/** Where a crew session opens: with its read link when the creator minted one. */
export function crewSessionLink(s: CrewSession): string {
  return s.shareToken ? `/c/${s.sessionId}?share=${encodeURIComponent(s.shareToken)}` : `/c/${s.sessionId}`;
}

export function CrewSessions({ crew, maintainer }: { crew: Crew; maintainer: boolean }) {
  const { me } = useAuth();
  const toast = useToast();
  const sessions = useRpc(async (signal) => (await api.crews.listCrewSessions({ crewId: crew.id }, { signal })).sessions, [crew.id], { pollMs: 30000 });
  const [steering, setSteering] = useState<CrewSession>();

  return (
    <section aria-labelledby="sessions-title" className="section">
      <h2 id="sessions-title">Shared conversations</h2>
      <p className="muted small">
        Conversations members shared with the crew. Anyone in the crew can open one and steer it; the agent still acts as the person who started it,
        and the activity log records who steered.
      </p>
      {sessions.error && <ErrorBanner message={sessions.error} onRetry={sessions.reload} />}
      {sessions.loading && !sessions.data && <Skeleton lines={3} />}
      {sessions.data && sessions.data.length === 0 && (
        <EmptyState icon={<MessageSquare size={22} />} title="Nothing shared yet">
          Open one of your conversations and choose Share, then “Share with a crew”.
        </EmptyState>
      )}
      <ul className="list">
        {sessions.data?.map((s) => {
          const mine = s.creator?.id === me?.person?.id;
          return (
            <li key={s.sessionId} className="list-row static crew-session">
              <MessageSquare size={18} className="muted" aria-hidden />
              <span className="list-main">
                <SessionTitle session={s} />
                <span className="list-sub">
                  Started by {mine ? "you" : personName(s.creator)} · shared <RelativeTime at={s.addedAt} />
                  {s.addedBy && s.addedBy.id !== s.creator?.id ? ` by ${personName(s.addedBy)}` : ""}
                </span>
              </span>
              <span className="row-actions">
                <Link to={crewSessionLink(s)} className="btn btn-secondary btn-sm">
                  Open
                </Link>
                <Button size="sm" icon={<Navigation size={14} />} onClick={() => setSteering(s)}>
                  Steer
                </Button>
                {(mine || maintainer) && (
                  <Button
                    size="sm"
                    variant="ghost"
                    icon={<Unlink size={14} />}
                    onClick={async () => {
                      try {
                        await api.crews.unshareSessionFromCrew({ crewId: crew.id, sessionId: s.sessionId });
                        toast("No longer shared with the crew.", "success");
                        sessions.reload();
                      } catch (err) {
                        toast(friendlyError(err), "danger");
                      }
                    }}
                  >
                    Unshare
                  </Button>
                )}
              </span>
            </li>
          );
        })}
      </ul>
      {steering && <SteerDialog crew={crew} session={steering} onClose={() => setSteering(undefined)} />}
    </section>
  );
}

/** CrewSession carries no title, so the row reads the session's name. */
function SessionTitle({ session }: { session: CrewSession }) {
  const name = useRpc(async (signal) => (await api.sessions.getSession({ sessionId: session.sessionId }, { signal })).session?.name ?? "", [session.sessionId]);
  return <span className="list-title">{name.data || `Conversation with ${session.agent || "the builder"}`}</span>;
}

function SteerDialog({ crew, session, onClose }: { crew: Crew; session: CrewSession; onClose: () => void }) {
  const toast = useToast();
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const send = async () => {
    setBusy(true);
    setError(undefined);
    try {
      await api.crews.steerCrewSession({ crewId: crew.id, sessionId: session.sessionId, text: text.trim() });
      toast("Sent to the agent. It's in the conversation now.", "success");
      onClose();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog
      open
      onClose={onClose}
      title="Steer this conversation"
      footer={
        <>
          <Link to={crewSessionLink(session)} className="btn btn-ghost btn-md">
            Open it instead
          </Link>
          <Button variant="primary" busy={busy} disabled={!text.trim()} onClick={() => void send()}>
            Send
          </Button>
        </>
      }
    >
      <p className="muted small">
        Your message goes into {personName(session.creator)}'s conversation as a new turn. The agent acts as {personName(session.creator)}; Workbench
        records that you sent it for the {crew.name} crew.
      </p>
      {error && <ErrorBanner message={error} />}
      <Field label="What should the agent do?">
        {(id) => <TextArea id={id} rows={4} value={text} onChange={(e) => setText(e.target.value)} placeholder="e.g. Also add a test for refunds in a foreign currency." autoFocus />}
      </Field>
    </Dialog>
  );
}
