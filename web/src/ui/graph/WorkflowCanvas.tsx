/**
 * The workflow canvas (P6.3): a crew's workflow graph drawn with React Flow
 * (xyflow, MIT) so it can be edited. Nodes are dragged to move, a palette
 * block is dropped to add it, and two ports are clicked (or one dragged to
 * the other) to join nodes. The canvas holds no graph of its own: every
 * edit is reported to the page, which owns the graph and may refuse it.
 * With `readOnly` it only draws, which is how a run is shown (P6.4).
 * Loaded lazily, as the fleet graph is.
 */
import { createContext, memo, useCallback, useContext, useEffect, useMemo, useRef, useState, type DragEvent, type KeyboardEvent, type MouseEvent } from "react";
import {
  applyNodeChanges,
  Background,
  Controls,
  Handle,
  MarkerType,
  Position,
  ReactFlow,
  type Edge,
  type EdgeChange,
  type Node,
  type NodeChange,
  type NodeProps,
  type ReactFlowInstance,
} from "@xyflow/react";
import "@xyflow/react/dist/style.css";
import "./graph.css";
import "./workflow.css";
import { nodeName, type GraphIssue, type WorkflowGraph, type WorkflowNode } from "@/library/workflow";
import { NODE_HEIGHT, NODE_WIDTH } from "./layout";
import { BLOCK_MIME, edgeKey, edgeText, issuesByPlace, kindLabel, nodeSub } from "./workflowEdit";

/** What is selected on the canvas: a node, an edge, or nothing. */
export type CanvasSelection = { node: string } | { edge: { from: string; to: string } } | undefined;

/** Where a node stands in a run, for the canvas to draw on it (P6.4). */
export interface CanvasNodeState {
  /** A few words: "Running", "Waiting for Dana". */
  label: string;
  tone: "neutral" | "info" | "success" | "warning" | "danger";
  /** A second fact beside the label, such as what the step has spent. */
  detail?: string;
}

export interface WorkflowCanvasProps {
  graph: WorkflowGraph;
  /** Accessible name of the canvas. */
  label: string;
  selection?: CanvasSelection;
  /** Problems from the checks, drawn on the node or edge each is about. */
  issues?: readonly GraphIssue[];
  /** Node IDs on a traced path (the dry run), emphasised with the edges between them. */
  highlight?: ReadonlySet<string>;
  /** Each node's state in a run, by node ID. */
  nodeStates?: ReadonlyMap<string, CanvasNodeState>;
  /** A bot's display name from its name. */
  botName?: (name: string) => string;
  /** Draw only: nothing moves, joins or is removed. Selecting still works. */
  readOnly?: boolean;
  onSelect?: (selection: CanvasSelection) => void;
  onMove?: (id: string, position: { x: number; y: number }) => void;
  onConnect?: (from: string, to: string) => void;
  /** A palette block (by key) was dropped at a canvas position; none when the position could not be read. */
  onDropBlock?: (key: string, position?: { x: number; y: number }) => void;
  onRemoveNode?: (id: string) => void;
  onRemoveEdge?: (from: string, to: string) => void;
}

interface CanvasNodeData extends Record<string, unknown> {
  node: WorkflowNode;
  sub: string;
  problems: GraphIssue[];
  highlighted: boolean;
  state?: CanvasNodeState;
}

type CanvasNode = Node<CanvasNodeData, "workflow">;

interface Ports {
  readOnly: boolean;
  /** The node whose out port was clicked and waits for an in port. */
  pending?: string;
  start: (id: string) => void;
  finish: (id: string) => void;
}

const PortsContext = createContext<Ports>({ readOnly: true, start: () => {}, finish: () => {} });

// A port sits inside its node: a click on it is not a click on the node.
const onPort = (run: () => void) => (e: MouseEvent) => {
  e.stopPropagation();
  run();
};

const onKey = (run: () => void) => (e: KeyboardEvent) => {
  if (e.key === "Enter" || e.key === " ") {
    e.preventDefault();
    e.stopPropagation();
    run();
  }
};

const WorkflowNodeView = memo(function WorkflowNodeView({ data }: NodeProps<CanvasNode>) {
  const n = data.node;
  const ports = useContext(PortsContext);
  const name = nodeName(n);
  const errors = data.problems.filter((p) => p.severity === "error").length;
  const tone = errors > 0 ? "danger" : data.problems.length > 0 ? "warning" : "";
  const takesIn = n.kind !== "source";
  const sendsOut = n.kind !== "output";
  return (
    <div
      className={`fleet-node wf-node wf-node-${n.kind}${data.highlighted ? " fleet-node-highlighted" : ""}${tone ? ` wf-node-${tone}` : ""}`}
      title={data.problems.map((p) => p.message).join("\n") || name}
    >
      {takesIn && (
        <Handle
          type="target"
          position={Position.Left}
          isConnectable={!ports.readOnly}
          className={`wf-port${ports.pending && ports.pending !== n.id ? " wf-port-open" : ""}`}
          {...(ports.readOnly
            ? {}
            : {
                role: "button",
                tabIndex: 0,
                "aria-label": `Connect into ${name}`,
                onClick: onPort(() => ports.finish(n.id)),
                onKeyDown: onKey(() => ports.finish(n.id)),
              })}
        />
      )}
      <span className="fleet-node-kind">{kindLabel(n.kind)}</span>
      <span className="fleet-node-label">{name}</span>
      {data.sub && <span className="fleet-node-sub">{data.sub}</span>}
      {data.problems.length > 0 && (
        <span className={`wf-node-flag wf-node-flag-${tone}`} aria-hidden>
          {data.problems.length}
        </span>
      )}
      {data.state && (
        <span className={`wf-node-state badge badge-${data.state.tone}`}>
          {data.state.label}
          {data.state.detail ? ` · ${data.state.detail}` : ""}
        </span>
      )}
      {sendsOut && (
        <Handle
          type="source"
          position={Position.Right}
          isConnectable={!ports.readOnly}
          className={`wf-port${ports.pending === n.id ? " wf-port-pending" : ""}`}
          {...(ports.readOnly
            ? {}
            : {
                role: "button",
                tabIndex: 0,
                "aria-label": `Connect from ${name}`,
                "aria-pressed": ports.pending === n.id,
                onClick: onPort(() => ports.start(n.id)),
                onKeyDown: onKey(() => ports.start(n.id)),
              })}
        />
      )}
    </div>
  );
});

const nodeTypes = { workflow: WorkflowNodeView };

/** How the canvas first frames the graph. Fit View in the controls shows all of it. */
const FIT = { maxZoom: 1, minZoom: 0.8 };

const PORT = 12;
/** Where the ports are, so edges are drawn before (and without) the browser measuring them. */
const handlesOf = (n: WorkflowNode) => [
  ...(n.kind !== "source" ? [{ type: "target" as const, position: Position.Left, x: -PORT / 2, y: NODE_HEIGHT / 2 - PORT / 2, width: PORT, height: PORT }] : []),
  ...(n.kind !== "output" ? [{ type: "source" as const, position: Position.Right, x: NODE_WIDTH - PORT / 2, y: NODE_HEIGHT / 2 - PORT / 2, width: PORT, height: PORT }] : []),
];

const sameSelection = (a: CanvasSelection, b: CanvasSelection): boolean => JSON.stringify(a ?? null) === JSON.stringify(b ?? null);

export function WorkflowCanvas({
  graph,
  label,
  selection,
  issues,
  highlight,
  nodeStates,
  botName,
  readOnly = false,
  onSelect,
  onMove,
  onConnect,
  onDropBlock,
  onRemoveNode,
  onRemoveEdge,
}: WorkflowCanvasProps) {
  const flow = useRef<ReactFlowInstance<CanvasNode, Edge> | undefined>(undefined);
  const wrapper = useRef<HTMLDivElement>(null);
  const [pending, setPending] = useState<string>();
  const placed = useMemo(() => issuesByPlace(issues ?? []), [issues]);
  const selectedNode = selection && "node" in selection ? selection.node : undefined;
  const selectedEdge = selection && "edge" in selection ? edgeKey(selection.edge.from, selection.edge.to) : undefined;

  const drawn = useMemo<CanvasNode[]>(
    () =>
      graph.nodes.map((n) => {
        const problems = placed.nodes.get(n.id) ?? [];
        const state = nodeStates?.get(n.id);
        const said = [kindLabel(n.kind), nodeName(n), state?.label, state?.detail, problems.length ? `${problems.length} ${problems.length === 1 ? "problem" : "problems"}` : ""];
        return {
          id: n.id,
          type: "workflow",
          position: n.position ?? { x: 0, y: 0 },
          width: NODE_WIDTH,
          height: NODE_HEIGHT,
          handles: handlesOf(n),
          selected: n.id === selectedNode,
          ariaLabel: said.filter(Boolean).join(", "),
          data: { node: n, sub: nodeSub(n, botName), problems, highlighted: highlight?.has(n.id) ?? false, state },
        };
      }),
    [graph.nodes, placed, nodeStates, botName, highlight, selectedNode],
  );

  // React Flow moves a node while it is dragged, so it holds the nodes; the
  // graph replaces them whenever it changes, and a finished move is
  // reported to the page.
  const [nodes, setNodes] = useState<CanvasNode[]>(drawn);
  useEffect(() => setNodes(drawn), [drawn]);

  const edges = useMemo<Edge[]>(() => {
    const ids = new Set(graph.nodes.map((n) => n.id));
    const names = new Map(graph.nodes.map((n) => [n.id, nodeName(n)]));
    return graph.edges
      .filter((e) => ids.has(e.from) && ids.has(e.to) && e.from !== e.to)
      .map((e) => {
        const key = edgeKey(e.from, e.to);
        const problems = placed.edges.get(key) ?? [];
        const on = (highlight?.has(e.from) && highlight.has(e.to) && !e.retry && !e.onRequest) ?? false;
        const text = edgeText(e);
        return {
          id: key,
          source: e.from,
          target: e.to,
          label: text || undefined,
          selected: key === selectedEdge,
          ariaLabel: `Connection from ${names.get(e.from)} to ${names.get(e.to)}${text ? `, ${text}` : ""}${problems.length ? `, ${problems.length} ${problems.length === 1 ? "problem" : "problems"}` : ""}`,
          className: `fleet-edge wf-edge${e.retry ? " wf-edge-retry" : ""}${e.onRequest ? " wf-edge-on-request" : ""}${problems.length ? " wf-edge-problem" : ""}${on ? " fleet-edge-highlighted" : ""}`,
          markerEnd: { type: MarkerType.ArrowClosed },
        };
      });
  }, [graph, placed, highlight, selectedEdge]);

  const select = useCallback(
    (next: CanvasSelection) => {
      if (!sameSelection(next, selection)) onSelect?.(next);
    },
    [onSelect, selection],
  );

  const onNodesChange = useCallback(
    (changes: NodeChange<CanvasNode>[]) => {
      setNodes((now) => applyNodeChanges(changes.filter((c) => c.type === "position" || c.type === "dimensions"), now));
      for (const c of changes) {
        if (c.type === "position" && c.position && !c.dragging && !readOnly) onMove?.(c.id, c.position);
        if (c.type === "select" && c.selected) select({ node: c.id });
      }
    },
    [onMove, readOnly, select],
  );

  const onEdgesChange = useCallback(
    (changes: EdgeChange[]) => {
      for (const c of changes) {
        if (c.type !== "select" || !c.selected) continue;
        const [from, to] = c.id.split("\n");
        if (from && to) select({ edge: { from, to } });
      }
    },
    [select],
  );

  const ports = useMemo<Ports>(
    () => ({
      readOnly,
      pending,
      start: (id) => setPending((now) => (now === id ? undefined : id)),
      finish: (id) => {
        if (!pending || pending === id) return;
        setPending(undefined);
        onConnect?.(pending, id);
      },
    }),
    [readOnly, pending, onConnect],
  );

  const drop = (e: DragEvent) => {
    const key = e.dataTransfer.getData(BLOCK_MIME);
    if (!key || readOnly) return;
    e.preventDefault();
    // Before React Flow's onInit the viewport is still the default (no pan, zoom 1), so
    // the position on the canvas element is the flow position.
    const box = flow.current ? undefined : wrapper.current?.getBoundingClientRect();
    const at = flow.current
      ? flow.current.screenToFlowPosition({ x: e.clientX, y: e.clientY })
      : box && { x: e.clientX - box.left, y: e.clientY - box.top };
    // Where the pointer is becomes the node's middle. Without a position the page finds a free spot.
    onDropBlock?.(key, at && Number.isFinite(at.x) && Number.isFinite(at.y) ? { x: at.x - NODE_WIDTH / 2, y: at.y - NODE_HEIGHT / 2 } : undefined);
  };

  return (
    <div
      ref={wrapper}
      className={`fleet-canvas wf-canvas${readOnly ? " wf-canvas-readonly" : ""}`}
      role="figure"
      aria-label={label}
      onDragOver={(e) => {
        if (readOnly || !e.dataTransfer.types.includes(BLOCK_MIME)) return;
        e.preventDefault();
        e.dataTransfer.dropEffect = "copy";
      }}
      onDrop={drop}
    >
      <PortsContext.Provider value={ports}>
        <ReactFlow
          nodes={nodes}
          edges={edges}
          nodeTypes={nodeTypes}
          onInit={(instance) => {
            flow.current = instance;
            // A long workflow opens readable rather than whole, and then on where it starts.
            // A run is looked at, not drawn on, so it shows the whole graph.
            void instance.fitView(readOnly ? { maxZoom: 1, minZoom: 0.6, padding: 0.05 } : FIT).then(() => {
              const nodes = instance.getNodes();
              if (nodes.length === 0) return;
              const { x, y, zoom } = instance.getViewport();
              const left = instance.getNodesBounds(nodes).x * zoom + x;
              if (left < 0) void instance.setViewport({ x: x - left + 24, y, zoom });
            });
          }}
          onNodesChange={onNodesChange}
          onEdgesChange={onEdgesChange}
          onNodeClick={(_, n) => select({ node: n.id })}
          onEdgeClick={(_, e) => select({ edge: { from: e.source, to: e.target } })}
          onPaneClick={() => {
            setPending(undefined);
            select(undefined);
          }}
          onConnect={(c) => {
            setPending(undefined);
            if (c.source && c.target) onConnect?.(c.source, c.target);
          }}
          onNodesDelete={(gone) => gone.forEach((n) => onRemoveNode?.(n.id))}
          onEdgesDelete={(gone) => gone.forEach((e) => onRemoveEdge?.(e.source, e.target))}
          nodesDraggable={!readOnly}
          nodesConnectable={!readOnly}
          // Ports are joined by clicking one and then the other here, so the
          // same click works from the keyboard; dragging between them is React Flow's.
          connectOnClick={false}
          deleteKeyCode={readOnly ? null : ["Backspace", "Delete"]}
          // Delete removes what is selected only while the keyboard is on the canvas, not in a form beside it.
          onBeforeDelete={async () => !!wrapper.current?.contains(document.activeElement)}
          minZoom={0.2}
          maxZoom={1.5}
          proOptions={{ hideAttribution: true }}
        >
          <Background gap={24} />
          <Controls showInteractive={false} />
        </ReactFlow>
      </PortsContext.Provider>
    </div>
  );
}

export default WorkflowCanvas;
