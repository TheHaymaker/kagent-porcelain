/**
 * The fleet graph drawn read-only with React Flow (xyflow, MIT), laid out
 * left to right by layoutFleet. Clicking a node opens its page. Loaded
 * lazily, so the canvas is only fetched by screens that draw it.
 */
import { memo, useMemo } from "react";
import { useNavigate } from "react-router";
import { Background, Controls, Handle, MarkerType, Position, ReactFlow, type Edge, type Node, type NodeProps } from "@xyflow/react";
import "@xyflow/react/dist/style.css";
import "./graph.css";
import { FleetEdgeKind, FleetNodeKind, type GetFleetGraphResponse } from "@/gen/workbench/v1/graph_pb";
import { countsLabel, kindLabel, layoutFleet, type FlowNodeData } from "./layout";

type FleetFlowNode = Node<FlowNodeData, "fleet">;

const KIND_CLASS: Record<FleetNodeKind, string> = {
  [FleetNodeKind.UNSPECIFIED]: "",
  [FleetNodeKind.CREW]: "crew",
  [FleetNodeKind.SOURCE]: "source",
  [FleetNodeKind.RULE]: "rule",
  [FleetNodeKind.BOT]: "bot",
  [FleetNodeKind.TOOL_SERVER]: "tool",
  [FleetNodeKind.OUTPUT]: "output",
};

const FleetNodeView = memo(function FleetNodeView({ data }: NodeProps<FleetFlowNode>) {
  const n = data.node;
  const sub =
    n.kind === FleetNodeKind.BOT
      ? [n.autonomy, n.model, n.status && n.status !== "active" ? n.status : ""].filter(Boolean).join(" · ")
      : n.kind === FleetNodeKind.SOURCE
        ? countsLabel(n.counts) || n.detail
        : n.detail;
  return (
    <div
      className={`fleet-node fleet-node-${KIND_CLASS[n.kind]}${data.highlighted ? " fleet-node-highlighted" : ""}${data.href ? " fleet-node-link" : ""}`}
      title={n.detail || n.label}
    >
      <Handle type="target" position={Position.Left} isConnectable={false} />
      <span className="fleet-node-kind">
        {kindLabel(n.kind)}
        {data.crewName ? ` · ${data.crewName}` : ""}
      </span>
      <span className="fleet-node-label">{n.label}</span>
      {sub && <span className="fleet-node-sub">{sub}</span>}
      <Handle type="source" position={Position.Right} isConnectable={false} />
    </div>
  );
});

const nodeTypes = { fleet: FleetNodeView };

export interface FleetGraphCanvasProps {
  graph: GetFleetGraphResponse;
  /** Node IDs on one item's path, to emphasise (P5.5's dry run). */
  highlight?: ReadonlySet<string>;
  /** Accessible name of the canvas. */
  label: string;
}

export function FleetGraphCanvas({ graph, highlight, label }: FleetGraphCanvasProps) {
  const navigate = useNavigate();
  const { nodes, edges } = useMemo(() => {
    const laid = layoutFleet(graph, highlight);
    const nodes: FleetFlowNode[] = laid.nodes;
    const edges: Edge[] = laid.edges.map((e) => ({
      id: e.id,
      source: e.source,
      target: e.target,
      label: e.label,
      animated: e.animated,
      className: `fleet-edge fleet-edge-${FleetEdgeKind[e.kind].toLowerCase()}${e.highlighted ? " fleet-edge-highlighted" : ""}`,
      markerEnd: { type: MarkerType.ArrowClosed },
    }));
    return { nodes, edges };
  }, [graph, highlight]);

  return (
    <div className="fleet-canvas" role="figure" aria-label={label}>
      <ReactFlow
        nodes={nodes}
        edges={edges}
        nodeTypes={nodeTypes}
        nodesDraggable={false}
        nodesConnectable={false}
        elementsSelectable={false}
        edgesFocusable={false}
        onNodeClick={(_, n) => {
          const href = (n.data as FlowNodeData).href;
          if (href) navigate(href);
        }}
        fitView
        minZoom={0.2}
        maxZoom={1.5}
        fitViewOptions={{ maxZoom: 1 }}
        proOptions={{ hideAttribution: true }}
      >
        <Background gap={24} />
        <Controls showInteractive={false} />
      </ReactFlow>
    </div>
  );
}

export default FleetGraphCanvas;
