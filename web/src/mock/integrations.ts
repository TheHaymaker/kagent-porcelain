/**
 * IntegrationService in mock mode (ADR 0017). Five integrations the signed-in
 * person sees differently (Finance Systems' GitLab project and Jira board,
 * which she manages as a maintainer; Data Platform's GitLab project, which she
 * only sees as a member; Payments' alerts and an unassigned Grafana contact
 * point, which only platform engineers see). URL parsing follows the ADR's
 * rules; creating with a token adds the webhook "automatically" unless the
 * token or the source refuses, and otherwise falls back to the manual setup.
 */
import { create } from "@bufbuild/protobuf";
import { timestampFromDate, type Timestamp } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { BotStatus } from "@/gen/workbench/v1/bots_pb";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import {
  IntegrationCheckState,
  IntegrationKind,
  IntegrationSchema,
  IntegrationService,
  IntegrationStatus,
  ParseIntegrationURLResponseSchema,
  WebhookMode,
  WebhookSetupSchema,
  type Integration,
  type IntegrationCredential,
  type ParseIntegrationURLResponse,
  type WebhookSetup,
} from "@/gen/workbench/v1/integrations_pb";
import { isAlertSource, KIND_LABEL, WORK_ITEM_SOURCE } from "@/integrations/logic";
import { crewState, isPlatform, roleIn } from "./crews";
import { ME, type World } from "./world";
import { uuid } from "./runtime";

/** How sources reach /hooks/ingest in mock mode (integrations.publicUrl). */
export const PUBLIC_URL = "https://workbench.example.com";

const ago = (minutes: number): Timestamp => timestampFromDate(new Date(Date.now() - minutes * 60_000));
const now = () => timestampFromDate(new Date());
const denied = (why: string) => new ConnectError(why, Code.PermissionDenied);
const invalid = (why: string) => new ConnectError(why, Code.InvalidArgument);
const notFound = () => new ConnectError("integration not found", Code.NotFound);

const JIRA_KEY = /^[A-Z][A-Z0-9_]{1,9}$/;
const GITLAB_RESERVED = new Set(["explore", "dashboard", "users", "admin", "help", "search", "-", "projects", "snippets"]);

export function credentialHelp(kind: IntegrationKind, baseUrl = ""): string {
  if (kind === IntegrationKind.GITLAB)
    return "A personal, project or group access token. With the api scope and the Maintainer role, Workbench checks the project and adds the webhook itself; the read_api scope (any role) is enough to check the project and import its open issues.";
  if (kind === IntegrationKind.JIRA)
    return baseUrl.endsWith(".atlassian.net")
      ? "The account's email address and an API token. Workbench uses them to check the project, add the webhook (Jira administrators only) and look for missed events every five minutes."
      : "A personal access token. Workbench uses it to check the project, add the webhook (Jira administrators only) and look for missed events every five minutes.";
  return "";
}

/** ParseIntegrationURL's rules: reads the address, calls nothing. */
export function parseIntegrationUrl(raw: string, chosen: IntegrationKind = IntegrationKind.UNSPECIFIED): ParseIntegrationURLResponse {
  type Init = Partial<Omit<ParseIntegrationURLResponse, "$typeName" | "$unknown">>;
  const out = (init: Init) =>
    create(ParseIntegrationURLResponseSchema, { ...init, credentialHelp: init.kind ? credentialHelp(init.kind, init.baseUrl) : "" });
  const text = raw.trim();
  if (!text) return out({ problem: "Paste the address of a Jira or GitLab project." });

  const ssh = /^[\w.-]+@([\w.-]+):([\w./-]+?)(?:\.git)?\/?$/.exec(text);
  if (ssh) return gitlab(`https://${ssh[1]}`, ssh[2]!, out);

  let url: URL;
  try {
    url = new URL(text);
  } catch {
    return out({ problem: "That isn't a web address. Paste the whole address, starting with https://." });
  }
  if (url.protocol !== "https:" && url.protocol !== "http:") return out({ problem: "Use an https address." });
  if (url.protocol === "http:") return out({ problem: "Use the https address: Workbench only calls sources over https." });

  const host = url.hostname.toLowerCase();
  const path = decodeURIComponent(url.pathname);
  const base = url.origin;
  const jiraKey = jiraKeyOf(url, path);
  const jiraLike = host.endsWith(".atlassian.net") || /^\/(browse|jira|projects|secure|issues)\b/.test(path) || url.searchParams.has("jql");
  const gitlabLike = host === "gitlab.com" || host.startsWith("gitlab.") || path.includes("/-/") || path.endsWith(".git");

  let kind = chosen;
  if (!kind) {
    if (host.endsWith(".atlassian.net")) kind = IntegrationKind.JIRA;
    else if (gitlabLike) kind = IntegrationKind.GITLAB;
    else if (jiraLike && jiraKey) kind = IntegrationKind.JIRA;
  }
  if (kind === IntegrationKind.JIRA) {
    if (!jiraKey)
      return out({ kind, baseUrl: base, problem: `Workbench found a Jira site at ${host} but no project in this address. Paste a link to an issue, a board or the project.` });
    return out({ kind, baseUrl: base, target: jiraKey, suggestedName: jiraKey });
  }
  if (kind === IntegrationKind.GITLAB) return gitlab(base, path, out);
  if (kind === IntegrationKind.CLOUD_MONITORING || kind === IntegrationKind.GRAFANA) return out({ kind });
  return out({ problem: `Workbench can't tell what ${host} is. Choose whether it's GitLab or Jira.` });
}

function jiraKeyOf(url: URL, path: string): string {
  const browse = /\/browse\/([A-Z][A-Z0-9_]+)-\d+/.exec(path);
  if (browse) return browse[1]!;
  const project = /\/projects\/([A-Z][A-Z0-9_]+)(?:\/|$)/.exec(path);
  if (project) return project[1]!;
  const key = url.searchParams.get("projectKey");
  if (key && JIRA_KEY.test(key)) return key;
  const jql = url.searchParams.get("jql");
  const m = jql ? /project\s*(?:=|in\s*\()\s*"?([A-Z][A-Z0-9_]+)"?/i.exec(jql) : null;
  return m ? m[1]!.toUpperCase() : "";
}

function gitlab(base: string, rawPath: string, out: (init: Partial<Omit<ParseIntegrationURLResponse, "$typeName" | "$unknown">>) => ParseIntegrationURLResponse): ParseIntegrationURLResponse {
  const path = rawPath
    .split("/-/")[0]!
    .replace(/\.git$/, "")
    .replace(/^\/+|\/+$/g, "");
  const parts = path.split("/").filter(Boolean);
  const host = base.replace(/^https?:\/\//, "");
  if (parts.length < 2 || GITLAB_RESERVED.has(parts[0]!))
    return out({ kind: IntegrationKind.GITLAB, baseUrl: base, problem: `That's an address on ${host}, but not a project. Paste the project's page or its clone URL.` });
  return out({ kind: IntegrationKind.GITLAB, baseUrl: base, target: parts.join("/"), suggestedName: parts.join("/") });
}

interface Stored {
  integration: Integration;
  generation: number;
  secret: string;
  credential?: IntegrationCredential;
  /** The issues an import brought in (ImportOpenIssues), by IID. */
  imported?: Set<number>;
}

/** The open issues every mock GitLab project has; the last is confidential. */
const OPEN_ISSUES: { iid: number; title: string; labels: string[]; confidential?: boolean }[] = [
  { iid: 3, title: "Reminder emails go out twice on retries", labels: ["bug"] },
  { iid: 5, title: "Add a dry-run mode for the reminder job", labels: ["feature"] },
  { iid: 8, title: "Upgrade the HTTP client", labels: ["chore"] },
  { iid: 9, title: "Document the reminder schedule", labels: ["chore"] },
  { iid: 12, title: "Rotate the payment provider key", labels: ["security"], confidential: true },
];

const states = new WeakMap<World, Map<string, Stored>>();

function state(world: World): Map<string, Stored> {
  let s = states.get(world);
  if (!s) {
    s = new Map();
    states.set(world, s);
    seed(world, s);
  }
  return s;
}

/** An integration the caller may see, for the readiness checks; undefined when hidden or missing. */
export function visibleIntegration(world: World, id: string): Integration | undefined {
  const s = state(world).get(id);
  return s && canSee(world, s.integration) ? s.integration : undefined;
}

const SOURCE_SLUG: Record<IntegrationKind, string> = {
  [IntegrationKind.UNSPECIFIED]: "unknown",
  [IntegrationKind.GITLAB]: "gitlab",
  [IntegrationKind.JIRA]: "jira",
  [IntegrationKind.CLOUD_MONITORING]: "cloud-monitoring",
  [IntegrationKind.GRAFANA]: "grafana",
};

function newSecret(): string {
  return (uuid() + uuid()).replace(/-/g, "").slice(0, 64);
}

function hint(c: IntegrationCredential): string {
  const last4 = c.token.slice(-4);
  return c.username ? `${c.username}, token ending ${last4}` : `Token ending ${last4}`;
}

function webhookUrl(s: Stored): string {
  const i = s.integration;
  return `${PUBLIC_URL}/hooks/ingest/${SOURCE_SLUG[i.kind]}/${i.id}.${s.generation}`;
}

function setup(s: Stored): WebhookSetup {
  const i = s.integration;
  const url = webhookUrl(s);
  const auto = i.webhookMode === WebhookMode.AUTOMATIC;
  switch (i.kind) {
    case IntegrationKind.GITLAB:
      return create(WebhookSetupSchema, {
        url,
        secret: s.secret,
        sourceSettingsUrl: `${i.baseUrl}/${i.target}/-/hooks`,
        addedAutomatically: auto,
        steps: [
          `In GitLab, open ${i.target} and go to Settings > Webhooks.`,
          "Select Add new webhook.",
          "Paste the URL, and paste the secret into Secret token.",
          "Under Trigger, select Pipeline events, Merge request events and Issues events.",
          "Keep Enable SSL verification on, then select Add webhook.",
        ],
      });
    case IntegrationKind.JIRA:
      return create(WebhookSetupSchema, {
        url,
        secret: s.secret,
        sourceSettingsUrl: `${i.baseUrl}/plugins/servlet/webhooks`,
        addedAutomatically: auto,
        steps: [
          "In Jira, go to Settings > System > WebHooks (Jira administrators only).",
          "Select Create a WebHook and give it a name, such as Workbench.",
          "Paste the URL, and paste the secret into Secret.",
          `Under Issue related events, enter the JQL: project = ${i.target}.`,
          "Select Issue created, updated and deleted, then Create.",
        ],
      });
    case IntegrationKind.CLOUD_MONITORING:
      return create(WebhookSetupSchema, {
        url: `${url}?auth_token=${s.secret}`,
        secret: s.secret,
        sourceSettingsUrl: "https://console.cloud.google.com/monitoring/alerting/notifications",
        steps: [
          "In the Google Cloud console, go to Monitoring > Alerting > Edit notification channels.",
          "Next to Webhooks, select Add new.",
          "Paste the URL (it includes the token) and give it a display name, such as Workbench.",
          "Select Save, then add the channel to the alert policies whose incidents should reach the crew.",
        ],
      });
    default:
      return create(WebhookSetupSchema, {
        url,
        secret: s.secret,
        steps: [
          "In Grafana, go to Alerting > Contact points and select Add contact point.",
          "Choose the Webhook integration and paste the URL.",
          "Under Optional Webhook settings, paste the secret into HMAC signature secret.",
          "Save the contact point, then use it in a notification policy.",
        ],
      });
  }
}

function seed(world: World, s: Map<string, Stored>): void {
  const day = 60 * 24;
  const add = (init: Partial<Omit<Integration, "$typeName">> & { id: string }, credential?: IntegrationCredential) => {
    const integration = create(IntegrationSchema, { createdBy: ME, createdAt: ago(day * 12), updatedAt: ago(day * 2), handoffComments: true, ...init });
    const stored: Stored = { integration, generation: 1, secret: newSecret(), credential };
    integration.hasCredential = !!credential;
    integration.credentialHint = credential ? hint(credential) : "";
    integration.webhookUrl = webhookUrl(stored);
    s.set(integration.id, stored);
  };
  const cred = (token: string, username = ""): IntegrationCredential => ({ $typeName: "workbench.v1.IntegrationCredential", username, token });
  add(
    {
      id: "int_fin_gitlab",
      kind: IntegrationKind.GITLAB,
      name: "finance/invoice-reminders",
      url: "https://gitlab.com/acme/finance/invoice-reminders",
      baseUrl: "https://gitlab.com",
      target: "acme/finance/invoice-reminders",
      crewId: "crew_finance",
      defaultBot: "dependency-maintainer",
      webhookMode: WebhookMode.AUTOMATIC,
      status: IntegrationStatus.CONNECTED,
      lastDeliveryAt: ago(14),
    },
    cred("glpat-x8Tq2mVn7c3d"),
  );
  add(
    {
      id: "int_fin_jira",
      kind: IntegrationKind.JIRA,
      name: "FIN board",
      url: "https://acme.atlassian.net/jira/software/projects/FIN/boards/12",
      baseUrl: "https://acme.atlassian.net",
      target: "FIN",
      crewId: "crew_finance",
      defaultBot: "ticket-triager",
      webhookMode: WebhookMode.MANUAL,
      status: IntegrationStatus.NEEDS_ATTENTION,
      statusDetail: "The stored token stopped working: Jira answered 401 when Workbench looked for missed events. Replace the credential.",
      lastDeliveryAt: ago(day * 2 + 180),
      createdBy: world.me,
    },
    cred("ATATT3xFfGF0k9Qe", "ops-bot@acme.com"),
  );
  add({
    id: "int_data_gitlab",
    kind: IntegrationKind.GITLAB,
    name: "data/pipelines",
    url: "https://gitlab.acme.dev/data/pipelines",
    baseUrl: "https://gitlab.acme.dev",
    target: "data/pipelines",
    crewId: "crew_data",
    webhookMode: WebhookMode.MANUAL,
    status: IntegrationStatus.WAITING,
    createdAt: ago(80),
    updatedAt: ago(80),
  });
  add({
    id: "int_pay_alerts",
    kind: IntegrationKind.CLOUD_MONITORING,
    name: "Payments alerts",
    crewId: "crew_payments",
    defaultBot: "oncall-investigator",
    webhookMode: WebhookMode.MANUAL,
    status: IntegrationStatus.CONNECTED,
    lastDeliveryAt: ago(95),
    createdAt: ago(day * 30),
  });
  add({
    id: "int_grafana",
    kind: IntegrationKind.GRAFANA,
    name: "Shared Grafana",
    webhookMode: WebhookMode.MANUAL,
    status: IntegrationStatus.DISABLED,
    lastDeliveryAt: ago(day * 9),
    createdAt: ago(day * 45),
  });
}

function canSee(world: World, i: Integration): boolean {
  if (isPlatform(world) || world.ops.isAuditor()) return true;
  return !!i.crewId && roleIn(world, i.crewId) !== CrewRole.UNSPECIFIED;
}

function canManage(world: World, crewId: string): boolean {
  return isPlatform(world) || (!!crewId && roleIn(world, crewId) === CrewRole.MAINTAINER);
}

/** The integration as the caller sees it. */
function view(world: World, s: Stored): Integration {
  return create(IntegrationSchema, { ...s.integration, canManage: canManage(world, s.integration.crewId) });
}

/** Tries to add the webhook at the source with the credential, as the server would. */
function tryAddWebhook(s: Stored): { ok: boolean; detail: string } {
  const i = s.integration;
  const c = s.credential;
  if (!c?.token) return { ok: false, detail: "" };
  if (/readonly|read_only/i.test(c.token))
    return { ok: false, detail: `${i.kind === IntegrationKind.JIRA ? "Jira" : "GitLab"} refused to add the webhook: the token can't change ${i.target}. Add it yourself from the setup below, or replace the token with one that has the api scope and the Maintainer role.` };
  if (i.kind === IntegrationKind.JIRA && i.baseUrl.endsWith(".atlassian.net") && !c.username)
    return { ok: false, detail: "Jira Cloud needs the account's email address with the API token. Add the webhook from the setup below, or replace the credential." };
  if (i.kind === IntegrationKind.JIRA && !/admin/i.test(c.username + c.token))
    return { ok: false, detail: "Jira refused to add the webhook: only Jira administrators can. Ask one to add it from the setup below." };
  return { ok: true, detail: "" };
}

export function serveIntegrations(router: ConnectRouter, world: World): void {
  const find = (id: string): Stored => {
    const s = state(world).get(id);
    if (!s || !canSee(world, s.integration)) throw notFound();
    return s;
  };
  const manage = (id: string): Stored => {
    const s = find(id);
    if (!canManage(world, s.integration.crewId)) throw denied("Only the crew's maintainers or a platform engineer can change this integration.");
    return s;
  };
  const touch = (s: Stored, type: string, summary: string) => {
    s.integration.updatedAt = now();
    world.recordAudit(type, summary, {});
  };
  // A newly chosen default bot must be active, as the server checks.
  const checkDefaultBot = (crewId: string, name: string) => {
    if (!name) return;
    const b = world.ops.bots.find((x) => x.name === name && x.crewId === crewId && x.status !== BotStatus.RETIRED);
    if (!b) throw invalid(`${name} isn't one of the crew's bots.`);
    if (b.status !== BotStatus.ACTIVE) throw invalid(`the bot ${name} is ${BotStatus[b.status].toLowerCase()}: activate it first`);
  };
  world.ops.integrationSource = (id) => state(world).get(id)?.integration;
  world.ops.integrationsOf = (crewId) => [...state(world).values()].map((s) => s.integration).filter((i) => !!crewId && i.crewId === crewId);

  router.service(IntegrationService, {
    async parseIntegrationURL(req) {
      return parseIntegrationUrl(req.url, req.kind);
    },
    async listIntegrations(req) {
      const integrations = [...state(world).values()]
        .filter((s) => canSee(world, s.integration))
        .filter((s) => (!req.crewId || s.integration.crewId === req.crewId) && (!req.kind || s.integration.kind === req.kind))
        .sort((a, b) => a.integration.name.localeCompare(b.integration.name))
        .map((s) => view(world, s));
      return { integrations };
    },
    async getIntegration(req) {
      return { integration: view(world, find(req.id)) };
    },
    async createIntegration(req) {
      if (!req.kind) throw invalid("Choose what to connect.");
      if (!canManage(world, req.crewId))
        throw denied(req.crewId ? "Only the crew's maintainers or a platform engineer can add integrations for it." : "Choose a crew you maintain.");
      if (req.crewId && !crewState(world).crews.has(req.crewId)) throw invalid("That crew doesn't exist.");
      checkDefaultBot(req.crewId, req.defaultBot);
      let baseUrl = "";
      let target = "";
      if (req.kind === IntegrationKind.GITLAB || req.kind === IntegrationKind.JIRA) {
        const parsed = parseIntegrationUrl(req.url, req.kind);
        if (parsed.problem) throw invalid(parsed.problem);
        baseUrl = parsed.baseUrl;
        target = parsed.target;
      }
      const id = `int_${uuid().slice(0, 8)}`;
      const credential = req.credential?.token && (req.kind === IntegrationKind.GITLAB || req.kind === IntegrationKind.JIRA) ? req.credential : undefined;
      const integration = create(IntegrationSchema, {
        id,
        kind: req.kind,
        name: req.name.trim() || target || (req.kind === IntegrationKind.CLOUD_MONITORING ? "Cloud Monitoring alerts" : "Grafana alerts"),
        url: req.url.trim(),
        baseUrl,
        target,
        crewId: req.crewId,
        defaultBot: req.defaultBot,
        hasCredential: !!credential,
        credentialHint: credential ? hint(credential) : "",
        webhookMode: WebhookMode.MANUAL,
        status: IntegrationStatus.WAITING,
        handoffComments: true,
        createdBy: world.me,
        createdAt: now(),
        updatedAt: now(),
      });
      const stored: Stored = { integration, generation: 1, secret: newSecret(), credential };
      integration.webhookUrl = webhookUrl(stored);
      if (req.addWebhook && credential) {
        const added = tryAddWebhook(stored);
        if (added.ok) integration.webhookMode = WebhookMode.AUTOMATIC;
        else {
          integration.status = IntegrationStatus.NEEDS_ATTENTION;
          integration.statusDetail = added.detail;
        }
      }
      state(world).set(id, stored);
      world.recordAudit("integration.created", `Added ${integration.name}`, {});
      return { integration: view(world, stored), setup: setup(stored) };
    },
    async updateIntegration(req) {
      const s = manage(req.id);
      const i = s.integration;
      const mask = req.updateMask;
      if (mask.includes("crew_id") && req.crewId !== i.crewId) {
        if (!canManage(world, req.crewId)) throw denied("You can only move it to a crew you maintain.");
        i.crewId = req.crewId;
        if (!mask.includes("default_bot")) i.defaultBot = "";
      }
      if (mask.includes("default_bot")) {
        if (req.defaultBot !== i.defaultBot || mask.includes("crew_id")) checkDefaultBot(i.crewId, req.defaultBot);
        i.defaultBot = req.defaultBot;
      }
      if (mask.includes("name")) {
        if (!req.name.trim()) throw invalid("Give it a name.");
        i.name = req.name.trim();
      }
      if (mask.includes("enabled")) {
        if (!req.enabled) i.status = IntegrationStatus.DISABLED;
        else if (i.status === IntegrationStatus.DISABLED) i.status = i.lastDeliveryAt ? IntegrationStatus.CONNECTED : IntegrationStatus.WAITING;
      }
      if (mask.includes("handoff_comments")) i.handoffComments = req.handoffComments;
      if (mask.includes("label_filter")) {
        if (isAlertSource(i.kind)) throw invalid("Only GitLab and Jira issues can be filtered by label.");
        const labels: string[] = [];
        for (const l of req.labelFilter.map((x) => x.trim())) {
          if (l && !labels.some((o) => o.toLowerCase() === l.toLowerCase())) labels.push(l);
        }
        if (labels.length > 20) throw invalid("Filter on at most 20 labels.");
        i.labelFilter = labels;
      }
      if (mask.includes("credential")) {
        if (isAlertSource(i.kind)) throw invalid("Workbench holds no credential for alert sources.");
        s.credential = req.credential?.token ? req.credential : undefined;
        i.hasCredential = !!s.credential;
        i.credentialHint = s.credential ? hint(s.credential) : "";
        if (s.credential && i.status === IntegrationStatus.NEEDS_ATTENTION) {
          i.status = i.lastDeliveryAt ? IntegrationStatus.CONNECTED : IntegrationStatus.WAITING;
          i.statusDetail = "";
        }
      }
      touch(s, "integration.updated", `Changed ${i.name}: ${mask.join(", ").replace(/_/g, " ")}`);
      return { integration: view(world, s) };
    },
    async rotateWebhookSecret(req) {
      const s = manage(req.id);
      s.generation += 1;
      s.secret = newSecret();
      s.integration.webhookUrl = webhookUrl(s);
      touch(s, "integration.rotated", `Rotated the webhook secret of ${s.integration.name}`);
      return { integration: view(world, s), setup: setup(s) };
    },
    async getWebhookSetup(req) {
      const s = manage(req.id);
      world.recordAudit("integration.secret_shown", `Showed the webhook setup of ${s.integration.name}`, {});
      return { setup: setup(s) };
    },
    async testIntegration(req) {
      const s = manage(req.id);
      const i = s.integration;
      const done = (checks: [IntegrationCheckState, string][]) => {
        const states = checks.map(([state]) => state);
        const outcome = states.includes(IntegrationCheckState.FAILED)
          ? IntegrationCheckState.FAILED
          : states.includes(IntegrationCheckState.PASSED)
            ? IntegrationCheckState.PASSED
            : IntegrationCheckState.SKIPPED;
        world.recordAudit("integration.tested", `Tested ${i.name}: ${IntegrationCheckState[outcome].toLowerCase()}`, {});
        return {
          ok: outcome !== IntegrationCheckState.FAILED,
          outcome,
          results: checks.map(([, message]) => message),
          checks: checks.map(([state, message]) => ({ state, message })),
          integration: view(world, s),
        };
      };
      if (isAlertSource(i.kind))
        return done([
          [
            IntegrationCheckState.SKIPPED,
            `Credential checks skipped: Workbench holds no credential for ${KIND_LABEL[i.kind]}. Send a test from ${KIND_LABEL[i.kind]} itself, or send a sample event.`,
          ],
        ]);
      if (!s.credential)
        return done([
          [
            IntegrationCheckState.SKIPPED,
            "Token checks skipped (no token: manual setup). The status turns Connected when the first delivery arrives; send a sample event to try the rest of the path.",
          ],
        ]);
      if (i.status === IntegrationStatus.NEEDS_ATTENTION && i.kind === IntegrationKind.JIRA && i.id === "int_fin_jira")
        return done([[IntegrationCheckState.FAILED, `Jira refused the token for ${s.credential.username}: 401 Unauthorized.`]]);
      const checks: [IntegrationCheckState, string][] =
        i.kind === IntegrationKind.GITLAB
          ? [[IntegrationCheckState.PASSED, `Project ${i.target} is visible`]]
          : [
              [IntegrationCheckState.PASSED, `Signed in to Jira as ${s.credential.username || "the token's account"}`],
              [IntegrationCheckState.PASSED, `Project ${i.target} is visible`],
            ];
      if (i.kind === IntegrationKind.GITLAB && i.webhookMode === WebhookMode.AUTOMATIC) {
        checks.push([IntegrationCheckState.PASSED, "GitLab sent a test pipeline event"]);
        i.lastDeliveryAt = now();
        if (i.status === IntegrationStatus.WAITING) i.status = IntegrationStatus.CONNECTED;
      } else if (i.kind === IntegrationKind.GITLAB) {
        checks.push([IntegrationCheckState.SKIPPED, "Test delivery skipped: the webhook was added by hand. Use Test in GitLab's webhook settings, or send a sample event."]);
      }
      return done(checks);
    },
    async sendSampleWorkItem(req) {
      const s = manage(req.id);
      const i = s.integration;
      if (i.status === IntegrationStatus.DISABLED) throw invalid("the integration is turned off, so its deliveries are refused: turn it on first");
      const n = uuid().slice(0, 8);
      const alert = isAlertSource(i.kind);
      const source = WORK_ITEM_SOURCE[i.kind];
      const title =
        i.kind === IntegrationKind.GITLAB
          ? `[Sample] Test issue in ${i.target} from Workbench`
          : i.kind === IntegrationKind.JIRA
            ? `[Sample] ${i.target}: Test ticket from Workbench`
            : `[Sample] ${KIND_LABEL[i.kind]} test alert from Workbench`;
      const externalId = i.kind === IntegrationKind.GITLAB ? `${i.target}#sample-${n}` : i.kind === IntegrationKind.JIRA ? `${i.target}-SAMPLE-${n}` : `sample-${n}`;
      const dedupeKey = `sample:${i.id}:${n}`;
      world.ops.addSampleItem({
        source,
        kind: alert ? "alert" : "issue",
        state: alert ? "firing" : i.kind === IntegrationKind.JIRA ? "issue_created" : "open",
        externalId,
        dedupeKey,
        title,
        project: i.target,
        crewId: i.crewId,
        bot: i.defaultBot,
        integrationId: i.id,
        body: `This is a sample work item, not real work. ${world.me.displayName} sent it from Workbench to try integration "${i.name}".`,
      });
      world.recordAudit("integration.sample_sent", `Sent a sample work item through ${i.name}`, {});
      return { title, dedupeKey, externalId, integration: view(world, s) };
    },
    async importOpenIssues(req) {
      const s = manage(req.id);
      const i = s.integration;
      if (i.kind !== IntegrationKind.GITLAB) throw invalid("importing open issues is for GitLab integrations");
      if (i.status === IntegrationStatus.DISABLED) throw invalid("the integration is turned off, so its work is refused: turn it on first");
      if (!s.credential)
        throw invalid(
          `GitLab does not show project ${i.target} without a token (it is private or internal): add a token with the read_api scope (a personal, project or group access token) under Access, then import again`,
        );
      const imported = (s.imported ??= new Set());
      let queued = 0;
      let alreadyPresent = 0;
      let skipped = 0;
      for (const issue of OPEN_ISSUES) {
        if (issue.confidential) skipped++;
        else if (imported.has(issue.iid)) alreadyPresent++;
        else {
          imported.add(issue.iid);
          queued++;
          world.ops.addImportedItem({
            source: "gitlab",
            kind: "issue",
            state: "open",
            externalId: `${i.target}#${issue.iid}`,
            dedupeKey: `gitlab:issue:4711:${issue.iid}:open`,
            title: `#${issue.iid}: ${issue.title}`,
            project: i.target,
            crewId: i.crewId,
            bot: i.defaultBot,
            integrationId: i.id,
            body: "",
            labels: issue.labels,
            reporter: "dana",
          });
        }
      }
      world.recordAudit(
        "integration.imported",
        `Open issues of integration ${i.name} imported: ${OPEN_ISSUES.length} found, ${queued} new, ${alreadyPresent} already there, ${skipped} skipped`,
        {},
      );
      const route = world.ops.integrationRoute(i.id, i.crewId, i.defaultBot);
      const these = queued === 1 ? "This issue" : `These ${queued} issues`;
      const warning =
        queued === 0 || route.bot
          ? ""
          : route.code === "integration.no_crew"
            ? `${these} will wait on Work items, unless a routing rule claims them: the integration has no crew, so no bot takes its work.`
            : route.code === "integration.no_default_bot"
              ? `${these} will wait on Work items until you choose a default bot or start them by hand.`
              : `${these} will wait on Work items: the default bot ${i.defaultBot} is not active. Activate it, then start the waiting items, or start them by hand.`;
      return { found: OPEN_ISSUES.length, queued, alreadyPresent, skipped, remaining: 0, capped: false, anonymous: false, integration: view(world, s), warning };
    },
    async deleteIntegration(req) {
      const s = manage(req.id);
      state(world).delete(req.id);
      world.recordAudit("integration.deleted", `Deleted ${s.integration.name}`, {});
      return {};
    },
  });
}

