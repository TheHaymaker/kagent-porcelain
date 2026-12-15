import { Button } from "@/ui/Button";
import type { BoardState } from "./useBoard";

/**
 * Shown over a board that is still drawn but stopped updating: only once its
 * watch has been down for about 30 seconds, so a single dropped watch that
 * comes back says nothing. It goes as soon as the watch opens again.
 */
export function StaleNotice({ state }: { state: Pick<BoardState, "board" | "stale" | "reconnecting" | "reconnect"> }) {
  if (!state.board || !state.stale) return null;
  return (
    <p className="small muted board-stale" role="status">
      <span>This board stopped updating, so it may be out of date.</span>{" "}
      <Button variant="ghost" size="sm" busy={state.reconnecting} onClick={state.reconnect}>
        {state.reconnecting ? "Reconnecting…" : "Reconnect"}
      </Button>
    </p>
  );
}
