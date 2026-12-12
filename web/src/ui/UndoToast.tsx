import { useCallback } from "react";
import { useShowToast } from "./Toast";

/** How long Undo is offered (design v2.1: Ignore and bulk Ignore give 10 seconds). */
export const UNDO_SECONDS = 10;

export interface UndoOptions {
  /** Called when the person presses Undo. */
  onUndo: () => void;
  /** Called when Undo is no longer offered. */
  onExpire?: () => void;
  seconds?: number;
}

/**
 * Offers Undo after an action that has already been done, such as Ignore:
 * `undoable("Ignored #44", { onUndo: () => reopen(44) })`. The toast stays
 * for 10 seconds by default; after that the action is undone elsewhere
 * (for Ignore, by reopening from Ignored). Returns a function that withdraws
 * the offer.
 */
export function useUndoToast() {
  const show = useShowToast();
  return useCallback(
    (text: string, { onUndo, onExpire, seconds = UNDO_SECONDS }: UndoOptions) =>
      show(text, { action: { label: "Undo", onPress: onUndo }, durationMs: seconds * 1000, onExpire }),
    [show],
  );
}
