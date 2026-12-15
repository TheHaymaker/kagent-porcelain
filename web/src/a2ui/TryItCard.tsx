/**
 * The "Try it" card (P2.10): a phase ready to try. The agent gives the
 * phase's "You can try" steps; the preview address comes from the AppService
 * and the checks chip from the WorkService, so neither can be made up. Ask for
 * a change goes back to the conversation as the ask_for_change action and
 * takes the person to the message box to say what should change.
 */
import { useState } from "react";
import { AlertTriangle, CheckCircle2, CircleDashed, ExternalLink, MessageSquarePlus } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { askInComposer } from "@/conversation/composerHint";
import { EnvironmentName } from "@/gen/workbench/v1/apps_pb";
import type { WorkTask } from "@/gen/workbench/v1/work_pb";
import { safeHttpsUrl } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import "./tryit.css";

export const MAX_TRY_STEPS = 8;

/** What the message box asks for after Ask for a change. */
export const ASK_FOR_CHANGE_HINT = "What should change?";

export interface TryChecks {
  passed: number;
  failed: number;
  total: number;
}

/**
 * The phase task's checks: those recorded on its current attempt, out of the
 * check tasks that verify it (some may not have reported yet).
 */
export function tryChecks(tasks: WorkTask[], taskId: string): TryChecks | undefined {
  const task = tasks.find((t) => t.id === taskId);
  if (!task) return undefined;
  const recorded = task.verification?.checks ?? [];
  const expected = tasks.filter((t) => t.verifiesTaskId === taskId).length;
  const passed = recorded.filter((c) => c.passed).length;
  return { passed, failed: recorded.length - passed, total: Math.max(recorded.length, expected) };
}

function ChecksChip({ checks }: { checks: TryChecks }) {
  const noun = checks.total === 1 ? "check" : "checks";
  if (checks.failed > 0) {
    return (
      <Badge tone="danger" icon={<AlertTriangle size={14} aria-hidden />}>
        {checks.failed} of {checks.total} {noun} failed
      </Badge>
    );
  }
  if (checks.passed === checks.total) {
    return (
      <Badge tone="success" icon={<CheckCircle2 size={14} aria-hidden />}>
        {checks.total === 1 ? "Its check passed" : `All ${checks.total} checks passed`}
      </Badge>
    );
  }
  return (
    <Badge tone="neutral" icon={<CircleDashed size={14} aria-hidden />}>
      {checks.passed} of {checks.total} {noun} passed so far
    </Badge>
  );
}

export function TryItCardView({
  appId,
  goalId,
  taskId,
  title,
  steps,
  onAskForChange,
}: {
  appId: string;
  goalId?: string;
  taskId?: string;
  title: string;
  steps: string[];
  onAskForChange: () => Promise<void>;
}) {
  const appRpc = useRpc(async (signal) => (await api.apps.getApp({ id: appId }, { signal })).app, [appId], { pollMs: 15000 });
  const goalRpc = useRpc(
    async (signal) => (goalId && taskId ? await api.work.getGoal({ id: goalId }, { signal }) : undefined),
    [goalId, taskId],
    { pollMs: goalId && taskId ? 15000 : undefined },
  );
  const [ask, setAsk] = useState<"idle" | "busy" | "error">("idle");
  const [askError, setAskError] = useState<string>();

  const app = appRpc.data;
  const url = safeHttpsUrl(app?.environments.find((e) => e.name === EnvironmentName.PREVIEW)?.url);
  const checks = goalRpc.data && taskId ? tryChecks(goalRpc.data.tasks, taskId) : undefined;
  const heading = title || (app?.name ? `Try ${app.name}` : "Ready to try");

  return (
    <section className="a2-tryit" aria-label={heading}>
      <div className="a2-tryit-head">
        <strong className="a2-tryit-title">{heading}</strong>
        {checks && checks.total > 0 && <ChecksChip checks={checks} />}
      </div>
      {steps.length > 0 ? (
        <div className="a2-tryit-steps">
          <p className="muted small">You can try</p>
          <ol>
            {steps.slice(0, MAX_TRY_STEPS).map((s, i) => (
              <li key={i}>{s}</li>
            ))}
          </ol>
        </div>
      ) : (
        <p className="muted small">Open the preview and look around.</p>
      )}
      <div className="a2-tryit-actions">
        {url ? (
          <a className="btn btn-primary btn-sm" href={url} target="_blank" rel="noopener noreferrer">
            <span>Open the test version</span>
            <ExternalLink size={14} aria-hidden />
            <span className="sr-only"> (opens in a new tab)</span>
          </a>
        ) : app ? (
          <span className="muted small">The preview isn't up yet.</span>
        ) : appRpc.error ? (
          <span className="muted small">
            Couldn't get the test version's address.{" "}
            <Button variant="ghost" size="sm" onClick={appRpc.reload}>
              Try again
            </Button>
          </span>
        ) : (
          <span className="muted small">Getting the preview's address…</span>
        )}
        <Button
          variant="secondary"
          size="sm"
          icon={<MessageSquarePlus size={16} aria-hidden />}
          busy={ask === "busy"}
          disabled={ask === "busy"}
          onClick={async () => {
            setAsk("busy");
            setAskError(undefined);
            try {
              await onAskForChange();
              setAsk("idle");
              askInComposer(ASK_FOR_CHANGE_HINT);
            } catch (err) {
              setAskError(friendlyError(err));
              setAsk("error");
            }
          }}
        >
          Ask for a change
        </Button>
      </div>
      {askError && (
        <p className="a2-error" role="alert">
          {askError}
        </p>
      )}
    </section>
  );
}
