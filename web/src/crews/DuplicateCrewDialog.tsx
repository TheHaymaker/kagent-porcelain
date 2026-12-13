import { useState } from "react";
import { Link } from "react-router";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import type { Crew, DuplicateCrewResponse } from "@/gen/workbench/v1/crews_pb";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, TextInput } from "@/ui/Field";
import { ErrorBanner } from "@/ui/States";

/** What a copy takes and leaves (P1.27), as DuplicateCrew does it. */
export const COPIES = "Bots (with their autonomy, caps and on/off state), tool grants, the autonomy ceiling, the budget, and each integration's default bot, label filter and handoff comments.";
export const LEAVES = "Secrets, tokens, the model gateway key, integrations' credentials and webhooks, and all history: work items, conversations, runs and the audit trail.";

/**
 * Duplicate a crew (P1.27): the copy is a new crew, set up like any other,
 * with the source's bots and settings and none of its secrets or history.
 * Platform engineers only, as for creating a crew.
 */
export function DuplicateCrewDialog({ crew, open, onClose }: { crew: Crew; open: boolean; onClose: () => void }) {
  const [slug, setSlug] = useState(`${crew.slug}-copy`);
  const [name, setName] = useState(`${crew.name} (copy)`);
  const [members, setMembers] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [done, setDone] = useState<DuplicateCrewResponse>();

  const close = () => {
    setDone(undefined);
    setError(undefined);
    onClose();
  };
  const save = async () => {
    setBusy(true);
    setError(undefined);
    try {
      setDone(await api.crews.duplicateCrew({ id: crew.id, slug: slug.trim(), name: name.trim(), includeMembers: members }));
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  if (done?.crew) {
    const copy = done.crew;
    return (
      <Dialog
        open={open}
        onClose={close}
        title={`${copy.name} is ready`}
        footer={
          <>
            <Button variant="ghost" onClick={close}>
              Close
            </Button>
            <Link className="btn btn-primary" to={`/crews/${copy.id}`} onClick={close}>
              Open {copy.name}
            </Link>
          </>
        }
      >
        <p>
          {done.bots.length > 0 ? `Copied ${done.bots.length === 1 ? "1 bot" : `${done.bots.length} bots`}: ${done.bots.join(", ")}.` : "No bots were copied."}
        </p>
        {done.integrations.length > 0 && (
          <p>
            {done.integrations.join(", ")} {done.integrations.length === 1 ? "is" : "are"} copied but turned off: add a credential to connect{" "}
            {done.integrations.length === 1 ? "it" : "them"}.
          </p>
        )}
        {done.notCopied.length > 0 && (
          <>
            <p className="field-label">Not copied</p>
            <ul>
              {done.notCopied.map((n) => (
                <li key={n}>{n}</li>
              ))}
            </ul>
          </>
        )}
      </Dialog>
    );
  }

  return (
    <Dialog
      open={open}
      onClose={close}
      title={`Duplicate ${crew.name}`}
      footer={
        <>
          <Button variant="ghost" onClick={close}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} disabled={!slug.trim() || !name.trim()} onClick={() => void save()}>
            Duplicate
          </Button>
        </>
      }
    >
      {error && <ErrorBanner message={error} />}
      <Field label="Name">{(id) => <TextInput id={id} value={name} onChange={(e) => setName(e.target.value)} data-autofocus />}</Field>
      <Field label="Short name" hint="Lowercase letters, digits and hyphens. The crew's namespace is crew-<short name>.">
        {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={slug} onChange={(e) => setSlug(e.target.value)} />}
      </Field>
      <label className="radio">
        <input type="checkbox" checked={members} onChange={(e) => setMembers(e.target.checked)} /> Copy the members too
      </label>
      <p className="page-desc">Copies: {COPIES}</p>
      <p className="page-desc">Leaves out: {LEAVES}</p>
    </Dialog>
  );
}
