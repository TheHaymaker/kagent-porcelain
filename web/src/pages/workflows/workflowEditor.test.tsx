/** The workflow canvas editor (P6.3), against the mock: drag, connect, a refused edge, keyboard-only editing, save and publish. */
import { afterEach, describe, expect, it } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";
import { api } from "@/api/clients";
import { setApiTransport } from "@/api/transport";
import { AuthProvider } from "@/auth/AuthContext";
import { ApprovalState } from "@/gen/workbench/v1/approvals_pb";
import { WorkspaceMode } from "@/gen/workbench/v1/preferences_pb";
import { WorkflowStatus } from "@/gen/workbench/v1/workflows_pb";
import { WorkspaceProvider } from "@/layout/Workspace";
import { graphOf } from "@/library/workflow";
import { useMockWorld } from "@/test/render";
import { ToastProvider } from "@/ui/Toast";
import { BLOCK_MIME } from "@/ui/graph/workflowEdit";
import { WorkflowEditorPage } from "./WorkflowEditorPage";
import { WorkflowsPage } from "./WorkflowsPage";

afterEach(() => {
  setApiTransport(undefined);
  localStorage.clear();
});

const SEEDED = "wf_issue_to_change";

function renderAt(path: string, withWorkspace = false) {
  const routes = (
    <Routes>
      <Route path="/crews/:crewId/workflows" element={<WorkflowsPage />} />
      <Route path="/crews/:crewId/workflows/:workflowId" element={<WorkflowEditorPage />} />
      <Route path="/approvals/:approvalId" element={<p>Approval page</p>} />
    </Routes>
  );
  return render(
    <AuthProvider>
      <ToastProvider>
        <MemoryRouter initialEntries={[path]}>{withWorkspace ? <WorkspaceProvider>{routes}</WorkspaceProvider> : routes}</MemoryRouter>
      </ToastProvider>
    </AuthProvider>,
  );
}

/** Opens the seeded workflow and waits for the canvas and the first check. */
async function openSeeded() {
  renderAt(`/crews/crew_finance/workflows/${SEEDED}`);
  const canvas = await screen.findByRole("figure", { name: "The workflow issue-to-change" });
  await checked("Valid · 3 bot steps");
  return canvas;
}

/** A new, empty workflow in the Finance crew, opened in the editor. */
async function openEmpty() {
  const { workflow } = await api.workflows.saveWorkflow({ crewId: "crew_finance", name: "weekly-report", manifest: { description: "A weekly report.", nodes: [], edges: [] } });
  renderAt(`/crews/crew_finance/workflows/${workflow!.id}`);
  await screen.findByRole("figure", { name: "The workflow weekly-report" });
  await screen.findByRole("button", { name: "Add Triage" });
  return workflow!.id;
}

const badge = () => screen.getByRole("status", { name: /^Checks:/ });
const checked = (text: string | RegExp) => waitFor(() => expect(badge()).toHaveTextContent(text), { timeout: 3000 });
// Selected with a bare click: d3-drag reads the window off a mousedown, and user-event leaves it out in jsdom.
const nodeOnCanvas = (name: string | RegExp) => within(screen.getByRole("figure")).getByRole("group", { name });
const savedGraph = async (id: string) => graphOf((await api.workflows.getWorkflow({ id })).workflow!.manifest);

describe("the workflow editor's screen", () => {
  it("draws the saved workflow with its checks, estimate, palette and inspector", async () => {
    useMockWorld();
    const canvas = await openSeeded();
    expect(screen.getByRole("heading", { level: 1, name: "Workflow graph" })).toBeInTheDocument();
    const crumbs = screen.getByRole("navigation", { name: "Breadcrumb" });
    expect(within(crumbs).getByRole("link", { name: "Finance Systems" })).toHaveAttribute("href", "/crews/crew_finance");
    expect(within(crumbs).getByRole("link", { name: "Routing & control flow" })).toHaveAttribute("href", "/crews/crew_finance/workflows");
    expect(screen.getByText(/About \$[\d.]+ a run · at most \$[\d.]+/)).toBeInTheDocument();
    expect(screen.getByText("Drag steps to move them. Join two steps by clicking the dot on each.")).toBeInTheDocument();
    for (const name of ["Auto-layout", "Reset", "Save workflow", "Dry run", "Publish"]) expect(screen.getByRole("button", { name })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save workflow" })).toBeDisabled();

    // The palette is built from the crew's own bots, integrations and connectors.
    const palette = screen.getByRole("complementary", { name: "Steps" });
    for (const group of ["Ingestion sources", "Bots", "Connectors & Data"]) expect(within(palette).getByRole("heading", { name: group })).toBeInTheDocument();
    for (const block of ["finance/invoice-reminders", "Schedule", "Started by hand", "Triage", "Implementer", "jira-mcp", "Human Approval", "Report card"]) {
      expect(within(palette).getByRole("button", { name: `Add ${block}` })).toBeInTheDocument();
    }

    // Seven nodes and seven connections are drawn; the retry edge says how often.
    expect(within(canvas).getAllByRole("group", { name: /^(Comes in from|Bot|Decision|Human approval|Result goes to), / })).toHaveLength(7);
    expect(within(canvas).getByRole("group", { name: "Connection from Human approval to Implementer, retry ×2 · changes asked for" })).toBeInTheDocument();
    expect(within(canvas).getByText("yes")).toBeInTheDocument();

    const inspector = screen.getByRole("complementary", { name: "Selected step" });
    expect(within(inspector).getByLabelText("What it does")).toHaveValue(
      "Triage each new issue; small changes get a draft merge request a maintainer signs off, the rest get a docs suggestion.",
    );
  });

  it("shows the inspector for a selected node: name, role and rule, the dial, connections and Remove node", async () => {
    useMockWorld();
    const user = userEvent.setup();
    await openSeeded();
    fireEvent.click(nodeOnCanvas("Bot, Implementer"));
    const inspector = screen.getByRole("complementary", { name: "Selected step" });
    expect(within(inspector).getByLabelText("Step name")).toHaveValue("Implementer");
    expect(within(inspector).getByRole("group", { name: "Role & rule" })).toBeInTheDocument();
    expect(within(inspector).getByLabelText("Bot")).toHaveValue("implementer");
    expect(within(inspector).getByText("2 incoming · 1 outgoing")).toBeInTheDocument();
    expect(within(inspector).getByRole("button", { name: "Remove node" })).toBeInTheDocument();

    // The Implementer is set to Draft: a step can lower that, never raise it.
    const dial = within(inspector).getByRole("group", { name: "Autonomy dial" });
    expect(within(dial).getByRole("button", { name: "Draft" })).toHaveAttribute("aria-pressed", "true");
    const ready = within(dial).getByRole("button", { name: "Ready" });
    expect(ready).toHaveAttribute("aria-disabled", "true");
    expect(ready).toHaveAttribute("title", expect.stringContaining("a step cannot raise that"));
    await user.click(ready);
    expect(within(dial).getByRole("button", { name: "Draft" })).toHaveAttribute("aria-pressed", "true");
    await user.click(within(dial).getByRole("button", { name: "Suggest" }));
    expect(within(dial).getByRole("button", { name: "Suggest" })).toHaveAttribute("aria-pressed", "true");
    expect(nodeOnCanvas("Bot, Implementer")).toHaveTextContent("Implementer · Suggest");
    expect(screen.getByText("Unsaved changes")).toBeInTheDocument();
  });

  it("shows each check's problem on its node, in the badge and in the inspector", async () => {
    useMockWorld();
    const user = userEvent.setup();
    await openSeeded();
    fireEvent.click(nodeOnCanvas("Bot, Triage"));
    const inspector = screen.getByRole("complementary", { name: "Selected step" });
    await user.selectOptions(within(inspector).getByLabelText("Bot"), "");
    // The shape check answers at once; the server's check then says the same.
    await checked("Triage: choose which of the crew's bots does this step.");
    expect(nodeOnCanvas("Bot, Triage, 1 problem")).toBeInTheDocument();
    expect(within(within(inspector).getByRole("list", { name: "Problems here" })).getByText("Triage: choose which of the crew's bots does this step")).toBeInTheDocument();

    // A bot that is not active is something only the server's check knows.
    await user.selectOptions(within(inspector).getByLabelText("Bot"), "ticket-triager");
    await checked(/Ticket triager is (paused|a draft|not active)/);
  });
});

describe("drawing", () => {
  it("adds a block dropped on the canvas where it was dropped, and one pressed in the palette", async () => {
    useMockWorld();
    const user = userEvent.setup();
    const id = await openEmpty();
    expect(screen.getByText("Nothing drawn yet", { selector: ".empty-title" })).toBeInTheDocument();
    expect(badge()).toHaveTextContent("Nothing drawn yet");

    const canvas = screen.getByRole("figure");
    const dataTransfer = { types: [BLOCK_MIME], getData: (type: string) => (type === BLOCK_MIME ? "source:manual" : ""), dropEffect: "none" };
    fireEvent.dragOver(canvas, { dataTransfer });
    // jsdom has no DragEvent: a mouse event carries the pointer's position.
    const drop = new MouseEvent("drop", { bubbles: true, cancelable: true, clientX: 300, clientY: 200 });
    Object.defineProperty(drop, "dataTransfer", { value: dataTransfer });
    fireEvent(canvas, drop);
    expect(await within(canvas).findByRole("group", { name: "Comes in from, Started by hand" })).toBeInTheDocument();
    // The inspector opens on what was just added.
    expect(screen.getByLabelText("Step name")).toHaveValue("Started by hand");

    // Something dragged that is not a block is left alone.
    fireEvent.drop(canvas, { dataTransfer: { types: ["text/plain"], getData: () => "" } });
    await user.click(screen.getByRole("button", { name: "Add Triage" }));
    expect(within(canvas).getAllByRole("group", { name: /^(Comes in from|Bot), / })).toHaveLength(2);

    await user.click(screen.getByRole("button", { name: "Save workflow" }));
    expect(await screen.findByText("Saved the draft.")).toBeInTheDocument();
    const saved = await savedGraph(id);
    expect(saved.nodes.map((n) => [n.id, n.kind])).toEqual([
      ["started-by-hand", "source"],
      ["triage", "bot"],
    ]);
    // Dropped at the pointer (the node's middle), and the added one to its right.
    expect(saved.nodes[0]!.position).toEqual({ x: 200, y: 168 });
    expect(saved.nodes[1]!.position!.x).toBeGreaterThan(400);
  });

  it("connects two nodes by clicking one's out port and the other's in port", async () => {
    useMockWorld();
    const user = userEvent.setup();
    await openEmpty();
    await user.click(screen.getByRole("button", { name: "Add Started by hand" }));
    await user.click(screen.getByRole("button", { name: "Add Triage" }));
    const canvas = screen.getByRole("figure");
    const out = within(canvas).getByRole("button", { name: "Connect from Started by hand" });
    await user.click(out);
    expect(out).toHaveAttribute("aria-pressed", "true");
    await user.click(within(canvas).getByRole("button", { name: "Connect into Triage" }));
    expect(await within(canvas).findByRole("group", { name: "Connection from Started by hand to Triage" })).toBeInTheDocument();
    // The new connection is selected, so its options are in the inspector.
    const inspector = screen.getByRole("complementary", { name: "Selected step" });
    expect(within(inspector).getByRole("button", { name: "Remove connection" })).toBeInTheDocument();
    await checked(/^Valid · 1 bot step/);
  });

  it("refuses an edge the checks would refuse and says why", async () => {
    useMockWorld();
    const user = userEvent.setup();
    const canvas = await openSeeded();
    const edges = () => within(canvas).queryAllByRole("group", { name: /^Connection from/ }).length;
    expect(edges()).toBe(7);

    // Into the source.
    fireEvent.click(nodeOnCanvas("Bot, Triage"));
    const inspector = screen.getByRole("complementary", { name: "Selected step" });
    await user.selectOptions(within(inspector).getByLabelText("Connect to…"), "issues");
    await user.click(within(inspector).getByRole("button", { name: "Connect" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Not connected. GitLab issues is where work comes in, so nothing can lead into it.");
    expect(edges()).toBe(7);

    // Backwards without a retry: the reason explains the retry, and offers it.
    await user.click(within(canvas).getByRole("button", { name: "Connect from Docs writer" }));
    await user.click(within(canvas).getByRole("button", { name: "Connect into Triage" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(
      "Not connected. These steps go round in a loop: Triage, then Small change?, then Docs writer, then back to Triage. The work would never finish. To send work back for another try, make the returning edge a retry with a limit.",
    );
    expect(edges()).toBe(7);
    await user.click(within(alert).getByRole("button", { name: "Connect as a retry" }));
    expect(await within(canvas).findByRole("group", { name: "Connection from Docs writer to Triage, retry ×2" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(edges()).toBe(8);

    // Onto itself is not offered; twice is refused.
    await user.click(within(canvas).getByRole("button", { name: "Connect from Triage" }));
    await user.click(within(canvas).getByRole("button", { name: "Connect into Small change?" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Not connected. Triage is joined to Small change? twice.");
    await user.click(within(screen.getByRole("alert")).getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("sets a connection's answer, retry and on-request mark, and removes it", async () => {
    useMockWorld();
    const user = userEvent.setup();
    const canvas = await openSeeded();
    fireEvent.click(nodeOnCanvas("Decision, Small change?"));
    const inspector = screen.getByRole("complementary", { name: "Selected step" });
    await user.click(within(inspector).getByRole("button", { name: /^To Docs writer/ }));
    const answer = within(inspector).getByLabelText("For which answer");
    expect(answer).toHaveValue("no");
    await user.clear(answer);
    await user.type(answer, "it is docs");
    expect(within(canvas).getByRole("group", { name: "Connection from Small change? to Docs writer, it is docs" })).toBeInTheDocument();
    await user.click(within(inspector).getByRole("checkbox", { name: /on request/ }));
    expect(within(canvas).getByRole("group", { name: /to Docs writer, it is docs · on request$/ })).toBeInTheDocument();

    // A forward edge cannot be a retry: the reason is the check's.
    await user.click(within(inspector).getByRole("checkbox", { name: /a retry/ }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Not connected. Only a bot or a person's approval can send work back for another try, and Small change? is neither.");

    // The real retry edge takes a limit between 1 and 5.
    await user.selectOptions(within(inspector).getByLabelText("Selected"), "sign-off");
    await user.click(within(inspector).getByRole("button", { name: /^To Implementer/ }));
    const tries = within(inspector).getByLabelText("How many more tries");
    expect(tries).toHaveValue(2);
    fireEvent.change(tries, { target: { value: "4" } });
    expect(within(canvas).getByRole("group", { name: /to Implementer, retry ×4/ })).toBeInTheDocument();
    fireEvent.change(tries, { target: { value: "9" } });
    expect(within(canvas).getByRole("group", { name: /to Implementer, retry ×4/ })).toBeInTheDocument();

    await user.click(within(inspector).getByRole("button", { name: "Remove connection" }));
    expect(within(canvas).queryByRole("group", { name: /^Connection from Human approval to Implementer/ })).not.toBeInTheDocument();
    // Back on the node it left.
    expect(within(inspector).getByLabelText("Step name")).toHaveValue("Human approval");
  });

  it("lays the graph out again and goes back to the last saved draft", async () => {
    useMockWorld();
    const user = userEvent.setup();
    const canvas = await openSeeded();
    await user.click(screen.getByRole("button", { name: "Add Report card" }));
    expect(within(canvas).getByRole("group", { name: /^Result goes to, Report card/ })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Auto-layout" }));
    expect(screen.getByText("Unsaved changes")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Reset" }));
    const dialog = await screen.findByRole("dialog", { name: "Go back to the last saved draft?" });
    await user.click(within(dialog).getByRole("button", { name: "Discard changes" }));
    await waitFor(() => expect(within(canvas).queryByRole("group", { name: /^Result goes to, Report card/ })).not.toBeInTheDocument());
    expect(screen.queryByText("Unsaved changes")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save workflow" })).toBeDisabled();
  });
});

describe("editing with the keyboard alone", () => {
  it("adds blocks, names one, connects them, and removes a connection and a node", async () => {
    useMockWorld();
    const user = userEvent.setup();
    const id = await openEmpty();
    const inspector = screen.getByRole("complementary", { name: "Selected step" });
    const press = async (name: string | RegExp, key = "{Enter}") => {
      const button = screen.getByRole("button", { name });
      button.focus();
      expect(button).toHaveFocus();
      await user.keyboard(key);
    };

    // Every palette block is a button, reached by Tab like any other.
    await user.tab();
    expect(document.activeElement?.closest("a, button")).not.toBeNull();
    await press("Add Schedule");
    await press("Add Triage", " ");
    await press("Add Human Approval");
    await press("Add Report card");

    // Pick a step from the inspector's list, without the canvas.
    const selected = within(inspector).getByLabelText("Selected");
    selected.focus();
    await user.selectOptions(selected, "triage");
    const name = within(inspector).getByLabelText("Step name");
    name.focus();
    await user.keyboard("{Control>}a{/Control}First look");
    expect(nodeOnCanvas(/^Bot, First look/)).toBeInTheDocument();

    const joinTo = async (from: string, to: string) => {
      await user.selectOptions(within(inspector).getByLabelText("Selected"), from);
      const target = within(inspector).getByLabelText("Connect to…");
      target.focus();
      await user.selectOptions(target, to);
      await press("Connect");
    };
    await joinTo("schedule", "triage");
    await joinTo("triage", "human-approval");
    await joinTo("human-approval", "report-card");
    expect(within(screen.getByRole("figure")).getAllByRole("group", { name: /^Connection from/ })).toHaveLength(3);

    // A retry back to the bot, from the same form.
    await user.selectOptions(within(inspector).getByLabelText("Selected"), "human-approval");
    await user.selectOptions(within(inspector).getByLabelText("Connect to…"), "triage");
    const again = within(inspector).getByRole("checkbox", { name: /a retry/ });
    again.focus();
    await user.keyboard(" ");
    await press("Connect");
    expect(within(screen.getByRole("figure")).getByRole("group", { name: "Connection from Human approval to First look, retry ×2" })).toBeInTheDocument();
    await checked(/^Valid · 1 bot step/);

    // The canvas itself takes the keyboard too: a port is a button.
    const out = within(screen.getByRole("figure")).getByRole("button", { name: "Connect from First look" });
    out.focus();
    await user.keyboard("{Enter}");
    const into = within(screen.getByRole("figure")).getByRole("button", { name: "Connect into Report card" });
    into.focus();
    await user.keyboard(" ");
    expect(within(screen.getByRole("figure")).getByRole("group", { name: "Connection from First look to Report card" })).toBeInTheDocument();
    await press("Remove connection");
    expect(within(screen.getByRole("figure")).queryByRole("group", { name: "Connection from First look to Report card" })).not.toBeInTheDocument();

    // Remove the approval: its connections go with it.
    await user.selectOptions(within(inspector).getByLabelText("Selected"), "human-approval");
    await press("Remove node");
    expect(within(screen.getByRole("figure")).queryByRole("group", { name: /^Human approval, / })).not.toBeInTheDocument();
    expect(within(screen.getByRole("figure")).getAllByRole("group", { name: /^Connection from/ })).toHaveLength(1);
    expect(within(inspector).getByLabelText("Selected")).toHaveValue("");

    await press("Save workflow");
    expect(await screen.findByText("Saved the draft.")).toBeInTheDocument();
    const saved = await savedGraph(id);
    expect(saved.nodes.map((n) => n.id)).toEqual(["schedule", "triage", "report-card"]);
    expect(saved.nodes[1]!.label).toBe("First look");
    expect(saved.edges).toEqual([{ from: "schedule", to: "triage" }]);
  });
});

describe("saving and publishing", () => {
  it("saves the draft with the version it read, and says when someone else saved first", async () => {
    useMockWorld();
    const user = userEvent.setup();
    await openSeeded();
    fireEvent.click(nodeOnCanvas("Bot, Triage"));
    const name = screen.getByLabelText("Step name");
    await user.clear(name);
    await user.type(name, "Sort");
    await user.click(screen.getByRole("button", { name: "Save workflow" }));
    expect(await screen.findByText("Saved the draft.")).toBeInTheDocument();
    const first = (await api.workflows.getWorkflow({ id: SEEDED })).workflow!;
    expect(first.version).toBe(2);
    expect(graphOf(first.manifest).nodes[1]!.label).toBe("Sort");
    expect(screen.getByRole("button", { name: "Save workflow" })).toBeDisabled();

    // Someone else saves; this page still holds version 2.
    await api.workflows.saveWorkflow({ id: SEEDED, version: 2, manifest: { ...first.manifest!, description: "Theirs." } });
    await user.type(screen.getByLabelText("Step name"), "ing");
    await user.click(screen.getByRole("button", { name: "Save workflow" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("someone else saved this workflow since you opened it; reload and try again");
    expect((await api.workflows.getWorkflow({ id: SEEDED })).workflow!.description).toBe("Theirs.");
    await user.click(within(alert).getByRole("button", { name: "Load the latest" }));
    await user.selectOptions(await screen.findByLabelText("Selected"), "");
    await waitFor(() => expect(screen.getByLabelText("What it does")).toHaveValue("Theirs."));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("publishes: in review, then published with its routing rule, and unpublishes", async () => {
    const world = useMockWorld();
    const user = userEvent.setup();
    await openSeeded();
    await user.click(screen.getByRole("button", { name: "Publish" }));
    const panel = await screen.findByRole("region", { name: "Publishing" });
    expect(panel).toHaveTextContent("Sent for review by");
    expect(screen.getByText("In review")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Publish" })).not.toBeInTheDocument();
    const sent = (await api.workflows.getWorkflow({ id: SEEDED })).workflow!;
    expect(sent.status).toBe(WorkflowStatus.IN_REVIEW);
    expect(within(panel).getByRole("link", { name: "Open the request" })).toHaveAttribute("href", `/approvals/${sent.approvalId}`);

    // The crew's reviewer approves it on the Approvals page.
    world.approvals.get(sent.approvalId)!.state = ApprovalState.APPROVED;
    await user.click(within(panel).getByRole("button", { name: "Check for an answer" }));
    await waitFor(() => expect(panel).toHaveTextContent("Published"));
    expect(panel).toHaveTextContent("The rule workflow-issue-to-change is proposed to acme/finance/invoice-reminders");
    expect(within(panel).getByRole("link", { name: "this merge request" })).toHaveAttribute("href", "https://gitlab.com/acme/finance/invoice-reminders/-/merge_requests/61");
    // Engineers also read the rule itself.
    expect(within(panel).getByLabelText("The routing rule as YAML")).toHaveTextContent("bot: triage");

    await user.click(within(panel).getByRole("button", { name: "Unpublish" }));
    const dialog = await screen.findByRole("dialog", { name: "Unpublish issue-to-change?" });
    await user.click(within(dialog).getByRole("button", { name: "Unpublish" }));
    expect(await screen.findByText("Unpublished. The draft is kept.")).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: "Publish" })).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Publishing" })).toHaveTextContent("is taken out by this merge request");
  });

  it("saves first when publishing unsaved changes, and shows why a drawing cannot be published", async () => {
    useMockWorld();
    const user = userEvent.setup();
    await openSeeded();
    fireEvent.click(nodeOnCanvas("Bot, Triage"));
    await user.selectOptions(screen.getByLabelText("Bot"), "");
    await user.click(screen.getByRole("button", { name: "Save and publish" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Triage: choose which of the crew's bots does this step");
    // The draft was saved; it was not sent.
    const w = (await api.workflows.getWorkflow({ id: SEEDED })).workflow!;
    expect(w.version).toBe(2);
    expect(w.status).toBe(WorkflowStatus.DRAFT);
  });

  it("says why a refused request did not go through, and lets a request be withdrawn", async () => {
    const world = useMockWorld();
    const user = userEvent.setup();
    await openSeeded();
    await user.click(screen.getByRole("button", { name: "Publish" }));
    const panel = await screen.findByRole("region", { name: "Publishing" });
    const sent = (await api.workflows.getWorkflow({ id: SEEDED })).workflow!;
    const approval = world.approvals.get(sent.approvalId)!;
    approval.state = ApprovalState.REJECTED;
    approval.reason = "Name who signs off.";
    await user.click(within(panel).getByRole("button", { name: "Check for an answer" }));
    expect(await screen.findByText("The request to publish was refused: Name who signs off.")).toBeInTheDocument();

    await user.click(await screen.findByRole("button", { name: "Publish" }));
    await user.click(await screen.findByRole("button", { name: "Withdraw the request" }));
    await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Withdraw" }));
    expect(await screen.findByText("Withdrawn. The draft is kept.")).toBeInTheDocument();
    expect((await api.workflows.getWorkflow({ id: SEEDED })).workflow!.status).toBe(WorkflowStatus.DRAFT);
  });
});

describe("a dry run and the manifest", () => {
  it("traces a sample item through the drawing without starting anything", async () => {
    const world = useMockWorld();
    const user = userEvent.setup();
    await openSeeded();
    const runs = world.ops.runs.length;
    await user.click(screen.getByRole("button", { name: "Dry run" }));
    const panel = await screen.findByRole("region", { name: "Dry run" });
    const item = await within(panel).findByLabelText("Sample item");
    expect((item as HTMLSelectElement).options.length).toBeGreaterThan(0);
    const fromGitlab = world.ops.items.find((w) => w.crewId === "crew_finance" && w.source === "gitlab" && w.project === "acme/finance/invoice-reminders");
    const fromElsewhere = world.ops.items.find((w) => w.crewId === "crew_finance" && w.source !== "gitlab");
    expect(fromGitlab && fromElsewhere).toBeTruthy();

    await user.selectOptions(item, fromGitlab!.id);
    await user.click(within(panel).getByRole("button", { name: "Run the dry run" }));
    const result = await within(panel).findByRole("status");
    expect(result).toHaveTextContent("This workflow would take it. It comes from GitLab and matches project acme/finance/invoice-reminders.");
    expect(within(result).getAllByRole("listitem").map((li) => li.textContent)).toEqual([
      "GitLab issues",
      "Triage",
      "Small change?",
      "Implementer",
      "Docs writer",
      "Human approval",
      "Draft merge request",
    ]);
    expect(result).toHaveTextContent("Each decision is made when the work reaches it");
    await waitFor(() => expect(result).toHaveTextContent(/Under today's routing rules/));
    expect(document.querySelectorAll(".fleet-node-highlighted")).toHaveLength(7);

    await user.selectOptions(item, fromElsewhere!.id);
    await user.click(within(panel).getByRole("button", { name: "Run the dry run" }));
    expect(await within(panel).findByText("This workflow would not take it.")).toBeInTheDocument();
    expect(document.querySelectorAll(".fleet-node-highlighted")).toHaveLength(0);
    expect(world.ops.runs).toHaveLength(runs);
  });

  it("lets engineers open the manifest as YAML", async () => {
    useMockWorld();
    const user = userEvent.setup();
    await openSeeded();
    await user.click(screen.getByRole("button", { name: "Open manifest YAML" }));
    const dialog = await screen.findByRole("dialog", { name: "Manifest YAML" });
    const yaml = within(dialog).getByLabelText("The workflow manifest as YAML");
    expect(yaml).toHaveTextContent("- id: issues");
    expect(yaml).toHaveTextContent('when: "yes"');
    expect(within(dialog).getByRole("button", { name: "Copy YAML" })).toBeInTheDocument();
    // Engineers see a node's ID too.
    await user.click(within(dialog).getByRole("button", { name: /close/i }));
    fireEvent.click(nodeOnCanvas("Bot, Triage"));
    expect(screen.getByText("triage", { selector: "code" })).toBeInTheDocument();
  });

  it("keeps the YAML and IDs away from makers, who read plain labels", async () => {
    useMockWorld();
    await api.preferences.updateWorkspacePreference({ preference: { crewId: "crew_finance", mode: WorkspaceMode.MAKER } });
    renderAt(`/crews/crew_finance/workflows/${SEEDED}`, true);
    await screen.findByRole("figure", { name: "The workflow issue-to-change" });
    await waitFor(() => expect(screen.queryByRole("button", { name: "Open manifest YAML" })).not.toBeInTheDocument());
    fireEvent.click(nodeOnCanvas("Bot, Triage"));
    expect(screen.getByLabelText("What it does at this step")).toBeInTheDocument();
    expect(screen.queryByText("triage", { selector: "code" })).not.toBeInTheDocument();
  });
});

describe("states", () => {
  it("says so when the workflow cannot be found", async () => {
    useMockWorld();
    renderAt("/crews/crew_finance/workflows/wf_gone");
    expect(await screen.findByText("The workflow didn't load")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Try again" })).toBeInTheDocument();
  });
});

describe("a crew's workflows", () => {
  it("lists them with where each stands, and starts a new one on the canvas", async () => {
    useMockWorld();
    const user = userEvent.setup();
    renderAt("/crews/crew_finance/workflows");
    const list = await screen.findByRole("list", { name: "Workflows" });
    expect(within(list).getByRole("link", { name: "issue-to-change" })).toHaveAttribute("href", `/crews/crew_finance/workflows/${SEEDED}`);
    expect(within(list).getByText("Draft")).toBeInTheDocument();
    expect(within(list).getByText(/7 nodes/)).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "New workflow" }));
    const dialog = await screen.findByRole("dialog", { name: "New workflow" });
    await user.type(within(dialog).getByLabelText("Name"), "Weekly Report");
    await user.click(within(dialog).getByRole("button", { name: "Create and open" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("lower-case letters, digits and hyphens");
    await user.clear(within(dialog).getByLabelText("Name"));
    await user.type(within(dialog).getByLabelText("Name"), "issue-to-change");
    await user.click(within(dialog).getByRole("button", { name: "Create and open" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("the crew already has a workflow called issue-to-change");
    await user.clear(within(dialog).getByLabelText("Name"));
    await user.type(within(dialog).getByLabelText("Name"), "weekly-report");
    await user.type(within(dialog).getByLabelText("What it does"), "A report every Monday.");
    await user.click(within(dialog).getByRole("button", { name: "Create and open" }));
    expect(await screen.findByRole("figure", { name: "The workflow weekly-report" })).toBeInTheDocument();
    expect(screen.getByLabelText("What it does")).toHaveValue("A report every Monday.");
  });

  it("deletes a draft after asking, and says what to draw when there are none", async () => {
    useMockWorld();
    const user = userEvent.setup();
    renderAt("/crews/crew_finance/workflows");
    await user.click(await screen.findByRole("button", { name: "Delete issue-to-change" }));
    const dialog = await screen.findByRole("dialog", { name: "Delete issue-to-change?" });
    await user.click(within(dialog).getByRole("button", { name: "Delete workflow" }));
    expect(await screen.findByText("No workflows yet")).toBeInTheDocument();
    expect((await api.workflows.listWorkflows({ crewId: "crew_finance" })).workflows).toHaveLength(0);
  });
});

describe("the workflow mock keeps the server's rules", () => {
  it("refuses a manifest it cannot read, a bad name, and deleting what is in review", async () => {
    useMockWorld();
    await expect(api.workflows.saveWorkflow({ crewId: "crew_finance", name: "x", manifest: { description: "", nodes: [], edges: [] } })).rejects.toThrow(/name the workflow in lower-case letters/);
    await expect(api.workflows.saveWorkflow({ id: SEEDED, manifest: { description: "x", nodes: [], edges: [], colour: "red" } })).rejects.toThrow(/unknown field "colour"/);
    await expect(api.workflows.saveWorkflow({ crewId: "crew_payments", name: "not-mine", manifest: {} })).rejects.toThrow(/not found/);
    const { workflow } = await api.workflows.publishWorkflow({ id: SEEDED });
    expect(workflow!.status).toBe(WorkflowStatus.IN_REVIEW);
    // Publishing again changes nothing.
    expect((await api.workflows.publishWorkflow({ id: SEEDED })).workflow!.approvalId).toBe(workflow!.approvalId);
    await expect(api.workflows.deleteWorkflow({ id: SEEDED })).rejects.toThrow(/unpublish the workflow before deleting it/);
    // A draft saved while it is in review is marked as changed.
    const next = await api.workflows.saveWorkflow({ id: SEEDED, manifest: { ...workflow!.manifest!, description: "Changed." } });
    expect(next.workflow!.changed).toBe(true);
    expect((await api.workflows.listWorkflowRuns({ id: SEEDED })).runs).toEqual([]);
  });
});
