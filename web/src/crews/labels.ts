import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { CrewMemberKind, CrewProvisionState, CrewRole, type CrewMember } from "@/gen/workbench/v1/crews_pb";
import { personName, type Tone } from "@/lib/format";

export const CREW_ROLE_LABEL: Record<CrewRole, string> = {
  [CrewRole.UNSPECIFIED]: "Not a member",
  [CrewRole.MEMBER]: "Member",
  [CrewRole.MAINTAINER]: "Maintainer",
};

export const PROVISION_LABEL: Record<CrewProvisionState, string> = {
  [CrewProvisionState.UNSPECIFIED]: "Unknown",
  [CrewProvisionState.PENDING]: "Being set up",
  [CrewProvisionState.READY]: "Ready",
  [CrewProvisionState.FAILED]: "Set-up failed",
};

export const PROVISION_TONE: Record<CrewProvisionState, Tone> = {
  [CrewProvisionState.UNSPECIFIED]: "neutral",
  [CrewProvisionState.PENDING]: "info",
  [CrewProvisionState.READY]: "success",
  [CrewProvisionState.FAILED]: "danger",
};

export function memberName(m: CrewMember): string {
  if (m.kind === CrewMemberKind.GROUP) return m.subject;
  return m.person ? personName(m.person) : m.subject;
}

/** A DNS label from a name: the crew's namespace is crew-<slug>. */
export function slugify(name: string): string {
  return name
    .toLowerCase()
    .normalize("NFKD")
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 40)
    .replace(/-+$/, "");
}

/** The crews the signed-in person belongs to. */
export function useMyCrews(deps: readonly unknown[] = []) {
  return useRpc(async (signal) => (await api.crews.listCrews({ mine: true }, { signal })).crews, deps);
}
