/**
 * The Library's words and rules for the screen (ADR 0012): kind and scope
 * labels, the one lifecycle every kind shares, and a starting manifest per
 * kind. Validation is the server's (server/internal/library/manifest.go); the
 * editor shows its errors as they come back.
 */
import type { JsonObject } from "@bufbuild/protobuf";
import {
  LibraryEntryKind,
  LibraryInstallStatus,
  LibraryScope,
  LibraryVersionStatus,
  type LibraryEntry,
  type LibraryVersion,
} from "@/gen/workbench/v1/library_pb";
import type { Tone } from "@/lib/format";

/** The Library's sections, as a trail names them: Library › Connectors › connector (P2.25). */
export const KIND_SECTION: Record<LibraryEntryKind, string> = {
  [LibraryEntryKind.UNSPECIFIED]: "Everything",
  [LibraryEntryKind.AGENT]: "Agents",
  [LibraryEntryKind.SKILL]: "Skills",
  [LibraryEntryKind.MCP_SERVER]: "Connectors",
  [LibraryEntryKind.WORKFLOW]: "Workflows",
  [LibraryEntryKind.APP_VIEW]: "App views",
};

export const KIND_LABEL: Record<LibraryEntryKind, string> = {
  [LibraryEntryKind.UNSPECIFIED]: "Any kind",
  [LibraryEntryKind.AGENT]: "Agent",
  [LibraryEntryKind.SKILL]: "Skill",
  [LibraryEntryKind.MCP_SERVER]: "MCP server",
  [LibraryEntryKind.WORKFLOW]: "Workflow",
  [LibraryEntryKind.APP_VIEW]: "App view",
};

/** What installing an entry of each kind produces, in plain words. */
export const INSTALLS_AS: Record<LibraryEntryKind, string> = {
  [LibraryEntryKind.UNSPECIFIED]: "",
  [LibraryEntryKind.AGENT]: "An agent in the crew's namespace",
  [LibraryEntryKind.SKILL]: "A skill added to one of the crew's agents",
  [LibraryEntryKind.MCP_SERVER]: "A tool server and its policy entries",
  [LibraryEntryKind.WORKFLOW]: "A bot and its routing rules",
  [LibraryEntryKind.APP_VIEW]: "A tab in the web app",
};

export const LIB_SCOPE_LABEL: Record<LibraryScope, string> = {
  [LibraryScope.UNSPECIFIED]: "Any scope",
  [LibraryScope.PERSONAL]: "Personal",
  [LibraryScope.CREW]: "Crew",
  [LibraryScope.ORGANISATION]: "Organisation",
};

export const VERSION_STATUS_LABEL: Record<LibraryVersionStatus, string> = {
  [LibraryVersionStatus.UNSPECIFIED]: "Unknown",
  [LibraryVersionStatus.DRAFT]: "Draft",
  [LibraryVersionStatus.IN_REVIEW]: "In review",
  [LibraryVersionStatus.PUBLISHED]: "Published",
  [LibraryVersionStatus.DEPRECATED]: "Deprecated",
  [LibraryVersionStatus.RETIRED]: "Retired",
};

export const VERSION_STATUS_TONE: Record<LibraryVersionStatus, Tone> = {
  [LibraryVersionStatus.UNSPECIFIED]: "neutral",
  [LibraryVersionStatus.DRAFT]: "neutral",
  [LibraryVersionStatus.IN_REVIEW]: "info",
  [LibraryVersionStatus.PUBLISHED]: "success",
  [LibraryVersionStatus.DEPRECATED]: "warning",
  [LibraryVersionStatus.RETIRED]: "neutral",
};

export const INSTALL_STATUS_LABEL: Record<LibraryInstallStatus, string> = {
  [LibraryInstallStatus.UNSPECIFIED]: "Unknown",
  [LibraryInstallStatus.OPENED]: "Merge request open",
  [LibraryInstallStatus.MERGED]: "Merged",
  [LibraryInstallStatus.CLOSED]: "Closed",
  [LibraryInstallStatus.FAILED]: "Failed",
};

export const INSTALL_STATUS_TONE: Record<LibraryInstallStatus, Tone> = {
  [LibraryInstallStatus.UNSPECIFIED]: "neutral",
  [LibraryInstallStatus.OPENED]: "info",
  [LibraryInstallStatus.MERGED]: "success",
  [LibraryInstallStatus.CLOSED]: "neutral",
  [LibraryInstallStatus.FAILED]: "danger",
};

/** The lifecycle (library.go transitions). In review moves on only through its approval. */
const TRANSITIONS: Partial<Record<LibraryVersionStatus, LibraryVersionStatus[]>> = {
  [LibraryVersionStatus.DRAFT]: [LibraryVersionStatus.IN_REVIEW, LibraryVersionStatus.RETIRED],
  [LibraryVersionStatus.IN_REVIEW]: [LibraryVersionStatus.PUBLISHED, LibraryVersionStatus.DRAFT],
  [LibraryVersionStatus.PUBLISHED]: [LibraryVersionStatus.DEPRECATED, LibraryVersionStatus.RETIRED],
  [LibraryVersionStatus.DEPRECATED]: [LibraryVersionStatus.RETIRED],
};

export function canTransition(from: LibraryVersionStatus, to: LibraryVersionStatus): boolean {
  return TRANSITIONS[from]?.includes(to) ?? false;
}

export interface LibraryViewer {
  personId: string;
  platform: boolean;
  crewIds: string[];
}

/** What the viewer may do with one version of an entry. */
export function versionActions(entry: LibraryEntry, version: LibraryVersion, v: LibraryViewer) {
  const owner = entry.owner?.id === v.personId;
  const author = version.author?.id === v.personId;
  const memberOfTarget = v.platform || entry.scope !== LibraryScope.CREW || v.crewIds.includes(entry.scopeId);
  return {
    submit: (owner || author) && canTransition(version.status, LibraryVersionStatus.IN_REVIEW),
    deprecate: (owner || v.platform) && canTransition(version.status, LibraryVersionStatus.DEPRECATED),
    retire: (owner || v.platform) && canTransition(version.status, LibraryVersionStatus.RETIRED),
    install: version.status === LibraryVersionStatus.PUBLISHED && (v.platform || v.crewIds.length > 0) && memberOfTarget,
  };
}

export function mayAddVersion(entry: LibraryEntry, v: LibraryViewer): boolean {
  return entry.owner?.id === v.personId || v.platform;
}

/** A starting manifest for a new version of each kind, so the editor is never blank. */
export function starterManifest(kind: LibraryEntryKind, name: string): JsonObject {
  switch (kind) {
    case LibraryEntryKind.AGENT:
      return { description: "", harnessRef: "claude-code", modelConfigRef: "default-model", systemPrompt: "", tools: [] };
    case LibraryEntryKind.SKILL:
      return { description: "" };
    case LibraryEntryKind.MCP_SERVER:
      return { description: "", url: "https://", protocol: "STREAMABLE_HTTP", tools: [{ name: "", policyClass: "ordinary" }] };
    case LibraryEntryKind.WORKFLOW:
      return {
        description: "",
        bot: name,
        agent: "",
        trigger: { source: "manual" },
        steps: [{ name: "do-the-work", instruction: "" }],
        verification: { kind: "checks" },
        writeBack: { target: "none" },
      };
    case LibraryEntryKind.APP_VIEW:
      return { title: "", dataSources: [], renderer: { kind: "declarative", layout: [] } };
    default:
      return {};
  }
}

/** The SKILL.md a skill bundle starts from. */
export function starterSkillFile(name: string): string {
  return `---\nname: ${name}\ndescription: When to use this skill, in one sentence.\n---\n\n# ${name}\n\nWhat to do, step by step.\n`;
}

/** Parses the manifest editor's text: a JSON object, or a message saying what's wrong. */
export function parseManifest(text: string): { manifest?: JsonObject; error?: string } {
  if (!text.trim()) return { manifest: {} };
  try {
    const value: unknown = JSON.parse(text);
    if (!value || typeof value !== "object" || Array.isArray(value)) return { error: "The manifest must be a JSON object, in { … }." };
    return { manifest: value as JsonObject };
  } catch (err) {
    return { error: `The manifest isn't valid JSON: ${err instanceof Error ? err.message : String(err)}` };
  }
}

export const SEMVER = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$/;

/** The next minor version after the highest one, for the "new version" form. */
export function nextSemver(versions: LibraryVersion[]): string {
  const parsed = versions
    .map((v) => v.semver.match(/^(\d+)\.(\d+)\.(\d+)/))
    .filter((m): m is RegExpMatchArray => !!m)
    .map((m) => [Number(m[1]), Number(m[2])] as const)
    .sort((a, b) => b[0] - a[0] || b[1] - a[1]);
  const highest = parsed[0];
  return highest ? `${highest[0]}.${highest[1] + 1}.0` : "0.1.0";
}
