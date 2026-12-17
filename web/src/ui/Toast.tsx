import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from "react";

export type ToastTone = "info" | "danger" | "success";

/** A button shown on a toast, such as Undo. Pressing it closes the toast. */
export interface ToastAction {
  label: string;
  onPress: () => void;
}

export interface ToastOptions {
  tone?: ToastTone;
  action?: ToastAction;
  /** How long the toast stays, in milliseconds. */
  durationMs?: number;
  /** Called when the toast leaves by itself, not through its action. */
  onExpire?: () => void;
}

interface Toast extends ToastOptions {
  id: number;
  text: string;
}

type Push = (text: string, tone?: ToastTone) => void;
type Show = (text: string, options?: ToastOptions) => () => void;

const DEFAULT_MS = 4500;
/** Failures and toasts with a button stay long enough to read and act on. */
const LONG_MS = 9000;

const ToastContext = createContext<{ push: Push; show: Show }>({ push: () => {}, show: () => () => {} });

export function ToastProvider({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<Toast[]>([]);
  const timers = useRef(new Map<number, ReturnType<typeof setTimeout>>());
  const nextId = useRef(1);

  useEffect(() => {
    const all = timers.current;
    return () => all.forEach((t) => clearTimeout(t));
  }, []);

  const remove = useCallback((id: number) => {
    const t = timers.current.get(id);
    if (t) clearTimeout(t);
    timers.current.delete(id);
    setToasts((all) => all.filter((x) => x.id !== id));
  }, []);

  const show = useCallback<Show>(
    (text, options = {}) => {
      const id = nextId.current++;
      setToasts((all) => [...all, { id, text, ...options }]);
      timers.current.set(
        id,
        setTimeout(() => {
          remove(id);
          options.onExpire?.();
        }, options.durationMs ?? (options.action || options.tone === "danger" ? LONG_MS : DEFAULT_MS)),
      );
      return () => remove(id);
    },
    [remove],
  );

  const push = useCallback<Push>((text, tone = "info") => void show(text, { tone }), [show]);

  const draw = (t: Toast) => (
    <div key={t.id} className={`toast toast-${t.tone ?? "info"}${t.action ? " toast-with-action" : ""}`}>
      <span>{t.text}</span>
      {t.action && (
        <button
          type="button"
          className="toast-action"
          onClick={() => {
            remove(t.id);
            t.action!.onPress();
          }}
        >
          {t.action.label}
        </button>
      )}
    </div>
  );

  return (
    <ToastContext.Provider value={{ push, show }}>
      {children}
      <div className="toasts">
        {/* A failure interrupts (alert); anything else waits its turn (status). */}
        <div className="toast-stack" role="status">
          {toasts.filter((t) => t.tone !== "danger").map(draw)}
        </div>
        {toasts.some((t) => t.tone === "danger") && (
          <div className="toast-stack" role="alert">
            {toasts.filter((t) => t.tone === "danger").map(draw)}
          </div>
        )}
      </div>
    </ToastContext.Provider>
  );
}

/** Shows a short message: `toast("Saved")`, `toast("Failed", "danger")`. */
export function useToast() {
  return useContext(ToastContext).push;
}

/** Shows a toast with options (an action, a duration); returns a function that closes it. */
export function useShowToast() {
  return useContext(ToastContext).show;
}
