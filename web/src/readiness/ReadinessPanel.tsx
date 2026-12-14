import { Link } from "react-router";
import { AlertTriangle, CheckCircle2, Circle } from "lucide-react";
import { api } from "@/api/clients";
import { CreatePrompt } from "@/crews/CreatePrompt";
import { useRpc } from "@/api/useRpc";
import { ReadinessStatus, type ReadinessCheck, type ReadinessKind } from "@/gen/workbench/v1/readiness_pb";
import { isNotSetUp } from "@/integrations/logic";
import { Badge } from "@/ui/Badge";
import { ErrorBanner } from "@/ui/States";
import { groupChecks, READINESS_STATUS_LABEL, READINESS_STATUS_TONE, readinessSummary } from "./logic";

const ICON: Record<ReadinessStatus, typeof Circle> = {
  [ReadinessStatus.UNSPECIFIED]: Circle,
  [ReadinessStatus.READY]: CheckCircle2,
  [ReadinessStatus.NEEDS_YOU]: AlertTriangle,
  [ReadinessStatus.OPTIONAL]: Circle,
};

/**
 * What an integration, crew or bot still needs before its work can run,
 * as a checklist with a fix link on each line (ADR 0020 section 3). It
 * stays open at the top of the page until everything is ready, then folds
 * to one line.
 */
export function ReadinessPanel({ kind, id, here }: { kind: ReadinessKind; id: string; here: string }) {
  const res = useRpc(
    async (signal) => {
      try {
        return await api.readiness.getReadiness({ kind, id }, { signal });
      } catch (err) {
        if (isNotSetUp(err)) return undefined;
        throw err;
      }
    },
    [kind, id],
    { pollMs: 30000 },
  );
  if (res.error && !res.data) return <ErrorBanner message={res.error} onRetry={res.reload} />;
  const checks = res.data?.checks ?? [];
  if (checks.length === 0) return null;
  const ready = res.data?.ready ?? false;
  const body = (
    <div className="readiness-groups">
      {groupChecks(checks).map((g) => (
        <div key={g.key} className="readiness-group">
          {g.title && <p className="detail-label">{g.title}</p>}
          <ul className="readiness-list">
            {g.checks.map((c, i) => (
              <CheckLine key={`${c.code}:${i}`} check={c} here={here} onCreated={res.reload} />
            ))}
          </ul>
        </div>
      ))}
    </div>
  );
  return (
    <section aria-labelledby="readiness-title" className={`section readiness ${ready ? "readiness-ready" : "readiness-blocked"}`}>
      {ready ? (
        <details>
          <summary>
            <h2 id="readiness-title" className="inline-h">
              Readiness
            </h2>{" "}
            <Badge tone="success">{readinessSummary(checks)}</Badge>
          </summary>
          {body}
        </details>
      ) : (
        <>
          <div className="section-head">
            <h2 id="readiness-title">Readiness</h2>
            <Badge tone="warning">{readinessSummary(checks)}</Badge>
          </div>
          {body}
        </>
      )}
    </section>
  );
}

function CheckLine({ check: c, here, onCreated }: { check: ReadinessCheck; here: string; onCreated: () => void }) {
  const Icon = ICON[c.status];
  const link = c.fix?.link;
  if (c.create && c.status !== ReadinessStatus.READY) {
    return (
      <li className={`readiness-line readiness-${READINESS_STATUS_TONE[c.status]}`} data-code={c.code}>
        <Icon size={16} aria-hidden />
        <div className="readiness-text">
          <span>{c.message}</span>
          <CreatePrompt offer={c.create} onCreated={onCreated} />
        </div>
        <Badge tone={READINESS_STATUS_TONE[c.status]}>{READINESS_STATUS_LABEL[c.status]}</Badge>
      </li>
    );
  }
  return (
    <li className={`readiness-line readiness-${READINESS_STATUS_TONE[c.status]}`} data-code={c.code}>
      <Icon size={16} aria-hidden />
      <div className="readiness-text">
        <span>{c.message}</span>
        {c.status !== ReadinessStatus.READY && c.fix?.label && (
          <span className="small">
            {link && link !== here ? <Link to={link}>{c.fix.label}</Link> : <span className="muted">{c.fix.label}</span>}
          </span>
        )}
      </div>
      <Badge tone={READINESS_STATUS_TONE[c.status]}>{READINESS_STATUS_LABEL[c.status]}</Badge>
    </li>
  );
}
