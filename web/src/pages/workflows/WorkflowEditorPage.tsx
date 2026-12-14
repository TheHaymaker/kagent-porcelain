/**
 * The workflow canvas editor (P6.3, workflow_graph_builder): a crew member
 * draws a workflow from the crew's own bots, sources and connectors, sees
 * P6.1's checks on each node as they draw, saves the draft, tries it on a
 * sample item and asks for it to be published (P6.2).
 */
import { lazy, Suspense, useCallback, useEffect, useMemo, useState } from "react";
import { Link, useParams } from "react-router";
import { AlertTriangle, CheckCircle2, CircleDashed, FlaskConical, MousePointerClick, Network, RotateCcw, Send, Workflow as WorkflowIcon } from "lucide-react";
import type { JsonObject } from "@bufbuild/protobuf";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { BotStatus } from "@/gen/workbench/v1/bots_pb";
import { IntegrationKind } from "@/gen/workbench/v1/integrations_pb";
import { WorkflowIssueSeverity, type CheckLibraryWorkflowResponse } from "@/gen/workbench/v1/library_pb";
import { WorkflowStatus, type Workflow } from "@/gen/workbench/v1/workflows_pb";
import { useWorkspace } from "@/layout/Workspace";
import { graphOf, graphProblems, manifestOf, type GraphIssue, type WorkflowEdge, type WorkflowGraph, type WorkflowNode } from "@/library/workflow";
import { Badge } from "@/ui/Badge";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { Button } from "@/ui/Button";
import { ConfirmDialog } from "@/ui/ConfirmDialog";
import { CopyButton } from "@/ui/CopyButton";
import { Dialog } from "@/ui/Dialog";
import { EmptyState, ErrorBanner, ErrorState, Skeleton } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import type { CanvasSelection } from "@/ui/graph/WorkflowCanvas";
import {
  addNode,
  autoLayout,
  badgeOf,
  connect,
  estimateText,
  findBlock,
  moveNode,
  paletteOf,
  removeEdge,
  removeNode,
  toYaml,
  updateEdge,
  updateNode,
  withPositions,
  type Block,
  type EdgeEdit,
  type PaletteSources,
} from "@/ui/graph/workflowEdit";
import "@/ui/graph/workflow.css";
import { DryRunPanel } from "./DryRunPanel";
import { Inspector, Palette } from "./EditorPanels";
import { PublishPanel, STATUS_LABEL, STATUS_TONE } from "./PublishPanel";

const WorkflowCanvas = lazy(() => import("@/ui/graph/WorkflowCanvas"));

const CHECK_DELAY_MS = 350;
const REVIEW_POLL_MS = 20_000;

const TRIGGER_OF_KIND: Partial<Record<IntegrationKind, string>> = {
  [IntegrationKind.GITLAB]: "gitlab",
  [IntegrationKind.JIRA]: "jira",
  [IntegrationKind.CLOUD_MONITORING]: "alert",
  [IntegrationKind.GRAFANA]: "alert",
};

interface Refusal {
  reason: string;
  retryOffer?: { from: string; to: string };
}

const descriptionOf = (m: JsonObject | undefined): string => (typeof m?.description === "string" ? m.description : "");

function serverIssues(check: CheckLibraryWorkflowResponse): GraphIssue[] {
  return check.issues.map((i) => ({
    severity: i.severity === WorkflowIssueSeverity.WARNING ? "warning" : "error",
    code: i.code,
    nodeId: i.nodeId || undefined,
    from: i.edgeFrom || undefined,
    to: i.edgeTo || undefined,
    message: i.message,
  }));
}

export function WorkflowEditorPage() {
  const { crewId = "", workflowId = "" } = useParams();
  const { mode } = useWorkspace();
  const engineer = mode === "engineer";
  const toast = useToast();

  const loaded = useRpc(async (signal) => (await api.workflows.getWorkflow({ id: workflowId }, { signal })).workflow, [workflowId]);
  const crew = useRpc(async (signal) => api.crews.getCrew({ id: crewId }, { signal }), [crewId]);
  const bots = useRpc(async (signal) => (await api.bots.listBots({ crewId }, { signal })).bots, [crewId]);
  const integrations = useRpc(async (signal) => (await api.integrations.listIntegrations({ crewId }, { signal })).integrations, [crewId]);

  const [saved, setSaved] = useState<Workflow>();
  const [graph, setGraph] = useState<WorkflowGraph>({ nodes: [], edges: [] });
  const [description, setDescription] = useState("");
  const [base, setBase] = useState("");
  const [selection, setSelection] = useState<CanvasSelection>();
  const [refusal, setRefusal] = useState<Refusal>();
  const [busy, setBusy] = useState<"save" | "publish">();
  const [saveError, setSaveError] = useState("");
  const [resetOpen, setResetOpen] = useState(false);
  const [yamlOpen, setYamlOpen] = useState(false);
  const [dryRun, setDryRun] = useState(false);
  const [highlight, setHighlight] = useState<ReadonlySet<string>>();
  const [check, setCheck] = useState<{ of: string; result: CheckLibraryWorkflowResponse }>();
  const [checkError, setCheckError] = useState("");

  /** Takes a workflow from the server as the drawing: on load, after Save, Publish and Reset. */
  const adopt = useCallback((w: Workflow, keepDrawing = false) => {
    setSaved(w);
    if (keepDrawing) return;
    const g = withPositions(graphOf(w.manifest));
    setGraph(g);
    setDescription(descriptionOf(w.manifest));
    setBase(JSON.stringify(manifestOf(descriptionOf(w.manifest), g)));
    setSelection(undefined);
    setRefusal(undefined);
    setHighlight(undefined);
  }, []);
  useEffect(() => {
    if (loaded.data) adopt(loaded.data);
  }, [loaded.data, adopt]);

  // While it waits for review, look now and then for the answer. The drawing on screen is kept.
  const waitingId = saved?.status === WorkflowStatus.IN_REVIEW ? saved.id : "";
  useEffect(() => {
    if (!waitingId) return;
    const timer = setInterval(() => {
      api.workflows
        .getWorkflow({ id: waitingId })
        .then((r) => r.workflow && adopt(r.workflow, true))
        .catch(() => {});
    }, REVIEW_POLL_MS);
    return () => clearInterval(timer);
  }, [waitingId, adopt]);

  const manifest = useMemo(() => manifestOf(description, graph), [description, graph]);
  const current = useMemo(() => JSON.stringify(manifest), [manifest]);
  const dirty = !!saved && current !== base;

  // P6.1's check, asked for a little after the drawing stops changing.
  useEffect(() => {
    if (!saved || graph.nodes.length === 0) return;
    let stale = false;
    const timer = setTimeout(() => {
      api.library
        .checkLibraryWorkflow({ crewId: saved.crewId, manifest })
        .then((result) => {
          if (stale) return;
          setCheck({ of: current, result });
          setCheckError("");
        })
        .catch((err: unknown) => {
          if (!stale) setCheckError(friendlyError(err));
        });
    }, CHECK_DELAY_MS);
    return () => {
      stale = true;
      clearTimeout(timer);
    };
    // The manifest is `current` as an object.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [saved?.crewId, current]);

  const checked = check?.of === current ? check.result : undefined;
  // Until the server answers, the drawing's own shape is checked here, in the same words.
  const issues = useMemo<GraphIssue[]>(() => (checked ? serverIssues(checked) : graph.nodes.length ? graphProblems(graph) : []), [checked, graph]);
  const badge = badgeOf(graph, issues, !checked && !checkError);

  const sources = useMemo<PaletteSources>(
    () => ({
      bots: (bots.data ?? [])
        .filter((b) => b.status !== BotStatus.RETIRED)
        .map((b) => ({ name: b.name, displayName: b.spec?.displayName ?? "", autonomy: b.spec?.autonomy || "suggest", active: b.status === BotStatus.ACTIVE })),
      integrations: (integrations.data ?? []).map((i) => ({ id: i.id, name: i.name, kind: TRIGGER_OF_KIND[i.kind] ?? "", target: i.target })),
      grants: (crew.data?.grants ?? []).map((g) => ({ server: g.server, tool: g.tool })),
    }),
    [bots.data, integrations.data, crew.data],
  );
  const palette = useMemo(() => paletteOf(sources), [sources]);
  const botName = useCallback((name: string) => sources.bots.find((b) => b.name === name)?.displayName || name, [sources]);

  const edit = (next: WorkflowGraph) => {
    setGraph(next);
    setRefusal(undefined);
    setHighlight(undefined);
  };
  const tried = (result: EdgeEdit, select?: CanvasSelection): boolean => {
    if (!result.ok) {
      setRefusal({ reason: result.reason, retryOffer: result.retryOffer });
      return false;
    }
    edit(result.graph);
    if (select) setSelection(select);
    return true;
  };
  const add = (block: Block, position?: { x: number; y: number }) => {
    const after = selection && "node" in selection ? selection.node : undefined;
    const { graph: next, id } = addNode(graph, block, position, after);
    edit(next);
    setSelection({ node: id });
  };
  const join = (from: string, to: string, retry?: number) => tried(connect(graph, from, to, { retry }), { edge: { from, to } });
  const dropNode = (id: string) => {
    setGraph((g) => removeNode(g, id));
    setSelection((s) => (s && "node" in s && s.node === id ? undefined : s && "edge" in s && (s.edge.from === id || s.edge.to === id) ? undefined : s));
    setRefusal(undefined);
    setHighlight(undefined);
  };
  const dropEdge = (from: string, to: string) => {
    setGraph((g) => removeEdge(g, from, to));
    setSelection((s) => (s && "edge" in s && s.edge.from === from && s.edge.to === to ? { node: from } : s));
    setRefusal(undefined);
  };

  const save = async (): Promise<Workflow | undefined> => {
    if (!saved) return undefined;
    setBusy("save");
    setSaveError("");
    try {
      const { workflow } = await api.workflows.saveWorkflow({ id: saved.id, version: saved.version, manifest });
      if (!workflow) throw new Error("The workflow was saved, but did not come back. Reload the page.");
      setSaved(workflow);
      setBase(current);
      toast("Saved the draft.", "success");
      return workflow;
    } catch (err) {
      setSaveError(friendlyError(err));
      return undefined;
    } finally {
      setBusy(undefined);
    }
  };
  const publish = async () => {
    const draft = dirty ? await save() : saved;
    if (!draft) return;
    setBusy("publish");
    setSaveError("");
    try {
      const { workflow } = await api.workflows.publishWorkflow({ id: draft.id });
      if (workflow) {
        adopt(workflow, true);
        toast(workflow.status === WorkflowStatus.PUBLISHED ? "The workflow is published." : "Sent for review. It runs once the crew's approval reviewer approves it.", "success");
      }
    } catch (err) {
      setSaveError(friendlyError(err));
    } finally {
      setBusy(undefined);
    }
  };

  const crumbs = [
    { label: "Crews", to: "/crews" },
    { label: crew.data?.crew?.name ?? "Crew", to: `/crews/${crewId}` },
    { label: "Routing & control flow", to: `/crews/${crewId}/workflows` },
    { label: saved?.name ?? "Workflow" },
  ];

  if (!saved) {
    return (
      <div className="page page-wide wf-editor">
        <Breadcrumbs items={crumbs} />
        {loaded.error ? <ErrorState title="The workflow didn't load" message={loaded.error} onRetry={loaded.reload} /> : <Skeleton lines={5} label="Loading the workflow" />}
      </div>
    );
  }

  const sideError = crew.error || bots.error || integrations.error;
  const BadgeIcon = badge.tone === "success" ? CheckCircle2 : badge.tone === "neutral" ? CircleDashed : AlertTriangle;
  const estimate = estimateText(checked?.estimate);

  return (
    <div className="page page-wide wf-editor">
      <header className="wf-header">
        <div className="wf-header-main">
          <Breadcrumbs items={crumbs} />
          <div className="wf-title">
            <h1>Workflow graph</h1>
            <span className={`badge badge-${badge.tone} wf-badge`} role="status" aria-label={`Checks: ${badge.text}`}>
              <BadgeIcon size={14} aria-hidden />
              {badge.text}
            </span>
            <Badge tone={STATUS_TONE[saved.status]}>{STATUS_LABEL[saved.status]}</Badge>
            {dirty && <Badge tone="warning">Unsaved changes</Badge>}
          </div>
          <p className="muted small">
            <span className="mono">{saved.name}</span>
            {estimate && <span> · {estimate}</span>}
          </p>
        </div>
        <div className="page-actions">
          <Button size="sm" icon={<Network size={16} />} onClick={() => edit(autoLayout(graph))} disabled={graph.nodes.length === 0}>
            Auto-layout
          </Button>
          <Button size="sm" icon={<RotateCcw size={16} />} onClick={() => (dirty ? setResetOpen(true) : adopt(saved))}>
            Reset
          </Button>
          <Button size="sm" icon={<FlaskConical size={16} />} aria-expanded={dryRun} onClick={() => setDryRun((on) => !on)}>
            Dry run
          </Button>
          {engineer && <Button size="sm" onClick={() => setYamlOpen(true)}>Open manifest YAML</Button>}
          <Button size="sm" variant="primary" busy={busy === "save"} disabled={!dirty || busy === "publish"} onClick={() => void save()}>
            Save workflow
          </Button>
          {saved.status === WorkflowStatus.DRAFT && (
            <Button size="sm" icon={<Send size={16} />} busy={busy === "publish"} disabled={busy === "save" || graph.nodes.length === 0} onClick={() => void publish()}>
              {dirty ? "Save and publish" : "Publish"}
            </Button>
          )}
        </div>
      </header>

      {saveError && (
        <div className="banner banner-danger" role="alert">
          <AlertTriangle size={18} aria-hidden />
          <span>{saveError}</span>
          {/reload/i.test(saveError) && (
            <Button size="sm" variant="ghost" onClick={() => { setSaveError(""); loaded.reload(); }}>
              Load the latest
            </Button>
          )}
        </div>
      )}
      {sideError && <ErrorBanner message={`The crew's building blocks didn't all load: ${sideError}`} onRetry={() => { crew.reload(); bots.reload(); integrations.reload(); }} />}
      {checkError && <ErrorBanner message={`The checks couldn't run: ${checkError} Problems with the drawing's shape still show.`} />}
      <PublishPanel workflow={saved} engineer={engineer} onChanged={(w) => adopt(w, true)} />
      {badge.problems.length > 1 && (
        <details className="wf-all-problems">
          <summary>
            {badge.problems.length} things to look at
          </summary>
          <ul>
            {badge.problems.map((p, i) => (
              <li key={i}>{p}</li>
            ))}
          </ul>
        </details>
      )}
      {refusal && (
        <div className="banner banner-warning" role="alert">
          <AlertTriangle size={18} aria-hidden />
          <span>Not connected. {refusal.reason}</span>
          {refusal.retryOffer && (
            <Button size="sm" onClick={() => join(refusal.retryOffer!.from, refusal.retryOffer!.to, 2)}>
              Connect as a retry
            </Button>
          )}
          <Button size="sm" variant="ghost" onClick={() => setRefusal(undefined)}>
            Dismiss
          </Button>
        </div>
      )}

      <div className="wf-panes">
        <Palette groups={palette} onAdd={(b) => add(b)} />
        <section aria-label="Workflow graph canvas" className="wf-stage">
          <p className="wf-hint">
            <MousePointerClick size={14} aria-hidden /> Drag nodes to move · Click two ports to connect
          </p>
          {graph.nodes.length === 0 && (
            <div className="wf-empty">
              <EmptyState icon={<WorkflowIcon size={22} />} title="Nothing drawn yet">
                Add a source from the building blocks, then a bot, and connect them. A workflow starts at one source.
              </EmptyState>
            </div>
          )}
          <Suspense fallback={<Skeleton lines={4} label="Drawing the graph" />}>
            <WorkflowCanvas
              graph={graph}
              label={`The workflow ${saved.name}`}
              selection={selection}
              issues={issues}
              highlight={highlight}
              botName={botName}
              onSelect={setSelection}
              onMove={(id, at) => setGraph((g) => moveNode(g, id, at))}
              onConnect={(from, to) => join(from, to)}
              onDropBlock={(key, at) => {
                const block = findBlock(palette, key);
                if (block) add(block, at);
              }}
              onRemoveNode={dropNode}
              onRemoveEdge={dropEdge}
            />
          </Suspense>
        </section>
        <Inspector
          graph={graph}
          description={description}
          selection={selection}
          issues={issues}
          sources={sources}
          engineer={engineer}
          onSelect={setSelection}
          onDescription={setDescription}
          onNode={(id, patch: Partial<Omit<WorkflowNode, "id" | "kind">>) => edit(updateNode(graph, id, patch))}
          onRemoveNode={dropNode}
          onConnect={join}
          onEdge={(from, to, patch: Partial<Omit<WorkflowEdge, "from" | "to">>) => tried(updateEdge(graph, from, to, patch))}
          onRemoveEdge={dropEdge}
        />
      </div>

      {dryRun && <DryRunPanel crewId={saved.crewId} graph={graph} onTrace={setHighlight} />}

      <p className="muted small">
        <Link to={`/crews/${crewId}/workflows`}>All of the crew's workflows</Link> · <Link to={`/crews/${crewId}/workflows/${saved.id}/runs`}>Runs of this workflow</Link>
      </p>

      <ConfirmDialog
        open={resetOpen}
        title="Go back to the last saved draft?"
        confirmLabel="Discard changes"
        tone="danger"
        onCancel={() => setResetOpen(false)}
        onConfirm={() => {
          adopt(saved);
          setResetOpen(false);
        }}
      >
        Everything changed since the last save is lost.
      </ConfirmDialog>
      <Dialog open={yamlOpen} onClose={() => setYamlOpen(false)} title="Manifest YAML" footer={<CopyButton text={toYaml(manifest)} label="Copy YAML" />}>
        <p className="muted small">The drawing as a Library workflow manifest, as it would be saved now. Read-only: change it on the canvas.</p>
        <pre className="wf-yaml" tabIndex={0} aria-label="The workflow manifest as YAML">
          {toYaml(manifest)}
        </pre>
      </Dialog>
    </div>
  );
}
