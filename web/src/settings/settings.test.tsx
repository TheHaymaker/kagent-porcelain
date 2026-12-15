import { cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it } from "vitest";
import { api } from "@/api/clients";
import { StartRole } from "@/gen/workbench/v1/settings_pb";
import { WorkspaceProvider } from "@/layout/Workspace";
import { SettingsPage } from "@/pages/SettingsPage";
import { renderMockPage, useMockWorld } from "@/test/render";
import { botsAbove, botsLabel, toggledModels } from "./logic";

afterEach(() => {
  cleanup();
  window.localStorage.clear();
});

const renderSettings = (crewId = "crew_finance") => {
  window.localStorage.setItem("workbench.workspace", JSON.stringify({ crewId }));
  return renderMockPage(
    <WorkspaceProvider>
      <SettingsPage />
    </WorkspaceProvider>,
    "/settings",
  );
};

describe("Settings, the crew", () => {
  it("shows the ceiling, who may start bots, the locked rules and the gateway", async () => {
    useMockWorld();
    renderSettings();
    expect(await screen.findByRole("heading", { name: "Crew: Finance Systems" })).toBeInTheDocument();
    const dial = await screen.findByRole("radiogroup", { name: "Most a bot may do" });
    expect(within(dial).getByRole("radio", { name: /Draft/ })).toHaveAttribute("aria-checked", "true");
    const rules = screen.getByRole("list", { name: "Rules nobody can change" });
    for (const t of ["People merge", "People put apps into production", "People change access and delete data", "People change bots"])
      expect(within(rules).getByText(t)).toBeInTheDocument();
    expect(screen.getByText("Metered")).toBeInTheDocument();
    // Bulk starts are never opened to every member.
    expect(within(screen.getByLabelText("On many items at once")).queryByRole("option", { name: "Any member" })).not.toBeInTheDocument();
  });

  it("lets a maintainer tighten who may start bots, kept on the server", async () => {
    useMockWorld();
    renderSettings();
    const single = await screen.findByLabelText("On one work item");
    await userEvent.selectOptions(single, "Maintainers");
    expect(await screen.findByText("Saved who may start the crew's bots.")).toBeInTheDocument();
    const res = await api.settings.getCrewSettings({ crewId: "crew_finance" });
    expect(res.settings?.startPolicy?.singleItem).toBe(StartRole.MAINTAINERS);
    expect(res.settings?.startPolicy?.bulk).toBe(StartRole.MAINTAINERS);
  });

  it("asks before lowering the ceiling below bots set higher", async () => {
    useMockWorld();
    renderSettings();
    const dial = await screen.findByRole("radiogroup", { name: "Most a bot may do" });
    await userEvent.click(within(dial).getByRole("radio", { name: /Ready/ }));
    await waitFor(() => expect(within(dial).getByRole("radio", { name: /Ready/ })).toHaveAttribute("aria-checked", "true"));
    await userEvent.click(within(dial).getByRole("radio", { name: /Suggest/ }));
    expect(await screen.findByText("Lower the most a bot may do?")).toBeInTheDocument();
    expect(screen.getByText(/set higher will keep that setting/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Lower it" }));
    await waitFor(() => expect(within(dial).getByRole("radio", { name: /Suggest/ })).toHaveAttribute("aria-checked", "true"));
    expect((await api.settings.getCrewSettings({ crewId: "crew_finance" })).settings?.maxAutonomy).toBe("suggest");
  });
});

describe("Settings, the models the crew's bots may use", () => {
  it("lets a maintainer keep the crew's bots off a model, and the bot form then leaves it out", async () => {
    useMockWorld();
    renderSettings();
    const list = await screen.findByRole("list", { name: "Models bots may use" });
    // The default is always allowed.
    expect(within(list).getByRole("checkbox", { name: /gemini-2\.5-flash/ })).toBeDisabled();
    const pro = within(list).getByRole("checkbox", { name: /gemini-2\.5-pro/ });
    expect(pro).toBeChecked();
    await userEvent.click(pro);
    expect(await screen.findByText("Saved the models the crew's bots may use.")).toBeInTheDocument();
    await waitFor(() => expect(within(list).getByRole("checkbox", { name: /gemini-2\.5-pro/ })).not.toBeChecked());
    const offered = async (crewId: string) => (await api.bots.listBotModels({ crewId })).models.map((m) => m.name);
    expect(await offered("crew_finance")).toEqual(["claude-sonnet", "gemini-2.5-flash", "gpt-oss-120b"]);
    // Another crew is not narrowed.
    expect(await offered("crew_data")).toContain("gemini-2.5-pro");
    // Ticking it again allows the whole list: nothing is narrowed.
    await userEvent.click(within(list).getByRole("checkbox", { name: /gemini-2\.5-pro/ }));
    await waitFor(() => expect(within(list).getByRole("checkbox", { name: /gemini-2\.5-pro/ })).toBeChecked());
    expect(await offered("crew_finance")).toContain("gemini-2.5-pro");
  });

  it("refuses a model the organisation's list lacks", async () => {
    useMockWorld();
    await expect(api.settings.setCrewAllowedModels({ crewId: "crew_finance", models: ["made-up"] })).rejects.toThrow(/organisation's model list/);
  });
});

describe("toggledModels", () => {
  const models = [
    { name: "a", allowed: true, isDefault: true },
    { name: "b", allowed: true, isDefault: false },
    { name: "c", allowed: false, isDefault: false },
  ] as Parameters<typeof toggledModels>[0];
  it("names what is allowed afterwards, and nothing when that is the whole list", () => {
    expect(toggledModels(models, "b", false)).toEqual(["a"]);
    expect(toggledModels(models, "c", true)).toEqual([]);
    // The default cannot be turned off.
    expect(toggledModels(models, "a", false)).toEqual(["a", "b"]);
  });
});

describe("Settings, a crew the person only belongs to", () => {
  it("shows the settings without letting them change", async () => {
    useMockWorld();
    renderSettings("crew_data");
    expect(await screen.findByRole("heading", { name: "Crew: Data Platform" })).toBeInTheDocument();
    expect(await screen.findByLabelText("On one work item")).toBeDisabled();
    expect(screen.getByRole("radiogroup", { name: "Most a bot may do" })).toHaveAttribute("aria-readonly", "true");
    expect(screen.getAllByText(/Only a crew maintainer changes it/)).toHaveLength(2);
    expect(within(screen.getByRole("list", { name: "Models bots may use" })).getByRole("checkbox", { name: /gpt-oss-120b/ })).toBeDisabled();
    expect(screen.getByText("Not metered")).toBeInTheDocument();
  });
});

describe("botsAbove", () => {
  it("counts bots set above a level", () => {
    const tiles = [
      { level: "suggest", bots: 1 },
      { level: "draft", bots: 2 },
      { level: "ready", bots: 3 },
    ] as Parameters<typeof botsAbove>[0];
    expect(botsAbove(tiles, "suggest")).toBe(5);
    expect(botsAbove(tiles, "ready")).toBe(0);
    expect(botsLabel(1)).toBe("1 bot");
  });
});

describe("Settings, you", () => {
  it("says which mode the person is in and what each mode is for", async () => {
    useMockWorld();
    renderSettings();
    expect(
      await screen.findByText(
        /^You're in (Maker|Engineer) mode\. Maker: make apps, reports and connectors\. Engineer: also run the bots, crews and integrations behind them\. Switch at the top of the menu\.$/,
      ),
    ).toBeInTheDocument();
  });
});
