import { useCallback, useEffect, useRef, useState } from "react";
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
  /**
   * The last board is still shown, but the watch has been down for STALE_MS,
   * so it may be out of date. A single dropped watch that comes back quickly
   * never sets this.
   */
  stale: boolean;
  /** A watch is opening again after a drop. */
  reconnecting: boolean;
}

/** Waits this long before re-opening a watch that ended or failed. */
const RECONNECT_MS = 5000;
/** Once the board is stale, tries again this often (and at once on Reconnect, focus or online). */
const STALE_RECONNECT_MS = 30_000;
/** A watch down this long marks the board as possibly out of date. */
export const STALE_MS = 30_000;
/**
 * The server sends at least this often (a keepalive every 25 seconds), so a
 * watch quiet for longer is probably dead, for example after a phone slept.
 */
const SILENT_MS = 35_000;

/**
 * Follows a board with WorkService.WatchBoard: the server sends it now and
 * again whenever it changes, with an empty keepalive in between. A watch that
 * ends or fails is opened again, and at once when the tab is shown again or
 * the device comes back online.
 */
export function useBoard(scope: BoardScope, enabled = true): BoardState {
  const { goalId = "", appId = "", crewId = "" } = scope;
  const [board, setBoard] = useState<Board>();
  const [error, setError] = useState<string>();
  const [loading, setLoading] = useState(enabled);
  const [attempt, setAttempt] = useState(0);
  // When the watch last dropped; undefined while it is open and sending.
  const [downSince, setDownSince] = useState<number>();
  const [stale, setStale] = useState(false);
  const [connecting, setConnecting] = useState(false);
  const lastHeard = useRef(0);
  const down = useRef(false);
  const staleRef = useRef(false);

  useEffect(() => {
    if (!enabled || (!goalId && !appId && !crewId)) {
      setLoading(false);
      return;
    }
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    setLoading(true);
    setConnecting(true);
    void (async () => {
      try {
        for await (const res of api.work.watchBoard({ goalId, appId, crewId }, { signal: controller.signal })) {
          // Any response, a keepalive with no board included, means the watch is open.
          if (res.board) setBoard(res.board);
          lastHeard.current = Date.now();
          down.current = false;
          setDownSince(undefined);
          setConnecting(false);
          setError(undefined);
          setLoading(false);
        }
      } catch (err) {
        if (controller.signal.aborted || isAbort(err)) return;
        setError(friendlyError(err));
      }
      if (controller.signal.aborted) return;
      setLoading(false);
      setConnecting(false);
      down.current = true;
      setDownSince((since) => since ?? Date.now());
      timer = setTimeout(() => setAttempt((n) => n + 1), staleRef.current ? STALE_RECONNECT_MS : RECONNECT_MS);
    })();
    return () => {
      controller.abort();
      if (timer) clearTimeout(timer);
    };
  }, [goalId, appId, crewId, enabled, attempt]);

  // Say the board may be out of date only once the watch has been down a while.
  useEffect(() => {
    if (downSince === undefined) {
      staleRef.current = false;
      setStale(false);
      return;
    }
    const t = setTimeout(() => {
      staleRef.current = true;
      setStale(true);
    }, Math.max(0, downSince + STALE_MS - Date.now()));
    return () => clearTimeout(t);
  }, [downSince]);

  // A phone that slept or a network that changed leaves a watch that looks
  // open but is dead: try again at once when the page is back.
  useEffect(() => {
    if (!enabled) return;
    const again = () => setAttempt((n) => n + 1);
    const onVisible = () => {
      if (document.visibilityState === "visible" && (down.current || Date.now() - lastHeard.current > SILENT_MS)) again();
    };
    document.addEventListener("visibilitychange", onVisible);
    window.addEventListener("online", again);
    return () => {
      document.removeEventListener("visibilitychange", onVisible);
      window.removeEventListener("online", again);
    };
  }, [enabled]);

  const applyTask = useCallback((task: WorkTask) => setBoard((b) => (b ? withTask(b, task) : b)), []);
  const reconnect = useCallback(() => setAttempt((n) => n + 1), []);
  return { board, error, loading, applyTask, reconnect, stale, reconnecting: connecting && downSince !== undefined };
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
