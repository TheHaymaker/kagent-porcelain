import { createContext, useCallback, useContext, useMemo, useRef, useState, type ReactNode } from "react";
import { ConfirmDialog } from "./ConfirmDialog";

export interface ConfirmOptions {
  /** The verb-first label of the button that does it, e.g. "Delete schedule". */
  confirmLabel: string;
  /** "danger" for actions that stop, remove or cannot be undone. */
  tone?: "primary" | "danger";
  /** The label of the button that backs out, when "Cancel" would read as the action. */
  cancelLabel?: string;
}

export interface ReasonOptions extends ConfirmOptions {
  /** "required" keeps the button off until a reason is typed. Defaults to "required". */
  reason?: "required" | "optional";
  /** The reason field's label, e.g. "Why ignore?". */
  reasonLabel?: string;
  reasonHint?: string;
}

type Ask = (message: string, options: ConfirmOptions) => Promise<boolean>;
type AskReason = (message: string, options: ReasonOptions) => Promise<string | null>;

interface Asked {
  message: string;
  options: ReasonOptions;
  withReason: boolean;
}

const ConfirmContext = createContext<{ ask: Ask; askReason: AskReason } | undefined>(undefined);

/** The question up to its first "?" is the title; the rest explains what will happen. */
export function splitQuestion(message: string): {
  title: string;
  body: string;
} {
  const at = message.indexOf("?");
  if (at < 0) return { title: message.trim(), body: "" };
  return {
    title: message.slice(0, at + 1).trim(),
    body: message.slice(at + 1).trim(),
  };
}

/**
 * Lets any handler ask "are you sure?" in the app's own dialog instead of the
 * browser's: `if (!(await confirm("Delete it? It won't run again.", { confirmLabel: "Delete" }))) return;`
 */
export function ConfirmProvider({ children }: { children: ReactNode }) {
  const [asked, setAsked] = useState<Asked>();
  const answer = useRef<(value: string | null) => void>(undefined);

  const open = useCallback((next: Asked) => {
    // A second question while one is open answers the first with "no".
    answer.current?.(null);
    setAsked(next);
    return new Promise<string | null>((resolve) => {
      answer.current = resolve;
    });
  }, []);

  const value = useMemo(
    () => ({
      ask: (async (message, options) => (await open({ message, options, withReason: false })) !== null) as Ask,
      askReason: ((message, options) => open({ message, options, withReason: true })) as AskReason,
    }),
    [open],
  );

  const settle = (reason: string | null) => {
    answer.current?.(reason);
    answer.current = undefined;
    setAsked(undefined);
  };

  const parts = asked ? splitQuestion(asked.message) : { title: "", body: "" };
  const o = asked?.options;
  return (
    <ConfirmContext.Provider value={value}>
      {children}
      {asked && (
        <ConfirmDialog
          open
          title={parts.title}
          confirmLabel={o?.confirmLabel ?? "Continue"}
          tone={o?.tone}
          cancelLabel={o?.cancelLabel}
          reason={asked?.withReason ? (o?.reason ?? "required") : undefined}
          reasonLabel={o?.reasonLabel}
          reasonHint={o?.reasonHint}
          onConfirm={(reason) => settle(reason)}
          onCancel={() => settle(null)}
        >
          {parts.body || undefined}
        </ConfirmDialog>
      )}
    </ConfirmContext.Provider>
  );
}

/**
 * Asks in the app's dialog. Outside a ConfirmProvider (a page drawn on its
 * own) it falls back to the browser's confirm, so the question is still asked.
 */
export function useConfirm(): Ask {
  const ctx = useContext(ConfirmContext);
  return useCallback<Ask>((message, options) => (ctx ? ctx.ask(message, options) : Promise.resolve(window.confirm(message))), [ctx]);
}

/** Asks for a reason in the app's dialog; resolves to the reason, or null on Cancel. */
export function useAskReason(): AskReason {
  const ctx = useContext(ConfirmContext);
  return useCallback<AskReason>(
    (message, options) => (ctx ? ctx.askReason(message, options) : Promise.resolve(window.prompt(options.reasonLabel ?? message))),
    [ctx],
  );
}
