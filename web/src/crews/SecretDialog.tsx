import { useState } from "react";
import { Lock } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import type { CrewSecret } from "@/gen/workbench/v1/secrets_pb";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, TextInput } from "@/ui/Field";

const NAME = /^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$/;

export interface SecretDialogProps {
  open: boolean;
  crewId: string;
  crewName: string;
  /** The secret whose value is being replaced; leave out to add one. */
  replacing?: CrewSecret;
  /** A name and purpose to start from, e.g. from a connector's link. */
  suggestedName?: string;
  suggestedPurpose?: string;
  onClose: () => void;
  onSaved: (secret: CrewSecret, replaced: boolean) => void;
}

/**
 * The one place a secret is typed (P4.4): a password field that goes straight
 * to the server. The value is never shown again, kept in the page, or sent
 * anywhere else.
 */
export function SecretDialog({ open, crewId, crewName, replacing, suggestedName = "", suggestedPurpose = "", onClose, onSaved }: SecretDialogProps) {
  const [name, setName] = useState("");
  const [purpose, setPurpose] = useState("");
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();

  // Each opening starts clean, and closing drops what was typed. This is
  // done while rendering, not in an effect, so the dialog's first frame
  // already has the suggested name rather than flashing empty fields.
  const opening = open ? JSON.stringify([replacing?.name ?? null, replacing?.purpose ?? null, suggestedName, suggestedPurpose]) : "";
  const [shownFor, setShownFor] = useState("");
  if (opening !== shownFor) {
    setShownFor(opening);
    setName(open ? (replacing?.name ?? suggestedName) : "");
    setPurpose(open ? (replacing?.purpose ?? suggestedPurpose) : "");
    setValue("");
    setError(undefined);
    setBusy(false);
  }

  const nameOk = NAME.test(name);
  const ready = nameOk && value.trim() !== "" && !busy;

  async function save() {
    if (!ready) return;
    setBusy(true);
    setError(undefined);
    try {
      const res = await api.secrets.putCrewSecret({ crewId, name, value, purpose });
      setValue("");
      if (res.secret) onSaved(res.secret, res.replaced);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onClose();
      }}
      title={replacing ? `Replace ${replacing.name}` : "Add a secret"}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant="primary" icon={<Lock size={16} />} onClick={() => void save()} disabled={!ready} busy={busy}>
            {replacing ? "Replace secret" : "Store secret"}
          </Button>
        </>
      }
    >
      <form
        className="secret-form"
        autoComplete="off"
        onSubmit={(e) => {
          e.preventDefault();
          void save();
        }}
      >
        <p className="small">
          {replacing
            ? "The new value takes the place of the old one. Workbench can't show you either."
            : `Stored encrypted for ${crewName}. Once it's stored, nobody can read it back here, including you.`}
        </p>
        <Field
          label="Name"
          hint={replacing ? "A secret keeps its name; what uses it finds it by name." : "Lowercase letters, digits and hyphens. A connector's setup tells you which name it expects."}
        >
          {(id, hintId) => (
            <TextInput
              id={id}
              aria-describedby={hintId}
              aria-invalid={name !== "" && !nameOk ? true : undefined}
              className="mono"
              value={name}
              onChange={(e) => setName(e.target.value.trim().toLowerCase())}
              disabled={busy || !!replacing}
              placeholder="crm-lookup-upstream"
              spellCheck={false}
              autoCapitalize="none"
              required
              {...(replacing ? {} : { "data-autofocus": true })}
            />
          )}
        </Field>
        <Field label="What it's for (optional)" hint="Which system, and what the key can do. Don't put the secret here.">
          {(id, hintId) => (
            <TextInput id={id} aria-describedby={hintId} value={purpose} maxLength={200} onChange={(e) => setPurpose(e.target.value)} disabled={busy} placeholder="Read-only key for the CRM" />
          )}
        </Field>
        <Field label="Secret" hint="The password, token or key, on one line. It's hidden as you type or paste.">
          {(id, hintId) => (
            <TextInput
              id={id}
              aria-describedby={hintId}
              type="password"
              value={value}
              onChange={(e) => setValue(e.target.value)}
              disabled={busy}
              autoComplete="new-password"
              spellCheck={false}
              required
              {...(replacing ? { "data-autofocus": true } : {})}
            />
          )}
        </Field>
        {/* Enter in a field submits. */}
        <button type="submit" hidden disabled={!ready} />
        {error && (
          <p className="banner banner-danger" role="alert">
            <span>{error}</span>
          </p>
        )}
      </form>
    </Dialog>
  );
}
