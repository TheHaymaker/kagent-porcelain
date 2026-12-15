import { useMemo, useState } from "react";
import type { JsonObject } from "@bufbuild/protobuf";
import { Plus, Trash2 } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { LibraryEntryKind, type LibraryEntry } from "@/gen/workbench/v1/library_pb";
import {
  connectorForm,
  connectorManifest,
  NEEDS_APPROVAL,
  nextSemver,
  parseManifest,
  SEMVER,
  starterManifest,
  starterSkillFile,
  VERSION_HOLDS,
  type ConnectorForm,
} from "@/library/logic";
import { Button, IconButton } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";

/**
 * Writes a new draft version: its semantic version, the kind's manifest as
 * JSON, and for a skill its SKILL.md. A connector is written in a form
 * instead (its address and tools), with Edit as JSON for the rest of its
 * manifest (T5-2). The server validates the manifest against the kind
 * (library/manifest.go) and its message is shown as it is, next to the
 * editor, so the writer can fix it and try again.
 */
export function VersionEditor({ entry, onClose, onCreated }: { entry: LibraryEntry; onClose: () => void; onCreated: () => void }) {
  const latest = entry.versions[0];
  const base = useMemo<JsonObject>(() => latest?.manifest ?? starterManifest(entry.kind, entry.name), [latest, entry.kind, entry.name]);
  const isConnector = entry.kind === LibraryEntryKind.MCP_SERVER;
  const [semver, setSemver] = useState(nextSemver(entry.versions));
  const [manifest, setManifest] = useState(() => JSON.stringify(base, null, 2));
  // A connector starts in the form; the JSON box holds the whole manifest while it's open.
  const [asJson, setAsJson] = useState(!isConnector);
  const [form, setForm] = useState<ConnectorForm>(() => connectorForm(base));
  const [skill, setSkill] = useState(latest?.files["SKILL.md"] ?? starterSkillFile(entry.name));
  const [busy, setBusy] = useState(false);
  const [localError, setLocalError] = useState<string>();
  const [serverError, setServerError] = useState<string>();
  const isSkill = entry.kind === LibraryEntryKind.SKILL;

  const save = async () => {
    setLocalError(undefined);
    setServerError(undefined);
    if (!SEMVER.test(semver.trim())) return setLocalError("Use a semantic version, like 1.2.0.");
    const parsed: { manifest?: JsonObject; error?: string } = asJson ? parseManifest(manifest) : { manifest: connectorManifest(parseManifest(manifest).manifest ?? base, form) };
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
  const switchToJson = () => {
    setManifest(JSON.stringify(connectorManifest(parseManifest(manifest).manifest ?? base, form), null, 2));
    setAsJson(true);
  };
  const switchToForm = () => {
    const parsed = parseManifest(manifest);
    if (parsed.error) return setLocalError(parsed.error);
    setLocalError(undefined);
    setForm(connectorForm(parsed.manifest ?? {}));
    setAsJson(false);
  };
  const setTool = (i: number, change: Partial<ConnectorForm["tools"][number]>) =>
    setForm((f) => ({ ...f, tools: f.tools.map((t, j) => (j === i ? { ...t, ...change } : t)) }));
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
        {VERSION_HOLDS[entry.kind]} It's saved as a draft. Nothing is published until it's submitted and approved.
      </p>
      {error && (
        <div className="banner banner-danger manifest-error" role="alert" id="manifest-error">
          <span>
            <strong>{serverError ? "Workbench didn't accept this version." : asJson ? "Check the manifest." : "Check the connector."}</strong> {error.replace(/^invalid: /, "")}
          </span>
        </div>
      )}
      <Field label="Version" hint="Semantic version: major.minor.patch.">
        {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={semver} onChange={(e) => setSemver(e.target.value)} />}
      </Field>
      {isConnector && !asJson && (
        <>
          <Field label="What it does">
            {(id) => <TextArea id={id} rows={2} value={form.description} onChange={(e) => setForm({ ...form, description: e.target.value })} />}
          </Field>
          <Field label="Address" hint="Where the connector runs, starting https://.">
            {(id, hintId) => (
              <TextInput id={id} aria-describedby={hintId} inputMode="url" spellCheck={false} value={form.url} onChange={(e) => setForm({ ...form, url: e.target.value })} />
            )}
          </Field>
          <fieldset className="ceiling-fieldset">
            <legend className="field-label">Tools</legend>
            <p className="muted small">Each action the connector offers. A tool that needs approval asks a person before every call.</p>
            <ul className="connector-tools">
              {form.tools.map((t, i) => (
                <li key={i} className="connector-tool">
                  <Field label="Tool name">
                    {(id) => <TextInput id={id} spellCheck={false} value={t.name} onChange={(e) => setTool(i, { name: e.target.value })} />}
                  </Field>
                  <Field label="What it does">{(id) => <TextInput id={id} value={t.description} onChange={(e) => setTool(i, { description: e.target.value })} />}</Field>
                  <Field label="Needs approval">
                    {(id) => (
                      <Select id={id} value={t.policyClass} onChange={(e) => setTool(i, { policyClass: e.target.value })}>
                        {NEEDS_APPROVAL.some((o) => o.value === t.policyClass) ? null : <option value={t.policyClass}>{t.policyClass}</option>}
                        {NEEDS_APPROVAL.map((o) => (
                          <option key={o.value} value={o.value}>
                            {o.label}
                          </option>
                        ))}
                      </Select>
                    )}
                  </Field>
                  <IconButton
                    label={`Remove tool ${t.name || i + 1}`}
                    disabled={form.tools.length === 1}
                    onClick={() => setForm((f) => ({ ...f, tools: f.tools.filter((_, j) => j !== i) }))}
                  >
                    <Trash2 size={16} aria-hidden />
                  </IconButton>
                </li>
              ))}
            </ul>
            <Button size="sm" icon={<Plus size={14} />} onClick={() => setForm((f) => ({ ...f, tools: [...f.tools, { name: "", description: "", policyClass: "ordinary" }] }))}>
              Add a tool
            </Button>
          </fieldset>
          <Button variant="link" onClick={switchToJson}>
            Edit as JSON
          </Button>
        </>
      )}
      {asJson && (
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
      )}
      {isConnector && asJson && (
        <Button variant="link" onClick={switchToForm}>
          Back to the form
        </Button>
      )}
      {isSkill && (
        <Field label="SKILL.md" hint="Starts with front matter naming the skill and saying when to use it.">
          {(id, hintId) => <TextArea id={id} aria-describedby={hintId} rows={8} className="mono" spellCheck={false} value={skill} onChange={(e) => setSkill(e.target.value)} />}
        </Field>
      )}
    </Dialog>
  );
}
