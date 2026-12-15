import { useEffect, useId, useRef, useState } from "react";
import { Link } from "react-router";
import { Bot, Check, ChevronDown, Clock, Undo2, ShieldCheck, UserRound, X } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useMyId } from "@/auth/AuthContext";
import { ActionKind, ApprovalState, RememberScope, ReviewStatus, type Approval } from "@/gen/workbench/v1/approvals_pb";
import {
  APPROVAL_STATE_LABEL,
  APPROVAL_STATE_TONE,
  KIND_LABEL,
  KIND_TONE,
  personName,
  relativeTime,
} from "@/lib/format";
import { argSummary, humanToolName, plainStep } from "@/lib/tools";
import { useWorkspace } from "@/layout/Workspace";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { JsonView } from "@/ui/JsonView";
import { ErrorBanner, Skeleton } from "@/ui/States";
import { approvalTitle, canDecide, canReverse, isSettled, REMEMBER_LABEL, rememberOptions, reviewRuleLabel, waitingOn, whyNotDecider } from "./logic";

const POLL_MS = 4000;

export interface ApprovalPanelProps {
  approvalId: string;
  /** An approval already in hand (from a list), shown while the live one loads. */
  initial?: Approval;
  /**
   * What the agent wrote on its ApprovalCard. Agent text never becomes the
   * heading: it is shown under the server's heading as the agent's own note.
   */
  agentNote?: string;
  /** Called once when a pending approval becomes decided or superseded. */
  onSettled?: (approval: Approval) => void;
  /** Show a link to the conversation that asked. */
  showConversationLink?: boolean;
  variant?: "inline" | "detail";
}

/**
 * One approval, drawn entirely from the ApprovalService. Polls while pending so
 * a decision made elsewhere (by an approver, in Teams) shows up here.
 */
export function ApprovalPanel({ approvalId, initial, agentNote, onSettled, showConversationLink, variant = "inline" }: ApprovalPanelProps) {
  const [pollMs, setPollMs] = useState<number | undefined>(POLL_MS);
  const rpc = useRpc(
    async (signal) => (await api.approvals.getApproval({ id: approvalId }, { signal })).approval,
    [approvalId],
    { pollMs },
  );
  const approval = rpc.data ?? initial;
  const settledRef = useRef<boolean | undefined>(undefined);

  useEffect(() => {
    if (!approval) return;
    const settled = isSettled(approval);
    if (settled) setPollMs(undefined);
    if (settledRef.current === false && settled) onSettled?.(approval);
    settledRef.current = settled;
  }, [approval, onSettled]);

  if (!approval) {
    if (rpc.error) return <ErrorBanner message={rpc.error} onRetry={rpc.reload} />;
    return (
      <div className="approval approval-loading" aria-busy>
        <Skeleton lines={3} />
      </div>
    );
  }

  return (
    <ApprovalView
      approval={approval}
      agentNote={agentNote}
      variant={variant}
      showConversationLink={showConversationLink}
      onDecided={(next) => rpc.setData(next)}
    />
  );
}

export function ApprovalView({
  approval,
  agentNote,
  variant = "inline",
  showConversationLink,
  onDecided,
}: {
  approval: Approval;
  agentNote?: string;
  variant?: "inline" | "detail";
  showConversationLink?: boolean;
  onDecided?: (approval: Approval) => void;
}) {
  const myId = useMyId();
  const headingId = useId();
  const pending = approval.state === ApprovalState.PENDING;
  const decider = canDecide(approval);
  const why = whyNotDecider(approval, myId);
  const special = approval.kind !== ActionKind.ORDINARY && approval.kind !== ActionKind.UNSPECIFIED;

  return (
    <section
      className={`approval approval-${variant} ${pending ? "is-pending" : "is-settled"} ${special ? "is-special" : ""}`}
      aria-labelledby={headingId}
    >
      <div className="approval-head">
        <div className="approval-badges">
          <Badge tone={KIND_TONE[approval.kind]} icon={<ShieldCheck size={14} aria-hidden />}>
            {KIND_LABEL[approval.kind]}
          </Badge>
          <Badge tone={APPROVAL_STATE_TONE[approval.state]}>{APPROVAL_STATE_LABEL[approval.state]}</Badge>
        </div>
        {approval.createdAt && <span className="muted small">{relativeTime(approval.createdAt)}</span>}
      </div>
      <h3 id={headingId} className="approval-title">
        {approvalTitle(approval)}
      </h3>
      <AgentNote note={agentNote} heading={approvalTitle(approval)} />
      <p className="muted small">
        Requested by {personName(approval.requester)}
        {approval.agent ? ` through ${approval.agent.split("/").pop()}` : ""}
        {showConversationLink && approval.sessionId && (
          <>
            {" · "}
            <Link to={`/c/${approval.sessionId}`}>Open conversation</Link>
          </>
        )}
      </p>

      {approval.calls.length > 0 && <CallList approval={approval} defaultOpen={variant === "detail"} />}

      {approval.review && approval.review.status !== ReviewStatus.UNSPECIFIED && <ReviewNote approval={approval} />}

      {pending && decider && <DecisionForm approval={approval} onDecided={onDecided} />}

      {pending && !decider && (
        <div className="approval-waiting" role="status">
          <Clock size={18} aria-hidden />
          <div>
            <p>
              <strong>Waiting on {waitingOn(approval)}.</strong> This goes ahead as soon as they approve.
            </p>
            {why && <p className="muted small">{why}</p>}
          </div>
        </div>
      )}

      {!pending && (
        <div className={`approval-outcome outcome-${approval.state === ApprovalState.APPROVED ? "yes" : "no"}`}>
          {approval.state === ApprovalState.APPROVED ? <Check size={18} aria-hidden /> : <X size={18} aria-hidden />}
          <p>
            {approval.state === ApprovalState.SUPERSEDED
              ? "This is no longer needed — the conversation moved on."
              : `${APPROVAL_STATE_LABEL[approval.state]} by ${personName(approval.decidedBy)}`}
            {approval.decidedAt && <span className="muted"> · {relativeTime(approval.decidedAt)}</span>}
            {approval.reason && <span className="approval-reason">“{approval.reason}”</span>}
          </p>
        </div>
      )}

      {approval.reversal && (
        <div className="approval-outcome outcome-no" role="status">
          <Undo2 size={18} aria-hidden />
          <p>
            Reversed by {personName(approval.reversal.reversedBy)}
            {approval.reversal.reversedAt && <span className="muted"> · {relativeTime(approval.reversal.reversedAt)}</span>}
            {approval.reversal.reason && <span className="approval-reason">“{approval.reversal.reason}”</span>}
          </p>
        </div>
      )}

      {canReverse(approval) && <ReverseForm approval={approval} onReversed={onDecided} />}
    </section>
  );
}

/** The longest agent note shown on an approval; the rest is cut. */
export const AGENT_NOTE_MAX = 280;

/**
 * The agent's own words about an approval, marked as the agent's and kept
 * below the server's heading, so they can't pose as what is being approved.
 */
function AgentNote({ note, heading }: { note?: string; heading: string }) {
  const text = (note ?? "").replace(/\s+/g, " ").trim();
  if (!text || text === heading) return null;
  const shown = text.length > AGENT_NOTE_MAX ? `${text.slice(0, AGENT_NOTE_MAX - 1).trimEnd()}…` : text;
  return (
    <p className="approval-summary approval-agent-note">
      <span className="muted small">The agent's note: </span>
      <q>{shown}</q>
    </p>
  );
}

/** What the crew's approval reviewer did, by which rule, and why (P3.10). */
function ReviewNote({ approval }: { approval: Approval }) {
  const review = approval.review!;
  const who = review.botName ? humanToolName(review.botName) : "The approval reviewer";
  const what =
    review.status === ReviewStatus.REVIEWING
      ? `${who} is looking at this first.`
      : review.status === ReviewStatus.APPROVED
        ? `${who} approved this as routine.`
        : review.botName
          ? `${who} sent this to a crew maintainer.`
          : "This went straight to a crew maintainer.";
  return (
    <div className="approval-waiting approval-review" aria-label="Approval reviewer">
      <Bot size={18} aria-hidden />
      <div>
        <p>
          <strong>{what}</strong>
        </p>
        {review.rule && <p className="muted small">Rule: {reviewRuleLabel(review.rule)}</p>}
        {review.risks.length > 0 && (
          <ul className="small">
            {review.risks.map((r) => (
              <li key={r.rule}>{r.reason}</li>
            ))}
          </ul>
        )}
        {review.reasons && <p className="approval-reason">“{review.reasons}”</p>}
      </div>
    </div>
  );
}

function ReverseForm({ approval, onReversed }: { approval: Approval; onReversed?: (approval: Approval) => void }) {
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const reasonId = useId();
  const reverse = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const response = await api.approvals.reverse({ approvalId: approval.id, reason: reason.trim() });
      if (response.approval) onReversed?.(response.approval);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="decision">
      <label htmlFor={reasonId} className="field-label">
        Reverse the bot's approval <span className="muted">(the requester is told why)</span>
      </label>
      <textarea id={reasonId} className="input textarea" rows={2} value={reason} onChange={(e) => setReason(e.target.value)} />
      {error && <ErrorBanner message={error} />}
      <div className="decision-actions">
        <Button variant="secondary" icon={<Undo2 size={16} />} busy={busy} disabled={busy || !reason.trim()} onClick={() => void reverse()}>
          Reverse
        </Button>
      </div>
    </div>
  );
}

function CallList({ approval, defaultOpen }: { approval: Approval; defaultOpen: boolean }) {
  // Maker mode reads each step in plain words, closed; the tool and its
  // arguments wait under Technical details. Engineer mode is unchanged.
  const plain = useWorkspace().mode === "maker";
  return (
    <ul className="call-list" aria-label="What the agent wants to do">
      {approval.calls.map((call) => {
        const summary = argSummary(call.args);
        return (
          <li key={call.id || call.callId || call.name}>
            <details open={defaultOpen && !plain}>
              <summary>
                <ChevronDown size={16} className="chev" aria-hidden />
                <span className="call-name">{plain ? plainStep(call.name, call.args).done : humanToolName(call.name)}</span>
                {summary && !plain && <code className="call-arg">{summary}</code>}
                {call.kind !== ActionKind.ORDINARY && call.kind !== ActionKind.UNSPECIFIED && (
                  <Badge tone={KIND_TONE[call.kind]}>{KIND_LABEL[call.kind]}</Badge>
                )}
              </summary>
              {plain && <p className="muted small">Technical details for {humanToolName(call.name).toLowerCase()}, as the agent sent them</p>}
              <JsonView value={call.args ?? {}} label={`Details for ${call.name}`} />
            </details>
          </li>
        );
      })}
    </ul>
  );
}

function DecisionForm({ approval, onDecided }: { approval: Approval; onDecided?: (approval: Approval) => void }) {
  const [reason, setReason] = useState("");
  const options = rememberOptions(approval);
  const [remember, setRemember] = useState<RememberScope>(RememberScope.ONCE);
  const [busy, setBusy] = useState<"approve" | "refuse">();
  const [error, setError] = useState<string>();
  const reasonId = useId();
  const groupName = useId();

  const decide = async (approved: boolean) => {
    setBusy(approved ? "approve" : "refuse");
    setError(undefined);
    try {
      const response = await api.approvals.decide({
        approvalId: approval.id,
        approved,
        reason: reason.trim(),
        remember: options.includes(remember) ? remember : RememberScope.ONCE,
      });
      if (response.approval) onDecided?.(response.approval);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(undefined);
    }
  };

  return (
    <div className="decision">
      <label htmlFor={reasonId} className="field-label">
        Reason <span className="muted">(optional, shared with the requester)</span>
      </label>
      <textarea
        id={reasonId}
        className="input textarea"
        rows={2}
        value={reason}
        onChange={(e) => setReason(e.target.value)}
        placeholder="e.g. Looks good — checked the preview."
      />
      {options.length > 1 && (
        <fieldset className="remember" aria-describedby={`${groupName}-undo`}>
          <legend className="field-label">Remember this answer</legend>
          {options.map((scope) => (
            <label key={scope} className="radio">
              <input
                type="radio"
                name={groupName}
                checked={remember === scope}
                onChange={() => setRemember(scope)}
              />
              <span>{REMEMBER_LABEL[scope]}</span>
            </label>
          ))}
          <p id={`${groupName}-undo`} className="muted small">
            You can change this later in Settings, under Remembered answers.
          </p>
        </fieldset>
      )}
      {error && <ErrorBanner message={error} />}
      <div className="decision-actions">
        <Button variant="primary" icon={<Check size={16} />} busy={busy === "approve"} disabled={!!busy} onClick={() => void decide(true)}>
          Approve
        </Button>
        <Button variant="secondary" icon={<X size={16} />} busy={busy === "refuse"} disabled={!!busy} onClick={() => void decide(false)}>
          Refuse
        </Button>
        {approval.approverGroups.length > 0 && (
          <span className="muted small decision-note">
            <UserRound size={14} aria-hidden /> Approvers: {waitingOn(approval)}
          </span>
        )}
      </div>
    </div>
  );
}
