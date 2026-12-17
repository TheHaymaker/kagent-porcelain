/**
 * Routing on an integration's page (P5.5, integrations_routing): label
 * chips, Triage's comment switch, the rules read-only from Git, Replay for
 * platform engineers, and the wb hint.
 */
import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { create } from "@bufbuild/protobuf";
import { api } from "@/api/clients";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { GetMeResponseSchema } from "@/gen/workbench/v1/identity_pb";
import { RoutingMatchSchema, RoutingRuleSchema, RoutingTargetSchema } from "@/gen/workbench/v1/ingest_pb";
import { limitText, matchText, targetText, wbCommand } from "@/integrations/routing";
import { applyPersona } from "@/mock/persona";
import { createMockTransport } from "@/mock/transport";
import { resetMockWorld } from "@/mock/world";
import { ToastProvider } from "@/ui/Toast";
import { IntegrationDetailPage } from "./IntegrationDetailPage";

afterEach(() => {
  setApiTransport(undefined);
  vi.restoreAllMocks();
});

function renderPage(path: string, persona: "requester" | "platform" = "requester") {
  const world = resetMockWorld(0);
  applyPersona(world, persona);
  setApiTransport(createMockTransport(world));
  const me = create(GetMeResponseSchema, { person: world.me, roles: world.roles });
  return render(
    <StaticAuthProvider me={me}>
      <ToastProvider>
        <MemoryRouter initialEntries={[path]}>
          <Routes>
            <Route path="/integrations/:integrationId" element={<IntegrationDetailPage />} />
          </Routes>
        </MemoryRouter>
      </ToastProvider>
    </StaticAuthProvider>,
  );
}

const routing = async () => (await screen.findByRole("heading", { name: "Routing" })).closest("section")!;

describe("routing wording", () => {
  const m = (field: string, ...values: string[]) => create(RoutingMatchSchema, { field, values });
  it("says what a rule matches, where it sends work and under which limits", () => {
    expect(matchText([m("source", "gitlab"), m("kind", "merge_request"), m("state", "open", "update"), m("project", "apps/*")])).toBe(
      "GitLab merge request · state open or update · project apps/*",
    );
    expect(matchText([m("kind", "alert"), m("label", "@platform")])).toBe("alert · labelled @platform");
    expect(matchText([])).toBe("Everything");

    const ci = create(RoutingTargetSchema, { found: true, botDisplayName: "CI watcher", status: "active", autonomy: "draft", maxRunsPerMergeRequest: 2 });
    expect(targetText(create(RoutingRuleSchema, { action: "route", bot: "ci-watcher", target: ci }))).toBe("CI watcher");
    expect(limitText(ci)).toBe("At most 2 runs per merge request · Opens draft merge requests on its own branch");
    expect(limitText(create(RoutingTargetSchema, { found: true, handoff: true, autonomy: "suggest" }))).toBe("1 hop to a bot or a person · Comments only");
    expect(targetText(create(RoutingRuleSchema, { action: "route", bot: "triage", crew: "ops", target: {} }))).toBe(
      "triage in ops, which doesn't exist yet: the item waits with Create",
    );
    expect(targetText(create(RoutingRuleSchema, { action: "route", bot: "x", target: { found: true, botDisplayName: "X", status: "paused" } }))).toBe("X (paused)");
    expect(targetText(create(RoutingRuleSchema, { action: "ignore" }))).toBe("Ignored, recorded");
    expect(wbCommand("int_1")).toBe(`wb call WorkItemService/ListWorkItems --json '{"integrationId":"int_1"}'`);
  });
});

describe("routing on an integration", () => {
  it("shows the rules that can match it read-only, then every rule, Workbench's own rules and the wb hint", async () => {
    renderPage("/integrations/int_fin_gitlab");
    const section = await routing();
    expect(await within(section).findByText("deploy/routing/rules.yaml")).toBeInTheDocument();
    const table = within(section).getByRole("table");
    await waitFor(() => expect(within(table).getByText("failed-pipelines")).toBeInTheDocument());
    expect(table).toHaveTextContent("GitLab pipeline · state failed");
    expect(table).toHaveTextContent("Work no rule routes");
    expect(within(table).queryByText("alerts")).toBeNull();
    fireEvent.click(within(section).getByRole("button", { name: /Show every rule \(1 more/ }));
    expect(within(table).getByText("alerts")).toBeInTheDocument();
    expect(section).toHaveTextContent("Events for a closed or merged merge request wake no bot.");
    // Nothing here edits a rule, and Replay is for platform engineers.
    expect(within(section).queryByRole("button", { name: /Edit rule|Replay/ })).toBeNull();
    expect(section).toHaveTextContent(wbCommand("int_fin_gitlab"));
    expect(within(section).getByRole("button", { name: "Copy command" })).toBeInTheDocument();
  });

  it("lets a maintainer add and remove labels as chips and switch Triage's comment off", async () => {
    renderPage("/integrations/int_fin_gitlab");
    const section = await routing();
    const update = vi.spyOn(api.integrations, "updateIntegration");
    fireEvent.click(within(section).getByRole("button", { name: "Add label" }));
    fireEvent.change(within(section).getByLabelText("Label name"), { target: { value: "workbench" } });
    fireEvent.click(within(section).getByRole("button", { name: "Add" }));
    const chips = within(section).getByRole("list", { name: "Labels that send issues to bots" });
    expect(await within(chips).findByText("workbench")).toBeInTheDocument();
    expect(update).toHaveBeenLastCalledWith(expect.objectContaining({ updateMask: ["label_filter"], labelFilter: ["workbench"] }));

    fireEvent.click(within(section).getByRole("button", { name: "Remove workbench" }));
    await waitFor(() => expect(within(chips).queryByText("workbench")).toBeNull());
    expect(update).toHaveBeenLastCalledWith(expect.objectContaining({ updateMask: ["label_filter"], labelFilter: [] }));

    const toggle = within(section).getByRole("switch", { name: "Post Triage's reasoning on GitLab" });
    expect(toggle).toHaveAttribute("aria-checked", "true");
    fireEvent.click(toggle);
    await waitFor(() => expect(toggle).toHaveAttribute("aria-checked", "false"));
    expect(update).toHaveBeenLastCalledWith(expect.objectContaining({ updateMask: ["handoff_comments"], handoffComments: false }));
  });

  it("shows a crew member the labels and switch without changing them", async () => {
    renderPage("/integrations/int_data_gitlab");
    const section = await routing();
    expect(within(section).queryByRole("button", { name: "Add label" })).toBeNull();
    expect(within(section).getByRole("switch")).toBeDisabled();
  });

  it("lets a platform engineer replay the waiting items, the count confirmed first", async () => {
    renderPage("/integrations/int_fin_gitlab", "platform");
    const section = await routing();
    const replay = vi.spyOn(api.workItems, "replayIntegrationItems");
    fireEvent.click(within(section).getByRole("button", { name: "Replay waiting items" }));
    const dialog = await screen.findByRole("dialog", { name: /^Replay \d+ items? through routing\?$/, hidden: true });
    expect(replay).toHaveBeenLastCalledWith(expect.objectContaining({ integrationId: "int_fin_gitlab", confirmCount: 0 }));
    const count = Number(/Replay (\d+)/.exec(dialog.textContent ?? "")![1]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Replay", hidden: true }));
    await waitFor(() => expect(replay).toHaveBeenLastCalledWith(expect.objectContaining({ confirmCount: count })));
    expect(await screen.findByText(/^Replayed \d+ items?/)).toBeInTheDocument();
  });
});

describe("a dry run for one item", () => {
  it("says which rule would take the item, checks each rule in order, and records nothing", async () => {
    renderPage("/integrations/int_fin_gitlab");
    const section = await routing();
    const select = await within(section).findByLabelText("Item");
    const items = (await api.workItems.listWorkItems({ integrationId: "int_fin_gitlab" })).items;
    const mr = items.find((w) => w.kind === "merge_request")!;
    const issue = items.find((w) => w.kind === "issue")!;
    const before = (await api.workItems.listRoutingDecisions({})).decisions.length;

    fireEvent.change(select, { target: { value: mr.id } });
    fireEvent.click(within(section).getByRole("button", { name: "Dry run" }));
    let result = await within(section).findByRole("status", { name: "Dry run result" });
    expect(result).toHaveTextContent("Rule merge-request-review");
    const checks = within(result).getByRole("list", { name: "The file's rules, in order" });
    expect(checks).toHaveTextContent("quiet-pipelines doesn't match");
    expect(checks).toHaveTextContent("merge-request-review matches: this one would take it");
    expect(within(result).getByRole("link", { name: "Open the item" })).toHaveAttribute("href", `/inbox/${mr.id}`);

    fireEvent.change(select, { target: { value: issue.id } });
    expect(within(section).queryByRole("status", { name: "Dry run result" })).toBeNull();
    fireEvent.click(within(section).getByRole("button", { name: "Dry run" }));
    result = await within(section).findByRole("status", { name: "Dry run result" });
    expect(result).toHaveTextContent("Waits in the Inbox for a person");
    expect(result).toHaveTextContent("The default: no rule matches");

    expect((await api.workItems.listRoutingDecisions({})).decisions).toHaveLength(before);
  });
});
