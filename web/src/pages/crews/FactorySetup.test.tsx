import { afterEach, describe, expect, it } from "vitest";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { setApiTransport } from "@/api/transport";
import { currentStep, factoryProjects, presetApplied, presetBots, takesWorkFrom } from "@/crews/factory";
import type { Bot, BotTemplate } from "@/gen/workbench/v1/bots_pb";
import type { CrewTemplate } from "@/gen/workbench/v1/crews_pb";
import { Role } from "@/gen/workbench/v1/identity_pb";
import { IntegrationKind, type Integration } from "@/gen/workbench/v1/integrations_pb";
import { renderMockPage, useMockWorld } from "@/test/render";
import { FactorySetupPage } from "./FactorySetupPage";

afterEach(() => setApiTransport(undefined));

const PRESET = { name: "factory", title: "Software factory", bots: ["triage", "implementer"], ifAlertSource: ["oncall-investigator"], defaultBot: "triage" } as CrewTemplate;
const template = (name: string, displayName: string, autonomy: string, triggers: string[] = []) => ({ name, spec: { displayName, goal: `${displayName} goal`, autonomy, triggers } }) as BotTemplate;
const TEMPLATES = [template("triage", "Triage", "suggest"), template("implementer", "Implementer", "draft", ["schedule"])];

describe("what the factory setup works out (P5.7)", () => {
  it("lists the crew's GitLab projects, linked ones first", () => {
    const i = (id: string, crewId: string, kind: IntegrationKind, appId = "") => ({ id, name: id, crewId, kind, appId }) as Integration;
    const got = factoryProjects([i("b", "c1", IntegrationKind.GITLAB), i("a", "c1", IntegrationKind.GITLAB, "app_1"), i("j", "c1", IntegrationKind.JIRA), i("x", "c2", IntegrationKind.GITLAB)], "c1");
    expect(got.map((p) => p.id)).toEqual(["a", "b"]);
  });

  it("gives each preset bot its dial and where its work comes from", () => {
    const bots = presetBots(PRESET, TEMPLATES, [{ name: "triage", spec: { displayName: "Triage", autonomy: "draft", triggers: [] } } as unknown as Bot]);
    expect(bots.map((b) => [b.name, b.autonomy, b.exists, b.ifAlertSource])).toEqual([
      ["triage", "draft", true, false], // the crew's own bot's dial wins over the template's
      ["implementer", "draft", false, false],
      ["oncall-investigator", "suggest", false, true],
    ]);
    expect(bots[0]!.takesWorkFrom).toBe("Takes work from: the linked project's issues, as its default bot");
    expect(bots[1]!.takesWorkFrom).toBe("Takes work from: what Triage or a person hands it, its schedule");
    expect(takesWorkFrom("x", [], "")).toBe("Takes work from: what a person hands it");
    expect(presetApplied(bots)).toBe(false);
    expect(presetApplied(bots.map((b) => ({ ...b, exists: !b.ifAlertSource })))).toBe(true);
    expect(presetApplied([])).toBe(false);
    expect(presetBots(undefined, TEMPLATES, [])).toEqual([]);
  });

  it("works through the steps in order", () => {
    expect(currentStep({ link: false, preset: true, ready: true })).toBe("link");
    expect(currentStep({ link: true, preset: false, ready: true })).toBe("preset");
    expect(currentStep({ link: true, preset: true, ready: false })).toBe("ready");
    expect(currentStep({ link: true, preset: true, ready: true })).toBe("start");
  });
});

describe("Set up a software factory (P5.7)", () => {
  const open = () => renderMockPage(<FactorySetupPage />, "/crews/crew_finance/factory", "/crews/:crewId/factory");
  const step = (name: string) => screen.getByRole("region", { name });

  it("shows the four steps, the preset's bots with their dials, readiness and the batch note", async () => {
    useMockWorld();
    open();
    expect(await screen.findByRole("heading", { level: 1, name: "Set up a software factory" })).toBeInTheDocument();
    const steps = within(screen.getByRole("list", { name: "Steps" })).getAllByRole("listitem");
    expect(steps.map((s) => s.textContent?.replace(/ \(.*\)$/, ""))).toEqual(["1. Link a project", "2. Pick a preset", "3. Check readiness", "4. Start"]);
    expect(steps[0]).toHaveAttribute("aria-current", "step");

    const bots = within(screen.getByRole("list", { name: "Bots in the Software factory preset" })).getAllByRole("listitem");
    expect(bots.length).toBeGreaterThanOrEqual(6);
    expect(within(bots[0]!).getByText("Takes work from: the linked project's issues, as its default bot")).toBeInTheDocument();
    expect(within(bots[1]!).getByText(/^Takes work from: what .* or a person hands it/)).toBeInTheDocument();
    expect(within(bots[1]!).getByText(/^(suggest|draft|ready)$/)).toBeInTheDocument();

    expect(within(step("3. Check readiness")).getByText("Write-back token")).toBeInTheDocument();
    expect(within(step("3. Check readiness")).getByLabelText("Label filter")).toBeInTheDocument();
    expect(within(step("4. Start")).getByText(/5 at a time; the rest wait for a free slot/)).toBeInTheDocument();
    // Nothing starts before the earlier steps are done.
    expect(within(step("4. Start")).getByRole("button", { name: "Start the factory" })).toBeDisabled();
    expect(within(step("4. Start")).getByRole("button", { name: "Start without importing" })).toBeDisabled();
    // A maintainer who is not a platform engineer is told who applies the preset.
    expect(within(step("2. Pick a preset")).queryByRole("button", { name: /Apply/ })).toBeNull();
    expect(within(step("2. Pick a preset")).getByText(/a platform engineer does it/)).toBeInTheDocument();
  });

  it("takes a crew from a connected project to a running factory in one sitting", async () => {
    const world = useMockWorld();
    world.roles = [...world.roles, Role.PLATFORM_ENGINEER];
    open();

    // The project's own name is taken by an app Workbench built, and the page says so.
    await userEvent.click(await screen.findByRole("button", { name: "Link acme/finance/invoice-reminders" }));
    expect(await screen.findByText(/an app called "invoice-reminders" exists/)).toBeInTheDocument();
    await userEvent.type(within(step("1. Link a project")).getByLabelText("App name (optional)"), "reminders-repo");
    await userEvent.click(screen.getByRole("button", { name: "Link acme/finance/invoice-reminders" }));
    expect(await within(step("1. Link a project")).findByRole("link", { name: "Open the app" })).toBeInTheDocument();
    const app = [...world.apps.values()].find((a) => a.crewId === "crew_finance");
    expect(app).toBeDefined();

    await userEvent.click(within(step("2. Pick a preset")).getByRole("button", { name: "Apply the Software factory preset" }));
    expect(await within(step("2. Pick a preset")).findByText("The crew has every bot of the preset.")).toBeInTheDocument();

    // The label filter is saved on the integration.
    const filter = within(step("3. Check readiness")).getByLabelText("Label filter");
    await userEvent.clear(filter);
    await userEvent.type(filter, "workbench, bug");
    await userEvent.click(within(step("3. Check readiness")).getByRole("button", { name: "Save the filter" }));
    expect(await within(step("4. Start")).findByText(/open issues labelled workbench, bug/)).toBeInTheDocument();

    const before = world.ops.items.length;
    const start = within(step("4. Start")).getByRole("button", { name: "Start the factory" });
    await expect.poll(() => (start as HTMLButtonElement).disabled).toBe(false);
    await userEvent.click(start);
    expect(await within(step("4. Start")).findByText("The factory is running.")).toBeInTheDocument();
    expect(world.ops.items.length).toBeGreaterThan(before);
    expect(within(step("4. Start")).getByRole("link", { name: "Open the project's Inbox" })).toHaveAttribute("href", `/made/${app!.id}?tab=inbox`);
    expect(within(screen.getByRole("list", { name: "Steps" })).queryByText(/to do|now/)).toBeNull();
  });

  it("starts without importing when asked", async () => {
    const world = useMockWorld();
    world.roles = [...world.roles, Role.PLATFORM_ENGINEER];
    open();
    await userEvent.type(await screen.findByLabelText("App name (optional)"), "reminders-repo");
    await userEvent.click(screen.getByRole("button", { name: "Link acme/finance/invoice-reminders" }));
    await within(step("1. Link a project")).findByRole("link", { name: "Open the app" });
    await userEvent.click(await within(step("2. Pick a preset")).findByRole("button", { name: "Apply the Software factory preset" }));
    const before = world.ops.items.length;
    const start = within(step("4. Start")).getByRole("button", { name: "Start without importing" });
    await expect.poll(() => (start as HTMLButtonElement).disabled).toBe(false);
    await userEvent.click(start);
    expect(await within(step("4. Start")).findByText(/the open ones were not imported/)).toBeInTheDocument();
    expect(world.ops.items.length).toBe(before);
  });
});
