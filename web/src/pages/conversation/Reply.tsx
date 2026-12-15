/**
 * How a reply in progress, and one that never came, are shown (plan item
 * P2.14, design `maker_home_concierge.html`): a status row with a Stop
 * button while the agent works, one screen-reader announcement when it is
 * done (never per token), and a card with Try again when it could not
 * reply.
 */
import { useEffect, useRef, useState } from "react";
import { CheckCircle2, CloudOff, LoaderCircle, RefreshCw, Square, StopCircle } from "lucide-react";
import type { ConversationState } from "@/conversation/state";
import { Button } from "@/ui/Button";

export interface AgentLabel {
  /** What the person calls it: "Concierge", "Builder". */
  name: string;
  /** Its avatar letter. */
  initial: string;
  concierge: boolean;
}

/** Names the agent a conversation is with, from its `namespace/name`. */
export function agentLabel(agent: string): AgentLabel {
  const concierge = /concierge/i.test(agent.split("/").at(-1) ?? "");
  return concierge ? { name: "Concierge", initial: "C", concierge } : { name: "Builder", initial: "W", concierge };
}

/** The text of the person's latest message, to send again when its reply never came. */
export function lastUserText(state: ConversationState): string | undefined {
  for (let i = state.entries.length - 1; i >= 0; i -= 1) {
    const entry = state.entries[i]!;
    if (entry.kind !== "message") continue;
    const message = state.messages[entry.id];
    if (message?.role !== "user") continue;
    const text = message.parts.flatMap((p) => (p.kind === "text" && !p.thought ? [p.text] : [])).join("\n").trim();
    return text || undefined;
  }
  return undefined;
}

export type ReplyOutcome = "replied" | "stopped" | "failed" | "question" | "approval";

/** What a screen reader hears once, when the agent stops working. */
export function replyAnnouncement(who: string, outcome: ReplyOutcome): string {
  switch (outcome) {
    case "stopped":
      return `Stopped. ${who} did not finish replying.`;
    case "failed":
      return `${who} couldn't reply. Your message is saved; you can try again.`;
    case "question":
      return `${who} has a question for you.`;
    case "approval":
      return `${who} is waiting for an approval.`;
    default:
      return `${who} has replied.`;
  }
}

/**
 * The announcement for the reply that just ended: empty while the agent
 * works, set once when it stops. A reply streams in token by token, so the
 * conversation itself is not a live region; this is what speaks.
 */
export function useReplyAnnouncement(busy: boolean, who: string, outcome: ReplyOutcome): string {
  const [text, setText] = useState("");
  const wasBusy = useRef(false);
  useEffect(() => {
    if (busy) {
      wasBusy.current = true;
      setText("");
    } else if (wasBusy.current) {
      wasBusy.current = false;
      setText(replyAnnouncement(who, outcome));
    }
  }, [busy, who, outcome]);
  return text;
}

/** The agent is working: what on, and a Stop button. Silent to screen readers until it ends. */
export function ReplyWorking({ who, detail, onStop }: { who: AgentLabel; detail?: string; onStop: () => void }) {
  return (
    <div className="reply-working">
      <span className="reply-working-status">
        <LoaderCircle size={16} className="spin" aria-hidden />
        {detail ? `${who.name} is working: ${detail}` : who.concierge ? "Concierge is planning" : `${who.name} is working`}
      </span>
      <Button size="sm" variant="secondary" icon={<StopCircle size={16} />} onClick={onStop}>
        Stop
      </Button>
    </div>
  );
}

/** The reply never came. The message is kept, so Try again sends it once more. */
export function ReplyFailed({ who, detail, onRetry }: { who: AgentLabel; detail?: string; onRetry?: () => void }) {
  return (
    <div className="reply-failed" role="alert">
      <CloudOff size={20} aria-hidden />
      <div>
        <h3>{who.concierge ? "I couldn't reach the planning model just now" : `${who.name} couldn't reply just now`}</h3>
        <p>This is on our side, not something you did. Nothing was started.</p>
        {detail && <p className="small muted">{detail}</p>}
        <div className="reply-failed-actions">
          {onRetry && (
            <Button variant="primary" icon={<RefreshCw size={16} />} onClick={onRetry}>
              Try again
            </Button>
          )}
          <span className="reply-saved">
            <CheckCircle2 size={16} aria-hidden /> Your message is saved
          </span>
        </div>
      </div>
    </div>
  );
}

/**
 * The newest reply was stopped before it finished: by the Stop button here,
 * or elsewhere (another tab, the server) and found on load. What came before
 * is kept, so Try again asks for the same thing once more.
 */
export function ReplyStopped({ who, byYou, onRetry }: { who: AgentLabel; byYou: boolean; onRetry?: () => void }) {
  return (
    <div className="reply-stopped" role="status">
      <Square size={18} aria-hidden />
      <div>
        <h3>{byYou ? `You stopped ${who.name}` : `${who.name} was stopped before it finished`}</h3>
        <p>Everything up to here is kept. You can ask again, or tell {who.name} what to do instead.</p>
        {onRetry && (
          <div className="reply-failed-actions">
            <Button variant="secondary" icon={<RefreshCw size={16} />} onClick={onRetry}>
              Try again
            </Button>
          </div>
        )}
      </div>
    </div>
  );
}
