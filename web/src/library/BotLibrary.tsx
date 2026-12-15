/**
 * The bot library (P1.26): a bot's place in the Library on its detail page
 * (publish it; or, for a bot that came from the Library, what it follows,
 * pinning, and what changed between versions), and the dialog a library
 * bot entry uses to put the bot into a crew.
 */
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { BookOpen, Pin, Send } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { BotLibraryMode, BotStatus, type Bot, type BotLibraryOrigin, type PublishBotResponse } from "@/gen/workbench/v1/bots_pb";
import { LibraryScope, type LibraryEntry, type LibraryVersion } from "@/gen/workbench/v1/library_pb";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import { RadioTiles } from "@/ui/RadioTiles";
import { ErrorBanner } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { SEMVER } from "./logic";
import { RelativeTime } from "@/ui/RelativeTime";

/** The Library card on a bot's page. */
export function BotLibraryCard({ bot, canManage, onBot }: { bot: Bot; canManage: boolean; onBot: (b: Bot) => void }) {
  const origin = useRpc(async (signal) => (await api.bots.getBotLibraryOrigin({ botId: bot.id }, { signal })).origin ?? null, [bot.id]);
  const [publishing, setPublishing] = useState(false);
  const [sent, setSent] = useState<PublishBotResponse>();
  const o = origin.data;
  const retired = bot.status === BotStatus.RETIRED;

  return (
    <section aria-labelledby="library-title" className="card bot-card">
      <h2 id="library-title">Library</h2>
      {origin.error && <ErrorBanner message={origin.error} onRetry={origin.reload} />}
      {origin.data === null && (
        <>
          <p className="small">Not in the Library. Publish it so other crews can use or copy it.</p>
          {sent && (
            <p className="small">
              Version {sent.semver} is waiting on review.{" "}
              {sent.approvalId && <Link to={`/approvals/${sent.approvalId}?tab=mine`}>See its review</Link>}
              {" · "}
              <Link to={`/library/${sent.entryId}`}>Open in the Library</Link>
            </p>
          )}
          {canManage && !retired && (
            <Button size="sm" icon={<Send size={14} />} onClick={() => setPublishing(true)}>
              Publish to the Library
            </Button>
          )}
        </>
      )}
      {o && o.mode === BotLibraryMode.COPY && (
        <p className="small">
          Copied from <Link to={`/library/${o.entryId}`}>{o.entryName}</Link> {o.semver}. It's this crew's own bot now and doesn't follow new versions.
        </p>
      )}
      {o && o.mode === BotLibraryMode.USE && <UsedFrom origin={o} bot={bot} canManage={canManage && !retired} onPinned={(b, next) => (onBot(b), origin.setData(next))} />}
      {publishing && (
        <PublishDialog
          bot={bot}
          onClose={() => setPublishing(false)}
          onDone={(r) => {
            setPublishing(false);
            setSent(r);
          }}
        />
      )}
    </section>
  );
}

function UsedFrom({ origin: o, bot, canManage, onPinned }: { origin: BotLibraryOrigin; bot: Bot; canManage: boolean; onPinned: (b: Bot, o: BotLibraryOrigin) => void }) {
  const toast = useToast();
  const versions = useRpc(async (signal) => (await api.bots.listLibraryBotVersions({ entryId: o.entryId }, { signal })).versions, [o.entryId]);
  const [choice, setChoice] = useState(o.versionId);
  const [busy, setBusy] = useState(false);

  const pin = async (versionId: string) => {
    setBusy(true);
    try {
      const r = await api.bots.pinLibraryBot({ botId: bot.id, versionId });
      if (r.bot && r.origin) onPinned(r.bot, r.origin);
      toast(versionId ? `Pinned to ${r.origin?.semver}.` : "Follows the latest version again.", "success");
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <p className="small">
        <BookOpen size={14} aria-hidden /> Uses <Link to={`/library/${o.entryId}`}>{o.entryName}</Link> from the Library,{" "}
        {o.pinned ? (
          <>
            <strong>pinned to {o.semver}</strong>
            {o.latestSemver && o.latestSemver !== o.semver && <> (the latest is {o.latestSemver})</>}.
          </>
        ) : (
          <>
            at <strong>{o.semver}</strong>, and follows new versions.
          </>
        )}
      </p>
      <p className="small muted">A new version changes its goal, model and schedules. It keeps this crew's autonomy, run cap and tools: a new version never adds a tool.</p>
      {canManage && versions.data && versions.data.length > 0 && (
        <div className="lesson-actions">
          <Field label="Pin to a version">
            {(id) => (
              <Select id={id} value={choice} onChange={(e) => setChoice(e.target.value)}>
                {versions.data!.map((v) => (
                  <option key={v.versionId} value={v.versionId}>
                    {v.semver}
                  </option>
                ))}
              </Select>
            )}
          </Field>
          <Button size="sm" icon={<Pin size={14} />} busy={busy} disabled={o.pinned && choice === o.versionId} onClick={() => void pin(choice)}>
            Pin
          </Button>
          {o.pinned && (
            <Button size="sm" variant="ghost" busy={busy} onClick={() => void pin("")}>
              Follow the latest
            </Button>
          )}
        </div>
      )}
      {versions.error && <ErrorBanner message={versions.error} onRetry={versions.reload} />}
      {versions.data && versions.data.length > 0 && (
        <details>
          <summary className="small">What changed in each version</summary>
          <ul className="stack" aria-label="Library versions">
            {versions.data.map((v) => (
              <li key={v.versionId} className="small">
                <strong>{v.semver}</strong>
                {v.versionId === o.versionId && " (this bot)"}
                {v.publishedAt && <span className="muted"> · <RelativeTime at={v.publishedAt} /></span>}
                <ul>
                  {v.changes.map((c) => (
                    <li key={c}>{c}</li>
                  ))}
                </ul>
              </li>
            ))}
          </ul>
        </details>
      )}
    </>
  );
}

function PublishDialog({ bot, onClose, onDone }: { bot: Bot; onClose: () => void; onDone: (r: PublishBotResponse) => void }) {
  const [semver, setSemver] = useState("1.0.0");
  const [scope, setScope] = useState<"org" | "crew">("org");
  const [description, setDescription] = useState(bot.spec?.goal ?? "");
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const valid = SEMVER.test(semver.trim());

  const go = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const r = await api.bots.publishBot({
        botId: bot.id,
        semver: semver.trim(),
        scope: scope === "org" ? LibraryScope.ORGANISATION : LibraryScope.CREW,
        description: description.trim(),
        note: note.trim(),
      });
      onDone(r);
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
      title="Publish to the Library"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} disabled={!valid} onClick={() => void go()}>
            Send for review
          </Button>
        </>
      }
    >
      <p>
        The Library gets {bot.spec?.displayName || bot.name}'s definition: its goal, model, schedules, triggers and tools. Its lessons and this crew's agent namespace stay
        here. A reviewer approves each version before anyone can use it.
      </p>
      {error && <ErrorBanner message={error} />}
      <Field label="Version" hint="Like 1.2.0. Crews that use the bot follow each new version unless they pin one.">
        {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={semver} onChange={(e) => setSemver(e.target.value)} />}
      </Field>
      <RadioTiles
        label="Who can use it"
        value={scope}
        onChange={setScope}
        tiles={[
          { id: "org", title: "Every crew", description: "Organisation scope: the platform team reviews it." },
          { id: "crew", title: "This crew", description: "Crew scope: for this crew's own bots only." },
        ]}
      />
      <Field label="Description">{(id) => <TextArea id={id} rows={2} value={description} onChange={(e) => setDescription(e.target.value)} />}</Field>
      <Field label="Note for the reviewer (optional)">{(id) => <TextArea id={id} rows={2} value={note} onChange={(e) => setNote(e.target.value)} />}</Field>
    </Dialog>
  );
}

/** Puts a library bot into a crew: used (following new versions, or pinned to this one) or copied in. */
export function UseBotDialog({ entry, version, crews, onClose }: { entry: LibraryEntry; version: LibraryVersion; crews: { id: string; name: string }[]; onClose: () => void }) {
  const navigate = useNavigate();
  const toast = useToast();
  const [mode, setMode] = useState<"use" | "pin" | "copy">("use");
  const [crewId, setCrewId] = useState(crews[0]?.id ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();

  const go = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const r = await api.bots.useLibraryBot({ crewId, entryId: entry.id, versionId: mode === "use" ? "" : version.id, copy: mode === "copy" });
      const left = r.dropped.length ? ` Left out tools the crew may not use: ${r.dropped.join(", ")}.` : "";
      toast(`Added ${entry.name} as a draft.${left}`, "success");
      if (r.bot) navigate(`/bots/${r.bot.id}`);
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
      title={`Add ${entry.name} to a crew`}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} disabled={!crewId} onClick={() => void go()}>
            Add as a draft
          </Button>
        </>
      }
    >
      <p>The bot starts as a draft. It runs at the crew's own autonomy, never above the crew's ceiling, with only the tools the crew may use.</p>
      {error && <ErrorBanner message={error} />}
      {crews.length === 0 ? (
        <p className="muted">You don't maintain a crew to add it to.</p>
      ) : (
        <Field label="Crew">
          {(id) => (
            <Select id={id} value={crewId} onChange={(e) => setCrewId(e.target.value)}>
              {crews.map((c) => (
                <option key={c.id} value={c.id}>
                  {c.name}
                </option>
              ))}
            </Select>
          )}
        </Field>
      )}
      <RadioTiles
        label="How"
        value={mode}
        onChange={setMode}
        tiles={[
          { id: "use", title: "Use it", description: "Follows each new version, keeping the crew's autonomy and tools." },
          { id: "pin", title: `Use ${version.semver}`, description: "Stays on this version until someone pins another or lets it follow." },
          { id: "copy", title: "Copy it in", description: "The crew's own bot to change freely; it doesn't follow new versions." },
        ]}
      />
    </Dialog>
  );
}
