import { Role, type GetMeResponse } from "@/gen/workbench/v1/identity_pb";

/** Whether the signed-in person has any of the roles. Screens use this to offer actions; the server still decides. */
export function hasRole(me: GetMeResponse | undefined, ...roles: Role[]): boolean {
  return !!me && me.roles.some((r) => roles.includes(r));
}

export function isPlatform(me: GetMeResponse | undefined): boolean {
  return hasRole(me, Role.PLATFORM_ENGINEER);
}
