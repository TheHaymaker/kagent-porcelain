/**
 * "Set up a software factory" (P5.7): what each of the four steps needs,
 * worked out from what the crew already has.
 */
import type { Bot, BotTemplate } from "@/gen/workbench/v1/bots_pb";
import type { CrewTemplate } from "@/gen/workbench/v1/crews_pb";
import { IntegrationKind, type Integration } from "@/gen/workbench/v1/integrations_pb";
import { AUTONOMY_LEVELS, type Autonomy } from "@/bots/logic";

/** The preset the screen sets up (agents/crews/defaults.yaml). */
export const FACTORY_PRESET = "factory";

export type FactoryStep = "link" | "preset" | "ready" | "start";
export const FACTORY_STEPS: { id: FactoryStep; title: string }[] = [
  { id: "link", title: "Link a project" },
  { id: "preset", title: "Pick a preset" },
  { id: "ready", title: "Check readiness" },
  { id: "start", title: "Start" },
];

/** The crew's GitLab projects: linked ones first, then the ones that could be linked. */
export function factoryProjects(integrations: readonly Integration[], crewId: string): Integration[] {
  return integrations
    .filter((i) => i.kind === IntegrationKind.GITLAB && i.crewId === crewId)
    .sort((a, b) => Number(!!b.appId) - Number(!!a.appId) || a.name.localeCompare(b.name));
}

export interface PresetBot {
  name: string;
  displayName: string;
  goal: string;
  /** The bot's dial: the crew's own bot's when it exists, else the template's. */
  autonomy: Autonomy;
  /** The crew already has it. */
  exists: boolean;
  /** Only made for a crew with an alert source. */
  ifAlertSource: boolean;
  /** One line on where its work comes from. */
  takesWorkFrom: string;
}

const dial = (level: string | undefined): Autonomy => (AUTONOMY_LEVELS.includes(level as Autonomy) ? (level as Autonomy) : "suggest");

/** Where a preset bot's work comes from, in words: the project's issues for the default bot, hand-offs for the rest. */
export function takesWorkFrom(name: string, triggers: readonly string[], defaultBot: string, defaultBotName = defaultBot): string {
  if (name === defaultBot) return "Takes work from: the linked project's issues, as its default bot";
  const parts = [defaultBot ? `what ${defaultBotName} or a person hands it` : "what a person hands it"];
  if (triggers.includes("schedule")) parts.push("its schedule");
  if (triggers.includes("heartbeat")) parts.push("its heartbeat");
  return `Takes work from: ${parts.join(", ")}`;
}

/** The preset's bots, in its order, each with its dial and where its work comes from. */
export function presetBots(preset: CrewTemplate | undefined, templates: readonly BotTemplate[], bots: readonly Bot[]): PresetBot[] {
  if (!preset) return [];
  const specOf = (name: string) => bots.find((b) => b.name === name)?.spec ?? templates.find((t) => t.name === name)?.spec;
  const defaultName = specOf(preset.defaultBot)?.displayName || preset.defaultBot;
  const one = (name: string, ifAlertSource: boolean): PresetBot => {
    const bot = bots.find((b) => b.name === name);
    const spec = specOf(name);
    return {
      name,
      displayName: spec?.displayName || name,
      goal: spec?.goal ?? "",
      autonomy: dial(spec?.autonomy),
      exists: !!bot,
      ifAlertSource,
      takesWorkFrom: takesWorkFrom(name, spec?.triggers ?? [], preset.defaultBot, defaultName),
    };
  };
  return [...preset.bots.map((n) => one(n, false)), ...preset.ifAlertSource.map((n) => one(n, true))];
}

/** The preset is in place when the crew has every bot it always makes. */
export function presetApplied(bots: readonly PresetBot[]): boolean {
  const required = bots.filter((b) => !b.ifAlertSource);
  return required.length > 0 && required.every((b) => b.exists);
}

/** The first step that is not done, or "start" when the rest are. */
export function currentStep(done: Record<Exclude<FactoryStep, "start">, boolean>): FactoryStep {
  if (!done.link) return "link";
  if (!done.preset) return "preset";
  if (!done.ready) return "ready";
  return "start";
}
