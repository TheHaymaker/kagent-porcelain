import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { isPlatform } from "@/auth/roles";
import { UsageGroupBy, type UsageLine } from "@/gen/workbench/v1/usage_pb";
import { money } from "@/lib/format";
import { PageHeader } from "@/ui/PageHeader";
import { Meter } from "@/ui/Meter";
import { EmptyState, Skeleton, States } from "@/ui/States";
import { useWorkspace } from "@/layout/Workspace";
import { CrewBudgetSection } from "@/usage/CrewBudget";
import { limitLabel } from "@/usage/logic";

// The charts ask for the caller's own spend (mine: true): calls tied to
// them. A crew's spend tied to no person, such as its bots' runs, counts
// toward the crew's budget but is not in these charts.
const SCOPE = "These charts count only spend tied to you. Crew spend that isn't tied to a person, such as its bots' runs, counts toward the crew's budget but not here.";

/** Where setting limits, and spend that doesn't show, are explained for platform engineers. */
const LIMITS_DOCS_URL = "https://github.com/thehaymaker/kagent-porcelain/blob/main/docs/setup-checklist.md#10-spending-limits-and-spend-that-doesnt-show";

function since(days: number) {
  return timestampFromDate(new Date(Date.now() - days * 86400_000));
}

export function UsagePage() {
  const { me } = useAuth();
  const daily = useRpc(async (signal) => api.usage.getUsageSummary({ mine: true, groupBy: UsageGroupBy.DAY, since: since(14) }, { signal }), []);
  const byApp = useRpc(async (signal) => api.usage.getUsageSummary({ mine: true, groupBy: UsageGroupBy.APP, since: since(30) }, { signal }), []);
  const byModel = useRpc(async (signal) => api.usage.getUsageSummary({ mine: true, groupBy: UsageGroupBy.MODEL, since: since(30) }, { signal }), []);
  const limits = useRpc(async (signal) => (await api.usage.listLimits({}, { signal })).limits, []);
  const platform = isPlatform(me);
  // The crew the rail has active (P2.22): its budget, bots and sessions.
  const { crewId } = useWorkspace();

  return (
    <div className="page">
      <PageHeader
        title="Usage"
        description="What your work has cost and the limits that apply. A bot stops when it reaches a limit and says so."
      />
      {crewId && <CrewBudgetSection crewId={crewId} />}
      <section className="section" aria-labelledby="limits-title">
        <h2 id="limits-title">Your limits</h2>
        <States
          rpc={limits}
          loading={<Skeleton shape="cards" count={2} label="Loading limits" />}
          errorTitle="Limits didn't load"
          isEmpty={(items) => items.length === 0}
          empty={
            <EmptyState title={platform ? "No spending limits are set yet" : "No spending limit applies to you"}>
              {platform ? (
                <a href={LIMITS_DOCS_URL} target="_blank" rel="noreferrer">
                  How to set a limit
                  <span className="sr-only"> (opens in a new tab)</span>
                </a>
              ) : (
                "Your spending is not capped. A platform engineer can set a monthly limit for you or your team; you will see it here, and be told when you reach it."
              )}
            </EmptyState>
          }
        >
          {(items) => (
            <div className="stat-grid">
              {items.map((l) => {
                const spent = Number(l.spentCentsMtd);
                const cap = Number(l.monthlyCents);
                const label = limitLabel(l, me?.person?.id);
                return (
                  <div key={`${l.subject}-${l.subjectId}`} className="card stat">
                    <p className="stat-label">{label}</p>
                    <p className="stat-value">
                      {money(spent)} {cap > 0 && <span className="muted stat-of">of {money(cap)}</span>}
                    </p>
                    {cap > 0 && <Meter value={spent} max={cap} label={`${label}: ${money(spent)} of ${money(cap)}`} />}
                    <p className="muted small">{cap > 0 ? `${Math.round((spent / cap) * 100)}% used · ${money(Math.max(0, cap - spent))} left` : "No limit"}</p>
                  </div>
                );
              })}
            </div>
          )}
        </States>
      </section>

      <section className="section" aria-labelledby="daily-title">
        <h2 id="daily-title">Your spend per day, last 14 days</h2>
        <p className="muted small">{SCOPE}{crewId ? " The active crew's budget, with all its spend, is above." : ""}</p>
        <States
          rpc={daily}
          loading={<Skeleton shape="cards" count={1} label="Loading daily spend" />}
          errorTitle="Daily spend didn't load"
          isEmpty={(d) => d.lines.length === 0}
          empty={
            <p className="muted small">
              Nothing recorded for you yet. Your spend is counted for model calls made for you through Workbench's model gateway.
              {platform && (
                <>
                  {" "}
                  If agents ran but nothing shows,{" "}
                  <a href={LIMITS_DOCS_URL} target="_blank" rel="noreferrer">
                    the setup docs say what to check
                    <span className="sr-only"> (opens in a new tab)</span>
                  </a>
                  .
                </>
              )}
            </p>
          }
        >
          {(d) => <DailyBars lines={d.lines} total={Number(d.totalCostCents)} />}
        </States>
      </section>

      <div className="detail-grid">
        <section className="section" aria-labelledby="byapp-title">
          <h2 id="byapp-title">Your spend by app, this month</h2>
          <States rpc={byApp} loading={<Skeleton lines={3} label="Loading spend by app" />} errorTitle="Spend by app didn't load">
            {(d) => <Breakdown lines={d.lines} blank="Not tied to an app" />}
          </States>
        </section>
        <section className="section" aria-labelledby="bymodel-title">
          <h2 id="bymodel-title">Your spend by what was used, this month</h2>
          <States rpc={byModel} loading={<Skeleton lines={3} label="Loading spend by model" />} errorTitle="Spend by model didn't load">
            {(d) => <Breakdown lines={d.lines} />}
          </States>
        </section>
      </div>
    </div>
  );
}

function DailyBars({ lines, total }: { lines: UsageLine[]; total: number }) {
  const max = Math.max(1, ...lines.map((l) => Number(l.costCents)));
  const day = (key: string) => new Date(`${key}T12:00:00`).toLocaleDateString(undefined, { weekday: "short", day: "numeric", month: "short" });
  return (
    <div className="card chart-card">
      <p className="chart-total">
        {money(total)} <span className="muted small">in 14 days</span>
      </p>
      <div className="bars" role="list" aria-label={`Daily spend over 14 days, ${money(total)} in total. A table follows.`}>
        {lines.map((l) => {
          const cents = Number(l.costCents);
          return (
            <div key={l.key} className="bar-col" role="listitem" tabIndex={0} aria-label={`${day(l.key)}: ${money(cents)}`}>
              <span className="bar-tip" aria-hidden>
                {day(l.key)}
                <strong>{money(cents)}</strong>
              </span>
              <div className="bar" style={{ height: `${(cents / max) * 100}%` }} />
            </div>
          );
        })}
      </div>
      <div className="bars-axis" aria-hidden>
        <span>{lines[0] ? day(lines[0].key) : ""}</span>
        <span>{lines.at(-1) ? day(lines.at(-1)!.key) : ""}</span>
      </div>
      <details className="table-toggle">
        <summary>Show as a table</summary>
        <table className="table">
          <thead>
            <tr>
              <th scope="col">Day</th>
              <th scope="col">Spend</th>
            </tr>
          </thead>
          <tbody>
            {lines.map((l) => (
              <tr key={l.key}>
                <td>{day(l.key)}</td>
                <td>{money(l.costCents)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </details>
    </div>
  );
}

function Breakdown({ lines, blank = "Other" }: { lines: UsageLine[]; blank?: string }) {
  const max = Math.max(1, ...lines.map((l) => Number(l.costCents)));
  if (lines.length === 0) return <p className="muted">Nothing this month.</p>;
  return (
    <ul className="breakdown card">
      {lines.map((l) => (
        <li key={l.key || blank}>
          <span className="breakdown-label">{l.key || blank}</span>
          <span className="breakdown-track" aria-hidden>
            <span className="breakdown-fill" style={{ width: `${(Number(l.costCents) / max) * 100}%` }} />
          </span>
          <span className="breakdown-value">{money(l.costCents)}</span>
        </li>
      ))}
    </ul>
  );
}
