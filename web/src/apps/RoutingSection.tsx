import { useState } from "react";
import { ExternalLink, RefreshCw } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import type { AppRouting } from "@/gen/workbench/v1/apps_pb";
import { relativeTime, safeHttpsUrl } from "@/lib/format";
import { Button } from "@/ui/Button";
import { ErrorBanner, Loading } from "@/ui/States";
import { NONE } from "@/lib/words";

const short = (commit: string) => commit.slice(0, 8);

/**
 * A linked project's routing rules (P5.16), read-only: they live in the
 * repository's .workbench/routing.yaml and change by merge request there.
 * Shows the commit of the file in force and, when a newer file was not
 * taken, why.
 */
export function RoutingSection({ appId }: { appId: string }) {
  const routing = useRpc(async (signal) => (await api.apps.getAppRouting({ appId }, { signal })).routing, [appId]);
  const [fresh, setFresh] = useState<AppRouting>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const r = fresh ?? routing.data;

  const check = async () => {
    setBusy(true);
    setError(undefined);
    try {
      setFresh((await api.apps.syncAppRouting({ appId })).routing);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section aria-labelledby="routing-title" className="section">
      <div className="section-head">
        <h2 id="routing-title">Routing</h2>
        {r && (
          <Button size="sm" variant="ghost" icon={<RefreshCw size={14} />} busy={busy} onClick={() => void check()}>
            Check again
          </Button>
        )}
      </div>
      {routing.error && !r && <ErrorBanner message={routing.error} onRetry={routing.reload} />}
      {!r && !routing.error && <Loading label="Loading routing rules" />}
      {error && <ErrorBanner message={error} />}
      {r && (
        <>
          <p className="muted">
            Which bot takes which of this project's items is decided by <code>{r.file}</code> on the repository's default branch. Change it with a merge
            request there; Workbench reads it every few minutes and shows it here.
          </p>
          {r.problem && (
            <div className="banner banner-warning" role="status">
              <span>
                <strong>{r.problemCommit ? `The newest file (commit ${short(r.problemCommit)}) is not in use.` : "The file could not be read."}</strong>{" "}
                {r.inForce ? "The rules below stay in force." : "Workbench's central rules route this project's items meanwhile."}
                <pre className="routing-problem">{r.problem}</pre>
              </span>
            </div>
          )}
          {!r.inForce && !r.problem && (
            <p>
              {r.checked
                ? `This repository has no ${r.file}, so Workbench's central rules route its items.`
                : "Workbench has not read this repository yet."}
            </p>
          )}
          {r.inForce && (
            <>
              <p className="small">
                In force: commit <CommitLink routing={r} />
                {r.checkedAt ? `, checked ${relativeTime(r.checkedAt)}` : ""}.
              </p>
              <div className="table-wrap">
                <table className="table">
                  <caption className="sr-only">Routing rules, first match wins</caption>
                  <thead>
                    <tr>
                      <th scope="col">Rule</th>
                      <th scope="col">Matches</th>
                      <th scope="col">Goes to</th>
                    </tr>
                  </thead>
                  <tbody>
                    {r.rules.map((rule) => (
                      <tr key={rule.name}>
                        <td>{rule.name}</td>
                        <td>{rule.match}</td>
                        <td>{rule.action === "ignore" ? <span className="muted">Ignored</span> : rule.bot}</td>
                      </tr>
                    ))}
                    <tr>
                      <td className="muted">Anything else</td>
                      <td className="muted">{NONE}</td>
                      <td>{defaultText(r.default)}</td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </>
          )}
        </>
      )}
    </section>
  );
}

function defaultText(d: string): string {
  if (d.startsWith("route to ")) return d.slice("route to ".length);
  if (d === "ignore") return "Ignored";
  return "The integration's default bot, or left for a person";
}

function CommitLink({ routing }: { routing: AppRouting }) {
  const url = safeHttpsUrl(routing.commitUrl);
  if (!url) return <code>{short(routing.commit)}</code>;
  return (
    <a href={url} target="_blank" rel="noopener noreferrer">
      <code>{short(routing.commit)}</code> <ExternalLink size={12} aria-hidden />
      <span className="sr-only"> (opens in a new tab)</span>
    </a>
  );
}
