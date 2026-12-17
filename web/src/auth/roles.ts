import { Role, type GetMeResponse } from "@/gen/workbench/v1/identity_pb";

/**
 * What the signed-in person's roles let the UI offer. The server checks every
 * call again; these only decide which buttons and screens to show.
 */
export interface Abilities {
  /** Platform engineers manage every bot and crew, replay work items and record any check. */
  platform: boolean;
  /** Auditors (and platform engineers, who are auditors too) read everything and verify the audit chain. */
  auditor: boolean;
}

export function abilities(me: GetMeResponse | undefined): Abilities {
  const roles = me?.roles ?? [];
  const platform = roles.includes(Role.PLATFORM_ENGINEER);
  return { platform, auditor: platform || roles.includes(Role.AUDITOR) };
}

/** Whether the signed-in person has any of the roles. */
export function hasRole(me: GetMeResponse | undefined, ...roles: Role[]): boolean {
  return !!me && me.roles.some((r) => roles.includes(r));
}

export function isPlatform(me: GetMeResponse | undefined): boolean {
  return abilities(me).platform;
}
