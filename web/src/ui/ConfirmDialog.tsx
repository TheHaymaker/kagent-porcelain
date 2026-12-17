import { useEffect, useState, type ReactNode } from "react";
import { Button } from "./Button";
import { Dialog } from "./Dialog";
import { Field, TextArea } from "./Field";

export interface ConfirmDialogProps {
  open: boolean;
  /** A question in sentence case, e.g. "Pause the Implementer?". */
  title: string;
  /** What will happen, in plain words. */
  children?: ReactNode;
  /** The verb-first label of the button that does it, e.g. "Pause bot". */
  confirmLabel: string;
  /** "danger" for actions that stop, remove or spend. */
  tone?: "primary" | "danger";
  /**
   * Whether to ask for a reason. "required" for Pause bot, autonomy change,
   * Redeliver, Replay, raise budget and merge (design v2.1); the reason goes
   * into the audit event.
   */
  reason?: "required" | "optional";
  reasonLabel?: string;
  reasonHint?: string;
  /** The label of the button that backs out. Defaults to "Cancel"; give another when the action itself is a cancel. */
  cancelLabel?: string;
  /** Does the action. The dialog stays open and shows the error if it throws. */
  onConfirm: (reason: string) => void | Promise<void>;
  onCancel: () => void;
}

/** The one confirm dialog every risky action uses (P2.23). */
export function ConfirmDialog({
  open,
  title,
  children,
  confirmLabel,
  tone = "primary",
  reason,
  reasonLabel = "Reason",
  reasonHint = "Saved with the action in Activity.",
  cancelLabel = "Cancel",
  onConfirm,
  onCancel,
}: ConfirmDialogProps) {
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // Each opening starts clean.
  useEffect(() => {
    if (open) {
      setText("");
      setError(null);
      setBusy(false);
    }
  }, [open]);

  const missingReason = reason === "required" && text.trim() === "";

  async function confirm() {
    if (missingReason || busy) return;
    setBusy(true);
    setError(null);
    try {
      await onConfirm(text.trim());
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onCancel();
      }}
      title={title}
      footer={
        <>
          <Button variant="ghost" onClick={onCancel} disabled={busy}>
            {cancelLabel}
          </Button>
          <Button variant={tone} onClick={() => void confirm()} disabled={missingReason} busy={busy}>
            {confirmLabel}
          </Button>
        </>
      }
    >
      {children && <div className="confirm-body">{children}</div>}
      {reason && (
        <Field label={reason === "required" ? reasonLabel : `${reasonLabel} (optional)`} hint={reasonHint}>
          {(id, hintId) => (
            <TextArea
              id={id}
              aria-describedby={hintId}
              aria-required={reason === "required" || undefined}
              rows={3}
              value={text}
              onChange={(e) => setText(e.target.value)}
              disabled={busy}
            />
          )}
        </Field>
      )}
      {error && (
        <p className="banner banner-danger" role="alert">
          <span>{error}</span>
        </p>
      )}
    </Dialog>
  );
}
