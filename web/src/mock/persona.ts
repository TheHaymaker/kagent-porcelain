/**
 * Mock mode signs everyone in as Ava, a requester and approver. Adding
 * `?as=platform` (or `?as=auditor`) to the address makes her a platform
 * engineer (or auditor) for the rest of the tab, so the role-gated screens
 * can be tried; `?as=requester` goes back.
 */
import { Role } from "@/gen/workbench/v1/identity_pb";
import { ROLES_ME, type World } from "./world";

const KEY = "workbench.mock.as";

export type Persona = "requester" | "platform" | "auditor";

export function readPersona(search: string, storage: Pick<Storage, "getItem" | "setItem"> | undefined): Persona {
  const asked = new URLSearchParams(search).get("as");
  if (asked === "platform" || asked === "auditor" || asked === "requester") {
    try {
      storage?.setItem(KEY, asked);
    } catch {
      /* storage unavailable */
    }
    return asked;
  }
  try {
    const kept = storage?.getItem(KEY);
    if (kept === "platform" || kept === "auditor") return kept;
  } catch {
    /* storage unavailable */
  }
  return "requester";
}

export function applyPersona(world: World, persona: Persona): void {
  world.roles =
    persona === "platform"
      ? [...ROLES_ME, Role.PLATFORM_ENGINEER, Role.AUDITOR]
      : persona === "auditor"
        ? [...ROLES_ME, Role.AUDITOR]
        : [...ROLES_ME];
}
