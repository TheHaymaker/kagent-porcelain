import { useState } from "react";
import { Link } from "react-router";
import { Users } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import type { ReviewPanelOffer, ReviewPanelRun } from "@/gen/workbench/v1/ingest_pb";
import { money } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { ConfirmDialog } from "@/ui/ConfirmDialog";
import { ErrorBanner } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { RelativeTime } from "@/ui/RelativeTime";

/** Micros of a dollar as money: about $0.30. */
export function panelCost(micros: bigint | number): string {
  return money(Math.round(Number(micros) / 10_000));
}

const PASS_WORDS = ["no", "one", "two", "three", "four"];

/** "two passes, about $0.30": what asking costs, as the button says it. */
export function panelCostLine(offer: ReviewPanelOffer): string {
  const n = offer.seats.length;
  return `${PASS_WORDS[n] ?? n} ${n === 1 ? "pass" : "passes"}, about ${panelCost(offer.estimateMicros)}`;
}

/** "Review panel (Gemini) on gemini-4-neon and Review panel (gpt-oss) on gpt-oss-120b". */
export function panelSeatsLine(offer: ReviewPanelOffer): string {
  const seats = offer.seats.map((s) => `${s.displayName || s.bot}${s.model ? ` on ${s.model}` : ""}${s.checker ? " (checks the findings)" : ""}`);
  return seats.length <= 1 ? seats.join("") : `${seats.slice(0, -1).join(", ")} and ${seats[seats.length - 1]}`;
}

const STATUS: Record<string, { label: string; tone: "info" | "success" | "danger" }> = {
  running: { label: "Reviewing", tone: "info" },
  posted: { label: "Comment posted", tone: "success" },
  failed: { label: "Did not finish", tone: "danger" },
};

/**
 * The Review panel on a merge request's page (P1.19): a crew member asks
 * for two independent reviews on different model families, and Workbench
 * posts one comment with what they found. It never approves or merges.
 */
export function ReviewPanelSection({ itemId }: { itemId: string }) {
  const toast = useToast();
  const got = useRpc(async (signal) => api.workItems.getReviewPanel({ workItemId: itemId }, { signal }), [itemId], { pollMs: 15000 });
  const [asking, setAsking] = useState(false);
  const offer = got.data?.offer;
  if (got.error) return null;
  if (!offer?.applies) return null;
  const runs = got.data?.runs ?? [];
  const running = runs.some((r) => r.status === "running");

  async function ask() {
    await api.workItems.askReviewPanel({ workItemId: itemId });
    setAsking(false);
    toast("The Review panel is reviewing it. Its comment will appear on the merge request.", "success");
    got.reload();
  }

  return (
    <section aria-labelledby="wi-panel" className="section">
      <h2 id="wi-panel">Review panel</h2>
      <p className="muted small">
        Two reviewers on different model families review the merge request on their own; Workbench posts one comment listing what each found. It
        never approves or merges. The crew pays.
      </p>
      {offer.seats.length > 0 && <p className="small">Reviewers: {panelSeatsLine(offer)}.</p>}
      {offer.canAsk && !running ? (
        <Button onClick={() => setAsking(true)}>
          <Users size={16} aria-hidden /> Ask the Review panel ({panelCostLine(offer)})
        </Button>
      ) : (
        !running && offer.unavailable && <p className="muted small">{capitalizeFirst(offer.unavailable)}.</p>
      )}
      {running && <p className="small">The panel is reviewing it now; you can ask again once it has posted.</p>}
      {runs.length > 0 && (
        <ol className="audit-list" aria-label="Review panels asked for">
          {runs.map((r) => (
            <PanelRun key={r.id} run={r} />
          ))}
        </ol>
      )}
      {asking && (
        <ConfirmDialog
          open
          title="Ask the Review panel?"
          confirmLabel="Ask the Review panel"
          tone="danger"
          onConfirm={async () => {
            try {
              await ask();
            } catch (e) {
              throw new Error(friendlyError(e), { cause: e });
            }
          }}
          onCancel={() => setAsking(false)}
        >
          <p>
            {panelSeatsLine(offer)} each review this merge request: {panelCostLine(offer)}, from the crew's budget. Workbench posts one comment on the
            merge request when both are done.
          </p>
        </ConfirmDialog>
      )}
    </section>
  );
}

function capitalizeFirst(s: string): string {
  return s.charAt(0).toUpperCase() + s.slice(1);
}

function PanelRun({ run }: { run: ReviewPanelRun }) {
  const st = STATUS[run.status] ?? { label: run.status, tone: "info" as const };
  const via = run.via === "comment" ? "with a /review-panel comment" : "from Workbench";
  return (
    <li>
      <Badge tone={st.tone}>{st.label}</Badge> Asked by {run.requestedByName || run.requestedBy} {via} <RelativeTime at={run.createdAt} /> ·{" "}
      <Link to={`/board?goal=${run.goalId}`}>its reviews</Link>
      {run.status === "failed" && run.detail && <ErrorBanner message={run.detail} />}
      {run.comment && (
        <details>
          <summary>The panel's comment</summary>
          <pre className="panel-comment">{run.comment}</pre>
        </details>
      )}
    </li>
  );
}
