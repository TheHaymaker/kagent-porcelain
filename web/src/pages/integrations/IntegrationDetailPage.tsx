import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { AlertTriangle, Eye, KeyRound, Pencil, Power, RotateCw, Send, Trash2 } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { isPlatform } from "@/auth/roles";
import { IntegrationKind, IntegrationStatus, WebhookMode, type Integration, type TestIntegrationResponse, type WebhookSetup } from "@/gen/workbench/v1/integrations_pb";
import { ReadinessKind } from "@/gen/workbench/v1/readiness_pb";
import { ReadinessPanel } from "@/readiness/ReadinessPanel";
import { hasUrl, hostOf, isJiraCloud, isNotSetUp, KIND_LABEL, sourceName } from "@/integrations/logic";
import { fullTime, personName, relativeTime } from "@/lib/format";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextInput } from "@/ui/Field";
import { DetailPending, ErrorBanner } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { DefaultBotField, useManagedCrews } from "./AddIntegrationDialog";
import { NotSetUp } from "./IntegrationsPage";
import { RoutingSection } from "./RoutingSection";
import { CredentialFields, ImportIssues, KindIcon, KindLabel, SendSample, StatusBadge, TestResults, WebhookSetupView } from "./parts";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { useConfirm } from "@/ui/useConfirm";
import { RelativeTime } from "@/ui/RelativeTime";

export function IntegrationDetailPage() {
  const { integrationId = "" } = useParams();
  const { me } = useAuth();
  const toast = useToast();
  const confirm = useConfirm();
  const navigate = useNavigate();
  const loaded = useRpc(
    async (signal) => {
      try {
        return { integration: (await api.integrations.getIntegration({ id: integrationId }, { signal })).integration, notSetUp: false };
      } catch (err) {
        if (isNotSetUp(err)) return { integration: undefined, notSetUp: true };
        throw err;
      }
    },
    [integrationId],
    { pollMs: 30000 },
  );
  const crews = useRpc(async (signal) => (await api.crews.listCrews({}, { signal })).crews, []);
  const [busy, setBusy] = useState<string>();
  const [setup, setSetup] = useState<{ setup: WebhookSetup; rotated: boolean }>();
  const [test, setTest] = useState<TestIntegrationResponse>();
  const [editOpen, setEditOpen] = useState(false);
  const [credentialOpen, setCredentialOpen] = useState(false);

  const back = <Breadcrumbs items={[{ label: "Integrations", to: "/integrations" }, { label: loaded.data?.integration?.name ?? "Integration" }]} />;
  if (loaded.data?.notSetUp)
    return (
      <div className="page">
        {back}
        <NotSetUp />
      </div>
    );
  const i = loaded.data?.integration;
  if (!i) return <DetailPending crumbs={[{ label: "Integrations", to: "/integrations" }, { label: "Integration" }]} what="integration" error={loaded.error} onRetry={loaded.reload} />;

  const source = sourceName(i.kind);
  const off = i.status === IntegrationStatus.DISABLED;
  const update = (next: Integration) => loaded.setData({ integration: next, notSetUp: false });

  const act = async <T,>(what: string, fn: () => Promise<T>, done: (res: T) => string | undefined) => {
    setBusy(what);
    try {
      const res = await fn();
      const message = done(res);
      if (message) toast(message, "success");
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(undefined);
    }
  };

  const showSetup = () =>
    act("setup", () => api.integrations.getWebhookSetup({ id: i.id }), (res) => {
      if (res.setup) setSetup({ setup: res.setup, rotated: false });
      return undefined;
    });
  const rotate = async () => {
    const yes = await confirm(
      `Rotate the webhook secret of ${i.name}? The current address and secret stop working at once.${i.webhookMode === WebhookMode.AUTOMATIC ? ` Workbench updates the webhook it added in ${source}.` : ` You'll need to paste the new ones in ${source}.`}`,
      { confirmLabel: "Rotate webhook secret", tone: "danger" },
    );
    if (!yes) return;
    void act("rotate", () => api.integrations.rotateWebhookSecret({ id: i.id }), (res) => {
      if (res.integration) update(res.integration);
      if (res.setup) setSetup({ setup: res.setup, rotated: true });
      return "Rotated. The old address and webhook secret no longer work.";
    });
  };
  const runTest = () =>
    act("test", () => api.integrations.testIntegration({ id: i.id }), (res) => {
      setTest(res);
      if (res.integration) update(res.integration);
      return undefined;
    });
  const setEnabled = (enabled: boolean) =>
    act("enabled", () => api.integrations.updateIntegration({ id: i.id, updateMask: ["enabled"], enabled }), (res) => {
      if (res.integration) update(res.integration);
      return enabled ? "Turned on." : "Turned off. Deliveries are refused until you turn it back on.";
    });
  const forget = async () => {
    const yes = await confirm(
      `Forget the access token for ${i.name}? Workbench stops checking access${i.kind === IntegrationKind.JIRA ? " and looking for missed events" : ""}. The webhook keeps working.`,
      { confirmLabel: "Forget access token", tone: "danger" },
    );
    if (!yes) return;
    void act("forget", () => api.integrations.updateIntegration({ id: i.id, updateMask: ["credential"], credential: { username: "", token: "" } }), (res) => {
      if (res.integration) update(res.integration);
      return "Access token forgotten.";
    });
  };
  const remove = async () => {
    const yes = await confirm(
      `Delete ${i.name}? Its deliveries stop being accepted${i.webhookMode === WebhookMode.AUTOMATIC ? `, Workbench removes the webhook it added in ${source}` : ""} and its access token is forgotten. Items it brought in stay.`,
      { confirmLabel: "Delete integration", tone: "danger" },
    );
    if (!yes) return;
    void act("delete", () => api.integrations.deleteIntegration({ id: i.id }), () => {
      navigate("/integrations");
      return `Deleted ${i.name}.`;
    });
  };

  const crewName = i.crewId ? (crews.data?.find((c) => c.id === i.crewId)?.name ?? i.crewId) : "";

  return (
    <div className="page app-detail">
      {back}
      <header className="page-header">
        <div className="app-detail-title">
          <span className="app-icon app-icon-lg" aria-hidden>
            <KindIcon kind={i.kind} size={22} />
          </span>
          <div>
            <h1>{i.name}</h1>
            <p className="page-desc">
              {KIND_LABEL[i.kind]}
              {i.target && ` · ${i.target} on ${hostOf(i.baseUrl)}`} · {crewName ? `${crewName} crew` : "no crew"}
            </p>
          </div>
        </div>
        <div className="page-actions">
          <StatusBadge status={i.status} />
          {i.canManage && (
            <>
              <Button icon={<Pencil size={16} />} onClick={() => setEditOpen(true)}>
                Edit
              </Button>
              {off ? (
                <Button variant="primary" icon={<Power size={16} />} busy={busy === "enabled"} onClick={() => void setEnabled(true)}>
                  Turn on
                </Button>
              ) : (
                <Button icon={<Power size={16} />} busy={busy === "enabled"} onClick={() => void setEnabled(false)}>
                  Turn off
                </Button>
              )}
              <Button variant="ghost" icon={<Trash2 size={16} />} busy={busy === "delete"} onClick={() => void remove()}>
                Delete
              </Button>
            </>
          )}
        </div>
      </header>

      {i.status === IntegrationStatus.NEEDS_ATTENTION && (
        <div className="banner banner-warning" role="alert">
          <AlertTriangle size={18} aria-hidden />
          <span>{i.statusDetail || "Something needs a person to look at it."}</span>
        </div>
      )}
      {i.status === IntegrationStatus.WAITING && (
        <p className="banner banner-info">
          <span>
            No delivery has arrived yet. It turns <strong>Connected</strong> when {source} sends the first one.
          </span>
        </p>
      )}
      {!i.canManage && <p className="small muted">You can see this integration but not change it. A crew maintainer or a platform engineer can change it.</p>}
      <ReadinessPanel kind={ReadinessKind.INTEGRATION} id={i.id} here={`/integrations/${i.id}`} />

      <div className="detail-grid">
        <section aria-labelledby="details-title" className="section">
          <h2 id="details-title">Details</h2>
          <dl className="kv">
            <div>
              <dt>Kind</dt>
              <dd>
                <KindLabel kind={i.kind} />
              </dd>
            </div>
            {i.target && (
              <div>
                <dt>{i.kind === IntegrationKind.JIRA ? "Project key" : "Project"}</dt>
                <dd className="wrap">{i.target}</dd>
              </div>
            )}
            {i.baseUrl && (
              <div>
                <dt>Site</dt>
                <dd className="wrap">
                  {hostOf(i.baseUrl)}
                  {i.kind === IntegrationKind.JIRA && <span className="muted small"> · {isJiraCloud(i.baseUrl) ? "Jira Cloud" : "Data Center"}</span>}
                </dd>
              </div>
            )}
            <div>
              <dt>Crew</dt>
              <dd>{i.crewId ? <Link to={`/crews/${i.crewId}`}>{crewName}</Link> : <span className="muted">No crew: routing rules alone decide</span>}</dd>
            </div>
            <div>
              <dt>Default bot</dt>
              <dd>{i.defaultBot || <span className="muted">None</span>}</dd>
            </div>
            {(i.kind === IntegrationKind.GITLAB || i.kind === IntegrationKind.JIRA) && (
              <>
                <div>
                  <dt>Issues sent to bots</dt>
                  <dd className="wrap">{i.labelFilter.length ? `Only those labelled ${i.labelFilter.join(", ")}` : <span className="muted">Every issue</span>}</dd>
                </div>
                <div>
                  <dt>Handoff comments</dt>
                  <dd>{i.handoffComments ? "Triage comments on each issue it hands off" : <span className="muted">Off</span>}</dd>
                </div>
              </>
            )}
            <div>
              <dt>Last delivery</dt>
              <dd title={fullTime(i.lastDeliveryAt)}>{i.lastDeliveryAt ? relativeTime(i.lastDeliveryAt) : <span className="muted">None yet</span>}</dd>
            </div>
            <div>
              <dt>Webhook</dt>
              <dd>{i.webhookMode === WebhookMode.AUTOMATIC ? `Added automatically in ${source}` : "Added by hand"}</dd>
            </div>
            <div>
              <dt>Added</dt>
              <dd>
                <RelativeTime at={i.createdAt} /> <span className="muted small">by {personName(i.createdBy)}</span>
              </dd>
            </div>
          </dl>
          {i.url && (
            <p className="small">
              <a href={i.url} target="_blank" rel="noreferrer" className="wrap">
                {i.url}
              </a>
            </p>
          )}
        </section>

        {hasUrl(i.kind) && (
          <section aria-labelledby="access-title" className="section">
            <h2 id="access-title">Access</h2>
            <p className="small">
              {i.hasCredential ? (
                <>
                  <KeyRound size={14} aria-hidden /> {i.credentialHint ? `Stored: ${i.credentialHint}.` : "An access token is stored."} Workbench uses it to check access
                  {i.kind === IntegrationKind.JIRA ? ", manage the webhook and look for missed events every five minutes." : ", manage the webhook and import open issues."}
                </>
              ) : (
                "No access token is stored. Workbench can't check access or add the webhook itself."
              )}
            </p>
            {i.canManage && (
              <div className="row-actions">
                <Button size="sm" icon={<KeyRound size={16} />} onClick={() => setCredentialOpen(true)}>
                  {i.hasCredential ? "Replace access token" : "Add access token"}
                </Button>
                {i.hasCredential && (
                  <Button size="sm" variant="ghost" busy={busy === "forget"} onClick={() => void forget()}>
                    Forget access token
                  </Button>
                )}
              </div>
            )}
          </section>
        )}
      </div>

      <RoutingSection integration={i} platform={isPlatform(me)} onSaved={update} />

      {i.canManage && (
        <section aria-labelledby="webhook-title" className="section">
          <h2 id="webhook-title">Webhook</h2>
          <p className="small muted">
            Showing the webhook secret is saved to Activity. Rotating issues a new address and webhook secret; the old ones stop working at once. Test checks the
            token; a sample event tries the rest of the path.
          </p>
          <div className="row-actions">
            <Button size="sm" icon={<Eye size={16} />} busy={busy === "setup"} onClick={() => void showSetup()}>
              Show webhook setup
            </Button>
            <Button size="sm" icon={<RotateCw size={16} />} busy={busy === "rotate"} onClick={() => void rotate()}>
              Rotate webhook secret
            </Button>
            <Button size="sm" icon={<Send size={16} />} busy={busy === "test"} onClick={() => void runTest()}>
              Test
            </Button>
          </div>
          {test && <TestResults test={test} />}
          <SendSample integration={i} />
          {i.kind === IntegrationKind.GITLAB && <ImportIssues integration={i} />}
          {setup && (
            <div className="card">
              {setup.rotated && (
                <p className="small">
                  <strong>New address and webhook secret.</strong>{" "}
                  {setup.setup.addedAutomatically ? `Workbench updated the webhook in ${source}.` : `Paste them in ${source}; the old ones no longer work.`}
                </p>
              )}
              <WebhookSetupView setup={setup.setup} source={source} />
            </div>
          )}
        </section>
      )}

      {i.canManage && <EditDialog open={editOpen} onClose={() => setEditOpen(false)} integration={i} platform={isPlatform(me)} onSaved={update} />}
      {i.canManage && hasUrl(i.kind) && <CredentialDialog open={credentialOpen} onClose={() => setCredentialOpen(false)} integration={i} onSaved={update} />}
    </div>
  );
}

function EditDialog({ open, onClose, integration, platform, onSaved }: { open: boolean; onClose: () => void; integration: Integration; platform: boolean; onSaved: (i: Integration) => void }) {
  return (
    <Dialog open={open} onClose={onClose} title={`Edit ${integration.name}`}>
      {open && <EditForm onClose={onClose} integration={integration} platform={platform} onSaved={onSaved} />}
    </Dialog>
  );
}

function EditForm({ onClose, integration, platform, onSaved }: { onClose: () => void; integration: Integration; platform: boolean; onSaved: (i: Integration) => void }) {
  const toast = useToast();
  const [name, setName] = useState(integration.name);
  const [crewId, setCrewId] = useState(integration.crewId);
  const [defaultBot, setDefaultBot] = useState(integration.defaultBot);
  const issues = integration.kind === IntegrationKind.GITLAB || integration.kind === IntegrationKind.JIRA;
  const [labels, setLabels] = useState(integration.labelFilter.join(", "));
  const [handoffComments, setHandoffComments] = useState(integration.handoffComments);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const crews = useManagedCrews(platform);
  const crewOptions = [...(crews.data ?? [])];
  const current = integration.crewId && !crewOptions.some((c) => c.id === integration.crewId);

  const save = async () => {
    const mask: string[] = [];
    if (name.trim() !== integration.name) mask.push("name");
    if (crewId !== integration.crewId) mask.push("crew_id");
    if (defaultBot !== integration.defaultBot || crewId !== integration.crewId) mask.push("default_bot");
    const labelFilter = parseLabels(labels);
    if (issues && labelFilter.join("\n") !== integration.labelFilter.join("\n")) mask.push("label_filter");
    if (issues && handoffComments !== integration.handoffComments) mask.push("handoff_comments");
    if (!mask.length) return onClose();
    setBusy(true);
    setError(undefined);
    try {
      const { integration: next } = await api.integrations.updateIntegration({
        id: integration.id,
        updateMask: mask,
        name: name.trim(),
        crewId,
        defaultBot,
        labelFilter,
        handoffComments,
      });
      if (next) onSaved(next);
      toast("Saved.", "success");
      onClose();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="wizard">
      {error && <ErrorBanner message={error} />}
      <Field label="Name">{(id) => <TextInput id={id} value={name} onChange={(e) => setName(e.target.value)} />}</Field>
      <Field label="Crew" hint={platform ? undefined : "You can move it to another crew you maintain."}>
        {(id, hintId) => (
          <Select
            id={id}
            aria-describedby={hintId}
            value={crewId}
            onChange={(e) => {
              setCrewId(e.target.value);
              setDefaultBot("");
            }}
          >
            {platform && <option value="">No crew: routing rules alone decide</option>}
            {current && <option value={integration.crewId}>{integration.crewId}</option>}
            {crewOptions.map((c) => (
              <option key={c.id} value={c.id}>
                {c.name}
              </option>
            ))}
          </Select>
        )}
      </Field>
      {crewId && (
        <DefaultBotField
          crewId={crewId}
          value={defaultBot}
          onChange={setDefaultBot}
          platform={platform}
          hint="Takes the work no routing rule claims."
          kept={crewId === integration.crewId ? integration.defaultBot : ""}
        />
      )}
      {issues && (
        <>
          <Field
            label="Only issues with these labels (optional)"
            hint="Separate labels with commas. Issues without one of them stay in the Inbox but go to no bot. Leave empty to send every issue."
          >
            {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={labels} placeholder="e.g. workbench, bug" onChange={(e) => setLabels(e.target.value)} />}
          </Field>
          <label className="radio">
            <input type="checkbox" checked={handoffComments} onChange={(e) => setHandoffComments(e.target.checked)} /> Triage comments on the issue when it hands it to a bot
          </label>
        </>
      )}
      <footer className="wizard-footer">
        <Button variant="ghost" onClick={onClose}>
          Cancel
        </Button>
        <Button variant="primary" busy={busy} disabled={!name.trim()} onClick={() => void save()}>
          Save
        </Button>
      </footer>
    </div>
  );
}

function CredentialDialog({ open, onClose, integration, onSaved }: { open: boolean; onClose: () => void; integration: Integration; onSaved: (i: Integration) => void }) {
  return (
    <Dialog open={open} onClose={onClose} title={integration.hasCredential ? "Replace access token" : "Add access token"}>
      {open && <CredentialForm onClose={onClose} integration={integration} onSaved={onSaved} />}
    </Dialog>
  );
}

function CredentialForm({ onClose, integration, onSaved }: { onClose: () => void; integration: Integration; onSaved: (i: Integration) => void }) {
  const toast = useToast();
  const [value, setValue] = useState({ username: "", token: "" });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const help = useRpc(
    async (signal) => (await api.integrations.parseIntegrationURL({ url: integration.url, kind: integration.kind }, { signal })).credentialHelp,
    [integration.url, integration.kind],
    { enabled: !!integration.url },
  );

  const save = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const { integration: next } = await api.integrations.updateIntegration({
        id: integration.id,
        updateMask: ["credential"],
        credential: { username: value.username.trim(), token: value.token.trim() },
      });
      if (next) onSaved(next);
      toast("Access token saved.", "success");
      onClose();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="wizard">
      {error && <ErrorBanner message={error} />}
      <CredentialFields kind={integration.kind} jiraCloud={isJiraCloud(integration.baseUrl)} help={help.data ?? ""} value={value} onChange={setValue} />
      <footer className="wizard-footer">
        <Button variant="ghost" onClick={onClose}>
          Cancel
        </Button>
        <Button variant="primary" busy={busy} disabled={!value.token.trim()} onClick={() => void save()}>
          Save access token
        </Button>
      </footer>
    </div>
  );
}

/** parseLabels reads a comma-separated list of labels: trimmed, without empties or repeats in any letter case. */
export function parseLabels(text: string): string[] {
  const out: string[] = [];
  for (const raw of text.split(",")) {
    const l = raw.trim();
    if (l && !out.some((o) => o.toLowerCase() === l.toLowerCase())) out.push(l);
  }
  return out;
}
