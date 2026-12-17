/** Runs on the canvas (P6.4), against the mock: node states, spend, stop and retry. */
import { afterEach, describe, expect, it } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";
import { api } from "@/api/clients";
import { setApiTransport } from "@/api/transport";
import { AuthProvider } from "@/auth/AuthContext";
import { ApprovalState } from "@/gen/workbench/v1/approvals_pb";
import { TaskStatus } from "@/gen/workbench/v1/work_pb";
import { WorkflowStatus } from "@/gen/workbench/v1/workflows_pb";
import { advanceMockRun } from "@/mock/workflows";
import { useMockWorld } from "@/test/render";
import { ToastProvider } from "@/ui/Toast";
import { WorkflowRunsPage } from "./WorkflowRunsPage";

afterEach(() => {
  setApiTransport(undefined);
  localStorage.clear();
});

const SEEDED = "wf_issue_to_change";

function renderAt(path: string) {
  return render(
    <AuthProvider>
      <ToastProvider>
        <MemoryRouter initialEntries={[path]}>
          <Routes>
            <Route path="/crews/:crewId/workflows/:workflowId/runs" element={<WorkflowRunsPage />} />
            <Route path="/crews/:crewId/workflows/:workflowId/runs/:goalId" element={<WorkflowRunsPage />} />
          </Routes>
        </MemoryRouter>
      </ToastProvider>
    </AuthProvider>,
  );
}

/** Publishes the seeded workflow: asks, then has the request approved. */
async function publish(world: ReturnType<typeof useMockWorld>) {
  const { workflow } = await api.workflows.publishWorkflow({ id: SEEDED });
  world.approvals.get(workflow!.approvalId)!.state = ApprovalState.APPROVED;
  const got = await api.workflows.getWorkflow({ id: SEEDED });
  expect(got.workflow!.status).toBe(WorkflowStatus.PUBLISHED);
}

const node = (name: string | RegExp) => within(screen.getByRole("figure")).getByRole("group", { name });

describe("a workflow's runs on the canvas", () => {
  it("says there are none, and that an unpublished workflow starts none", async () => {
    useMockWorld();
    renderAt(`/crews/crew_finance/workflows/${SEEDED}/runs`);
    expect(await screen.findByText("No runs yet")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Start a run" })).toBeDisabled();
    expect(screen.getByText(/not published, so no new runs start/)).toBeInTheDocument();
  });

  it("draws a run on the graph, moves on as steps finish, and stops and retries a step", async () => {
    const world = useMockWorld();
    const user = userEvent.setup();
    await publish(world);
    renderAt(`/crews/crew_finance/workflows/${SEEDED}/runs`);
    await user.click(await screen.findByRole("button", { name: "Start a run" }));

    // The first bot runs, the rest wait, and the source shows it started.
    await screen.findByRole("figure", { name: "A run of the workflow issue-to-change" });
    await waitFor(() => expect(node(/^Bot, Triage/)).toHaveAccessibleName(/Running/));
    expect(node(/^Comes in from, GitLab issues/)).toHaveAccessibleName(/Started/);
    expect(node(/^Bot, Implementer/)).toHaveAccessibleName(/Waiting/);
    expect(node(/^Bot, Triage/)).toHaveAccessibleName(/\$0\.12/);
    expect(screen.getByRole("status", { name: "This run: Running" })).toBeInTheDocument();
    expect(screen.getByText(/\$0\.12 spent so far/)).toBeInTheDocument();

    // A step finishes: the page reads the run again and the next node runs.
    const { runs } = await api.workflows.listWorkflowRuns({ id: SEEDED });
    const goalId = runs[0]!.goalId;
    advanceMockRun(world, goalId, true);
    await waitFor(() => expect(node(/^Bot, Triage/)).toHaveAccessibleName(/Done/), { timeout: 8000 });
    expect(node(/^Bot, Implementer/)).toHaveAccessibleName(/Running/);

    // Stop the running step, with a reason.
    fireEvent.click(node(/^Bot, Implementer/));
    const panel = screen.getByRole("complementary", { name: "Step of the run" });
    expect(within(panel).getByText("Spent so far")).toBeInTheDocument();
    await user.click(within(panel).getByRole("button", { name: "Stop" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByRole("textbox"), "Wrong issue");
    await user.click(within(dialog).getByRole("button", { name: "Stop the step" }));
    await waitFor(() => expect(node(/^Bot, Implementer/)).toHaveAccessibleName(/Cancelled/));
    expect(within(panel).getByText("Wrong issue")).toBeInTheDocument();
    expect(screen.getByRole("status", { name: "This run: Cancelled" })).toBeInTheDocument();
    expect(within(panel).queryByRole("button", { name: "Stop" })).not.toBeInTheDocument();

    // Retry it: it runs again and has spent for two attempts.
    await user.click(within(panel).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(node(/^Bot, Implementer/)).toHaveAccessibleName(/Running, attempt 2/));
    expect(node(/^Bot, Implementer/)).toHaveAccessibleName(/\$0\.24/);
    const run = (await api.workflows.getWorkflowRun({ goalId })).run!;
    expect(run.tasks.find((t) => t.assignee === "implementer")!.status).toBe(TaskStatus.RUNNING);
  }, 20_000);

  it("says a run that is not this workflow's is not here", async () => {
    useMockWorld();
    renderAt(`/crews/crew_finance/workflows/${SEEDED}/runs/goal_nope`);
    expect(await screen.findByText("That run isn't one of this workflow's")).toBeInTheDocument();
  });
});
