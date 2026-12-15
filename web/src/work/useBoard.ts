import { useCallback, useEffect, useState } from "react";
import { create } from "@bufbuild/protobuf";
import { api } from "@/api/clients";
import { friendlyError, isAbort } from "@/api/errors";
import { BoardColumnSchema, type Board, type WorkTask } from "@/gen/workbench/v1/work_pb";
import { COLUMNS } from "./logic";

/** One of goalId, appId or crewId. */
export interface BoardScope {
  goalId?: string;
  appId?: string;
  crewId?: string;
}

export interface BoardState {
  board: Board | undefined;
  error: string | undefined;
  loading: boolean;
  /** Puts a task the server just returned on the board, before the next push. */
  applyTask: (task: WorkTask) => void;
  reconnect: () => void;
}

/** Waits this long before re-opening a watch that ended or failed. */
const RECONNECT_MS = 5000;

/**
 * Follows a board with WorkService.WatchBoard: the server sends it now and
 * again whenever it changes. A watch that ends or fails is opened again.
 */
export function useBoard(scope: BoardScope, enabled = true): BoardState {
  const { goalId = "", appId = "", crewId = "" } = scope;
  const [board, setBoard] = useState<Board>();
  const [error, setError] = useState<string>();
  const [loading, setLoading] = useState(enabled);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    if (!enabled || (!goalId && !appId && !crewId)) {
      setLoading(false);
      return;
    }
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    setLoading(true);
    void (async () => {
      try {
        for await (const res of api.work.watchBoard({ goalId, appId, crewId }, { signal: controller.signal })) {
          if (res.board) setBoard(res.board);
          setError(undefined);
          setLoading(false);
        }
      } catch (err) {
        if (controller.signal.aborted || isAbort(err)) return;
        setError(friendlyError(err));
      }
      if (controller.signal.aborted) return;
      setLoading(false);
      timer = setTimeout(() => setAttempt((n) => n + 1), RECONNECT_MS);
    })();
    return () => {
      controller.abort();
      if (timer) clearTimeout(timer);
    };
  }, [goalId, appId, crewId, enabled, attempt]);

  // A lost watch waits RECONNECT_MS before it tries again. When the tab
  // comes back into view or the network returns, try at once: a laptop that
  // slept or a redeploy that just finished shouldn't leave the board stale.
  useEffect(() => {
    if (!enabled || !error) return;
    const now = () => {
      if (document.visibilityState === "visible") setAttempt((n) => n + 1);
    };
    document.addEventListener("visibilitychange", now);
    window.addEventListener("online", now);
    return () => {
      document.removeEventListener("visibilitychange", now);
      window.removeEventListener("online", now);
    };
  }, [enabled, error]);

  const applyTask = useCallback((task: WorkTask) => setBoard((b) => (b ? withTask(b, task) : b)), []);
  const reconnect = useCallback(() => setAttempt((n) => n + 1), []);
  return { board, error, loading, applyTask, reconnect };
}

/** The board with one task replaced (or added) and moved to its status's column. */
export function withTask(board: Board, task: WorkTask): Board {
  const columns = COLUMNS.map((status) => {
    const existing = board.columns.find((c) => c.status === status);
    const tasks = (existing?.tasks ?? []).filter((t) => t.id !== task.id);
    if (task.status === status) {
      tasks.push(task);
      tasks.sort((a, b) => a.position - b.position);
    }
    return create(BoardColumnSchema, { status, tasks });
  });
  return { ...board, columns };
}
