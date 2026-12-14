import { useState } from "react";
import { FlaskConical, History, Plus, X } from "lucide-react";
import { Link } from "react-router";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import {
  IntegrationKind,
  type Integration,
} from "@/gen/workbench/v1/integrations_pb";
import type {
  DryRunRoutingResponse,
  RoutingRule,
  WorkItem,
} from "@/gen/workbench/v1/ingest_pb";
import {
  limitText,
  matchText,
  rulesFor,
  targetText,
  wbCommand,
} from "@/integrations/routing";
import { Button } from "@/ui/Button";
import { ConfirmDialog } from "@/ui/ConfirmDialog";
import { CopyButton } from "@/ui/CopyButton";
import { ErrorBanner, Skeleton } from "@/ui/States";
import { useToast } from "@/ui/Toast";

/**
 * Routing on an integration's page (P5.5, integrations_routing): the label
 * opt-in, Triage's comment switch, the routing rules read-only from Git,
 * a dry run for one item, Replay for platform engineers and the wb hint. Rules change by merge
 * request in the repo; nothing here edits them.
 */
export function RoutingSection({
  integration: i,
  platform,
  onSaved,
}: {
  integration: Integration;
  platform: boolean;
  onSaved: (i: Integration) => void;
}) {
  const issues =
    i.kind === IntegrationKind.GITLAB || i.kind === IntegrationKind.JIRA;
  return (
    <section aria-labelledby="routing-title" className="section">
      <h2 id="routing-title">Routing</h2>
      {issues && <LabelsAndComments integration={i} onSaved={onSaved} />}
      <RulesTable integration={i} />
      <DryRun integration={i} />
      {platform && <ReplayItems integration={i} />}
      <div className="routing-cli">
        <h3 className="eyebrow">Drive it from your editor or terminal</h3>
        <p className="small muted">
          Connect Claude Code to /mcp, or use the wb CLI, to list these items,
          start a bot or look at the Board.
        </p>
        <div className="row-actions">
          <code className="mono small wrap">{wbCommand(i.id)}</code>
          <CopyButton text={wbCommand(i.id)} label="Copy command" />
        </div>
      </div>
    </section>
  );
}

/** The label opt-in as chips, and the switch for Triage's comment, saved as they change. */
function LabelsAndComments({
  integration: i,
  onSaved,
}: {
  integration: Integration;
  onSaved: (i: Integration) => void;
}) {
  const toast = useToast();
  const [adding, setAdding] = useState(false);
  const [label, setLabel] = useState("");
  const [busy, setBusy] = useState(false);
  const save = async (
    mask: "label_filter" | "handoff_comments",
    labelFilter: string[],
    handoffComments: boolean,
    done: string,
  ) => {
    setBusy(true);
    try {
      const { integration: next } = await api.integrations.updateIntegration({
        id: i.id,
        updateMask: [mask],
        labelFilter,
        handoffComments,
      });
      if (next) onSaved(next);
      toast(done, "success");
      return true;
    } catch (err) {
      toast(friendlyError(err), "danger");
      return false;
    } finally {
      setBusy(false);
    }
  };
  const add = async () => {
    const name = label.trim();
    const more =
      !name || i.labelFilter.some((l) => l.toLowerCase() === name.toLowerCase())
        ? i.labelFilter
        : [...i.labelFilter, name];
    if (more.length === i.labelFilter.length) {
      setAdding(false);
      setLabel("");
      return;
    }
    if (
      await save(
        "label_filter",
        more,
        i.handoffComments,
        `Only issues labelled ${more.join(", ")} go to bots now.`,
      )
    ) {
      setAdding(false);
      setLabel("");
    }
  };
  return (
    <div className="routing-settings">
      <div>
        <h3 className="eyebrow">Only issues with these labels</h3>
        <ul className="chip-list" aria-label="Labels that send issues to bots">
          {i.labelFilter.map((l) => (
            <li key={l} className="chip">
              {l}
              {i.canManage && (
                <button
                  type="button"
                  className="chip-remove"
                  aria-label={`Remove ${l}`}
                  disabled={busy}
                  onClick={() => {
                    const rest = i.labelFilter.filter((x) => x !== l);
                    void save(
                      "label_filter",
                      rest,
                      i.handoffComments,
                      rest.length
                        ? `Removed ${l}.`
                        : "Every issue goes to bots now.",
                    );
                  }}
                >
                  <X size={12} aria-hidden />
                </button>
              )}
            </li>
          ))}
          {!i.labelFilter.length && (
            <li className="muted small">None: every issue goes to bots.</li>
          )}
        </ul>
        {i.canManage &&
          (adding ? (
            <form
              className="row-actions"
              onSubmit={(e) => {
                e.preventDefault();
                void add();
              }}
            >
              <label className="sr-only" htmlFor="new-label">
                Label name
              </label>
              <input
                id="new-label"
                className="input input-sm"
                value={label}
                spellCheck={false}
                placeholder="label name"
                onChange={(e) => setLabel(e.target.value)}
              />
              <Button
                size="sm"
                type="submit"
                busy={busy}
                disabled={!label.trim()}
              >
                Add
              </Button>
              <Button
                size="sm"
                variant="ghost"
                onClick={() => setAdding(false)}
              >
                Cancel
              </Button>
            </form>
          ) : (
            <Button
              size="sm"
              variant="ghost"
              icon={<Plus size={14} />}
              onClick={() => setAdding(true)}
            >
              Add label
            </Button>
          ))}
        <p className="small muted">
          Lets maintainers opt issues in, to keep the crew's spend predictable.
          Other issues stay in the Inbox and go to no bot.
        </p>
      </div>
      <div>
        <h3 className="eyebrow" id="triage-comment-label">
          Post Triage's reasoning on{" "}
          {i.kind === IntegrationKind.JIRA ? "Jira" : "GitLab"}
        </h3>
        <button
          type="button"
          role="switch"
          className={`switch${i.handoffComments ? " is-on" : ""}`}
          aria-checked={i.handoffComments}
          aria-labelledby="triage-comment-label"
          disabled={!i.canManage || busy}
          onClick={() =>
            void save(
              "handoff_comments",
              i.labelFilter,
              !i.handoffComments,
              i.handoffComments
                ? "Triage no longer comments on handoffs."
                : "Triage comments on each handoff.",
            )
          }
        >
          {i.handoffComments ? "On" : "Off"}
        </button>
        <p className="small muted">
          Triage posts one short comment per handoff, so engineers see which bot
          picked up the issue.
        </p>
      </div>
    </div>
  );
}

/** The routing rules, read-only: the integration's own default, the file's rules that can match its work, and Workbench's own rules. */
function RulesTable({ integration: i }: { integration: Integration }) {
  const rules = useRpc(
    async (signal) =>
      api.workItems.getRoutingRules({ integrationId: i.id }, { signal }),
    [i.id],
  );
  const [all, setAll] = useState(false);
  if (rules.loading && !rules.data)
    return <Skeleton shape="rows" count={3} label="Loading routing rules" />;
  if (rules.error && !rules.data)
    return <ErrorBanner message={rules.error} onRetry={rules.reload} />;
  const r = rules.data;
  if (!r) return null;
  const { applies, others } = rulesFor(r.rules);
  const shown = all ? r.rules : applies;
  const row = (rule: RoutingRule) => (
    <tr key={rule.name}>
      <td>
        {matchText(rule.match)}
        <div className="muted small mono">{rule.name}</div>
      </td>
      <td>{targetText(rule)}</td>
      <td className="small">
        {limitText(rule.target) || <span className="muted">—</span>}
      </td>
    </tr>
  );
  return (
    <div className="routing-rules">
      <h3 className="eyebrow">
        Routing rules (read-only · from Git){" "}
        <code className="mono">{r.file}</code>
        {r.version && (
          <span className="muted small"> · version {r.version}</span>
        )}
      </h3>
      {!r.configured ? (
        <p className="small muted">
          Ingestion has no routing rules loaded, so work waits in the Inbox.
        </p>
      ) : (
        <>
          <p className="small muted">
            Tried in order; the first match wins. They change by merge request
            in Git, with a platform engineer's review.
          </p>
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th scope="col">Event / match</th>
                  <th scope="col">Target bot</th>
                  <th scope="col">Limit</th>
                </tr>
              </thead>
              <tbody>
                {shown.map(row)}
                <tr>
                  <td>
                    Work no rule routes
                    <div className="muted small">integration default</div>
                  </td>
                  <td>
                    {i.crewId && i.defaultBot ? (
                      `${i.defaultBot} (the default bot)`
                    ) : (
                      <span className="muted">
                        None: it waits in the Inbox for a person
                      </span>
                    )}
                  </td>
                  <td className="small muted">
                    {r.default?.action === "ignore"
                      ? "The file's default ignores it first"
                      : "—"}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          {others.length > 0 && (
            <button
              type="button"
              className="link-btn small"
              onClick={() => setAll(!all)}
            >
              {all
                ? "Show only rules for this integration"
                : `Show every rule (${others.length} more can't match this integration)`}
            </button>
          )}
        </>
      )}
      <details className="routing-builtin">
        <summary className="small">
          Rules Workbench applies itself ({r.builtIn.length})
        </summary>
        <ol className="small">
          {r.builtIn.map((b, n) => (
            <li key={n}>
              {b.summary}{" "}
              <span className="muted">
                {b.beforeFile
                  ? "Before the file's rules."
                  : "After none matched."}
              </span>
            </li>
          ))}
        </ol>
      </details>
    </div>
  );
}

/** Replay an integration's newest items no bot has, under the current rules: platform engineers, count first. */
function ReplayItems({ integration: i }: { integration: Integration }) {
  const toast = useToast();
  const [count, setCount] = useState<number>();
  const [busy, setBusy] = useState(false);
  const preview = async () => {
    setBusy(true);
    try {
      const r = await api.workItems.replayIntegrationItems({
        integrationId: i.id,
        confirmCount: 0,
      });
      if (r.count === 0)
        toast(
          "Nothing to replay: every item from this integration is with a bot, or a person set it aside.",
          "info",
        );
      else setCount(r.count);
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(false);
    }
  };
  const items = (n: number) => `${n} ${n === 1 ? "item" : "items"}`;
  return (
    <div className="routing-replay">
      <Button
        size="sm"
        icon={<History size={16} />}
        busy={busy}
        onClick={() => void preview()}
      >
        Replay waiting items
      </Button>
      <p className="small muted">
        After fixing a rule or a bot: routes this integration's newest items
        that no bot has (up to 20) again. Items a person ignored stay ignored.
      </p>
      {count !== undefined && (
        <ConfirmDialog
          open
          title={`Replay ${items(count ?? 0)} through routing?`}
          confirmLabel="Replay"
          onCancel={() => setCount(undefined)}
          onConfirm={async () => {
            const r = await api.workItems.replayIntegrationItems({
              integrationId: i.id,
              confirmCount: count ?? 0,
            });
            setCount(undefined);
            const could = r.problems.length
              ? ` ${r.problems.length} could not: ${r.problems[0]!.message}.`
              : "";
            toast(
              `Replayed ${items(r.count)}: ${r.queued} waiting to start, 5 at a time.${could}`,
              "success",
            );
          }}
        >
          Triage and the other bots may pick some up again, and their runs count
          toward the crew's budget. They start 5 at a time.
        </ConfirmDialog>
      )}
    </div>
  );
}

/** What a work item is, in a line: its title, or its kind and id. */
function itemName(w: WorkItem): string {
  return w.title || `${w.kind.replace("_", " ")} ${w.externalId}`;
}

/** The outcome of a decision in words. */
function outcomeText(outcome: string, bot: string, crew: string): string {
  if (outcome === "routed") return `${bot} in ${crew || "its crew"}`;
  if (outcome === "ignored") return "Ignored, recorded";
  return "Waits in the Inbox for a person";
}

/**
 * A dry run for one item (P5.5, ADR 0020 step 12): which rule, built-in or
 * default would take it under the rules as they are now, and the sessions
 * and handoffs that already had it. Records nothing and starts nothing.
 */
function DryRun({ integration: i }: { integration: Integration }) {
  const items = useRpc(
    async (signal) =>
      api.workItems.listWorkItems(
        { integrationId: i.id, page: { pageSize: 20 } },
        { signal },
      ),
    [i.id],
  );
  const [picked, setPicked] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [run, setRun] = useState<DryRunRoutingResponse>();
  const list = items.data?.items ?? [];
  const id = picked || list[0]?.id || "";
  const dryRun = async () => {
    setBusy(true);
    setError("");
    try {
      setRun(await api.workItems.dryRunRouting({ workItemId: id }));
    } catch (err) {
      setRun(undefined);
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="routing-dry-run">
      <h3 className="eyebrow">Dry run for one item</h3>
      <p className="small muted">
        Which rule would take an item under the rules as they are now. Nothing
        is routed, recorded or started.
      </p>
      {items.error && !items.data ? (
        <ErrorBanner message={items.error} onRetry={items.reload} />
      ) : list.length === 0 ? (
        <p className="small muted">
          {items.loading
            ? "Loading items…"
            : "No items from this integration yet. Send a sample item to try one."}
        </p>
      ) : (
        <div className="row-actions">
          <label className="small" htmlFor="dry-run-item">
            Item
          </label>
          <select
            id="dry-run-item"
            className="input"
            value={id}
            onChange={(e) => {
              setPicked(e.target.value);
              setRun(undefined);
            }}
          >
            {list.map((w) => (
              <option key={w.id} value={w.id}>
                {itemName(w)}
              </option>
            ))}
          </select>
          <Button
            size="sm"
            icon={<FlaskConical size={16} />}
            busy={busy}
            disabled={!id}
            onClick={() => void dryRun()}
          >
            Dry run
          </Button>
        </div>
      )}
      {error && <ErrorBanner message={error} />}
      {run && <DryRunResult run={run} itemId={id} />}
    </div>
  );
}

function DryRunResult({
  run,
  itemId,
}: {
  run: DryRunRoutingResponse;
  itemId: string;
}) {
  const d = run.decision;
  if (!d) return null;
  const by = run.builtIn
    ? `Workbench's own rule ${run.builtIn}${run.fileRule ? `, before the file's ${run.fileRule}` : ""}`
    : d.rule === "default" || !d.rule
      ? "The default: no rule matches"
      : `Rule ${d.rule}`;
  const last = run.last;
  return (
    <div className="dry-run-result" role="status" aria-label="Dry run result">
      <p>
        <strong>
          {outcomeText(
            d.outcome,
            run.target?.botDisplayName || d.bot,
            d.crewId,
          )}
        </strong>
        <span className="muted"> · {by}</span>
      </p>
      <p className="small">{d.reason}</p>
      {run.target && limitText(run.target) && (
        <p className="small muted">{limitText(run.target)}</p>
      )}
      <p className="small muted">
        <code className="mono">{run.rulesFile}</code>
        {run.rulesVersion && <> · version {run.rulesVersion}</>}
      </p>
      {run.ruleChecks.length > 0 && (
        <ol className="small dry-run-checks" aria-label="The file's rules, in order">
          {run.ruleChecks.map((c) => (
            <li key={c.name}>
              <span className="mono">{c.name}</span>{" "}
              <span className={c.chosen ? "" : "muted"}>
                {c.chosen
                  ? "matches: this one would take it"
                  : c.matches
                    ? "matches, but an earlier rule wins"
                    : "doesn't match"}
              </span>
            </li>
          ))}
        </ol>
      )}
      <p className="small">
        {!last
          ? "Routing hasn't decided on this item before."
          : run.sameAsLast
            ? "Same as its last decision."
            : `Different from its last decision: ${outcomeText(last.outcome, last.bot, last.crewId)}${last.rule ? ` by ${last.rule}` : ""}.`}
      </p>
      {run.sessions.length > 0 && (
        <div className="small">
          Already had it:
          <ul>
            {run.sessions.map((s, n) => (
              <li key={s.sessionId || n}>
                {s.botDisplayName || s.bot} · {s.state.replace("_", " ")}
                {s.handedOver && (
                  <span className="muted">
                    {" "}
                    · handed over by{" "}
                    {s.handedOver.fromBotDisplayName || s.handedOver.fromBot}
                  </span>
                )}
                {s.next && (
                  <span className="muted">
                    {" "}
                    · handed on to{" "}
                    {s.next.toBotDisplayName || s.next.toBot || "a person"}
                  </span>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}
      <Link className="small" to={`/work-items/${itemId}`}>
        Open the item
      </Link>
    </div>
  );
}
