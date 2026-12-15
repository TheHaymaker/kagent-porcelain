import { useEffect, useState } from "react";
import { Link, useParams, useSearchParams } from "react-router";
import { Archive, ChevronDown, Download, ExternalLink, FilePlus, GitPullRequest, Send, Sparkles, TriangleAlert } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { ApprovalPanel } from "@/approvals/ApprovalPanel";
import { ConnectorPanel } from "@/library/ConnectorPanel";
import { UseBotDialog } from "@/library/BotLibrary";
import { useAuth } from "@/auth/AuthContext";
import { isPlatform } from "@/auth/roles";
import type { Approval } from "@/gen/workbench/v1/approvals_pb";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import { LibraryEntryKind, LibraryScope, type LibraryEntry, type LibraryInstall, type LibraryVersion } from "@/gen/workbench/v1/library_pb";
import {
  agentTemplates,
  INSTALL_STATUS_LABEL,
  INSTALL_STATUS_TONE,
  INSTALLS_AS,
  KIND_LABEL,
  KIND_SECTION,
  LIB_SCOPE_LABEL,
  listedVersion,
  mayAddVersion,
  versionActions,
  whoMayUse,
  VERSION_STATUS_LABEL,
  VERSION_STATUS_TONE,
  type LibraryViewer,
} from "@/library/logic";
import { fullTime, personName, safeHttpsUrl } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import { JsonView } from "@/ui/JsonView";
import { EmptyState, ErrorBanner, Loading } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { KindIcon } from "./LibraryPage";
import { VersionEditor } from "./VersionEditor";
import { RelativeTime } from "@/ui/RelativeTime";

type Pending = { kind: "submit" | "deprecate" | "retire" | "install" | "use"; version: LibraryVersion };

export function LibraryEntryPage() {
  const { entryId = "" } = useParams();
  const [search, setSearch] = useSearchParams();
  const { me } = useAuth();
  const entry = useRpc(async (signal) => (await api.library.getLibraryEntry({ id: entryId }, { signal })).entry, [entryId]);
  const installs = useRpc(async (signal) => (await api.library.listLibraryInstalls({ entryId }, { signal })).installs, [entryId]);
  const crews = useRpc(async (signal) => (await api.crews.listCrews({}, { signal })).crews, []);
  const myCrews = useRpc(async (signal) => (await api.crews.listCrews({ mine: true }, { signal })).crews, []);
  const [editorOpen, setEditorOpen] = useState(false);
  const [pending, setPending] = useState<Pending>();
  const [submitted, setSubmitted] = useState<Approval>();
  const [installed, setInstalled] = useState<LibraryInstall>();

  // A new entry opens straight into writing its first version.
  useEffect(() => {
    if (search.get("new") && entry.data) {
      setEditorOpen(true);
      search.delete("new");
      setSearch(search, { replace: true });
    }
  }, [search, setSearch, entry.data]);

  if (entry.error && !entry.data) return <div className="page"><ErrorBanner message={entry.error} onRetry={entry.reload} /></div>;
  if (!entry.data) return <div className="page"><Loading label="Loading entry" /></div>;
  const e = entry.data;
  const viewer: LibraryViewer = { personId: me?.person?.id ?? "", platform: isPlatform(me), crewIds: (myCrews.data ?? []).map((c) => c.id) };
  const crewName = (id: string) => crews.data?.find((c) => c.id === id)?.name ?? id;

  return (
    <div className="page library-entry">
      <Breadcrumbs
        items={[
          { label: "Library", to: "/library" },
          { label: KIND_SECTION[e.kind], to: `/library?kind=${e.kind}` },
          { label: e.name },
        ]}
      />
      <header className="page-header">
        <div className="app-detail-title">
          <span className={`app-icon app-icon-lg kind-icon kind-${e.kind}`} aria-hidden>
            <KindIcon kind={e.kind} size={24} />
          </span>
          <div>
            <h1>{e.name}</h1>
            <p className="page-desc">{e.description}</p>
            <div className="lesson-badges">
              <Badge>{KIND_LABEL[e.kind]}</Badge>
              <Badge>
                {e.kind === LibraryEntryKind.MCP_SERVER
                  ? whoMayUse(e.scope, crewName(e.scopeId)).label
                  : `${LIB_SCOPE_LABEL[e.scope]}${e.scope === LibraryScope.CREW ? ` · ${crewName(e.scopeId)}` : ""}`}
              </Badge>
            </div>
          </div>
        </div>
        <div className="page-actions">
          {mayAddVersion(e, viewer) && (
            <Button variant="primary" icon={<FilePlus size={16} />} onClick={() => setEditorOpen(true)}>
              New version
            </Button>
          )}
        </div>
      </header>

      {submitted && (
        <section aria-labelledby="review-title" className="section">
          <h2 id="review-title">Sent for review</h2>
          <p className="muted small">It's published once a reviewer approves it.</p>
          <ApprovalPanel approvalId={submitted.id} initial={submitted} variant="detail" onSettled={() => entry.reload()} />
        </section>
      )}
      {installed && (
        <div className="banner banner-success" role="status">
          <GitPullRequest size={18} aria-hidden />
          <span>
            Merge request opened into <strong>{crewName(installed.crewId)}</strong>'s configuration on branch <code>{installed.branch}</code>. It's installed once
            it's reviewed and merged.
          </span>
          {safeHttpsUrl(installed.mergeRequestUrl) && (
            <a href={safeHttpsUrl(installed.mergeRequestUrl)} target="_blank" rel="noopener noreferrer" className="lift">
              Open merge request <ExternalLink size={14} aria-hidden />
              <span className="sr-only"> (opens in a new tab)</span>
            </a>
          )}
        </div>
      )}

      {e.kind === LibraryEntryKind.MCP_SERVER && (
        <ConnectorPanel entry={e} version={listedVersion(e)} myCrews={myCrews.data ?? []} crewName={crewName} onChanged={() => entry.reload()} />
      )}

      <div className="detail-grid">
        <section aria-labelledby="about-title" className="section">
          <h2 id="about-title">About</h2>
          <dl className="kv">
            <div>
              <dt>Owner</dt>
              <dd>{personName(e.owner)}</dd>
            </div>
            <div>
              <dt>Written by</dt>
              <dd>{personName(e.author)}</dd>
            </div>
            <div>
              <dt>Installs as</dt>
              <dd>{INSTALLS_AS[e.kind]}</dd>
            </div>
            <div>
              <dt>Created</dt>
              <dd>{fullTime(e.createdAt)}</dd>
            </div>
          </dl>
          {e.promotedFromLessonId && (
            <p className="small lesson-note">
              <Sparkles size={14} aria-hidden /> Drafted from a lesson that kept coming up: <Link to={`/lessons?lesson=${e.promotedFromLessonId}`}>see the lesson</Link>
            </p>
          )}
        </section>
        {e.kind !== LibraryEntryKind.BOT && <InstallsSection installs={installs.data} error={installs.error} crewName={crewName} versions={e.versions} />}
      </div>

      <section aria-labelledby="versions-title" className="section">
        <h2 id="versions-title">Versions</h2>
        <p className="muted small">A version goes from draft to in review, then published, deprecated and finally retired. Versions never change once written; a fix is a new version.</p>
        {e.versions.length === 0 && (
          <EmptyState title="No versions yet" action={mayAddVersion(e, viewer) ? <Button onClick={() => setEditorOpen(true)}>Write the first version</Button> : undefined}>
            An entry is installed from a published version.
          </EmptyState>
        )}
        <ul className="stack">
          {e.versions.map((v) => (
            <li key={v.id}>
              <VersionCard entry={e} version={v} viewer={viewer} onAction={(kind) => setPending({ kind, version: v })} />
            </li>
          ))}
        </ul>
      </section>

      {editorOpen && <VersionEditor entry={e} onClose={() => setEditorOpen(false)} onCreated={() => entry.reload()} />}
      {pending?.kind === "use" && (
        <UseBotDialog
          entry={e}
          version={pending.version}
          crews={(viewer.platform ? crews.data : (myCrews.data ?? []).filter((c) => c.callerRole === CrewRole.MAINTAINER))?.filter((c) => e.scope !== LibraryScope.CREW || c.id === e.scopeId) ?? []}
          onClose={() => setPending(undefined)}
        />
      )}
      {pending && pending.kind !== "use" && (
        <ActionDialog
          entry={e}
          pending={pending}
          crews={e.scope === LibraryScope.CREW ? (myCrews.data ?? []).filter((c) => c.id === e.scopeId) : (viewer.platform ? crews.data : myCrews.data) ?? []}
          onClose={() => setPending(undefined)}
          onDone={(result) => {
            setPending(undefined);
            if (result.approval) setSubmitted(result.approval);
            if (result.install) {
              setInstalled(result.install);
              installs.reload();
            }
            entry.reload();
          }}
        />
      )}
    </div>
  );
}

function VersionCard({ entry, version, viewer, onAction }: { entry: LibraryEntry; version: LibraryVersion; viewer: LibraryViewer; onAction: (kind: Pending["kind"]) => void }) {
  const actions = versionActions(entry, version, viewer);
  const files = Object.entries(version.files);
  return (
    <article className="card version" aria-label={`Version ${version.semver}`}>
      <div className="version-head">
        <h3>{version.semver}</h3>
        <Badge tone={VERSION_STATUS_TONE[version.status]}>{VERSION_STATUS_LABEL[version.status]}</Badge>
        <span className="muted small">
          by {personName(version.author)} · <RelativeTime at={version.createdAt} />
          {version.publishedBy && <> · published by {personName(version.publishedBy)}</>}
        </span>
      </div>
      {version.reviewNote && (
        <p className="small lesson-note">
          <TriangleAlert size={14} aria-hidden /> {version.reviewNote}
        </p>
      )}
      {version.approvalId && (
        <p className="small">
          <Link to={`/approvals/${version.approvalId}?tab=mine`}>See its review</Link>
        </p>
      )}
      <details className="version-detail">
        <summary>
          Technical details <ChevronDown size={14} className="chev" aria-hidden />
        </summary>
        {version.ociRef && (
          <p className="small version-ref">
            <span className="muted">Reference</span> <code title={version.ociRef}>{version.ociRef}</code>
          </p>
        )}
        <p className="detail-label">Manifest{files.length > 0 ? ` and ${files.length === 1 ? "1 file" : `${files.length} files`}` : ""}</p>
        <JsonView value={version.manifest ?? {}} label={`Manifest of ${version.semver}`} />
        {files.map(([path, content]) => (
          <div key={path} className="version-file">
            <p className="detail-label">{path}</p>
            <pre className="json">{content}</pre>
          </div>
        ))}
      </details>
      {(actions.submit || actions.install || actions.use || actions.deprecate || actions.retire) && (
        <div className="lesson-actions">
          {actions.submit && (
            <Button size="sm" variant="primary" icon={<Send size={14} />} onClick={() => onAction("submit")}>
              Submit for review
            </Button>
          )}
          {actions.install && (
            <Button size="sm" icon={<Download size={14} />} onClick={() => onAction("install")}>
              Install into a crew
            </Button>
          )}
          {actions.use && (
            <Button size="sm" icon={<Download size={14} />} onClick={() => onAction("use")}>
              Use in a crew
            </Button>
          )}
          {actions.deprecate && (
            <Button size="sm" variant="ghost" onClick={() => onAction("deprecate")}>
              Deprecate
            </Button>
          )}
          {actions.retire && (
            <Button size="sm" variant="ghost" icon={<Archive size={14} />} onClick={() => onAction("retire")}>
              Retire
            </Button>
          )}
        </div>
      )}
    </article>
  );
}

function InstallsSection({ installs, error, crewName, versions }: { installs?: LibraryInstall[]; error?: string; crewName: (id: string) => string; versions: LibraryVersion[] }) {
  const semver = (id: string) => versions.find((v) => v.id === id)?.semver ?? "";
  return (
    <section aria-labelledby="installs-title" className="section">
      <h2 id="installs-title">Installed in</h2>
      {error && <ErrorBanner message={error} />}
      {installs && installs.length === 0 && <p className="muted small">Not installed in any of your crews.</p>}
      <ul className="list compact">
        {installs?.map((i) => (
          <li key={i.id} className="list-row static">
            <GitPullRequest size={16} className="muted" aria-hidden />
            <span className="list-main">
              <span className="list-title">
                {crewName(i.crewId)} <span className="muted">· {semver(i.versionId)}</span>
              </span>
              <span className="list-sub">
                {personName(i.requestedBy)} · <RelativeTime at={i.createdAt} />
                {i.target ? ` · into ${i.target}` : ""}
              </span>
            </span>
            <Badge tone={INSTALL_STATUS_TONE[i.status]}>{INSTALL_STATUS_LABEL[i.status]}</Badge>
            {safeHttpsUrl(i.mergeRequestUrl) && (
              <a href={safeHttpsUrl(i.mergeRequestUrl)} target="_blank" rel="noopener noreferrer" className="lift" aria-label={`Merge request for ${crewName(i.crewId)} (opens in a new tab)`}>
                <ExternalLink size={14} aria-hidden />
              </a>
            )}
          </li>
        ))}
      </ul>
    </section>
  );
}

const ACTION_TITLE: Record<Pending["kind"], string> = {
  submit: "Submit for review",
  install: "Install into a crew",
  use: "Use in a crew",
  deprecate: "Deprecate this version",
  retire: "Retire this version",
};

function ActionDialog({
  entry,
  pending,
  crews,
  onClose,
  onDone,
}: {
  entry: LibraryEntry;
  pending: Pending;
  crews: { id: string; name: string; namespace?: string }[];
  onClose: () => void;
  onDone: (r: { approval?: Approval; install?: LibraryInstall }) => void;
}) {
  const toast = useToast();
  const [note, setNote] = useState("");
  const [crewId, setCrewId] = useState(crews[0]?.id ?? "");
  const [target, setTarget] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const v = pending.version;
  // A skill joins one of the crew's agents: offer the agents running in the
  // crew's namespace, by the template a skill install patches (T5-21). If
  // they can't be listed, the name is typed instead.
  const namespace = crews.find((c) => c.id === (crewId || crews[0]?.id))?.namespace ?? "";
  const skillInstall = pending.kind === "install" && entry.kind === LibraryEntryKind.SKILL;
  const agents = useRpc(async (signal) => agentTemplates((await api.agents.listAgents({ namespace }, { signal })).agents), [namespace], {
    enabled: skillInstall && !!namespace,
  });
  const choices = agents.error ? [] : (agents.data ?? []);
  const agentTarget = (choices.length > 0 && !choices.includes(target) ? choices[0] : target) ?? "";

  const go = async () => {
    setBusy(true);
    setError(undefined);
    try {
      switch (pending.kind) {
        case "submit": {
          const r = await api.library.submitLibraryVersion({ versionId: v.id, note: note.trim() });
          onDone({ approval: r.approval });
          break;
        }
        case "install": {
          const r = await api.library.installLibraryVersion({ versionId: v.id, crewId: crewId || crews[0]?.id || "", target: agentTarget.trim() });
          onDone({ install: r.install });
          break;
        }
        case "deprecate":
          await api.library.deprecateLibraryVersion({ versionId: v.id, note: note.trim() });
          toast(`${entry.name} ${v.semver} is deprecated.`, "success");
          onDone({});
          break;
        case "retire":
          await api.library.retireLibraryVersion({ versionId: v.id, note: note.trim() });
          toast(`${entry.name} ${v.semver} is retired.`, "success");
          onDone({});
          break;
      }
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
      title={ACTION_TITLE[pending.kind]}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant={pending.kind === "retire" ? "danger" : "primary"} busy={busy} disabled={pending.kind === "install" && crews.length === 0} onClick={() => void go()}>
            {pending.kind === "install" ? "Open merge request" : ACTION_TITLE[pending.kind]}
          </Button>
        </>
      }
    >
      {pending.kind === "submit" && (
        <p>
          {entry.name} {v.semver} goes to {entry.scope === LibraryScope.ORGANISATION ? "a platform engineer" : "a reviewer"} for review. It's published once they approve it,
          and then crews can install it.
        </p>
      )}
      {pending.kind === "install" && (
        <p>
          Workbench opens a merge request that adds {entry.name} {v.semver} to the crew's configuration. Nothing is applied until someone reviews and merges it.
        </p>
      )}
      {pending.kind === "deprecate" && <p>Installed copies keep working, but people are told to move to a newer version.</p>}
      {pending.kind === "retire" && <p>It can't be installed any more. Copies already installed stay until the crew removes them.</p>}
      {error && <ErrorBanner message={error} />}
      {pending.kind === "install" ? (
        <>
          {crews.length === 0 ? (
            <p className="muted">{entry.scope === LibraryScope.CREW ? "This entry belongs to a crew you're not in." : "You're not in a crew to install into."}</p>
          ) : (
            <Field label="Crew">
              {(id) => (
                <Select id={id} value={crewId || crews[0]?.id || ""} onChange={(e) => setCrewId(e.target.value)}>
                  {crews.map((c) => (
                    <option key={c.id} value={c.id}>
                      {c.name}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
          )}
          {entry.kind === LibraryEntryKind.SKILL &&
            (choices.length > 0 ? (
              <Field label="Which agent gets this skill" hint="Every bot that runs on this agent can use it.">
                {(id, hintId) => (
                  <Select id={id} aria-describedby={hintId} value={agentTarget} onChange={(e) => setTarget(e.target.value)}>
                    {choices.map((name) => (
                      <option key={name} value={name}>
                        {name}
                      </option>
                    ))}
                  </Select>
                )}
              </Field>
            ) : (
              <Field label="Which agent gets this skill" hint="Its name in the crew, for example engineer. Every bot that runs on this agent can use it.">
                {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={target} onChange={(e) => setTarget(e.target.value)} />}
              </Field>
            ))}
        </>
      ) : (
        <Field label={pending.kind === "submit" ? "Note for the reviewer (optional)" : "Why (optional)"}>
          {(id) => <TextArea id={id} rows={3} value={note} onChange={(e) => setNote(e.target.value)} />}
        </Field>
      )}
    </Dialog>
  );
}
