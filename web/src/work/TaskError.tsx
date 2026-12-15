import { plainTaskError } from "./taskError";

/**
 * A failed step's error: a plain sentence first, and the raw text (the bot's
 * or a tool's own words) behind Full error. With showRaw false the raw text is
 * left out, for makers, who get the way to ask about it instead.
 */
export function TaskError({ error, showRaw = true, fallback = "This step stopped before it finished." }: { error: string; showRaw?: boolean; fallback?: string }) {
  const plain = plainTaskError(error);
  const raw = error.trim();
  return (
    <div className="task-error-box small">
      <p className="task-error">{plain ?? fallback}</p>
      {showRaw && raw && (
        <details className="task-error-raw">
          <summary className="small">Full error</summary>
          <p className="small muted">{raw}</p>
        </details>
      )}
    </div>
  );
}
