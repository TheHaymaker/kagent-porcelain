import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { abilities } from "@/auth/roles";
import type { Crew } from "@/gen/workbench/v1/crews_pb";
import { WorkspaceMode } from "@/gen/workbench/v1/preferences_pb";
import { useToast } from "@/ui/Toast";

/**
 * Maker or Engineer (P2.22). Mode changes what the rail and search show; it
 * never grants or blocks access: roles and the server still decide that.
 */
export type Mode = "maker" | "engineer";

/** What each mode is for, said beside the switch and in Settings. */
export const MODE_HINT = "Maker: make apps, reports and connectors. Engineer: also run the bots, crews and integrations behind them.";

export interface Workspace {
  /** The crew the person is working in, or "" for none. */
  crewId: string;
  mode: Mode;
  /** Crews the person can choose: their own, or every crew for a platform engineer. */
  crews: Crew[];
  setCrew: (crewId: string) => void;
  setMode: (mode: Mode) => void;
}

const KEY = "workbench.workspace";

interface Saved {
  crewId?: string;
  mode?: Mode;
}

function readSaved(): Saved {
  try {
    const v = JSON.parse(window.localStorage.getItem(KEY) ?? "{}") as Saved;
    return { crewId: typeof v.crewId === "string" ? v.crewId : undefined, mode: v.mode === "maker" || v.mode === "engineer" ? v.mode : undefined };
  } catch {
    return {};
  }
}

function writeSaved(s: Saved) {
  try {
    window.localStorage.setItem(KEY, JSON.stringify(s));
  } catch {
    // Storage can be blocked; the server copy still keeps the choice.
  }
}

const toWire = (m: Mode) => (m === "maker" ? WorkspaceMode.MAKER : WorkspaceMode.ENGINEER);
const fromWire = (m: WorkspaceMode): Mode | undefined =>
  m === WorkspaceMode.MAKER ? "maker" : m === WorkspaceMode.ENGINEER ? "engineer" : undefined;

const WorkspaceContext = createContext<Workspace>({ crewId: "", mode: "engineer", crews: [], setCrew: () => {}, setMode: () => {} });

/**
 * Keeps the chosen crew and mode above the routes, so moving between screens
 * keeps them, and stores them in this browser and on the server, so they
 * follow the person to their next visit and other devices.
 */
export function WorkspaceProvider({ children }: { children: ReactNode }) {
  const { me } = useAuth();
  const toast = useToast();
  const { platform, auditor } = abilities(me);
  const [saved, setSaved] = useState<Saved>(readSaved);

  const crews = useRpc(async (signal) => (await api.crews.listCrews({ mine: !platform }, { signal })).crews, [platform], { enabled: !!me });
  const server = useRpc(async (signal) => (await api.preferences.getWorkspacePreference({}, { signal })).preference, [], { enabled: !!me });

  // The server's copy wins once it arrives: it may come from another device.
  useEffect(() => {
    const p = server.data;
    if (!p) return;
    setSaved((s) => {
      const next = { crewId: p.crewId || s.crewId, mode: fromWire(p.mode) ?? s.mode };
      writeSaved(next);
      return next;
    });
  }, [server.data]);

  const list = useMemo(() => (crews.data ?? []).filter((c) => !c.archived), [crews.data]);
  const crewId = list.some((c) => c.id === saved.crewId) ? saved.crewId! : (list[0]?.id ?? "");
  // Nothing chosen yet: people in no crew start as makers; everyone else,
  // and everyone until their crews have loaded, as engineers.
  const mode: Mode = saved.mode ?? (!platform && !auditor && crews.data && list.length === 0 ? "maker" : "engineer");

  const save = useCallback(
    (next: Saved) => {
      setSaved(next);
      writeSaved(next);
      api.preferences
        .updateWorkspacePreference({ preference: { crewId: next.crewId ?? "", mode: toWire(next.mode ?? "engineer") } })
        .catch((e: unknown) => toast(`Couldn't save your choice: ${friendlyError(e)}`, "danger"));
    },
    [toast],
  );

  const value = useMemo<Workspace>(
    () => ({
      crewId,
      mode,
      crews: list,
      setCrew: (id) => save({ crewId: id, mode }),
      setMode: (m) => save({ crewId, mode: m }),
    }),
    [crewId, mode, list, save],
  );
  return <WorkspaceContext.Provider value={value}>{children}</WorkspaceContext.Provider>;
}

export function useWorkspace(): Workspace {
  return useContext(WorkspaceContext);
}
