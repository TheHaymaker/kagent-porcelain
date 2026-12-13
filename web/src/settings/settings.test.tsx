import { cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it } from "vitest";
import { api } from "@/api/clients";
import { StartRole } from "@/gen/workbench/v1/settings_pb";
import { WorkspaceProvider } from "@/layout/Workspace";
import { SettingsPage } from "@/pages/SettingsPage";
import { renderMockPage, useMockWorld } from "@/test/render";
import { botsAbove, botsLabel } from "./logic";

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
    const dial = await screen.findByRole("radiogroup", { name: "Autonomy ceiling" });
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
    const dial = await screen.findByRole("radiogroup", { name: "Autonomy ceiling" });
    await userEvent.click(within(dial).getByRole("radio", { name: /Ready/ }));
    await waitFor(() => expect(within(dial).getByRole("radio", { name: /Ready/ })).toHaveAttribute("aria-checked", "true"));
    await userEvent.click(within(dial).getByRole("radio", { name: /Suggest/ }));
    expect(await screen.findByText("Lower the autonomy ceiling?")).toBeInTheDocument();
    expect(screen.getByText(/set higher will keep that setting/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Lower it" }));
    await waitFor(() => expect(within(dial).getByRole("radio", { name: /Suggest/ })).toHaveAttribute("aria-checked", "true"));
    expect((await api.settings.getCrewSettings({ crewId: "crew_finance" })).settings?.maxAutonomy).toBe("suggest");
  });
});

describe("Settings, a crew the person only belongs to", () => {
  it("shows the settings without letting them change", async () => {
    useMockWorld();
    renderSettings("crew_data");
    expect(await screen.findByRole("heading", { name: "Crew: Data Platform" })).toBeInTheDocument();
    expect(await screen.findByLabelText("On one work item")).toBeDisabled();
    expect(screen.getByRole("radiogroup", { name: "Autonomy ceiling" })).toHaveAttribute("aria-readonly", "true");
    expect(screen.getByText(/Only the crew's maintainers change it/)).toBeInTheDocument();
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
