import { useMemo, useState } from "react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { LibraryEntryKind, type LibraryEntry } from "@/gen/workbench/v1/library_pb";
import { KIND_LABEL, nextSemver, parseManifest, SEMVER, starterManifest, starterSkillFile } from "@/library/logic";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, TextArea, TextInput } from "@/ui/Field";

/**
 * Writes a new draft version: its semantic version, the kind's manifest as
 * JSON, and for a skill its SKILL.md. The server validates the manifest
 * against the kind (library/manifest.go) and its message is shown as it is,
 * next to the editor, so the writer can fix it and try again.
 */
export function VersionEditor({ entry, onClose, onCreated }: { entry: LibraryEntry; onClose: () => void; onCreated: () => void }) {
  const latest = entry.versions[0];
  const initialManifest = useMemo(() => JSON.stringify(latest?.manifest ?? starterManifest(entry.kind, entry.name), null, 2), [latest, entry.kind, entry.name]);
  const [semver, setSemver] = useState(nextSemver(entry.versions));
  const [manifest, setManifest] = useState(initialManifest);
  const [skill, setSkill] = useState(latest?.files["SKILL.md"] ?? starterSkillFile(entry.name));
  const [busy, setBusy] = useState(false);
  const [localError, setLocalError] = useState<string>();
  const [serverError, setServerError] = useState<string>();
  const isSkill = entry.kind === LibraryEntryKind.SKILL;

  const save = async () => {
    setLocalError(undefined);
    setServerError(undefined);
    if (!SEMVER.test(semver.trim())) return setLocalError("Use a semantic version, like 1.2.0.");
    const parsed = parseManifest(manifest);
    if (parsed.error) return setLocalError(parsed.error);
    const files = isSkill ? { ...(latest?.files ?? {}), "SKILL.md": skill } : { ...(latest?.files ?? {}) };
    setBusy(true);
    try {
      await api.library.createLibraryVersion({ entryId: entry.id, semver: semver.trim(), manifest: parsed.manifest, files });
      onCreated();
      onClose();
    } catch (err) {
      setServerError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  const error = localError ?? serverError;
  return (
    <Dialog
      open
      onClose={onClose}
      title={`New version of ${entry.name}`}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} onClick={() => void save()}>
            Save draft
          </Button>
        </>
      }
    >
      <p className="muted small">
        A {KIND_LABEL[entry.kind].toLowerCase()} manifest. It's saved as a draft; nothing is published until it's submitted and approved.
      </p>
      {error && (
        <div className="banner banner-danger manifest-error" role="alert" id="manifest-error">
          <span>
            <strong>{serverError ? "Workbench didn't accept this version." : "Check the manifest."}</strong> {error.replace(/^invalid: /, "")}
          </span>
        </div>
      )}
      <Field label="Version" hint="Semantic version: major.minor.patch.">
        {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={semver} onChange={(e) => setSemver(e.target.value)} />}
      </Field>
      <Field label="Manifest (JSON)">
        {(id) => (
          <TextArea
            id={id}
            rows={14}
            className="mono manifest-input"
            spellCheck={false}
            aria-invalid={!!error || undefined}
            aria-describedby={error ? "manifest-error" : undefined}
            value={manifest}
            onChange={(e) => setManifest(e.target.value)}
          />
        )}
      </Field>
      {isSkill && (
        <Field label="SKILL.md" hint="Starts with front matter naming the skill and saying when to use it.">
          {(id, hintId) => <TextArea id={id} aria-describedby={hintId} rows={8} className="mono" spellCheck={false} value={skill} onChange={(e) => setSkill(e.target.value)} />}
        </Field>
      )}
    </Dialog>
  );
}
