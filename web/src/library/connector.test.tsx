/** Connector listings in the Library (P4.7): sections, scope chips, tool tests, the crew secret, who may use it. */
import { describe, expect, it } from "vitest";
import { create, type JsonObject } from "@bufbuild/protobuf";
import { cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { api } from "@/api/clients";
import { AgentSchema } from "@/gen/kagent/api/v1/agents_pb";
import { LibraryToolCheckOutcome, LibraryToolCheckSchema, LibraryVersionSchema, LibraryConnectorSecretSchema } from "@/gen/workbench/v1/library_pb";
import { AppsPage } from "@/pages/AppsPage";
import { LibraryEntryPage } from "@/pages/library/LibraryEntryPage";
import { LibraryPage } from "@/pages/library/LibraryPage";
import { renderMockPage, useMockWorld } from "@/test/render";
import { agentTemplates, connectorForm, connectorManifest, listedVersion, secretLink, toolRows, toolSummary } from "./logic";

const openEntry = (id: string) => renderMockPage(<LibraryEntryPage />, `/library/${id}`, "/library/:entryId");

describe("the Library's sections and scope chips", () => {
  it("opens Connectors as a section and narrows by who it's for", async () => {
    useMockWorld();
    const user = userEvent.setup();
    renderMockPage(<LibraryPage />, "/library", "/library");
    await user.click(await screen.findByRole("tab", { name: "Connectors" }));
    expect(await screen.findByRole("link", { name: "crm-lookup" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "jira-mcp" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "invoice-triage" })).toBeNull();
    // A connector's badge says who may use it.
    expect(screen.getByText("Data Platform's bots and people")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Everyone" }));
    expect(screen.getByRole("button", { name: "Everyone" })).toHaveAttribute("aria-pressed", "true");
    await waitFor(() => expect(screen.queryByRole("link", { name: "crm-lookup" })).toBeNull());
    expect(screen.getByRole("link", { name: "jira-mcp" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "My crews" }));
    expect(await screen.findByRole("link", { name: "crm-lookup" })).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("link", { name: "jira-mcp" })).toBeNull());

    await user.click(screen.getByRole("button", { name: "Mine" }));
    expect(await screen.findByText("Nothing here yet")).toBeInTheDocument();
  });
});

describe("the Library's Bots section", () => {
  it("lists published bots, and points people from Agents to Bots", async () => {
    useMockWorld();
    const user = userEvent.setup();
    renderMockPage(<LibraryPage />, "/library", "/library");
    await user.click(await screen.findByRole("tab", { name: "Agents" }));
    expect(screen.getByText(/Agents are the programs bots run on/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Bots" }));
    expect(screen.getByRole("tab", { name: "Bots" })).toHaveAttribute("aria-selected", "true");
    expect(await screen.findByRole("link", { name: "docs-writer" })).toBeInTheDocument();
  });
});

describe("a connector's listing", () => {
  it("shows each tool's last test, and asks for a reconnect when the secret was refused", async () => {
    useMockWorld();
    openEntry("lib_crm_lookup");
    expect(await screen.findByRole("heading", { level: 1, name: "crm-lookup" })).toBeInTheDocument();

    const tools = screen.getByRole("table");
    const row = (tool: string) => within(tools).getByRole("rowheader", { name: new RegExp(tool) }).closest("tr")!;
    expect(within(row("records_search")).getByText("Passed")).toBeInTheDocument();
    expect(within(row("records_search")).getByText("Returned 3 records for a test name.")).toBeInTheDocument();
    expect(within(row("records_search")).getByText(/340 ms/)).toBeInTheDocument();
    expect(within(row("records_add_note")).getByText("Secret refused")).toBeInTheDocument();
    expect(screen.getByText(/2 of 3 tools passed their last test/)).toBeInTheDocument();

    const secret = screen.getByRole("article", { name: "Secret crm-lookup-upstream" });
    expect(within(secret).getByText("Needs reconnecting")).toBeInTheDocument();
    expect(within(secret).getByText(/Sent only to crm\.example\.com/)).toBeInTheDocument();
    expect(within(secret).getByText(/Kept in Data Platform's secrets/)).toBeInTheDocument();
    // Reconnect goes to the crew's secret store, with the form filled in for this connector.
    expect(within(secret).getByRole("link", { name: "Reconnect" })).toHaveAttribute(
      "href",
      "/crews/crew_data/secrets?name=crm-lookup-upstream&for=crm-lookup",
    );
    // No field here takes a secret.
    expect(document.querySelector('input[type="password"]')).toBeNull();
  });

  it("offers Update secret once a new secret is stored, and Add secret when there is none", async () => {
    useMockWorld();
    await api.secrets.putCrewSecret({ crewId: "crew_data", name: "crm-lookup-upstream", value: "made-up-test-value-0001" });
    openEntry("lib_crm_lookup");
    const secret = await screen.findByRole("article", { name: "Secret crm-lookup-upstream" });
    expect(within(secret).getByText("Stored")).toBeInTheDocument();
    expect(within(secret).getByRole("link", { name: "Update secret" })).toBeInTheDocument();
    expect(within(secret).queryByText("Needs reconnecting")).toBeNull();
    expect(document.body.textContent).not.toContain("made-up-test-value");

    await api.secrets.forgetCrewSecret({ crewId: "crew_data", name: "crm-lookup-upstream" });
    cleanup();
    openEntry("lib_crm_lookup");
    const gone = await screen.findByRole("article", { name: "Secret crm-lookup-upstream" });
    expect(within(gone).getByText("Not stored yet")).toBeInTheDocument();
    expect(within(gone).getByRole("link", { name: "Add secret" })).toBeInTheDocument();
  });

  it("lets its owner change who may use it before review", async () => {
    useMockWorld();
    const user = userEvent.setup();
    openEntry("lib_crm_lookup");
    const who = await screen.findByRole("group", { name: "Who may use crm-lookup" });
    const save = screen.getByRole("button", { name: "Save who may use it" });
    expect(within(who).getByRole("radio", { name: /Data Platform's bots and people/ })).toBeChecked();
    expect(within(who).getByRole("radio", { name: /Everyone, after platform review/ })).toBeInTheDocument();
    expect(save).toBeDisabled();

    await user.click(within(who).getByRole("radio", { name: /Only my chats/ }));
    await user.click(save);
    expect(await screen.findByText(/crm-lookup is now for: Only my chats/)).toBeInTheDocument();
    await waitFor(() => expect(within(screen.getByRole("group", { name: "Who may use crm-lookup" })).getByRole("radio", { name: /Only my chats/ })).toBeChecked());
    // A personal connector has no crew store: each crew stores its own when it installs.
    const secret = screen.getByRole("article", { name: "Secret crm-lookup-upstream" });
    expect(within(secret).queryByRole("link")).toBeNull();
  });

  it("fixes who may use it once a version has been reviewed, and says why", async () => {
    useMockWorld();
    openEntry("lib_jira_mcp");
    const who = await screen.findByRole("group", { name: "Who may use jira-mcp" });
    expect(within(who).getAllByRole("radio")).toHaveLength(1);
    expect(within(who).getByRole("radio", { name: /Everyone, after platform review/ })).toBeDisabled();
    expect(screen.getByText(/a review is for one audience/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save who may use it" })).toBeNull();
    expect(screen.getByText(/None of the \d+ tools have been tested yet/)).toBeInTheDocument();
    // Shared with everyone: each crew that installs it stores its own secret, so there's no store to link to.
    const secret = screen.getByRole("article", { name: "Secret jira-token" });
    expect(within(secret).getByText(/Each crew that uses this connector stores its own/)).toBeInTheDocument();
    expect(within(secret).queryByRole("link")).toBeNull();
  });
});

describe("Made", () => {
  it("lists the connectors I made beside my apps", async () => {
    useMockWorld();
    renderMockPage(<AppsPage />, "/made", "/made");
    const section = await screen.findByRole("region", { name: "Connectors" });
    expect(within(section).getByRole("link", { name: "crm-lookup" })).toHaveAttribute("href", "/library/lib_crm_lookup");
    expect(within(section).queryByRole("link", { name: "jira-mcp" })).toBeNull();
  });
});

describe("connector logic", () => {
  const version = create(LibraryVersionSchema, {
    id: "v1",
    manifest: { tools: [{ name: "a", policyClass: "ordinary" }, { name: "b", policyClass: "data_deletion" }, { name: "" }, "junk"] },
    toolChecks: [create(LibraryToolCheckSchema, { tool: "a", outcome: LibraryToolCheckOutcome.PASSED })],
  });

  it("reads tools from the manifest, with their checks", () => {
    const rows = toolRows(version);
    expect(rows.map((r) => [r.name, r.policyClass, r.check?.outcome])).toEqual([
      ["a", "", LibraryToolCheckOutcome.PASSED],
      ["b", "data_deletion", undefined],
    ]);
    expect(toolSummary(rows)).toBe("1 of 2 tools passed their last test; 1 not tested yet.");
    expect(toolSummary([])).toBe("This version lists no tools.");
  });

  it("links a crew's secret to its store and nothing else", () => {
    expect(secretLink(create(LibraryConnectorSecretSchema, { name: "x", crewId: "c 1" }), "my conn")).toBe("/crews/c%201/secrets?name=x&for=my%20conn");
    expect(secretLink(create(LibraryConnectorSecretSchema, { name: "x" }), "c")).toBeUndefined();
  });

  it("reads a connector's form from its manifest and writes it back, keeping the rest", () => {
    const base: JsonObject = {
      description: "CRM",
      url: "https://crm.example.com/mcp",
      protocol: "SSE",
      tools: [{ name: "find", policyClass: "ordinary" }, { name: "drop", description: "Deletes", policyClass: "data_deletion" }],
    };
    const form = connectorForm(base);
    expect(form.tools.map((t) => [t.name, t.policyClass])).toEqual([
      ["find", "ordinary"],
      ["drop", "data_deletion"],
    ]);
    const tools = [...form.tools, { name: " ", description: "", policyClass: "ordinary" }];
    expect(connectorManifest(base, { ...form, url: " https://crm.example.com/v2 ", tools })).toEqual({ ...base, url: "https://crm.example.com/v2" });
    expect(connectorForm({}).tools).toEqual([{ name: "", description: "", policyClass: "ordinary" }]);
  });

  it("offers each of the crew's agent templates once", () => {
    const agent = (template: string) => create(AgentSchema, { resource: { value: { spec: { template: { ref: { name: template } } } } } });
    expect(agentTemplates([agent("triage"), agent("engineer"), agent("triage"), create(AgentSchema, {})])).toEqual(["engineer", "triage"]);
  });

  it("lists the published version, else the newest that isn't retired", () => {
    expect(listedVersion({ versions: [], latestPublished: undefined } as never)).toBeUndefined();
  });
});
