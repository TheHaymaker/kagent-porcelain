/** PreferenceService in mock mode: the same rules as the server (P2.22). */
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { PreferenceService, WorkspaceMode, WorkspacePreferenceSchema, type WorkspacePreference } from "@/gen/workbench/v1/preferences_pb";
import { crewState, isPlatform, myCrewIds } from "./crews";
import type { World } from "./world";

const saved = new WeakMap<World, { crewId: string; mode: WorkspaceMode }>();

function mayWorkIn(world: World, crewId: string): boolean {
  const crew = crewState(world).crews.get(crewId);
  if (!crew || crew.archived) return false;
  return isPlatform(world) || myCrewIds(world).includes(crewId);
}

function current(world: World): WorkspacePreference {
  const p = saved.get(world) ?? { crewId: "", mode: WorkspaceMode.UNSPECIFIED };
  return create(WorkspacePreferenceSchema, { crewId: p.crewId && mayWorkIn(world, p.crewId) ? p.crewId : "", mode: p.mode });
}

export function servePreferences(router: ConnectRouter, world: World): void {
  router.service(PreferenceService, {
    async getWorkspacePreference() {
      return { preference: current(world) };
    },
    async updateWorkspacePreference(request) {
      const p = request.preference;
      const crewId = p?.crewId ?? "";
      const mode = p?.mode ?? WorkspaceMode.UNSPECIFIED;
      if (!(mode in WorkspaceMode)) throw new ConnectError("unknown mode", Code.InvalidArgument);
      if (crewId && !mayWorkIn(world, crewId)) throw new ConnectError("you can only work in a crew you belong to", Code.PermissionDenied);
      saved.set(world, { crewId, mode });
      return { preference: current(world) };
    },
  });
}
