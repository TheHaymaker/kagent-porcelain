import { useState } from "react";
import { Link } from "react-router";
import { AlertTriangle, BellRing, CircleCheck, CircleMinus, CircleX, Download, ExternalLink, Eye, EyeOff, FlaskConical, GitBranch, Info, Siren, Ticket } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import {
  IntegrationCheckState,
  IntegrationKind,
  IntegrationStatus,
  type Integration,
  type ImportOpenIssuesResponse,
  type IntegrationCredential,
  type SendSampleWorkItemResponse,
  type TestIntegrationResponse,
  type WebhookSetup,
} from "@/gen/workbench/v1/integrations_pb";
import { describeImport, KIND_LABEL, masked, sourceName, STATUS_LABEL, STATUS_TONE, summarizeTest, WORK_ITEM_SOURCE } from "@/integrations/logic";
import { ErrorBanner } from "@/ui/States";
import { SESSIONS_AT_A_TIME } from "@/pages/workItemParts";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { CopyButton } from "@/ui/CopyButton";
import { Field, TextInput } from "@/ui/Field";
import { useConfirm } from "@/ui/useConfirm";

export function KindIcon({ kind, size = 18 }: { kind: IntegrationKind; size?: number }) {
  const Icon = kind === IntegrationKind.GITLAB ? GitBranch : kind === IntegrationKind.JIRA ? Ticket : kind === IntegrationKind.CLOUD_MONITORING ? Siren : BellRing;
  return <Icon size={size} aria-hidden />;
}

/** The kind's icon and name, side by side. */
export function KindLabel({ kind }: { kind: IntegrationKind }) {
  return (
    <span className="integration-kind">
      <KindIcon kind={kind} size={16} />
      {KIND_LABEL[kind]}
    </span>
  );
}

export function StatusBadge({ status }: { status: IntegrationStatus }) {
  return <Badge tone={STATUS_TONE[status]}>{STATUS_LABEL[status]}</Badge>;
}

/**
 * What to paste where: the address and secret with copy buttons (the secret
 * hidden until asked), a link to the source's webhook settings, and the steps
 * in the source's own words.
 */
export function WebhookSetupView({ setup, source }: { setup: WebhookSetup; source: string }) {
  const [shown, setShown] = useState(false);
  return (
    <div className="webhook-setup">
      <div className="setup-value">
        <p className="detail-label" id="setup-url-label">
          Address
        </p>
        <div className="setup-row">
          <code className="setup-code" aria-labelledby="setup-url-label">
            {setup.url}
          </code>
          <CopyButton text={setup.url} label="Copy address" />
        </div>
      </div>
      {setup.secret && (
        <div className="setup-value">
          <p className="detail-label" id="setup-secret-label">
            Secret
          </p>
          <div className="setup-row">
            <code className="setup-code" aria-labelledby="setup-secret-label">
              {shown ? setup.secret : masked(setup.secret)}
            </code>
            <Button size="sm" variant="ghost" icon={shown ? <EyeOff size={16} /> : <Eye size={16} />} onClick={() => setShown((s) => !s)} aria-pressed={shown}>
              {shown ? "Hide" : "Show"}
            </Button>
            <CopyButton text={setup.secret} label="Copy secret" />
          </div>
        </div>
      )}
      {setup.sourceSettingsUrl && (
        <p>
          <a href={setup.sourceSettingsUrl} target="_blank" rel="noreferrer" className="external-link">
            Open the webhook settings in {source} <ExternalLink size={14} aria-hidden />
          </a>
        </p>
      )}
      {setup.steps.length > 0 && (
        <div>
          <p className="detail-label">{setup.addedAutomatically ? "What Workbench set up, for reference" : `In ${source}`}</p>
          <ol className="setup-steps">
            {setup.steps.map((step) => (
              <li key={step}>{step}</li>
            ))}
          </ol>
        </div>
      )}
    </div>
  );
}

const CHECK_ICON: Record<IntegrationCheckState, typeof CircleCheck> = {
  [IntegrationCheckState.UNSPECIFIED]: CircleCheck,
  [IntegrationCheckState.PASSED]: CircleCheck,
  [IntegrationCheckState.FAILED]: CircleX,
  [IntegrationCheckState.SKIPPED]: CircleMinus,
};
const CHECK_WORD: Record<IntegrationCheckState, string> = {
  [IntegrationCheckState.UNSPECIFIED]: "",
  [IntegrationCheckState.PASSED]: "Passed",
  [IntegrationCheckState.FAILED]: "Failed",
  [IntegrationCheckState.SKIPPED]: "Skipped",
};

/**
 * The checks a test ran, each passed, failed or skipped. Skipped checks (no
 * token: manual setup) are not failures, and the heading says so.
 */
export function TestResults({ test }: { test: Pick<TestIntegrationResponse, "ok" | "results" | "checks" | "outcome"> }) {
  const s = summarizeTest(test);
  const Icon = s.tone === "danger" ? CircleX : s.tone === "info" ? Info : CircleCheck;
  return (
    <div className={`banner banner-${s.tone} test-results`} role="status">
      <Icon size={18} aria-hidden />
      <div>
        <p>
          <strong>{s.title}</strong>
        </p>
        <ul className="test-lines">
          {s.checks.map((c) => {
            const CheckIcon = CHECK_ICON[c.state];
            return (
              <li key={c.message} className={`test-line test-line-${CHECK_WORD[c.state].toLowerCase() || "passed"}`}>
                <CheckIcon size={14} aria-hidden />
                <span>
                  {CHECK_WORD[c.state] && <span className="sr-only">{CHECK_WORD[c.state]}: </span>}
                  {c.message}
                </span>
              </li>
            );
          })}
        </ul>
      </div>
    </div>
  );
}

/**
 * Sends a sample work item through the integration's path (the queue, the
 * routing rules, the default bot) without the source, and says where to see
 * it. Managers only; the server records it in the activity log.
 */
export function SendSample({ integration, size = "sm" }: { integration: Integration; size?: "sm" | "md" }) {
  const [busy, setBusy] = useState(false);
  const [sent, setSent] = useState<SendSampleWorkItemResponse>();
  const [error, setError] = useState<string>();
  const off = integration.status === IntegrationStatus.DISABLED;
  const send = async () => {
    setBusy(true);
    setError(undefined);
    try {
      setSent(await api.integrations.sendSampleWorkItem({ id: integration.id }));
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="send-sample">
      <Button
        size={size}
        icon={<FlaskConical size={16} />}
        busy={busy}
        disabled={off}
        title={off ? "Turn the integration on first: it refuses deliveries while off." : undefined}
        onClick={() => void send()}
      >
        Send a sample event
      </Button>
      {!sent && !error && (
        <p className="small muted">
          Publishes a work item marked as a sample through the same path a delivery from {sourceName(integration.kind)} takes: routing rules, then the default bot. Nothing
          is sent to {sourceName(integration.kind)}.
        </p>
      )}
      {error && <ErrorBanner message={error} />}
      {sent && (
        <p className="banner banner-success" role="status">
          <CircleCheck size={18} aria-hidden />
          <span>
            Sample sent: <strong>{sent.title}</strong>. It shows on{" "}
            <Link to={`/work-items?source=${WORK_ITEM_SOURCE[integration.kind]}`}>Work items</Link> within a few seconds,
            with where the routing rules sent it.
          </span>
        </p>
      )}
    </div>
  );
}

/**
 * Imports a GitLab project's open issues as work items: a webhook only
 * delivers what happens after it is added. Each goes the way the webhook's
 * delivery of its opening would (routing rules, then the default bot);
 * issues Workbench already has are left alone, so importing again is safe.
 * Managers only; the server records it in the activity log.
 */
export function ImportIssues({ integration, size = "sm" }: { integration: Integration; size?: "sm" | "md" }) {
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState<ImportOpenIssuesResponse>();
  const [error, setError] = useState<string>();
  const confirm = useConfirm();
  const off = integration.status === IntegrationStatus.DISABLED;
  const run = async () => {
    if (
      integration.defaultBot &&
      !(await confirm(
        `Import the open issues of ${integration.target}? Each one Workbench doesn't have yet goes to ${integration.defaultBot}, unless a routing rule claims it, and the bot starts on them ${SESSIONS_AT_A_TIME} at a time.`,
        { confirmLabel: "Import issues" },
      ))
    )
      return;
    setBusy(true);
    setError(undefined);
    try {
      setDone(await api.integrations.importOpenIssues({ id: integration.id }));
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  const summary = done && describeImport(done);
  return (
    <div className="send-sample">
      <Button
        size={size}
        icon={<Download size={16} />}
        busy={busy}
        disabled={off}
        title={off ? "Turn the integration on first: it refuses work while off." : undefined}
        onClick={() => void run()}
      >
        Import open issues
      </Button>
      {!done && !error && (
        <p className="small muted">
          The webhook only sends what happens from now on. This brings in the project's open issues as work items, the way the webhook would have when each was
          opened: routing rules, then the default bot. Issues Workbench already has are left alone. Needs a token with the read_api scope unless the project is public.
        </p>
      )}
      {error && <ErrorBanner message={error} />}
      {done?.warning && (
        <div className="banner banner-warning" role="alert">
          <AlertTriangle size={18} aria-hidden />
          <div>
            <p>{done.warning}</p>
            <p>
              <Link to={`/work-items?integration=${integration.id}`}>See the waiting items</Link>
            </p>
          </div>
        </div>
      )}
      {summary && (
        <div className={`banner banner-${done.queued > 0 ? "success" : "info"}`} role="status">
          {done.queued > 0 ? <CircleCheck size={18} aria-hidden /> : <Info size={18} aria-hidden />}
          <div>
            <p>
              <strong>{summary.title}</strong>
              {done.queued > 0 && (
                <>
                  {" "}
                  They show on <Link to={`/work-items?integration=${integration.id}`}>Work items</Link> within a few seconds.
                </>
              )}
            </p>
            {summary.details.length > 0 && (
              <ul className="test-lines">
                {summary.details.map((d) => (
                  <li key={d}>{d}</li>
                ))}
              </ul>
            )}
          </div>
        </div>
      )}
    </div>
  );
}


/** Email (Jira Cloud only) and token, with what they're used for. */
export function CredentialFields({
  kind,
  jiraCloud,
  help,
  value,
  onChange,
}: {
  kind: IntegrationKind;
  jiraCloud: boolean;
  help: string;
  value: Pick<IntegrationCredential, "username" | "token">;
  onChange: (next: Pick<IntegrationCredential, "username" | "token">) => void;
}) {
  return (
    <>
      {help && <p className="small credential-help">{help}</p>}
      {kind === IntegrationKind.JIRA && jiraCloud && (
        <Field label="Account email" hint="The Atlassian account the API token belongs to.">
          {(id, hintId) => (
            <TextInput
              id={id}
              aria-describedby={hintId}
              type="email"
              autoComplete="off"
              value={value.username}
              onChange={(e) => onChange({ ...value, username: e.target.value })}
              placeholder="ops-bot@example.com"
            />
          )}
        </Field>
      )}
      <Field label={kind === IntegrationKind.JIRA ? (jiraCloud ? "API token" : "Personal access token") : "Access token"} hint="Stored encrypted. Workbench never shows it again.">
        {(id, hintId) => (
          <TextInput id={id} aria-describedby={hintId} type="password" autoComplete="new-password" value={value.token} onChange={(e) => onChange({ ...value, token: e.target.value })} />
        )}
      </Field>
    </>
  );
}
