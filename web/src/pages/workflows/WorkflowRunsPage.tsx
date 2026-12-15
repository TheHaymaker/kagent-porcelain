/**
 * Runs on the canvas (P6.4): a run of a published workflow drawn on the
 * graph it ran, each node with its state and what it has spent, the item
 * the run is working on, and Stop and Retry for its steps.
 */
import { lazy, Suspense, useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { ExternalLink, Play, RotateCcw, Square, Workflow as WorkflowIcon } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { GoalStatus, TaskStatus } from "@/gen/workbench/v1/work_pb";
import { WorkflowStatus, type WorkflowRun } from "@/gen/workbench/v1/workflows_pb";
import { graphOf, nodeName } from "@/library/workflow";
import { Badge } from "@/ui/Badge";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { Button } from "@/ui/Button";
import { ConfirmDialog } from "@/ui/ConfirmDialog";
import { EmptyState, ErrorBanner, ErrorState, Skeleton } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import type { CanvasNodeState, CanvasSelection } from "@/ui/graph/WorkflowCanvas";
import { kindLabel, withPositions } from "@/ui/graph/workflowEdit";
import "@/ui/graph/workflow.css";
import { runNodes, runState, runTrigger, spendText, type RunNodeView } from "@/workflow/run";
import { RelativeTime } from "@/ui/RelativeTime";

const WorkflowCanvas = lazy(() => import("@/ui/graph/WorkflowCanvas"));

/** A run that can still change is read again this often; a finished one, rarely. */
const LIVE_POLL_MS = 4000;
const IDLE_POLL_MS = 30_000;

const isLive = (run: WorkflowRun | undefined): boolean =>
  !!run && run.goal?.status !== GoalStatus.DONE && run.goal?.status !== GoalStatus.CANCELLED &&
  run.tasks.some((t) => t.status !== TaskStatus.DONE && t.status !== TaskStatus.FAILED && t.status !== TaskStatus.CANCELLED);

export function WorkflowRunsPage() {
  const { crewId = "", workflowId = "", goalId = "" } = useParams();
  const navigate = useNavigate();
  const toast = useToast();
  const [selection, setSelection] = useState<CanvasSelection>();
  const [busy, setBusy] = useState<"start" | "retry">();
  const [actionError, setActionError] = useState("");
  const [stopping, setStopping] = useState<RunNodeView>();

  const crew = useRpc((signal) => api.crews.getCrew({ id: crewId }, { signal }), [crewId]);
  const loaded = useRpc((signal) => api.workflows.getWorkflow({ id: workflowId }, { signal }), [workflowId]);
  const [live, setLive] = useState(false);
  const list = useRpc((signal) => api.workflows.listWorkflowRuns({ id: workflowId }, { signal }), [workflowId], { pollMs: live ? LIVE_POLL_MS : IDLE_POLL_MS });

  const workflow = loaded.data?.workflow;
  const runs = list.data?.runs ?? [];
  const run = goalId ? runs.find((r) => r.goalId === goalId) : runs[0];
  const runIsLive = isLive(run);
  useEffect(() => setLive(runIsLive), [runIsLive]);
  useEffect(() => setSelection(undefined), [run?.goalId]);

  const graph = useMemo(() => withPositions(graphOf(run?.manifest)), [run?.manifest]);
  const views = useMemo(() => (run ? runNodes(run) : new Map<string, RunNodeView>()), [run]);
  const nodeStates = useMemo(
    () => new Map<string, CanvasNodeState>([...views].map(([id, v]) => [id, { label: v.label, tone: v.tone, detail: v.spend || undefined }])),
    [views],
  );

  const adopt = (next: WorkflowRun | undefined) => {
    if (!next) return;
    list.setData({ ...(list.data ?? { $typeName: "workbench.v1.ListWorkflowRunsResponse" as const }), runs: [next, ...runs.filter((r) => r.goalId !== next.goalId)].sort((a, b) => Number((b.createdAt?.seconds ?? 0n) - (a.createdAt?.seconds ?? 0n))) });
  };

  const start = async () => {
    setBusy("start");
    setActionError("");
    try {
      const res = await api.workflows.runWorkflow({ id: workflowId });
      adopt(res.run);
      if (res.run) navigate(`/crews/${crewId}/workflows/${workflowId}/runs/${res.run.goalId}`);
      toast("The run has started.", "success");
    } catch (err) {
      setActionError(friendlyError(err));
    } finally {
      setBusy(undefined);
    }
  };

  const retry = async (node: RunNodeView) => {
    if (!run) return;
    setBusy("retry");
    setActionError("");
    try {
      adopt((await api.workflows.retryWorkflowStep({ goalId: run.goalId, nodeId: node.nodeId })).run);
      toast("The step is running again.", "success");
    } catch (err) {
      setActionError(friendlyError(err));
    } finally {
      setBusy(undefined);
    }
  };

  const crumbs = [
    { label: "Crews", to: "/crews" },
    { label: crew.data?.crew?.name ?? "Crew", to: `/crews/${crewId}` },
    { label: "Routing & control flow", to: `/crews/${crewId}/workflows` },
    { label: workflow?.name ?? "Workflow", to: `/crews/${crewId}/workflows/${workflowId}` },
    { label: "Runs" },
  ];

  if (!workflow || (!list.data && !list.error)) {
    return (
      <div className="page page-wide wf-editor">
        <Breadcrumbs items={crumbs} />
        {loaded.error ? <ErrorState title="The workflow didn't load" message={loaded.error} onRetry={loaded.reload} /> : <Skeleton lines={5} label="Loading the runs" />}
      </div>
    );
  }

  const state = run ? runState(run) : undefined;
  const selectedId = selection && "node" in selection ? selection.node : "";
  const selected = views.get(selectedId);
  const selectedNode = graph.nodes.find((n) => n.id === selectedId);
  const published = workflow.status === WorkflowStatus.PUBLISHED;

  return (
    <div className="page page-wide wf-editor">
      <header className="wf-header">
        <div className="wf-header-main">
          <Breadcrumbs items={crumbs} />
          <div className="wf-title">
            <h1>Runs of {workflow.name}</h1>
            {state && (
              <span className={`badge badge-${state.tone}`} role="status" aria-label={`This run: ${state.label}`}>
                {state.label}
              </span>
            )}
          </div>
          {run && (
            <p className="muted small">
              {runTrigger(run)} · <RelativeTime at={run.createdAt} />
              {run.goal?.requester?.displayName ? ` · for ${run.goal.requester.displayName}` : ""}
              {spendText(run.spendMicros) ? ` · ${spendText(run.spendMicros)} spent so far` : " · nothing spent yet"}
            </p>
          )}
        </div>
        <div className="page-actions">
          <Button size="sm" variant="primary" icon={<Play size={16} />} busy={busy === "start"} disabled={!published} onClick={() => void start()}>
            Start a run
          </Button>
        </div>
      </header>

      {!published && <p className="muted small">This workflow is not published, so no new runs start. Runs from when it was published still show.</p>}
      {list.error && <ErrorBanner message={`The runs couldn't be read again: ${list.error}`} onRetry={list.reload} />}
      {actionError && <ErrorBanner message={actionError} />}

      {!run ? (
        <EmptyState icon={<WorkflowIcon size={22} />} title={goalId ? "That run isn't one of this workflow's" : "No runs yet"}>
          {goalId ? (
            <Link to={`/crews/${crewId}/workflows/${workflowId}/runs`}>See the workflow's runs</Link>
          ) : published ? (
            "A run starts when work comes in for the workflow, on its schedule, or when someone starts one here."
          ) : (
            "Publish the workflow and its runs show here, drawn on the graph."
          )}
        </EmptyState>
      ) : (
        <div className="wf-panes wf-run-panes">
          <nav aria-label="Runs of this workflow" className="wf-panel">
            <div className="wf-panel-head">
              <h2>Runs</h2>
              <p className="muted small">Newest first.</p>
            </div>
            <ul className="wf-run-list">
              {runs.map((r) => {
                const s = runState(r);
                return (
                  <li key={r.goalId}>
                    <Link
                      to={`/crews/${crewId}/workflows/${workflowId}/runs/${r.goalId}`}
                      className={`wf-run-link${r.goalId === run.goalId ? " wf-run-link-current" : ""}`}
                      aria-current={r.goalId === run.goalId ? "page" : undefined}
                    >
                      <span className="wf-run-title">{r.item?.title || r.goal?.title || "Run"}</span>
                      <span className="wf-run-meta">
                        <Badge tone={s.tone}>{s.label}</Badge>
                        <span className="muted small"><RelativeTime at={r.createdAt} /></span>
                      </span>
                    </Link>
                  </li>
                );
              })}
            </ul>
          </nav>

          <section aria-label="The run on the workflow's graph" className="wf-stage">
            <Suspense fallback={<Skeleton lines={4} label="Drawing the run" />}>
              <WorkflowCanvas graph={graph} label={`A run of the workflow ${workflow.name}`} selection={selection} nodeStates={nodeStates} readOnly onSelect={setSelection} />
            </Suspense>
          </section>

          <aside aria-label="Step of the run" className="wf-panel">
            {run.item && (
              <div className="wf-inspector-group">
                <h2>Working on</h2>
                <p>
                  {run.item.url ? (
                    <a href={run.item.url} target="_blank" rel="noreferrer">
                      {run.item.title || "The item"} <ExternalLink size={12} aria-hidden />
                    </a>
                  ) : (
                    run.item.title || "The item"
                  )}
                </p>
              </div>
            )}
            {!selected || !selectedNode ? (
              <div className="wf-inspector-group">
                <h2>Steps</h2>
                <p className="muted small">Select a node to see how it is going, what it has spent, and to stop or retry it.</p>
                <ul className="wf-run-steps">
                  {graph.nodes
                    .filter((n) => views.get(n.id)?.task && !views.get(n.id)?.carrierNodeId)
                    .map((n) => {
                      const v = views.get(n.id)!;
                      return (
                        <li key={n.id}>
                          <button type="button" className="wf-run-step" onClick={() => setSelection({ node: n.id })}>
                            <span>{nodeName(n)}</span>
                            <Badge tone={v.tone}>{v.label}</Badge>
                          </button>
                        </li>
                      );
                    })}
                </ul>
              </div>
            ) : (
              <div className="wf-inspector-group">
                <p className="muted small">{kindLabel(selectedNode.kind)}</p>
                <h2>{nodeName(selectedNode)}</h2>
                <p>
                  <Badge tone={selected.tone}>{selected.label}</Badge>
                </p>
                {selected.onRequest && <p className="muted small">This step only runs when someone asks for it, so it is not part of this run.</p>}
                {selected.carrierNodeId && (
                  <p className="muted small">
                    Carried out as part of{" "}
                    <button type="button" className="link-btn" onClick={() => setSelection({ node: selected.carrierNodeId })}>
                      {nodeName(graph.nodes.find((n) => n.id === selected.carrierNodeId) ?? selectedNode)}
                    </button>
                    , so it has no state or spend of its own.
                  </p>
                )}
                {selected.task && !selected.carrierNodeId && (
                  <dl className="wf-run-facts">
                    <dt>Spent so far</dt>
                    <dd>{selected.spend || "Nothing yet"}</dd>
                    <dt>Attempts</dt>
                    <dd>
                      {selected.task.attempts}
                      {selected.task.maxAttempts > 0 ? ` of ${selected.task.maxAttempts}` : ""}
                    </dd>
                    {run.item?.title && (
                      <>
                        <dt>Item</dt>
                        <dd>{run.item.title}</dd>
                      </>
                    )}
                    {selected.task.lastError && (
                      <>
                        <dt>{selected.task.status === TaskStatus.CANCELLED ? "Why it stopped" : "What went wrong"}</dt>
                        <dd>{selected.task.lastError}</dd>
                      </>
                    )}
                  </dl>
                )}
                {selected.task?.sessionId && !selected.carrierNodeId && (
                  <p className="small">
                    <Link to={`/c/${selected.task.sessionId}`}>Open the bot's session</Link>
                  </p>
                )}
                {(selected.canStop || selected.canRetry) && (
                  <div className="wf-run-actions">
                    {selected.canStop && (
                      <Button size="sm" variant="danger" icon={<Square size={14} />} onClick={() => setStopping(selected)}>
                        Stop
                      </Button>
                    )}
                    {selected.canRetry && (
                      <Button size="sm" variant="primary" icon={<RotateCcw size={14} />} busy={busy === "retry"} onClick={() => void retry(selected)}>
                        Retry
                      </Button>
                    )}
                  </div>
                )}
                {selected.task && !selected.carrierNodeId && !selected.canStop && !selected.canRetry &&
                  (selected.task.status === TaskStatus.FAILED || selected.task.status === TaskStatus.CANCELLED || selected.task.status === TaskStatus.RUNNING) && (
                    <p className="muted small">The person this run is for, or a maintainer of the crew, can stop and retry its steps.</p>
                  )}
                <p className="small">
                  <button type="button" className="link-btn" onClick={() => setSelection(undefined)}>
                    All steps
                  </button>
                </p>
              </div>
            )}
          </aside>
        </div>
      )}

      <p className="muted small">
        <Link to={`/crews/${crewId}/workflows/${workflowId}`}>Open the workflow on the canvas</Link>
        {run && (
          <>
            {" "}
            · <Link to={`/board?goal=${run.goalId}`}>Open this run's board</Link>
          </>
        )}
      </p>

      <ConfirmDialog
        open={!!stopping}
        title={`Stop ${stopping ? nodeName(graph.nodes.find((n) => n.id === stopping.nodeId) ?? { id: stopping.nodeId, kind: "bot" }) : "this step"}?`}
        confirmLabel="Stop the step"
        tone="danger"
        reason="optional"
        reasonLabel="Why (optional)"
        reasonHint="Shown on the step and kept in the audit trail."
        onCancel={() => setStopping(undefined)}
        onConfirm={async (reason) => {
          if (!run || !stopping) return;
          adopt((await api.workflows.stopWorkflowStep({ goalId: run.goalId, nodeId: stopping.nodeId, reason })).run);
          setStopping(undefined);
          toast("The step is stopped. The steps after it will not start.", "success");
        }}
      >
        Its session ends now and the steps after it do not start. What it has already spent stays spent. You can retry it afterwards.
      </ConfirmDialog>
    </div>
  );
}
