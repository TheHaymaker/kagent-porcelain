import { useEffect, useRef, useState } from "react";
import { useParams, useSearchParams } from "react-router";
import { KeyRound, Lock, Plus } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { SecretDialog } from "@/crews/SecretDialog";
import type { CrewSecret } from "@/gen/workbench/v1/secrets_pb";
import { personName } from "@/lib/format";
import { Button } from "@/ui/Button";
import { ConfirmDialog } from "@/ui/ConfirmDialog";
import { EmptyState, ErrorState, Skeleton } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { RelativeTime } from "@/ui/RelativeTime";

const NAME = /^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$/;

/**
 * A crew's secrets (P4.4): the passwords and keys its connectors use. The
 * screen lists names, never values, and is the only place a value is typed.
 * A link such as /crews/<id>/secrets?name=crm-lookup-upstream&for=CRM%20lookup
 * opens the form with the name filled in, so an agent can send a person here
 * instead of asking for the secret in chat.
 */
export function CrewSecretsPage() {
  const { crewId = "" } = useParams();
  const [params, setParams] = useSearchParams();
  const toast = useToast();
  const crew = useRpc(async (signal) => (await api.crews.getCrew({ id: crewId }, { signal })).crew, [crewId]);
  const list = useRpc(async (signal) => api.secrets.listCrewSecrets({ crewId }, { signal }), [crewId]);
  const [form, setForm] = useState<{ replacing?: CrewSecret } | undefined>();
  const [forgetting, setForgetting] = useState<CrewSecret>();

  const asked = params.get("name") ?? "";
  const askedName = NAME.test(asked) ? asked : "";
  const askedFor = (params.get("for") ?? "").slice(0, 80);
  const secrets = list.data?.secrets;
  const mayAdd = list.data?.callerMayAdd ?? false;

  // A link that names a secret opens the form for it, once the list is in,
  // and once only: storing reloads the list and must not reopen the form.
  const opened = useRef(false);
  useEffect(() => {
    if (!askedName || !secrets || form || opened.current) return;
    opened.current = true;
    const existing = secrets.find((s) => s.name === askedName);
    if (existing ? existing.callerMayChange : mayAdd) setForm({ replacing: existing });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [askedName, secrets]);

  const closeForm = () => {
    setForm(undefined);
    if (params.has("name") || params.has("for")) setParams({}, { replace: true });
  };

  const crewName = crew.data?.name ?? "this crew";
  const back = <Breadcrumbs items={[{ label: "Crews", to: "/crews" }, { label: crew.data?.name ?? "Crew", to: `/crews/${crewId}` }, { label: "Secrets" }]} />;

  return (
    <div className="page crew-secrets">
      {back}
      <header className="page-header">
        <div>
          <h1>Secrets</h1>
          <p className="page-desc">
            Passwords and keys {crewName}&rsquo;s connectors use to reach other systems. Workbench keeps them
            encrypted and never shows them again. Integration access tokens are kept on each integration&rsquo;s
            page, not here.
          </p>
        </div>
        <div className="page-actions">
          {mayAdd && (
            <Button variant="primary" icon={<Plus size={16} />} onClick={() => setForm({})}>
              Add a secret
            </Button>
          )}
        </div>
      </header>

      <div className="banner banner-info" role="note">
        <Lock size={18} aria-hidden />
        <span>Never paste a password or key into a chat: chats are kept and agents read them. Enter it here, and tell the agent it&rsquo;s stored.</span>
      </div>

      {list.error && !list.data ? (
        <ErrorState title="This crew's secrets didn't load" message={list.error} onRetry={list.reload} />
      ) : !secrets ? (
        <Skeleton shape="rows" count={3} label="Loading secrets" />
      ) : secrets.length === 0 ? (
        <EmptyState icon={<KeyRound size={22} />} title="No secrets yet">
          {mayAdd ? (
            <p>A connector&rsquo;s setup tells you which secret it needs and what to call it. Add it here when the other system&rsquo;s owner gives you one.</p>
          ) : (
            <p>This Workbench isn&rsquo;t set up to keep secrets yet. A platform engineer needs to give it an encryption key.</p>
          )}
        </EmptyState>
      ) : (
        <div className="table-wrap">
          <table className="table secrets-table">
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">What it&rsquo;s for</th>
                <th scope="col">Value</th>
                <th scope="col">Entered</th>
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {secrets.map((s) => (
                <tr key={s.id}>
                  <th scope="row" className="mono">
                    {s.name}
                  </th>
                  <td>{s.purpose || <span className="muted">Not said</span>}</td>
                  <td>
                    <span className="secret-hidden">
                      <Lock size={14} aria-hidden /> {s.hint.length > 1 ? `Hidden, ends in ${s.hint.slice(1)}` : "Hidden"}
                    </span>
                  </td>
                  <td>
                    <RelativeTime at={s.setAt} /> by {personName(s.setBy)}
                  </td>
                  <td>
                    <div className="row-actions">
                    {s.callerMayChange ? (
                      <>
                        <Button size="sm" onClick={() => setForm({ replacing: s })} aria-label={`Replace ${s.name}`}>
                          Replace
                        </Button>
                        <Button size="sm" variant="ghost" onClick={() => setForgetting(s)} aria-label={`Forget ${s.name}`}>
                          Forget
                        </Button>
                      </>
                    ) : (
                      <span className="muted small">Only {personName(s.setBy)} or a maintainer can change it</span>
                    )}
                  </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      <SecretDialog
        open={!!form}
        crewId={crewId}
        crewName={crewName}
        replacing={form?.replacing}
        suggestedName={askedName}
        suggestedPurpose={askedFor ? `For ${askedFor}` : ""}
        onClose={closeForm}
        onSaved={(secret, replaced) => {
          closeForm();
          list.reload();
          toast(replaced ? `Replaced ${secret.name}. The old value is gone.` : `Stored ${secret.name}. Workbench won't show it again.`, "success");
        }}
      />
      <ConfirmDialog
        open={!!forgetting}
        title={`Forget ${forgetting?.name ?? "this secret"}?`}
        confirmLabel="Forget secret"
        tone="danger"
        onCancel={() => setForgetting(undefined)}
        onConfirm={async () => {
          if (!forgetting) return;
          try {
            await api.secrets.forgetCrewSecret({ crewId, name: forgetting.name });
          } catch (err) {
            throw new Error(friendlyError(err), { cause: err });
          }
          toast(`Forgot ${forgetting.name}.`, "success");
          setForgetting(undefined);
          list.reload();
        }}
      >
        <p>Whatever uses it stops working until someone enters a new one. Workbench can&rsquo;t bring it back.</p>
      </ConfirmDialog>
    </div>
  );
}
