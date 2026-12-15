/**
 * Mock ReadinessService: the server's checks over the fixture world, minus
 * the ones that read kagent (Agents, Harnesses, tool servers), which the
 * mock has no cluster for.
 */
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { BotStatus, type Bot } from "@/gen/workbench/v1/bots_pb";
import { CrewProvisionState, CrewRole } from "@/gen/workbench/v1/crews_pb";
import { IntegrationKind, IntegrationStatus } from "@/gen/workbench/v1/integrations_pb";
import { ReadinessCheckSchema, ReadinessKind, ReadinessService, ReadinessStatus, type ReadinessCheck } from "@/gen/workbench/v1/readiness_pb";
import { crewState, isPlatform, roleIn } from "./crews";
import { visibleIntegration } from "./integrations";
import type { World } from "./world";

const { READY, NEEDS_YOU, OPTIONAL } = ReadinessStatus;
const links: Record<ReadinessKind, string> = {
  [ReadinessKind.UNSPECIFIED]: "",
  [ReadinessKind.INTEGRATION]: "/integrations/",
  [ReadinessKind.CREW]: "/crews/",
  [ReadinessKind.BOT]: "/bots/",
  [ReadinessKind.ROUTING_RULES]: "/integrations",
};

function list(kind: ReadinessKind, id: string, name: string) {
  const checks: ReadinessCheck[] = [];
  const here = (label: string) => ({ label, link: links[kind] + id });
  const add = (code: string, status: ReadinessStatus, message: string, fix?: { label: string; link: string }) =>
    checks.push(create(ReadinessCheckSchema, { code, status, message, fix, subjectKind: kind, subjectId: id, subjectName: name }));
  return { checks, here, add };
}

const dollars = (cents: bigint) => `$${(Number(cents) / 100).toFixed(2)}`;

function crewChecks(world: World, crewId: string): ReadinessCheck[] {
  const c = crewState(world).crews.get(crewId);
  if (!c) return [];
  const { checks, here, add } = list(ReadinessKind.CREW, c.id, c.name);
  if (c.provisionState === CrewProvisionState.READY) add("crew.not_provisioned", READY, `Its namespace ${c.namespace} is ready.`);
  else if (c.provisionState === CrewProvisionState.FAILED)
    add("crew.not_provisioned", NEEDS_YOU, `Setting up its namespace failed: ${c.provisionError || "no reason given"}.`, here("Ask a platform engineer to retry"));
  else add("crew.not_provisioned", NEEDS_YOU, "Its namespace is not set up yet, so its bots cannot run.", here("Ask a platform engineer to set it up"));
  if (c.litellmKeyRef) add("crew.no_gateway_key", READY, "Its bots call models through the gateway with the crew's key.");
  else add("crew.no_gateway_key", NEEDS_YOU, "No model gateway key: its bots' model calls are not metered or capped by its budget.", here("Ask a platform engineer to provision it"));
  if (c.monthlyBudgetCents <= 0n) add("crew.budget_spent", READY, `No monthly cap; ${dollars(c.spentCentsMtd)} spent this month.`);
  else if (c.spentCentsMtd >= c.monthlyBudgetCents)
    add(
      "crew.budget_spent",
      NEEDS_YOU,
      `Spent ${dollars(c.spentCentsMtd)} of ${dollars(c.monthlyBudgetCents)} this month: the gateway refuses its bots' model calls until the budget is raised or the month ends.`,
      here("Raise the budget"),
    );
  else add("crew.budget_spent", READY, `Spent ${dollars(c.spentCentsMtd)} of ${dollars(c.monthlyBudgetCents)} this month.`);
  const grants = crewState(world).grants.get(c.id) ?? [];
  if (grants.length === 0) add("crew.no_tool_grants", NEEDS_YOU, "No tools are granted to the crew, so its bots may use none.", here("Grant tools"));
  else add("crew.no_tool_grants", READY, `Tools granted on ${[...new Set(grants.map((g) => g.server))].join(", ")}.`);
  return checks;
}

function botChecks(world: World, b: Bot): ReadinessCheck[] {
  const { checks, here, add } = list(ReadinessKind.BOT, b.id, b.name);
  if (b.status === BotStatus.DRAFT) add("bot.draft", NEEDS_YOU, "A draft: it starts nothing until it is activated.", here("Activate"));
  else if (b.status === BotStatus.PAUSED) add("bot.paused", NEEDS_YOU, "Paused: it starts no new work.", here("Resume"));
  else if (b.status === BotStatus.RETIRED) {
    add("bot.retired", NEEDS_YOU, "Retired: it takes no more work. Make a new bot instead.", { label: "New bot", link: "/bots" });
    return checks;
  } else add("bot.draft", READY, "Active.");
  if (!b.spec?.agent.includes("/")) add("bot.agent_missing", NEEDS_YOU, "This bot isn't linked to an agent. Pick one, or ask a platform engineer.", here("Choose its agent"));
  const grants = (b.spec?.toolGrants ?? []).filter((g) => g.tools.length > 0);
  if (grants.length === 0) {
    add("bot.no_tools", NEEDS_YOU, "No tools: it cannot reply, read code or change anything.", here("Add tools"));
    return checks;
  }
  add("bot.no_tools", READY, `Tools on ${grants.map((g) => g.server).join(", ")}.`);
  const crewGrants = crewState(world).grants.get(b.crewId) ?? [];
  const refused = grants.flatMap((g) => g.tools.filter((t) => !crewGrants.some((c) => c.server === g.server && (c.tool === "*" || c.tool === t))).map((t) => `${g.server}/${t}`));
  if (refused.length > 0)
    add("bot.tools_not_granted", NEEDS_YOU, `Its crew may not use ${refused.join(", ")}: calls to them are refused.`, { label: "Grant them to the crew", link: `/crews/${b.crewId}` });
  else add("bot.tools_not_granted", READY, "Its crew may use every tool it has.");
  return checks;
}

function integrationChecks(world: World, id: string): ReadinessCheck[] {
  const i = visibleIntegration(world, id);
  if (!i) throw new ConnectError("integration not found", Code.NotFound);
  const { checks, here, add } = list(ReadinessKind.INTEGRATION, i.id, i.name);
  if (i.status === IntegrationStatus.DISABLED) add("integration.off", NEEDS_YOU, "Turned off: Workbench refuses its deliveries.", here("Turn it on"));
  else add("integration.off", READY, "Turned on: it accepts deliveries.");
  if (i.status === IntegrationStatus.CONNECTED) add("integration.waiting", READY, "Connected: deliveries arrive.");
  else if (i.status === IntegrationStatus.NEEDS_ATTENTION) add("integration.waiting", NEEDS_YOU, i.statusDetail || "The connection needs attention.", here("Check the setup"));
  else if (i.status === IntegrationStatus.WAITING) add("integration.waiting", OPTIONAL, "Nothing has arrived yet. Send a sample, or check the webhook setup.", here("See the setup"));
  if (i.kind === IntegrationKind.GITLAB || i.kind === IntegrationKind.JIRA) {
    if (i.hasCredential) add("integration.no_token", READY, `A token is stored${i.credentialHint ? ` (${i.credentialHint})` : ""}.`);
    else
      add(
        "integration.no_token",
        OPTIONAL,
        "No token stored: webhooks still arrive, but Workbench cannot add the webhook, test the connection or import. Bots reply on its items with this server's own write-back token.",
        here("Add a token"),
      );
  }
  add("integration.label_filter", OPTIONAL, "Every issue reaches the crew. Maintainers can limit this to issues with certain labels.", here("Edit the integration"));
  let bot: Bot | undefined;
  if (!i.crewId) add("integration.no_crew", NEEDS_YOU, "No crew: only routing rules decide where its work goes.", here("Choose a crew"));
  else {
    add("integration.no_crew", READY, "Its work belongs to a crew.");
    if (!i.defaultBot) add("integration.no_default_bot", NEEDS_YOU, "No default bot: work no routing rule claims waits for a person.", here("Choose a default bot"));
    else {
      add("integration.no_default_bot", READY, `Default bot: ${i.defaultBot}.`);
      bot = world.ops.bots.find((b) => b.crewId === i.crewId && b.name === i.defaultBot && b.status !== BotStatus.RETIRED);
      if (!bot) add("integration.default_bot_inactive", NEEDS_YOU, `The default bot ${i.defaultBot} no longer exists in the crew.`, here("Pick another default bot"));
      else if (bot.status !== BotStatus.ACTIVE)
        add("integration.default_bot_inactive", NEEDS_YOU, `The default bot ${bot.name} is ${bot.status === BotStatus.DRAFT ? "a draft" : "paused"}, so it cannot start work.`, {
          label: bot.status === BotStatus.PAUSED ? "Resume the bot" : "Activate the bot",
          link: `/bots/${bot.id}`,
        });
      else add("integration.default_bot_inactive", READY, `The default bot ${bot.name} is active.`);
    }
  }
  return [
    ...checks,
    ...(i.crewId ? crewChecks(world, i.crewId) : []),
    ...(bot ? botChecks(world, bot).filter((c) => c.code !== "bot.draft" && c.code !== "bot.paused") : []),
  ];
}

const seesCrew = (world: World, crewId: string) => isPlatform(world) || roleIn(world, crewId) !== CrewRole.UNSPECIFIED;

export function serveReadiness(router: ConnectRouter, world: World): void {
  router.service(ReadinessService, {
    async getReadiness(req) {
      let checks: ReadinessCheck[];
      switch (req.kind) {
        case ReadinessKind.INTEGRATION:
          checks = integrationChecks(world, req.id);
          break;
        case ReadinessKind.CREW:
          if (!crewState(world).crews.has(req.id) || !seesCrew(world, req.id)) throw new ConnectError("crew not found", Code.NotFound);
          checks = crewChecks(world, req.id);
          break;
        case ReadinessKind.BOT: {
          const b = world.ops.bots.find((x) => x.id === req.id);
          if (!b) throw new ConnectError("bot not found", Code.NotFound);
          checks = [...botChecks(world, b), ...(b.crewId && b.status !== BotStatus.RETIRED && seesCrew(world, b.crewId) ? crewChecks(world, b.crewId) : [])];
          break;
        }
        case ReadinessKind.ROUTING_RULES:
          // The mock world has no routing rules file.
          checks = [];
          break;
        default:
          throw new ConnectError("kind must be integration, crew, bot or routing rules", Code.InvalidArgument);
      }
      return { checks, ready: !checks.some((c) => c.status === NEEDS_YOU) };
    },
  });
}
