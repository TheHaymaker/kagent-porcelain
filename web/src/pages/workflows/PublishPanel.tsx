/**
 * Where a workflow stands (P6.2): draft, in review or published, why the
 * last request did not go through, and what publishing added: the routing
 * rule (a merge request, or YAML for the central rules) and the tools its
 * bots were granted. Unpublishing takes those away again.
 */
import { useState } from "react";
import { Link } from "react-router";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { WorkflowStatus, type Workflow } from "@/gen/workbench/v1/workflows_pb";
import { relativeTime, safeHttpsUrl, type Tone } from "@/lib/format";
import { Button } from "@/ui/Button";
import { ConfirmDialog } from "@/ui/ConfirmDialog";
import { CopyButton } from "@/ui/CopyButton";
import { useToast } from "@/ui/Toast";

export const STATUS_LABEL: Record<WorkflowStatus, string> = {
  [WorkflowStatus.UNSPECIFIED]: "Draft",
  [WorkflowStatus.DRAFT]: "Draft",
  [WorkflowStatus.IN_REVIEW]: "In review",
  [WorkflowStatus.PUBLISHED]: "Published",
};

export const STATUS_TONE: Record<WorkflowStatus, Tone> = {
  [WorkflowStatus.UNSPECIFIED]: "neutral",
  [WorkflowStatus.DRAFT]: "neutral",
  [WorkflowStatus.IN_REVIEW]: "info",
  [WorkflowStatus.PUBLISHED]: "success",
};

export function PublishPanel({ workflow: w, engineer, onChanged }: { workflow: Workflow; engineer: boolean; onChanged: (w: Workflow) => void }) {
  const toast = useToast();
  const [confirm, setConfirm] = useState(false);
  const [checking, setChecking] = useState(false);
  const inReview = w.status === WorkflowStatus.IN_REVIEW;
  const published = w.status === WorkflowStatus.PUBLISHED;
  const route = w.route;
  const mergeRequest = safeHttpsUrl(route?.mergeRequestUrl);
  const removal = safeHttpsUrl(route?.removalUrl);
  if (!inReview && !published && !w.reviewNote && !route) return null;
  return (
    <section aria-label="Publishing" className="card wf-publish">
      {w.reviewNote && (
        <p className="wf-publish-note" role="status">
          {w.reviewNote}
        </p>
      )}
      {inReview && (
        <p>
          Sent for review{w.submittedBy?.displayName ? ` by ${w.submittedBy.displayName}` : ""}. It runs once the crew's approval reviewer approves it.{" "}
          {w.approvalId && <Link to={`/approvals/${w.approvalId}`}>Open the request</Link>}
        </p>
      )}
      {published && (
        <p>
          Published{w.publishedAt ? ` ${relativeTime(w.publishedAt)}` : ""}. Each run is a goal on the Board.
        </p>
      )}
      {(inReview || published) && w.changed && (
        <p className="muted small">
          The saved draft differs from what {published ? "is published" : "was sent for review"}. {published ? "Unpublish it, then publish the new drawing." : "Withdraw the request to send the new drawing."}
        </p>
      )}
      {route && (
        <div className="wf-route">
          <h2 className="eyebrow">Routing rule</h2>
          {route.problem && <p className="wf-publish-note">{route.problem}</p>}
          {removal ? (
            <p>
              Unpublished: the rule <code>{route.ruleName}</code> is taken out by{" "}
              <a href={removal} target="_blank" rel="noreferrer">
                this merge request
              </a>
              . Work stops reaching the workflow once it is merged.
            </p>
          ) : route.target === "repository" ? (
            <p>
              The rule <code>{route.ruleName}</code> is proposed to {route.project || "the crew's repository"}
              {mergeRequest ? (
                <>
                  {" "}
                  in{" "}
                  <a href={mergeRequest} target="_blank" rel="noreferrer">
                    this merge request
                  </a>
                  . Work reaches the workflow once it is merged.
                </>
              ) : (
                ": its routing file has the rule already."
              )}
            </p>
          ) : (
            <p>The crew has no repository for routing rules, so a platform engineer adds this rule to the central rules:</p>
          )}
          {route.yaml && (engineer || route.target !== "repository") && !removal && (
            <>
              <pre className="wf-yaml" tabIndex={0} aria-label="The routing rule as YAML">
                {route.yaml}
              </pre>
              <CopyButton text={route.yaml} label="Copy rule" />
            </>
          )}
        </div>
      )}
      {w.grants.length > 0 && (
        <div className="wf-route">
          <h2 className="eyebrow">Tools granted by publishing</h2>
          <ul>
            {w.grants.map((g) => (
              <li key={`${g.botId}-${g.server}`}>
                <Link to={`/bots/${g.botId}`}>{g.bot}</Link> may use <code>{g.server}</code>
                {g.tools.length > 0 ? `: ${g.tools.join(", ")}` : " (all of the tools it is allowed)"}
              </li>
            ))}
          </ul>
        </div>
      )}
      {(inReview || published) && (
        <div className="row-actions">
          {inReview && (
            <Button
              size="sm"
              busy={checking}
              onClick={async () => {
                setChecking(true);
                try {
                  const { workflow } = await api.workflows.getWorkflow({ id: w.id });
                  if (workflow) onChanged(workflow);
                } catch (err) {
                  toast(friendlyError(err), "danger");
                } finally {
                  setChecking(false);
                }
              }}
            >
              Check for an answer
            </Button>
          )}
          <Button size="sm" variant={inReview ? "ghost" : "secondary"} onClick={() => setConfirm(true)}>
            {published ? "Unpublish" : "Withdraw the request"}
          </Button>
        </div>
      )}
      <ConfirmDialog
        open={confirm}
        title={published ? `Unpublish ${w.name}?` : `Withdraw the request to publish ${w.name}?`}
        confirmLabel={published ? "Unpublish" : "Withdraw"}
        tone="danger"
        onCancel={() => setConfirm(false)}
        onConfirm={async () => {
          try {
            const { workflow } = await api.workflows.unpublishWorkflow({ id: w.id });
            if (workflow) onChanged(workflow);
            setConfirm(false);
            toast(published ? "Unpublished. The draft is kept." : "Withdrawn. The draft is kept.", "success");
          } catch (err) {
            throw new Error(friendlyError(err), { cause: err });
          }
        }}
      >
        {published
          ? "New work stops starting runs of it, its routing rule is proposed for removal and the tools publishing granted its bots are taken back. Runs already going carry on. The draft is kept."
          : "The reviewer no longer sees it. The draft is kept."}
      </ConfirmDialog>
    </section>
  );
}
