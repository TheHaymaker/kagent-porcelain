import { useMemo } from "react";
import { Button } from "./Button";

/**
 * Counts the fields of `draft` that differ from `saved` (compared as JSON, so
 * lists and nested values count once each).
 */
export function countChanges<T extends object>(saved: T, draft: T): number {
  const keys = new Set([...Object.keys(saved), ...Object.keys(draft)] as (keyof T)[]);
  let n = 0;
  for (const k of keys) if (JSON.stringify(saved[k]) !== JSON.stringify(draft[k])) n++;
  return n;
}

export function useChangeCount<T extends object>(saved: T, draft: T): number {
  return useMemo(() => countChanges(saved, draft), [saved, draft]);
}

/**
 * The Save and Cancel bar for a form (P2.23): it shows how many changes are
 * waiting, and stays out of the way when there are none.
 */
export function SaveBar({
  changes,
  onSave,
  onCancel,
  busy,
  saveLabel = "Save",
}: {
  changes: number;
  onSave: () => void;
  onCancel: () => void;
  busy?: boolean;
  saveLabel?: string;
}) {
  if (changes === 0 && !busy) return null;
  return (
    <div className="save-bar" role="region" aria-label="Unsaved changes">
      <span className="save-bar-count" aria-live="polite">
        {changes === 1 ? "1 change" : `${changes} changes`} not saved
      </span>
      <Button variant="ghost" onClick={onCancel} disabled={busy}>
        Cancel
      </Button>
      <Button variant="primary" onClick={onSave} busy={busy}>
        {saveLabel}
      </Button>
    </div>
  );
}
