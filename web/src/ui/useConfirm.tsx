import { createContext, useCallback, useContext, useRef, useState, type ReactNode } from "react";
import { ConfirmDialog } from "./ConfirmDialog";

export interface ConfirmOptions {
  /** The verb-first label of the button that does it, e.g. "Delete schedule". */
  confirmLabel: string;
  /** "danger" for actions that stop, remove or cannot be undone. */
  tone?: "primary" | "danger";
}

type Ask = (message: string, options: ConfirmOptions) => Promise<boolean>;

const ConfirmContext = createContext<Ask | undefined>(undefined);

/** The question up to its first "?" is the title; the rest explains what will happen. */
export function splitQuestion(message: string): { title: string; body: string } {
  const at = message.indexOf("?");
  if (at < 0) return { title: message.trim(), body: "" };
  return { title: message.slice(0, at + 1).trim(), body: message.slice(at + 1).trim() };
}

/**
 * Lets any handler ask "are you sure?" with the app's own dialog instead of
 * the browser's: `if (!(await confirm("Delete it? It won't run again.", { confirmLabel: "Delete" }))) return;`
 */
export function ConfirmProvider({ children }: { children: ReactNode }) {
  const [asked, setAsked] = useState<{ message: string; options: ConfirmOptions }>();
  const answer = useRef<(yes: boolean) => void>(undefined);

  const ask = useCallback<Ask>((message, options) => {
    // A second question while one is open answers the first with "no".
    answer.current?.(false);
    setAsked({ message, options });
    return new Promise<boolean>((resolve) => {
      answer.current = resolve;
    });
  }, []);

  const settle = (yes: boolean) => {
    answer.current?.(yes);
    answer.current = undefined;
    setAsked(undefined);
  };

  const parts = asked ? splitQuestion(asked.message) : { title: "", body: "" };
  return (
    <ConfirmContext.Provider value={ask}>
      {children}
      <ConfirmDialog
        open={!!asked}
        title={parts.title}
        confirmLabel={asked?.options.confirmLabel ?? "Continue"}
        tone={asked?.options.tone}
        onConfirm={() => settle(true)}
        onCancel={() => settle(false)}
      >
        {parts.body || undefined}
      </ConfirmDialog>
    </ConfirmContext.Provider>
  );
}

/**
 * Outside a ConfirmProvider (a page drawn on its own), this falls back to
 * the browser's confirm, so the question is still asked.
 */
export function useConfirm(): Ask {
  const ask = useContext(ConfirmContext);
  return useCallback<Ask>((message, options) => (ask ? ask(message, options) : Promise.resolve(window.confirm(message))), [ask]);
}
