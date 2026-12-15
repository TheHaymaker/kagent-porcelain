/**
 * A connector's listing (P4.7): who may use it, what a test call to each tool
 * returned, and the secret it needs. The secret lives in the crew's secret
 * store (P4.4); this screen links there and never shows or takes a value.
 */
import { useState } from "react";
import { CircleCheck, KeyRound, Lock, TriangleAlert } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { LibraryScope, LibraryToolCheckOutcome, type LibraryConnectorSecret, type LibraryEntry, type LibraryVersion } from "@/gen/workbench/v1/library_pb";
import { personName } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button, ButtonLink } from "@/ui/Button";
import { ErrorBanner } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { originHost, secretLink, TOOL_CHECK_LABEL, TOOL_CHECK_TONE, toolRows, toolSummary, VERSION_STATUS_LABEL, whoMayUse } from "./logic";
import { RelativeTime } from "@/ui/RelativeTime";
import { NONE } from "@/lib/words";

interface CrewOption {
  id: string;
  name: string;
}

export function ConnectorPanel({
  entry,
  version,
  myCrews,
  crewName,
  onChanged,
}: {
  entry: LibraryEntry;
  version?: LibraryVersion;
  /** The crews the viewer could share it with. */
  myCrews: CrewOption[];
  crewName: (id: string) => string;
  onChanged: () => void;
}) {
  return (
    <div className="connector-panel">
      <WhoMayUse entry={entry} myCrews={myCrews} crewName={crewName} onChanged={onChanged} />
      {version ? (
        <>
          <ToolChecks version={version} />
          <Secrets entry={entry} version={version} crewName={crewName} />
        </>
      ) : (
        <p className="muted small">Tool tests and the secret appear here once the connector has a version.</p>
      )}
    </div>
  );
}

function WhoMayUse({ entry, myCrews, crewName, onChanged }: { entry: LibraryEntry; myCrews: CrewOption[]; crewName: (id: string) => string; onChanged: () => void }) {
  const toast = useToast();
  const current = entry.scope === LibraryScope.CREW ? `crew:${entry.scopeId}` : entry.scope === LibraryScope.ORGANISATION ? "org:" : "personal:";
  const [picked, setPicked] = useState(current);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const editable = entry.callerMayEdit && entry.scopeMayChange;

  // The crew it is in now stays a choice even if the viewer isn't in it.
  const crews = [...myCrews];
  if (entry.scope === LibraryScope.CREW && !crews.some((c) => c.id === entry.scopeId)) crews.unshift({ id: entry.scopeId, name: crewName(entry.scopeId) });
  const options = [
    { key: "personal:", scope: LibraryScope.PERSONAL, scopeId: "", ...whoMayUse(LibraryScope.PERSONAL) },
    ...crews.map((c) => ({ key: `crew:${c.id}`, scope: LibraryScope.CREW, scopeId: c.id, ...whoMayUse(LibraryScope.CREW, c.name) })),
    { key: "org:", scope: LibraryScope.ORGANISATION, scopeId: "", ...whoMayUse(LibraryScope.ORGANISATION) },
  ];
  const shown = editable ? options : options.filter((o) => o.key === current);

  const save = async () => {
    const choice = options.find((o) => o.key === picked);
    if (!choice) return;
    setBusy(true);
    setError(undefined);
    try {
      await api.library.changeLibraryEntryScope({ id: entry.id, scope: choice.scope, scopeId: choice.scopeId });
      toast(`${entry.name} is now for: ${choice.label}.`, "success");
      onChanged();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section aria-labelledby="who-title" className="section">
      <h2 id="who-title">Who may use it</h2>
      {error && <ErrorBanner message={error} />}
      <fieldset className="who-may-use" disabled={!editable || busy}>
        <legend className="sr-only">Who may use {entry.name}</legend>
        {shown.map((o) => (
          <label key={o.key} className={`choice who-choice ${picked === o.key ? "is-checked" : ""}`}>
            <input type="radio" name="who-may-use" value={o.key} checked={picked === o.key} onChange={() => setPicked(o.key)} />
            <span>
              <span className="who-label">{o.label}</span>
              <span className="who-detail muted small">{o.detail}</span>
            </span>
          </label>
        ))}
      </fieldset>
      {editable ? (
        <div className="who-actions">
          <Button variant="primary" size="sm" busy={busy} disabled={picked === current} onClick={() => void save()}>
            Save who may use it
          </Button>
          <span className="muted small">You can change this until a version is sent for review. Publishing is reviewed in every case.</span>
        </div>
      ) : (
        <p className="muted small">
          {entry.scopeMayChange
            ? "Only its owner can change this."
            : "This was fixed when a version was sent for review, because a review is for one audience. To share it differently, add a new connector."}
        </p>
      )}
    </section>
  );
}

function ToolChecks({ version }: { version: LibraryVersion }) {
  const rows = toolRows(version);
  return (
    <section aria-labelledby="tools-title" className="section">
      <h2 id="tools-title">Tools</h2>
      <p className="muted small">
        Version {version.semver} ({VERSION_STATUS_LABEL[version.status].toLowerCase()}). {toolSummary(rows)} The tester calls each tool for real and records what came back.
      </p>
      {rows.length > 0 && (
        <div className="table-scroll">
          <table className="table tool-checks">
            <thead>
              <tr>
                <th scope="col">Tool</th>
                <th scope="col">Last test</th>
                <th scope="col">What came back</th>
                <th scope="col">Tested</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => {
                const outcome = r.check?.outcome ?? LibraryToolCheckOutcome.UNSPECIFIED;
                return (
                  <tr key={r.name}>
                    <th scope="row">
                      <code>{r.name}</code>
                      {r.policyClass && <Badge tone="info">Needs approval: {r.policyClass.replace(/_/g, " ")}</Badge>}
                      {r.description && <span className="tool-desc muted small">{r.description}</span>}
                    </th>
                    <td>
                      <Badge tone={TOOL_CHECK_TONE[outcome]}>{TOOL_CHECK_LABEL[outcome]}</Badge>
                    </td>
                    <td className="tool-result">{r.check?.summary || <span className="muted">{r.check ? "Nothing recorded" : NONE}</span>}</td>
                    <td className="muted small">
                      {r.check ? (
                        <>
                          <RelativeTime at={r.check.checkedAt} />
                          {r.check.latencyMs > 0 && <> · {r.check.latencyMs} ms</>}
                          <span className="tool-by"> by {personName(r.check.checkedBy)}</span>
                        </>
                      ) : (
                        "Not yet"
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

function Secrets({ entry, version, crewName }: { entry: LibraryEntry; version: LibraryVersion; crewName: (id: string) => string }) {
  return (
    <section aria-labelledby="secret-title" className="section">
      <h2 id="secret-title">Secret</h2>
      {version.secrets.length === 0 ? (
        <p className="muted small">This connector doesn't use a secret.</p>
      ) : (
        <ul className="stack">
          {version.secrets.map((s) => (
            <li key={s.name}>
              <SecretRow secret={s} entry={entry} crewName={crewName} />
            </li>
          ))}
        </ul>
      )}
      <p className="muted small secret-note">
        <Lock size={14} aria-hidden /> Workbench keeps a secret encrypted and never shows it again, here or anywhere else.
      </p>
    </section>
  );
}

function SecretRow({ secret, entry, crewName }: { secret: LibraryConnectorSecret; entry: LibraryEntry; crewName: (id: string) => string }) {
  const link = secretLink(secret, entry.name);
  const where = secret.crewId ? crewName(secret.crewId) : "";
  const state = !secret.crewId ? "per-crew" : !secret.stored ? "missing" : secret.needsReconnect ? "refused" : "stored";
  return (
    <article className={`card connector-secret is-${state}`} aria-label={`Secret ${secret.name}`}>
      <div className="connector-secret-main">
        <span className="connector-secret-name">
          <KeyRound size={16} aria-hidden /> <code>{secret.name}</code>
          {state === "stored" && (
            <Badge tone="success" icon={<CircleCheck size={12} />}>
              Stored
            </Badge>
          )}
          {state === "refused" && (
            <Badge tone="warning" icon={<TriangleAlert size={12} />}>
              Needs reconnecting
            </Badge>
          )}
          {state === "missing" && <Badge tone="warning">Not stored yet</Badge>}
        </span>
        <span className="muted small">
          Sent only to {originHost(secret.origin)}.{" "}
          {state === "per-crew" && "Each crew that uses this connector stores its own, under this name, in its crew secrets."}
          {state === "missing" && `${where} hasn't stored it, so the connector can't reach the other system.`}
          {(state === "stored" || state === "refused") && (
            <>
              Kept in {where}'s secrets; entered <RelativeTime at={secret.setAt} /> by {personName(secret.setBy)}.
            </>
          )}
        </span>
        {state === "refused" && (
          <span className="connector-secret-warning small" role="status">
            The other system refused this secret the last time a tool was tested. It may have expired or been revoked. Get a new one from that system's owner and
            reconnect; the old one is never shown.
          </span>
        )}
      </div>
      {link && (
        <ButtonLink to={link} size="sm" variant={state === "stored" ? "secondary" : "primary"}>
          {state === "refused" ? "Reconnect" : state === "missing" ? "Add secret" : "Update secret"}
        </ButtonLink>
      )}
    </article>
  );
}
