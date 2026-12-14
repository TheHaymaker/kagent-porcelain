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
        }, options.durationMs ?? DEFAULT_MS),
      );
      return () => remove(id);
    },
    [remove],
  );

  const push = useCallback<Push>((text, tone = "info") => void show(text, { tone }), [show]);

  return (
    <ToastContext.Provider value={{ push, show }}>
      {children}
      <div className="toasts" role="status" aria-live="polite">
        {toasts.map((t) => (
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
        ))}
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
