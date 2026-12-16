import { useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router";
import { SetupCardView } from "@/a2ui/SetupCard";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { PageHeader } from "@/ui/PageHeader";

/**
 * Where GitLab sends the person back after they sign in for a setup run
 * (ADR 0022). It hands GitLab's state and code to the server once, takes
 * them out of the address and history, and shows the run as it goes on.
 */
export function IntegrationSetupCallbackPage() {
  const [params] = useSearchParams();
  const state = params.get("state") ?? "";
  const code = params.get("code") ?? "";
  const providerError = params.get("error") ?? "";
  const setupId = state.split(".")[0] ?? "";
  const sent = useRef(false);
  const [done, setDone] = useState(false);
  const [error, setError] = useState<string>();

  useEffect(() => {
    // The state works once, so it is sent once, even when React runs this twice.
    if (sent.current) return;
    sent.current = true;
    window.history.replaceState(null, "", window.location.pathname);
    if (!state) {
      setError("This page is where GitLab sends you back during a setup. Start the setup from its card.");
      return;
    }
    api.integrations
      .completeIntegrationSetup({ state, code, error: providerError })
      .then(() => setDone(true))
      .catch((err: unknown) => setError(friendlyError(err)));
  }, [state, code, providerError]);

  return (
    <div className="page">
      <Breadcrumbs items={[{ label: "Integrations", to: "/integrations" }, { label: "Setup" }]} />
      <PageHeader title="Connect a project" description="Back from GitLab: Workbench is finishing the setup." />
      <div style={{ maxWidth: 640 }}>
        {error && (
          <p className="a2-error" role="alert">
            {error}
          </p>
        )}
        {(done || error) && setupId && <SetupCardView setupId={setupId} title="" />}
        {!done && !error && <p className="muted">Finishing the setup…</p>}
        {done && <p className="muted small">If this opened in a window of its own, you can close it: the card in the chat shows the same.</p>}
      </div>
    </div>
  );
}
