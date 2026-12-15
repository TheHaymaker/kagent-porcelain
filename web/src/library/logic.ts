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
  LibraryToolCheckOutcome,
  LibraryVersionStatus,
  type LibraryConnectorSecret,
  type LibraryEntry,
  type LibraryToolCheck,
  type LibraryVersion,
} from "@/gen/workbench/v1/library_pb";
import type { Agent } from "@/gen/kagent/api/v1/agents_pb";
import type { Tone } from "@/lib/format";

/** The Library's sections, as a trail names them: Library › Connectors › connector (P2.25). */
export const KIND_SECTION: Record<LibraryEntryKind, string> = {
  [LibraryEntryKind.UNSPECIFIED]: "Everything",
  [LibraryEntryKind.AGENT]: "Agents",
  [LibraryEntryKind.SKILL]: "Skills",
  [LibraryEntryKind.MCP_SERVER]: "Connectors",
  [LibraryEntryKind.WORKFLOW]: "Workflows",
  [LibraryEntryKind.APP_VIEW]: "App views",
  [LibraryEntryKind.BOT]: "Bots",
};

export const KIND_LABEL: Record<LibraryEntryKind, string> = {
  [LibraryEntryKind.UNSPECIFIED]: "Any kind",
  [LibraryEntryKind.AGENT]: "Agent",
  [LibraryEntryKind.SKILL]: "Skill",
  [LibraryEntryKind.MCP_SERVER]: "Connector",
  [LibraryEntryKind.WORKFLOW]: "Workflow",
  [LibraryEntryKind.APP_VIEW]: "App view",
  [LibraryEntryKind.BOT]: "Bot",
};

/** What installing an entry of each kind produces, in plain words. */
export const INSTALLS_AS: Record<LibraryEntryKind, string> = {
  [LibraryEntryKind.UNSPECIFIED]: "",
  [LibraryEntryKind.AGENT]: "An agent in the crew's namespace",
  [LibraryEntryKind.SKILL]: "A skill added to one of the crew's agents",
  [LibraryEntryKind.MCP_SERVER]: "A connector, and which of its tools need approval. A platform engineer then adds its tools on the crew's page.",
  [LibraryEntryKind.WORKFLOW]: "A bot and its routing rules",
  [LibraryEntryKind.APP_VIEW]: "A tab in the web app",
  [LibraryEntryKind.BOT]: "A bot a crew uses or copies in, from the bot's page",
};

/** What a version of each kind holds, in one line, for the version editor (T5-22). */
export const VERSION_HOLDS: Record<LibraryEntryKind, string> = {
  [LibraryEntryKind.UNSPECIFIED]: "",
  [LibraryEntryKind.AGENT]: "An agent version holds its instructions, the model it uses and the connectors it may call.",
  [LibraryEntryKind.SKILL]: "A skill version holds a SKILL.md file: when to use the skill, then what to do.",
  [LibraryEntryKind.MCP_SERVER]: "A connector version holds its address and the tools it offers, and which of them need approval.",
  [LibraryEntryKind.WORKFLOW]: "A workflow version holds what starts it, the steps its bot takes and where the result goes.",
  [LibraryEntryKind.APP_VIEW]: "An app view version holds the tab's title, the data it reads and how it's laid out.",
  [LibraryEntryKind.BOT]: "A bot version is published from the bot's own page.",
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
    install: entry.kind !== LibraryEntryKind.BOT && version.status === LibraryVersionStatus.PUBLISHED && (v.platform || v.crewIds.length > 0) && memberOfTarget,
    // A library bot is used or copied into a crew, not installed (P1.26).
    use: entry.kind === LibraryEntryKind.BOT && version.status === LibraryVersionStatus.PUBLISHED && (v.platform || v.crewIds.length > 0) && memberOfTarget,
  };
}

export function mayAddVersion(entry: LibraryEntry, v: LibraryViewer): boolean {
  // A library bot's versions are published from the bot's own page.
  if (entry.kind === LibraryEntryKind.BOT) return false;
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

/**
 * The agent templates behind a crew's agents, sorted, for "Which agent gets
 * this skill" (T5-21). A skill install patches the AgentTemplate
 * (server/internal/library/render.go), so agents that share a template are
 * one choice. An Agent names its template at spec.template.ref.name.
 */
export function agentTemplates(agents: Agent[]): string[] {
  const names = new Set<string>();
  for (const a of agents) {
    const spec = a.resource?.value?.spec;
    const template = spec && typeof spec === "object" && !Array.isArray(spec) ? spec.template : undefined;
    const ref = template && typeof template === "object" && !Array.isArray(template) ? template.ref : undefined;
    const name = ref && typeof ref === "object" && !Array.isArray(ref) ? ref.name : undefined;
    if (typeof name === "string" && name) names.add(name);
  }
  return [...names].sort();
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

/* Connector listings (P4.7). A connector is an MCP server entry; its scope is who may use it. */

export const TOOL_CHECK_LABEL: Record<LibraryToolCheckOutcome, string> = {
  [LibraryToolCheckOutcome.UNSPECIFIED]: "Not tested",
  [LibraryToolCheckOutcome.PASSED]: "Passed",
  [LibraryToolCheckOutcome.FAILED]: "Failed",
  [LibraryToolCheckOutcome.SECRET_REJECTED]: "Secret refused",
};

export const TOOL_CHECK_TONE: Record<LibraryToolCheckOutcome, Tone> = {
  [LibraryToolCheckOutcome.UNSPECIFIED]: "neutral",
  [LibraryToolCheckOutcome.PASSED]: "success",
  [LibraryToolCheckOutcome.FAILED]: "danger",
  [LibraryToolCheckOutcome.SECRET_REJECTED]: "warning",
};

/**
 * Whether a call to a connector's tool needs a person's approval, and why.
 * The values are the server's policy kinds (server/internal/policy); every
 * kind but ordinary always asks.
 */
export const NEEDS_APPROVAL: { value: string; label: string }[] = [
  { value: "ordinary", label: "No" },
  { value: "production_deploy", label: "Yes, it deploys to production" },
  { value: "iam_change", label: "Yes, it changes who has access" },
  { value: "data_deletion", label: "Yes, it deletes data" },
  { value: "new_spend", label: "Yes, it spends money" },
];

export interface ConnectorToolForm {
  name: string;
  description: string;
  policyClass: string;
}

/** The fields a connector version's form edits; the rest of its manifest is kept as it was. */
export interface ConnectorForm {
  description: string;
  url: string;
  tools: ConnectorToolForm[];
}

/** Reads a connector manifest into the form's fields. */
export function connectorForm(manifest: JsonObject): ConnectorForm {
  const text = (v: unknown) => (typeof v === "string" ? v : "");
  const tools: ConnectorToolForm[] = [];
  if (Array.isArray(manifest.tools)) {
    for (const t of manifest.tools) {
      if (!t || typeof t !== "object" || Array.isArray(t)) continue;
      tools.push({ name: text(t.name), description: text(t.description), policyClass: text(t.policyClass) || "ordinary" });
    }
  }
  if (tools.length === 0) tools.push({ name: "", description: "", policyClass: "ordinary" });
  return { description: text(manifest.description), url: text(manifest.url), tools };
}

/** Writes the form's fields back over a connector manifest, keeping its other keys; tools with no name are left out. */
export function connectorManifest(base: JsonObject, form: ConnectorForm): JsonObject {
  const tools: JsonObject[] = form.tools
    .filter((t) => t.name.trim())
    .map((t) => {
      const tool: JsonObject = { name: t.name.trim(), policyClass: t.policyClass || "ordinary" };
      if (t.description.trim()) tool.description = t.description.trim();
      return tool;
    });
  return { ...base, description: form.description.trim(), url: form.url.trim(), tools };
}

/** Who may use a connector in each scope, in the words the listing uses. */
export function whoMayUse(scope: LibraryScope, crewName?: string): { label: string; detail: string } {
  switch (scope) {
    case LibraryScope.PERSONAL:
      return { label: "Only my chats", detail: "Just the person who made it, in their own conversations." };
    case LibraryScope.CREW:
      return {
        label: crewName ? `${crewName}'s bots and people` : "A crew's bots and people",
        detail: "Everyone in the crew and the bots the crew runs. The crew stores the secret once.",
      };
    case LibraryScope.ORGANISATION:
      return { label: "Everyone, after platform review", detail: "Any crew can install it once the platform team has reviewed it. Each crew stores its own secret." };
    default:
      return { label: "Not chosen", detail: "" };
  }
}

/** The version a connector's listing describes: the latest published one, else the newest that isn't retired. */
export function listedVersion(entry: LibraryEntry): LibraryVersion | undefined {
  const published = entry.latestPublished && entry.versions.find((v) => v.id === entry.latestPublished?.id);
  return published ?? entry.versions.find((v) => v.status !== LibraryVersionStatus.RETIRED) ?? entry.versions[0];
}

export interface ToolRow {
  name: string;
  description: string;
  /** The approval class a call needs, when it isn't an ordinary one. */
  policyClass: string;
  check?: LibraryToolCheck;
}

/** A version's tools from its manifest, each with its latest test call if there is one. */
export function toolRows(version: LibraryVersion): ToolRow[] {
  const tools = version.manifest?.tools;
  if (!Array.isArray(tools)) return [];
  const rows: ToolRow[] = [];
  for (const t of tools) {
    if (!t || typeof t !== "object" || Array.isArray(t)) continue;
    const name = typeof t.name === "string" ? t.name : "";
    if (!name) continue;
    const policy = typeof t.policyClass === "string" ? t.policyClass : "";
    rows.push({
      name,
      description: typeof t.description === "string" ? t.description : "",
      policyClass: policy === "ordinary" ? "" : policy,
      check: version.toolChecks.find((c) => c.tool === name),
    });
  }
  return rows;
}

/** "2 of 3 tools passed their last test", for the section's heading line. */
export function toolSummary(rows: ToolRow[]): string {
  if (rows.length === 0) return "This version lists no tools.";
  const tested = rows.filter((r) => r.check).length;
  if (tested === 0) return `None of the ${rows.length === 1 ? "tool has" : `${rows.length} tools have`} been tested yet.`;
  const passed = rows.filter((r) => r.check?.outcome === LibraryToolCheckOutcome.PASSED).length;
  const untested = rows.length - tested;
  return `${passed} of ${rows.length} ${rows.length === 1 ? "tool" : "tools"} passed ${rows.length === 1 ? "its" : "their"} last test${untested ? `; ${untested} not tested yet` : ""}.`;
}

/** Where the listing sends someone to store, update or reconnect a connector's secret: the crew's secret store (P4.4). */
export function secretLink(secret: LibraryConnectorSecret, connectorName: string): string | undefined {
  if (!secret.crewId) return undefined;
  return `/crews/${encodeURIComponent(secret.crewId)}/secrets?name=${encodeURIComponent(secret.name)}&for=${encodeURIComponent(connectorName)}`;
}

/** The host of an origin, for "sent to crm.example.com". */
export function originHost(origin: string): string {
  try {
    return new URL(origin).host;
  } catch {
    return origin;
  }
}
