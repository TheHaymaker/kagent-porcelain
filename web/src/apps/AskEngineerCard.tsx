import { useState } from "react";
import { Wrench } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { AppOrigin, AppStatus, type App, type AppHandoff } from "@/gen/workbench/v1/apps_pb";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea } from "@/ui/Field";
import { ErrorBanner, Loading } from "@/ui/States";

/** The longest note the server takes with an ask. */
export const MAX_ASK_NOTE = 2000;

/** Apps a person can ask an engineer about: ones Workbench built that they own and haven't archived. */
export function askable(apps: readonly App[], myId: string | undefined): App[] {
  return apps.filter((a) => a.origin !== AppOrigin.LINKED && a.status !== AppStatus.ARCHIVED && !!myId && a.owner?.id === myId);
}

/**
 * "Ask an engineer" (P5.4, requirement 35), the card at the bottom of
 * Made: one action puts an app, its repository and its goal history in an
 * engineering crew's Inbox. The maker keeps the app.
 */
export function AskEngineerCard({ apps, myId, onAsked }: { apps: readonly App[]; myId: string | undefined; onAsked: (handoff: AppHandoff, app: App) => void }) {
  const [open, setOpen] = useState(false);
  const mine = askable(apps, myId);
  return (
    <section className="card ask-engineer" aria-labelledby="ask-engineer-title">
      <span className="ask-engineer-icon" aria-hidden>
        <Wrench size={20} />
      </span>
      <div className="ask-engineer-text">
        <h2 id="ask-engineer-title">Ask an engineer</h2>
        <p className="muted">
          Stuck, or has an app outgrown what you can change yourself? Hand it to an engineering crew. It lands in their Inbox with its repository and
          everything you asked for so far. The app stays yours.
        </p>
      </div>
      <Button onClick={() => setOpen(true)} disabled={mine.length === 0} title={mine.length === 0 ? "You have no apps of your own to ask about yet." : undefined}>
        Ask an engineer
      </Button>
      <AskEngineerDialog
        open={open}
        apps={mine}
        onClose={() => setOpen(false)}
        onAsked={(h, app) => {
          setOpen(false);
          onAsked(h, app);
        }}
      />
    </section>
  );
}

function AskEngineerDialog({ open, apps, onClose, onAsked }: { open: boolean; apps: App[]; onClose: () => void; onAsked: (handoff: AppHandoff, app: App) => void }) {
  const crews = useRpc(async (signal) => (await api.apps.listEngineerCrews({}, { signal })).crews, [open], { enabled: open });
  const [appId, setAppId] = useState("");
  const [crewId, setCrewId] = useState("");
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const app = apps.find((a) => a.id === appId) ?? apps[0];
  const list = crews.data ?? [];
  const crew = list.find((c) => c.id === crewId) ?? list[0];

  const ask = async () => {
    if (!app || !crew) return;
    setBusy(true);
    setError(undefined);
    try {
      const { handoff } = await api.apps.requestEngineerHelp({ appId: app.id, crewId: crew.id, note: note.trim() });
      setNote("");
      if (handoff) onAsked(handoff, app);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title="Ask an engineer"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} disabled={!app || !crew} onClick={() => void ask()}>
            Send to their Inbox
          </Button>
        </>
      }
    >
      <p>The crew gets one item in its Inbox with the app, its repository and its goal history. Someone there picks it up; nothing about your app changes.</p>
      {error && <ErrorBanner message={error} />}
      {crews.error && <ErrorBanner message={crews.error} onRetry={crews.reload} />}
      {!crews.data && !crews.error && <Loading label="Loading crews" />}
      {crews.data && list.length === 0 && <p className="muted">There is no engineering crew to ask yet. A platform engineer creates crews under Crews.</p>}
      {app && crew && (
        <>
          <Field label="App">
            {(id) => (
              <Select id={id} value={app.id} onChange={(e) => setAppId(e.target.value)}>
                {apps.map((a) => (
                  <option key={a.id} value={a.id}>
                    {a.name}
                  </option>
                ))}
              </Select>
            )}
          </Field>
          <Field label="Crew" hint={crew.description || undefined}>
            {(id, hintId) => (
              <Select id={id} aria-describedby={hintId} value={crew.id} onChange={(e) => setCrewId(e.target.value)}>
                {list.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name}
                  </option>
                ))}
              </Select>
            )}
          </Field>
          <Field label="What do you need help with? (optional)">
            {(id) => (
              <TextArea id={id} rows={3} maxLength={MAX_ASK_NOTE} value={note} onChange={(e) => setNote(e.target.value)} placeholder="What is going wrong, or what you want it to do." />
            )}
          </Field>
        </>
      )}
    </Dialog>
  );
}
