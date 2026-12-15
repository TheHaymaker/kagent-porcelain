import type { ReactNode } from "react";
import { AlertTriangle } from "lucide-react";
import type { RpcState } from "@/api/useRpc";
import { Breadcrumbs, type Crumb } from "./Breadcrumbs";
import { Button } from "./Button";
import { Spinner } from "./Spinner";

/**
 * The loading, empty and error states every screen uses (P2.24). Pages
 * usually reach them through <States>, which picks one from a useRpc
 * result; the pieces are exported for screens that need their own layout.
 */

export function EmptyState({ icon, title, children, action }: { icon?: ReactNode; title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="empty">
      {icon && <div className="empty-icon" aria-hidden>{icon}</div>}
      <p className="empty-title">{title}</p>
      {children && <div className="empty-body">{children}</div>}
      {action}
    </div>
  );
}

/** A problem above content that is still shown, such as a refresh that failed. */
export function ErrorBanner({ message, onRetry }: { message: string; onRetry?: () => void }) {
  return (
    <div className="banner banner-danger" role="alert">
      <AlertTriangle size={18} aria-hidden />
      <span>{message}</span>
      {onRetry && (
        <Button size="sm" variant="ghost" onClick={onRetry}>
          Try again
        </Button>
      )}
    </div>
  );
}

/**
 * A region that could not load at all: what failed, why, and a way to try
 * again. It takes the place of the content, where ErrorBanner sits above it.
 */
export function ErrorState({ title, message, onRetry }: { title: string; message?: string; onRetry?: () => void }) {
  return (
    <div className="error-state" role="alert">
      <div className="error-state-icon" aria-hidden>
        <AlertTriangle size={20} />
      </div>
      <p className="error-state-title">{title}</p>
      {message && <p className="error-state-body">{message}</p>}
      {onRetry && (
        <Button size="sm" variant="secondary" onClick={onRetry}>
          Try again
        </Button>
      )}
    </div>
  );
}

/** A spinner with a label, for a wait with no shape to sketch (signing in). */
export function Loading({ label = "Loading" }: { label?: string }) {
  return (
    <div className="loading" role="status">
      <Spinner size={18} />
      <span>{label}…</span>
    </div>
  );
}

export type SkeletonShape = "lines" | "rows" | "cards";

/**
 * A sketch of the content to come. Screen readers hear the label; the
 * shapes are hidden from them. `count` is lines, table rows or cards.
 */
export function Skeleton({ lines, count, shape = "lines", label = "Loading" }: { lines?: number; count?: number; shape?: SkeletonShape; label?: string }) {
  const n = count ?? lines ?? 3;
  return (
    <div className={`skeleton skeleton-${shape}`} role="status" aria-busy="true">
      <span className="sr-only">{label}…</span>
      {Array.from({ length: n }, (_, i) =>
        shape === "lines" ? (
          <div key={i} className="skeleton-line" style={{ width: `${Math.max(90 - i * 15, 30)}%` }} aria-hidden />
        ) : shape === "rows" ? (
          <div key={i} className="skeleton-row" aria-hidden>
            <div className="skeleton-line" style={{ width: "40%" }} />
            <div className="skeleton-line" style={{ width: "20%" }} />
          </div>
        ) : (
          <div key={i} className="skeleton-card" aria-hidden>
            <div className="skeleton-line" style={{ width: "60%" }} />
            <div className="skeleton-line" style={{ width: "85%" }} />
          </div>
        ),
      )}
    </div>
  );
}

/**
 * Picks the state for one server read:
 * - nothing loaded yet: `loading` (a Skeleton by default);
 * - the first load failed: an ErrorState titled `errorTitle`, with Try again;
 * - a later refresh failed: the last data, under a banner that says so;
 * - `isEmpty(data)`: `empty`;
 * - otherwise the content.
 */
export function States<T>({
  rpc,
  children,
  loading,
  empty,
  isEmpty,
  errorTitle = "This didn't load",
}: {
  rpc: Pick<RpcState<T>, "data" | "error" | "reload">;
  children: (data: T) => ReactNode;
  loading?: ReactNode;
  empty?: ReactNode;
  isEmpty?: (data: T) => boolean;
  errorTitle?: string;
}) {
  const { data, error, reload } = rpc;
  if (data === undefined) {
    if (error) return <ErrorState title={errorTitle} message={error} onRetry={reload} />;
    return <>{loading ?? <Skeleton />}</>;
  }
  const body = empty !== undefined && isEmpty?.(data) ? empty : children(data);
  return (
    <>
      {error && <ErrorBanner message={`Couldn't refresh: ${error} Showing what loaded before.`} onRetry={reload} />}
      {body}
    </>
  );
}

/**
 * What a detail page shows before its record arrives: the trail back, then
 * a sketch of the page, or what went wrong with Try again. `what` names the
 * record ("bot", "crew"), so the page says "The bot didn't load".
 */
export function DetailPending({ crumbs, what, error, onRetry }: { crumbs: Crumb[]; what: string; error?: string; onRetry?: () => void }) {
  return (
    <div className="page">
      <Breadcrumbs items={crumbs} />
      {error ? <ErrorState title={`The ${what} didn't load`} message={error} onRetry={onRetry} /> : <Skeleton lines={6} label={`Loading the ${what}`} />}
    </div>
  );
}
