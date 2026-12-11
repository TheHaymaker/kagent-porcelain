import { useState } from "react";
import { BellRing, CircleCheck, CircleX, ExternalLink, Eye, EyeOff, GitBranch, Siren, Ticket } from "lucide-react";
import { IntegrationKind, IntegrationStatus, type IntegrationCredential, type WebhookSetup } from "@/gen/workbench/v1/integrations_pb";
import { KIND_LABEL, masked, STATUS_LABEL, STATUS_TONE } from "@/integrations/logic";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { CopyButton } from "@/ui/CopyButton";
import { Field, TextInput } from "@/ui/Field";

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

/** The lines a test returned, each with a tick or a cross. */
export function TestResults({ ok, results }: { ok: boolean; results: string[] }) {
  return (
    <div className={`banner ${ok ? "banner-success" : "banner-danger"} test-results`} role="status">
      {ok ? <CircleCheck size={18} aria-hidden /> : <CircleX size={18} aria-hidden />}
      <div>
        <p>
          <strong>{ok ? "Every check passed" : "A check failed"}</strong>
        </p>
        <ul className="test-lines">
          {results.map((r) => (
            <li key={r}>{r}</li>
          ))}
        </ul>
      </div>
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
