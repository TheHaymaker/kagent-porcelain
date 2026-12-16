/**
 * The Setup card (integration setup agent, ADR 0022): a setup run the
 * Concierge offered in chat. The agent names the run; the plan, the steps
 * and whether this person may start or cancel it come from
 * IntegrationService.GetIntegrationSetup, never from the agent. It shows
 * exactly what token Workbench would make before anyone presses Start, and
 * never shows a token. On the browser way in, a live run shows the setup
 * browser (SetupBrowserPanel) on the page.
 */
import { useEffect, useState } from "react";
import { Link as RouterLink } from "react-router";
import { CheckCircle2, CircleDashed, CircleSlash, Loader2, XCircle } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import {
  IntegrationSetupStatus,
  IntegrationSetupStepState,
  IntegrationSetupWayIn,
  type IntegrationSetup,
  type IntegrationSetupPlan,
} from "@/gen/workbench/v1/integrations_pb";
import type { Tone } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button, ButtonLink } from "@/ui/Button";
import { SetupBrowserPanel } from "./SetupBrowserPanel";
import "./setup.css";

export const SETUP_STATUS_LABEL: Record<IntegrationSetupStatus, string> = {
  [IntegrationSetupStatus.UNSPECIFIED]: "Unknown",
  [IntegrationSetupStatus.OFFERED]: "Not started",
  [IntegrationSetupStatus.STARTED]: "Running",
  [IntegrationSetupStatus.FINISHED]: "Connected",
  [IntegrationSetupStatus.FAILED]: "Stopped",
  [IntegrationSetupStatus.CANCELLED]: "Cancelled",
};

const SETUP_STATUS_TONE: Record<IntegrationSetupStatus, Tone> = {
  [IntegrationSetupStatus.UNSPECIFIED]: "neutral",
  [IntegrationSetupStatus.OFFERED]: "info",
  [IntegrationSetupStatus.STARTED]: "accent",
  [IntegrationSetupStatus.FINISHED]: "success",
  [IntegrationSetupStatus.FAILED]: "danger",
  [IntegrationSetupStatus.CANCELLED]: "neutral",
};

const STEP_STATE_LABEL: Record<IntegrationSetupStepState, string> = {
  [IntegrationSetupStepState.UNSPECIFIED]: "Waiting",
  [IntegrationSetupStepState.PENDING]: "Waiting",
  [IntegrationSetupStepState.RUNNING]: "In progress",
  [IntegrationSetupStepState.DONE]: "Done",
  [IntegrationSetupStepState.FAILED]: "Failed",
  [IntegrationSetupStepState.SKIPPED]: "Skipped",
};

function StepIcon({ state }: { state: IntegrationSetupStepState }) {
  switch (state) {
    case IntegrationSetupStepState.DONE:
      return <CheckCircle2 size={16} className="a2-setup-icon done" aria-hidden />;
    case IntegrationSetupStepState.RUNNING:
      return <Loader2 size={16} className="a2-setup-icon running spin" aria-hidden />;
    case IntegrationSetupStepState.FAILED:
      return <XCircle size={16} className="a2-setup-icon failed" aria-hidden />;
    case IntegrationSetupStepState.SKIPPED:
      return <CircleSlash size={16} className="a2-setup-icon" aria-hidden />;
    default:
      return <CircleDashed size={16} className="a2-setup-icon" aria-hidden />;
  }
}

const ROLE_LABEL: Record<string, string> = { guest: "Guest", reporter: "Reporter", developer: "Developer" };

/** The plan in plain words: exactly what Workbench would make, and where it keeps it. */
export function planWords(target: string, plan: IntegrationSetupPlan | undefined): string[] {
  if (!plan) return [];
  const role = ROLE_LABEL[plan.tokenRole] ?? plan.tokenRole;
  const scopes = plan.tokenScopes.join(", ");
  return [
    `A project token named ${plan.tokenName} for ${target}, with the ${role} role and the ${scopes} scope${plan.tokenScopes.length === 1 ? "" : "s"}, lasting ${plan.tokenDays} days.`,
    `It is stored for the crew's bots as the secret ${plan.secretName}, and is never shown in chat.`,
    "The webhook is added under your own GitLab sign-in.",
  ];
}

/** Where the person adds the project by hand: Add integration, on this address and crew. */
export function addByHandLink(s: Pick<IntegrationSetup, "url" | "crewId">): string {
  const q = new URLSearchParams({ add: s.url });
  if (s.crewId) q.set("crew", s.crewId);
  return `/integrations?${q.toString()}`;
}

function hostOf(base: string): string {
  try {
    return new URL(base).host;
  } catch {
    return base;
  }
}

export function SetupCardView({ setupId, title }: { setupId: string; title: string }) {
  const [running, setRunning] = useState(false);
  const rpc = useRpc(async (signal) => (await api.integrations.getIntegrationSetup({ id: setupId }, { signal })).setup, [setupId], {
    pollMs: running ? 4000 : 15000,
  });
  const setup = rpc.data;
  const live = setup?.status === IntegrationSetupStatus.STARTED;
  // Poll quickly only while the run is moving.
  useEffect(() => setRunning(live), [live]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();

  const target = setup?.target || title || "this project";
  const open = setup?.status === IntegrationSetupStatus.OFFERED;
  const byHand = setup?.wayIn === IntegrationSetupWayIn.MANUAL;
  const inBrowser = setup?.wayIn === IntegrationSetupWayIn.BROWSER;

  /**
   * Start opens GitLab's sign-in in a window of its own. The window is
   * opened on the click itself, so the browser allows it, and pointed at
   * GitLab once Workbench answers; without one, this tab goes there.
   */
  async function start() {
    if (inBrowser) return startBrowser();
    setBusy(true);
    setError(undefined);
    const w = window.open("", "workbench-gitlab-sign-in", "popup,width=640,height=760");
    try {
      const res = await api.integrations.startIntegrationSetup({ id: setupId });
      if (res.setup) rpc.setData(res.setup);
      if (!res.signInUrl.startsWith("https://") && !res.signInUrl.startsWith("http://")) throw new Error("Workbench didn't send a sign-in address");
      if (w) {
        // GitLab's page gets no handle on this one.
        w.opener = null;
        w.location.href = res.signInUrl;
      } else {
        window.location.assign(res.signInUrl);
      }
    } catch (err) {
      w?.close();
      setError(friendlyError(err));
      rpc.reload();
    } finally {
      setBusy(false);
    }
  }

  /** Start on the browser way in opens the setup browser on this page: no window. */
  async function startBrowser() {
    setBusy(true);
    setError(undefined);
    try {
      const res = await api.integrations.startIntegrationSetup({ id: setupId });
      if (res.setup) rpc.setData(res.setup);
    } catch (err) {
      setError(friendlyError(err));
      rpc.reload();
    } finally {
      setBusy(false);
    }
  }

  async function cancel() {
    setBusy(true);
    setError(undefined);
    try {
      const res = await api.integrations.cancelIntegrationSetup({ id: setupId });
      if (res.setup) rpc.setData(res.setup);
    } catch (err) {
      setError(friendlyError(err));
      rpc.reload();
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="a2-setup" aria-label={`Set up ${target}`}>
      <div className="a2-setup-head">
        <div className="a2-setup-title">
          <span className="detail-label">Connect a GitLab project</span>
          <span className="a2-setup-name">{target}</span>
        </div>
        {setup && <Badge tone={SETUP_STATUS_TONE[setup.status]}>{SETUP_STATUS_LABEL[setup.status]}</Badge>}
      </div>
      {rpc.error && !setup && <p className="muted small">Couldn't load the setup. {rpc.error}</p>}
      {setup && (
        <>
          {setup.crewSlug && <p className="muted small">For crew {setup.crewSlug}</p>}
          {open && !byHand && (
            <div className="a2-setup-plan">
              <p className="detail-label">What Workbench will make</p>
              <ul>
                {planWords(setup.target, setup.plan).map((w) => (
                  <li key={w}>{w}</li>
                ))}
              </ul>
            </div>
          )}
          <ol className="a2-setup-steps" aria-label="Steps">
            {setup.steps.map((st) => (
              <li key={st.key} className={`a2-setup-step state-${IntegrationSetupStepState[st.state].toLowerCase()}`}>
                <StepIcon state={st.state} />
                <span className="a2-setup-step-label">{st.label}</span>
                <span className="sr-only">{STEP_STATE_LABEL[st.state]}</span>
                {st.note && <span className="a2-setup-step-note muted small">{st.note}</span>}
              </li>
            ))}
          </ol>
          {open && inBrowser && setup.canStart && (
            <p className="muted small">
              Start opens GitLab in a setup browser on this page. You sign in yourself, check what Workbench filled in, and press Create and Add webhook yourself.
            </p>
          )}
          {setup.browserLive && <SetupBrowserPanel setupId={setupId} onStop={() => void cancel()} onEnded={() => rpc.reload()} />}
          {setup.detail && (
            <p className="a2-error" role="alert">
              {setup.detail}
            </p>
          )}
          {open && byHand && (
            <p className="muted small">
              Workbench can't sign in to {hostOf(setup.baseUrl)} for you yet, so a maintainer of the crew adds the project on the Integrations page, with a project
              token that has the {ROLE_LABEL[setup.plan?.tokenRole ?? ""] ?? "Developer"} role and the {setup.plan?.tokenScopes.join(", ") || "api"} scope. This card turns to
              Connected once it is there.
            </p>
          )}
          {setup.status === IntegrationSetupStatus.FINISHED && setup.integrationId && (
            <p className="small">
              <RouterLink to={`/integrations/${encodeURIComponent(setup.integrationId)}`}>Open the integration</RouterLink>
              {setup.tokenExpiresOn && <span className="muted"> · the token lasts until {setup.tokenExpiresOn}</span>}
            </p>
          )}
          {error && (
            <p className="a2-error" role="alert">
              {error}
            </p>
          )}
          {open && !byHand && !setup.canStart && <p className="muted small">A maintainer of the crew presses Start and signs in to GitLab.</p>}
          {setup.status === IntegrationSetupStatus.STARTED && inBrowser && !setup.browserLive && (
            <p className="muted small">The setup browser is open for the person who started this run.</p>
          )}
          {(open || setup.canCancel || setup.canStart) && (
            <div className="a2-setup-actions">
              {setup.canStart && (
                <Button variant="primary" onClick={() => void start()} disabled={busy}>
                  {open || inBrowser ? "Start" : "Sign in again"}
                </Button>
              )}
              {open && byHand && (
                <ButtonLink to={addByHandLink(setup)} variant="primary">
                  Add it on Integrations
                </ButtonLink>
              )}
              {setup.canCancel && (
                <Button variant="ghost" onClick={() => void cancel()} disabled={busy}>
                  Cancel setup
                </Button>
              )}
            </div>
          )}
        </>
      )}
    </div>
  );
}
