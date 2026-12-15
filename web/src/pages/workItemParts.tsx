import { useState } from "react";
import { CreatePrompt } from "@/crews/CreatePrompt";
import { Link } from "react-router";
import { AlertTriangle, Ban, Hourglass, Play, Undo2, UserCheck } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { BotStatus, type Bot } from "@/gen/workbench/v1/bots_pb";
import type { RoutingDecision, WorkItem, WorkItemMergeRequest } from "@/gen/workbench/v1/ingest_pb";
import { safeHttpsUrl } from "@/lib/format";
import type { Integration } from "@/gen/workbench/v1/integrations_pb";
import { Button } from "@/ui/Button";
import { Field, Select, TextInput } from "@/ui/Field";
import { ErrorBanner } from "@/ui/States";
import { mrLabel, mrRunLines } from "@/work/inbox";
import { capitalize, IGNORED_MESSAGE, nothingChanges, UNDONE_MESSAGE } from "@/work/logic";

/** How many sessions bulk starts and imports run at a time per integration (ADR 0021 decision 11). */
export const SESSIONS_AT_A_TIME = 5;

/** Whether the item waits for a person (or a slot) rather than for a bot. */
export function isWaiting(w: WorkItem): boolean {
  return w.startQueued || w.status === "unrouted" || w.status === "failed" || w.status === "ignored" || (w.status === "routed" && !w.sessionId);
}

/** Whether a person can set a bot to work on the item now. */
export function isStartable(w: WorkItem): boolean {
  return !w.startQueued && (w.status === "unrouted" || w.status === "failed" || w.status === "ignored" || (w.status === "routed" && !w.sessionId));
}

/**
 * "Why it is waiting" (ADR 0020 section 1): the latest decision's reason in
 * plain words, and one link to where it is fixed.
 */
export function WhyWaiting({
  item,
  decision,
  integration,
  bots,
  crewName,
  onCreated,
}: {
  item: WorkItem;
  decision?: RoutingDecision;
  integration?: Integration;
  bots: Bot[];
  /** The name of the crew the latest decision names, for its Create prompt. */
  crewName?: string;
  /** Called after Create made what the item waits for (P1.24). */
  onCreated?: () => void;
}) {
  if (!isWaiting(item)) return null;
  const reason = decision?.reason ? capitalize(decision.reason) + "." : "";
  let why: string;
  if (item.startQueued) why = `Waiting for a free slot: at most ${SESSIONS_AT_A_TIME} sessions run at a time for its integration. It starts when one finishes.`;
  else if (item.status === "failed") why = item.lastError ? `${item.bot || "The bot"} could not start: ${item.lastError}` : reason;
  else if (item.status === "routed") why = item.lastError || `Assigned to ${item.bot}, not started yet.`;
  else why = reason || "No rule matched, and nothing else routed it.";

  const integrationLink = integration ? `/integrations/${integration.id}` : item.integrationId ? `/integrations/${item.integrationId}` : "";
  let fix: { to: string; label: string } | undefined;
  switch (decision?.code) {
    case "integration.no_default_bot":
      if (integrationLink) fix = { to: integrationLink, label: "Choose a default bot" };
      break;
    case "integration.no_crew":
      if (integrationLink) fix = { to: integrationLink, label: "Choose a crew for the integration" };
      break;
    case "integration.default_bot_inactive": {
      const bot = integration && bots.find((b) => b.crewId === integration.crewId && b.name === integration.defaultBot);
      fix = bot ? { to: `/bots/${bot.id}`, label: `Turn on ${bot.name}` } : integrationLink ? { to: integrationLink, label: "Pick another default bot" } : undefined;
      break;
    }
  }
  // A crew or bot the rules name that does not exist: Create, never silently (P1.24).
  const offer = item.status === "unrouted" ? decision?.create : undefined;
  if (!fix && !offer && integrationLink && item.status !== "ignored" && !item.startQueued) fix = { to: integrationLink, label: "Open the integration" };

  return (
    <section aria-labelledby="wi-why" className={`banner banner-${item.status === "failed" ? "danger" : item.status === "ignored" ? "info" : "warning"}`}>
      {item.startQueued ? <Hourglass size={18} aria-hidden /> : <AlertTriangle size={18} aria-hidden />}
      <div>
        <h2 id="wi-why" className="inline-h">
          Why it is waiting
        </h2>
        <p>{why}</p>
        {item.status === "ignored" && <p className="small">Ignored in Workbench only. {nothingChanges([item.source])}</p>}
        {offer && <CreatePrompt offer={offer} workItemId={item.id} crewName={crewName} onCreated={() => onCreated?.()} />}
        {fix && (
          <p>
            <Link to={fix.to}>{fix.label}</Link>
          </p>
        )}
      </div>
    </section>
  );
}

/**
 * Start, Assign and Ignore for one item, and Undo on an ignored one, for the
 * members of its crew and platform engineers (ADR 0021 decision 7).
 */
export function WorkItemActions({
  item,
  bots,
  defaultBot,
  onDone,
}: {
  item: WorkItem;
  /** The item's crew's bots. */
  bots: Bot[];
  /** The default bot of the item's integration, when it is in the item's crew. */
  defaultBot: string;
  onDone: (message: string) => void;
}) {
  const active = bots.filter((b) => b.crewId === item.crewId && b.status === BotStatus.ACTIVE);
  const defaultActive = !!defaultBot && active.some((b) => b.name === defaultBot);
  const [bot, setBot] = useState(defaultActive ? "" : (active[0]?.name ?? ""));
  const [ignoring, setIgnoring] = useState(false);
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState<string>();
  const [error, setError] = useState<string>();

  const run = async (what: string, call: () => Promise<unknown>, message: string) => {
    setBusy(what);
    setError(undefined);
    try {
      await call();
      setIgnoring(false);
      setReason("");
      onDone(message);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(undefined);
    }
  };

  if (item.status === "ignored") {
    return (
      <div className="page-actions">
        {error && <ErrorBanner message={error} />}
        <Button
          icon={<Undo2 size={16} />}
          busy={busy === "undo"}
          onClick={() => void run("undo", () => api.workItems.undoIgnoreWorkItem({ id: item.id }), UNDONE_MESSAGE)}
        >
          Undo ignore
        </Button>
      </div>
    );
  }
  if (!isStartable(item)) return null;
  const chosen = bot || defaultBot;
  return (
    <section aria-labelledby="wi-act" className="section">
      <h2 id="wi-act">Set a bot to work</h2>
      {error && <ErrorBanner message={error} />}
      {active.length === 0 ? (
        <p className="muted small">The crew has no bot that's turned on. Turn one on from its page first.</p>
      ) : (
        <div className="filters">
          <Field label="Bot">
            {(id) => (
              <Select id={id} value={bot} onChange={(e) => setBot(e.target.value)}>
                {defaultActive && <option value="">Default bot ({defaultBot})</option>}
                {active
                  .filter((b) => !defaultActive || b.name !== defaultBot)
                  .map((b) => (
                    <option key={b.id} value={b.name}>
                      {b.spec?.displayName || b.name}
                    </option>
                  ))}
              </Select>
            )}
          </Field>
          <Button
            variant="primary"
            icon={<Play size={16} />}
            busy={busy === "start"}
            disabled={!chosen}
            onClick={() => void run("start", () => api.workItems.startWorkItem({ id: item.id, bot }), `${chosen} started on it.`)}
          >
            Start
          </Button>
          <Button
            icon={<UserCheck size={16} />}
            busy={busy === "assign"}
            disabled={!chosen}
            onClick={() => void run("assign", () => api.workItems.assignWorkItem({ id: item.id, bot }), `Assigned to ${chosen}; start it when you are ready.`)}
          >
            Assign
          </Button>
        </div>
      )}
      {!ignoring ? (
        <Button variant="ghost" icon={<Ban size={16} />} onClick={() => setIgnoring(true)}>
          Ignore…
        </Button>
      ) : (
        <div className="filters">
          <Field label="Why ignore it?" hint={`Kept with the item. ${nothingChanges([item.source])}`}>
            {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={reason} onChange={(e) => setReason(e.target.value)} />}
          </Field>
          <Button
            variant="danger"
            busy={busy === "ignore"}
            disabled={!reason.trim()}
            onClick={() => void run("ignore", () => api.workItems.ignoreWorkItem({ id: item.id, reason: reason.trim() }), IGNORED_MESSAGE)}
          >
            Ignore
          </Button>
          <Button variant="ghost" onClick={() => setIgnoring(false)}>
            Cancel
          </Button>
        </div>
      )}
    </section>
  );
}

/**
 * The item's merge request (P1.21): its link with the draft state, and the
 * CI watcher's fix count on it.
 */
export function MergeRequestLine({ mr }: { mr: WorkItemMergeRequest }) {
  const label = mrLabel(mr);
  const runs = mrRunLines(mr);
  const href = safeHttpsUrl(mr.url);
  return (
    <p className="inbox-mr small">
      {href ? (
        <a href={href} target="_blank" rel="noreferrer" title={mr.title || mr.reference}>
          {label}
        </a>
      ) : (
        <span title={mr.title || mr.reference}>{label}</span>
      )}
      {runs.map((r) => (
        <span key={r} className="muted">
          {" · "}
          {r}
        </span>
      ))}
    </p>
  );
}
