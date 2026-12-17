import { useEffect, useState } from "react";
import { CircleCheck, Send, AlertTriangle } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { BotStatus, type Bot } from "@/gen/workbench/v1/bots_pb";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import {
  IntegrationKind,
  type CreateIntegrationResponse,
  type ParseIntegrationURLResponse,
  type TestIntegrationResponse,
} from "@/gen/workbench/v1/integrations_pb";
import { describeParse, hasUrl, isJiraCloud, KIND_LABEL, looksLikeAddress, sourceName } from "@/integrations/logic";
import { Button, ButtonLink } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextInput } from "@/ui/Field";
import { ErrorBanner } from "@/ui/States";
import { CredentialFields, ImportIssues, KindIcon, SendSample, TestResults, WebhookSetupView } from "./parts";

type Source = "url" | IntegrationKind.CLOUD_MONITORING | IntegrationKind.GRAFANA;
type Step = 1 | 2 | 3 | "result";

const PARSE_DELAY_MS = 300;

/** The crews a person may add integrations for: the ones they maintain, or every crew for platform engineers. */
export function useManagedCrews(platform: boolean, enabled = true) {
  return useRpc(
    async (signal) => {
      const { crews } = await api.crews.listCrews({ mine: !platform }, { signal });
      return platform ? crews : crews.filter((c) => c.callerRole === CrewRole.MAINTAINER);
    },
    [platform],
    { enabled },
  );
}

/** The crew's bots that can take work, for the default-bot picker. */
export function useCrewBots(crewId: string) {
  return useRpc(
    async (signal) => (await api.bots.listBots({ crewId, page: { pageSize: 200 } }, { signal })).bots.filter((b) => b.crewId === crewId && b.status !== BotStatus.RETIRED),
    [crewId],
    { enabled: !!crewId },
  );
}

const statusWord = (b: Bot) => BotStatus[b.status].toLowerCase();

/**
 * The default-bot picker (ADR 0020 build step 2): each bot with its status,
 * inactive bots shown but not choosable (the server refuses them too), and
 * Activate for the bots the person may activate: their own, or any for a
 * platform engineer. `kept` is the integration's current default bot, which
 * stays choosable even if it has since been paused.
 */
export function DefaultBotField({
  crewId,
  value,
  onChange,
  platform,
  hint,
  kept = "",
}: {
  crewId: string;
  value: string;
  onChange: (name: string) => void;
  platform: boolean;
  hint: string;
  kept?: string;
}) {
  const bots = useCrewBots(crewId);
  const { me } = useAuth();
  const myId = me?.person?.id ?? "";
  const [activating, setActivating] = useState<string>();
  const [error, setError] = useState<string>();
  const list = bots.data ?? [];
  const inactive = list.filter((b) => b.status !== BotStatus.ACTIVE && (platform || (!!myId && b.owner?.id === myId)));
  const chosen = list.find((b) => b.name === value);
  const activate = async (b: Bot) => {
    setActivating(b.id);
    setError(undefined);
    try {
      await api.bots.resumeBot({ id: b.id });
      bots.reload();
      onChange(b.name);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setActivating(undefined);
    }
  };
  return (
    <>
      <Field label="Default bot (optional)" hint={hint}>
        {(id, hintId) => (
          <Select id={id} aria-describedby={hintId} value={value} onChange={(e) => onChange(e.target.value)}>
            <option value="">None</option>
            {list.map((b) => {
              const off = b.status !== BotStatus.ACTIVE;
              return (
                <option key={b.id} value={b.name} disabled={off && b.name !== kept}>
                  {b.spec?.displayName || b.name}
                  {off ? ` (${statusWord(b)}: turn it on first)` : " (active)"}
                </option>
              );
            })}
          </Select>
        )}
      </Field>
      {chosen && chosen.status !== BotStatus.ACTIVE && (
        <p className="small" role="note">
          {chosen.name} is {statusWord(chosen)}: work for it waits until it is active.
        </p>
      )}
      {error && <ErrorBanner message={error} />}
      {inactive.length > 0 && (
        <div className="link-row">
          {inactive.map((b) => (
            <Button key={b.id} size="sm" busy={activating === b.id} onClick={() => void activate(b)}>
              Turn on {b.name}
            </Button>
          ))}
        </div>
      )}
    </>
  );
}

/** Reads the pasted URL a moment after the person stops typing. */
function useParse(url: string, kind: IntegrationKind, enabled: boolean) {
  const [result, setResult] = useState<ParseIntegrationURLResponse>();
  const [error, setError] = useState<string>();
  const [parsing, setParsing] = useState(false);
  useEffect(() => {
    if (!enabled || !url.trim()) {
      setResult(undefined);
      setError(undefined);
      setParsing(false);
      return;
    }
    let cancelled = false;
    setParsing(true);
    const timer = setTimeout(() => {
      api.integrations
        .parseIntegrationURL({ url: url.trim(), kind })
        .then((r) => {
          if (cancelled) return;
          setResult(r);
          setError(undefined);
        })
        .catch((err: unknown) => {
          if (!cancelled) setError(friendlyError(err));
        })
        .finally(() => {
          if (!cancelled) setParsing(false);
        });
    }, PARSE_DELAY_MS);
    return () => {
      cancelled = true;
      clearTimeout(timer);
    };
  }, [url, kind, enabled]);
  return { result, error, parsing };
}

/**
 * `crewId` starts the dialog on that crew, as from a crew's own page; `url`
 * starts it on that address, as from a Setup card in chat.
 */
export function AddIntegrationDialog({
  open,
  onClose,
  platform,
  onAdded,
  crewId,
  url,
}: {
  open: boolean;
  onClose: () => void;
  platform: boolean;
  onAdded: () => void;
  crewId?: string;
  url?: string;
}) {
  return (
    <Dialog open={open} onClose={onClose} title="Add integration">
      {open && <AddIntegrationFlow onClose={onClose} platform={platform} onAdded={onAdded} initialCrewId={crewId} initialUrl={url} />}
    </Dialog>
  );
}

function AddIntegrationFlow({
  onClose,
  platform,
  onAdded,
  initialCrewId,
  initialUrl,
}: {
  onClose: () => void;
  platform: boolean;
  onAdded: () => void;
  initialCrewId?: string;
  initialUrl?: string;
}) {
  const [step, setStep] = useState<Step>(1);
  const [source, setSource] = useState<Source>("url");
  const [url, setUrl] = useState(initialUrl ?? "");
  const [chosenKind, setChosenKind] = useState(IntegrationKind.UNSPECIFIED);
  const parse = useParse(url, chosenKind, source === "url");
  const [name, setName] = useState("");
  const [nameTouched, setNameTouched] = useState(false);
  const [crewId, setCrewId] = useState(initialCrewId ?? "");
  const [defaultBot, setDefaultBot] = useState("");
  const [credential, setCredential] = useState({ username: "", token: "" });
  const [addWebhook, setAddWebhook] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [created, setCreated] = useState<CreateIntegrationResponse>();

  const crews = useManagedCrews(platform);
  useEffect(() => {
    if (!platform && !crewId && crews.data?.length) setCrewId(crews.data[0]!.id);
  }, [platform, crewId, crews.data]);

  const kind: IntegrationKind = source === "url" ? (parse.result && !parse.result.problem ? parse.result.kind : IntegrationKind.UNSPECIFIED) : source;
  const ambiguous = source === "url" && (chosenKind !== IntegrationKind.UNSPECIFIED || (!!parse.result && !parse.result.kind && looksLikeAddress(url)));
  const withCredential = hasUrl(kind);
  const lastStep = withCredential ? 3 : 2;
  const suggested = source === "url" ? (parse.result?.suggestedName ?? "") : `${KIND_LABEL[source]} alerts`;
  const effectiveName = nameTouched ? name : suggested;
  const token = credential.token.trim();
  const step1Ready = source !== "url" || (!!parse.result && !parse.result.problem && !!parse.result.kind && !parse.parsing);
  const step2Ready = !!effectiveName.trim() && (platform || !!crewId);

  const submit = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const res = await api.integrations.createIntegration({
        kind,
        url: source === "url" ? url.trim() : "",
        name: effectiveName.trim(),
        crewId,
        defaultBot,
        credential: withCredential && token ? { username: credential.username.trim(), token } : undefined,
        addWebhook: withCredential && !!token && addWebhook,
      });
      setCreated(res);
      setStep("result");
      onAdded();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  if (step === "result" && created?.integration && created.setup)
    return <AddResult created={created} onClose={onClose} />;

  return (
    <div className="wizard">
      <ol className="wizard-steps" aria-label="Steps">
        {(["What to connect", "Where its work goes", "Access"] as const).slice(0, lastStep).map((label, i) => (
          <li key={label} className={step === i + 1 ? "current" : typeof step === "number" && step > i + 1 ? "done" : ""} aria-current={step === i + 1 ? "step" : undefined}>
            <span className="wizard-num" aria-hidden>
              {i + 1}
            </span>
            {label}
          </li>
        ))}
      </ol>
      {error && <ErrorBanner message={error} />}

      {step === 1 && (
        <section aria-label="What to connect" className="wizard-body">
          <fieldset className="ceiling-fieldset">
            <legend className="field-label">What to connect</legend>
            <label className="radio">
              <input type="radio" name="int-source" checked={source === "url"} onChange={() => setSource("url")} /> A Jira or GitLab project, from its address
            </label>
            <label className="radio">
              <input type="radio" name="int-source" checked={source === IntegrationKind.CLOUD_MONITORING} onChange={() => setSource(IntegrationKind.CLOUD_MONITORING)} /> Cloud
              Monitoring alerts
            </label>
            <label className="radio">
              <input type="radio" name="int-source" checked={source === IntegrationKind.GRAFANA} onChange={() => setSource(IntegrationKind.GRAFANA)} /> Grafana alerts
            </label>
          </fieldset>
          {source === "url" ? (
            <>
              <Field
                label="Project address"
                hint="An issue, board, project or filter in Jira; a GitLab project's page or clone URL."
              >
                {(id, hintId) => (
                  <TextInput
                    id={id}
                    aria-describedby={hintId}
                    value={url}
                    onChange={(e) => setUrl(e.target.value)}
                    placeholder="https://acme.atlassian.net/browse/OPS-12"
                    autoFocus
                    spellCheck={false}
                  />
                )}
              </Field>
              <div aria-live="polite" className="parse-result">
                {parse.parsing && <p className="muted small">Reading the address…</p>}
                {!parse.parsing && parse.error && <ErrorBanner message={parse.error} />}
                {!parse.parsing && parse.result && !parse.result.problem && parse.result.kind !== IntegrationKind.UNSPECIFIED && (
                  <p className="parse-found">
                    <CircleCheck size={18} aria-hidden />
                    <span>
                      Found: <strong>{describeParse(parse.result)}</strong>
                    </span>
                  </p>
                )}
                {!parse.parsing && parse.result?.problem && (
                  <p className="parse-problem">
                    <AlertTriangle size={18} aria-hidden />
                    <span>{parse.result.problem}</span>
                  </p>
                )}
              </div>
              {ambiguous && (
                <fieldset className="ceiling-fieldset">
                  <legend className="field-label">Which is it?</legend>
                  {[IntegrationKind.GITLAB, IntegrationKind.JIRA].map((k) => (
                    <label key={k} className="radio">
                      <input type="radio" name="int-kind" checked={chosenKind === k} onChange={() => setChosenKind(k)} /> {k === IntegrationKind.GITLAB ? "GitLab (self-managed)" : "Jira (Data Center or Server)"}
                    </label>
                  ))}
                </fieldset>
              )}
            </>
          ) : (
            <p className="small muted">
              {KIND_LABEL[source]} has no address to paste. Workbench gives you an address and a secret; you create the{" "}
              {source === IntegrationKind.CLOUD_MONITORING ? "notification channel" : "contact point"} in {KIND_LABEL[source]} and attach it to your alerts.
            </p>
          )}
        </section>
      )}

      {step === 2 && (
        <section aria-label="Where its work goes" className="wizard-body">
          <p className="small muted">Routing rules in Git still come first. The default bot takes what no rule claims.</p>
          <Field label="Name">
            {(id) => (
              <TextInput
                id={id}
                value={effectiveName}
                onChange={(e) => {
                  setNameTouched(true);
                  setName(e.target.value);
                }}
              />
            )}
          </Field>
          {crews.error && <ErrorBanner message={crews.error} onRetry={crews.reload} />}
          {crews.data && crews.data.length === 0 && !platform ? (
            <p className="banner banner-info">You don't maintain a crew. A crew maintainer or a platform engineer adds a crew's integrations.</p>
          ) : (
            <Field label="Crew" hint={platform ? undefined : "The crews you maintain."}>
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
                  {crews.data?.map((c) => (
                    <option key={c.id} value={c.id}>
                      {c.name}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
          )}
          {crewId && (
            <DefaultBotField
              crewId={crewId}
              value={defaultBot}
              onChange={setDefaultBot}
              platform={platform}
              hint="Takes the work no routing rule claims. Without one, that work waits unrouted."
            />
          )}
        </section>
      )}

      {step === 3 && (
        <section aria-label="Access" className="wizard-body">
          <p className="small muted">Optional. Without a token, Workbench shows you what to paste where in {sourceName(kind)}.</p>
          <CredentialFields
            kind={kind}
            jiraCloud={isJiraCloud(parse.result?.baseUrl ?? "")}
            help={parse.result?.credentialHelp ?? ""}
            value={credential}
            onChange={(next) => {
              if (!credential.token.trim() && next.token.trim()) setAddWebhook(true);
              setCredential(next);
            }}
          />
          <label className="radio">
            <input type="checkbox" checked={!!token && addWebhook} disabled={!token} onChange={(e) => setAddWebhook(e.target.checked)} /> Add the webhook for me
          </label>
        </section>
      )}

      <footer className="wizard-footer">
        <Button variant="ghost" onClick={step === 1 ? onClose : () => setStep(((step as number) - 1) as Step)}>
          {step === 1 ? "Cancel" : "Back"}
        </Button>
        {step === lastStep ? (
          <Button variant="primary" busy={busy} disabled={!step1Ready || !step2Ready} onClick={() => void submit()}>
            Add integration
          </Button>
        ) : (
          <Button variant="primary" disabled={step === 1 ? !step1Ready : !step2Ready} onClick={() => setStep(((step as number) + 1) as Step)}>
            Next
          </Button>
        )}
      </footer>
    </div>
  );
}

/** What the person does next: nothing but a test, or the manual setup. */
export function AddResult({ created, onClose }: { created: CreateIntegrationResponse; onClose: () => void }) {
  const i = created.integration!;
  const setup = created.setup!;
  const source = sourceName(i.kind);
  const [test, setTest] = useState<TestIntegrationResponse>();
  const [testing, setTesting] = useState(false);
  const [testError, setTestError] = useState<string>();

  const sendTest = async () => {
    setTesting(true);
    setTestError(undefined);
    try {
      setTest(await api.integrations.testIntegration({ id: i.id }));
    } catch (err) {
      setTestError(friendlyError(err));
    } finally {
      setTesting(false);
    }
  };

  return (
    <div className="wizard">
      {setup.addedAutomatically ? (
        <>
          <div className="banner banner-success" role="status">
            <CircleCheck size={18} aria-hidden />
            <div>
              <p>
                <strong>Webhook added in {source}</strong>
              </p>
              <p className="small">
                {i.name} turns <strong>Connected</strong> when the first delivery arrives.
              </p>
            </div>
          </div>
          <div>
            <Button icon={<Send size={16} />} busy={testing} onClick={() => void sendTest()}>
              Send a test
            </Button>
          </div>
          {testError && <ErrorBanner message={testError} />}
          {test && <TestResults test={test} />}
          <SendSample integration={i} />
          {i.kind === IntegrationKind.GITLAB && <ImportIssues integration={i} />}
        </>
      ) : (
        <>
          {i.statusDetail && (
            <div className="banner banner-warning" role="status">
              <AlertTriangle size={18} aria-hidden />
              <span>{i.statusDetail}</span>
            </div>
          )}
          <h3 className="wizard-title">
            <KindIcon kind={i.kind} /> Add the webhook in {source}
          </h3>
          <p className="small muted">
            {i.name} turns <strong>Connected</strong> when the first delivery arrives. You can show this again from the integration's page.
          </p>
          <WebhookSetupView setup={setup} source={source} />
          <SendSample integration={i} />
          {i.kind === IntegrationKind.GITLAB && <ImportIssues integration={i} />}
        </>
      )}
      <footer className="wizard-footer">
        <ButtonLink to={`/integrations/${i.id}`} onClick={onClose} variant="secondary">
          <span>Open integration</span>
        </ButtonLink>
        <Button variant="primary" onClick={onClose}>
          Done
        </Button>
      </footer>
    </div>
  );
}
