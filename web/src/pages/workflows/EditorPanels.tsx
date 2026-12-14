/**
 * The workflow editor's two side panels (P6.3, workflow_graph_builder):
 * the palette of building blocks on the left and the inspector on the
 * right. Both work from the keyboard alone: every block is a button that
 * adds it, and the inspector picks a step, joins it to another and removes
 * it without the canvas.
 */
import { useState } from "react";
import { Bot, Database, FileOutput, GitBranch, Plug, Plus, ShieldCheck, Trash2, Waypoints, type LucideIcon } from "lucide-react";
import {
  MATCH_KEYS,
  MAX_RETRY,
  nodeName,
  OUTPUT_TARGETS,
  TRIGGER_SOURCES,
  type GraphIssue,
  type WorkflowEdge,
  type WorkflowGraph,
  type WorkflowNode,
} from "@/library/workflow";
import { Badge } from "@/ui/Badge";
import { Button, IconButton } from "@/ui/Button";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import type { CanvasSelection } from "@/ui/graph/WorkflowCanvas";
import {
  BLOCK_MIME,
  connectionsText,
  DEFAULT_DATA_SERVER,
  dialLevels,
  edgeKey,
  edgeText,
  findEdge,
  issuesByPlace,
  kindLabel,
  MATCH_LABEL,
  OUTPUT_LABEL,
  TRIGGER_LABEL,
  type Block,
  type PaletteGroup,
  type PaletteSources,
} from "@/ui/graph/workflowEdit";

const KIND_ICON: Record<string, LucideIcon> = {
  source: Waypoints,
  bot: Bot,
  connector_tool: Plug,
  data_query: Database,
  condition: GitBranch,
  person_approval: ShieldCheck,
  output: FileOutput,
};

/** The building blocks: drag one onto the canvas, or press it to add it. */
export function Palette({ groups, onAdd }: { groups: PaletteGroup[]; onAdd: (block: Block) => void }) {
  return (
    <aside aria-label="Node palette" className="wf-panel wf-palette">
      <div className="wf-panel-head">
        <h2>Building blocks</h2>
        <p className="muted small">Drag onto the canvas or click to add. Connect ports to set control flow.</p>
      </div>
      {groups.map((g) => (
        <section key={g.id} aria-labelledby={`wf-palette-${g.id}`} className="wf-palette-group">
          <h3 id={`wf-palette-${g.id}`} className="eyebrow">
            {g.title}
          </h3>
          {g.blocks.length === 0 && g.empty && <p className="muted small">{g.empty}</p>}
          <ul>
            {g.blocks.map((b) => {
              const Icon = KIND_ICON[b.node.kind] ?? Plug;
              return (
                <li key={b.key}>
                  <button
                    type="button"
                    className="wf-block"
                    draggable
                    aria-label={`Add ${b.title}`}
                    onDragStart={(e) => {
                      e.dataTransfer.setData(BLOCK_MIME, b.key);
                      e.dataTransfer.effectAllowed = "copy";
                    }}
                    onClick={() => onAdd(b)}
                  >
                    <span className={`wf-block-icon wf-block-icon-${b.node.kind}`} aria-hidden>
                      <Icon size={16} />
                    </span>
                    <span className="wf-block-text">
                      <span className="wf-block-title">{b.title}</span>
                      <span className="wf-block-sub">{b.sub}</span>
                    </span>
                    <Plus size={16} aria-hidden className="wf-block-add" />
                  </button>
                </li>
              );
            })}
          </ul>
        </section>
      ))}
    </aside>
  );
}

export interface InspectorProps {
  graph: WorkflowGraph;
  description: string;
  selection: CanvasSelection;
  issues: readonly GraphIssue[];
  sources: PaletteSources;
  /** Engineers also see node IDs and the data connector. */
  engineer: boolean;
  onSelect: (selection: CanvasSelection) => void;
  onDescription: (text: string) => void;
  onNode: (id: string, patch: Partial<Omit<WorkflowNode, "id" | "kind">>) => void;
  onRemoveNode: (id: string) => void;
  onConnect: (from: string, to: string, retry?: number) => void;
  onEdge: (from: string, to: string, patch: Partial<Omit<WorkflowEdge, "from" | "to">>) => void;
  onRemoveEdge: (from: string, to: string) => void;
}

const WHOLE = "";

function Problems({ problems }: { problems: GraphIssue[] }) {
  if (problems.length === 0) return null;
  return (
    <ul className="wf-problems" aria-label="Problems here">
      {problems.map((p, i) => (
        <li key={i} className={p.severity === "error" ? "wf-problem-error" : "wf-problem-warning"}>
          {p.message}
        </li>
      ))}
    </ul>
  );
}

/** The inspector: the whole workflow, one node, or one connection. */
export function Inspector(props: InspectorProps) {
  const { graph, selection, onSelect } = props;
  const node = selection && "node" in selection ? graph.nodes.find((n) => n.id === selection.node) : undefined;
  const edge = selection && "edge" in selection ? findEdge(graph, selection.edge.from, selection.edge.to) : undefined;
  return (
    <aside aria-label="Node inspector" className="wf-panel wf-inspector">
      <div className="wf-panel-head wf-inspector-head">
        <h2>Inspector</h2>
        <Badge tone="info">{node ? kindLabel(node.kind) : edge ? "Connection" : "Workflow"}</Badge>
      </div>
      <Field label="Selected">
        {(id) => (
          <Select id={id} value={node?.id ?? (edge ? edgeKey(edge.from, edge.to) : WHOLE)} onChange={(e) => onSelect(e.target.value ? { node: e.target.value } : undefined)}>
            <option value={WHOLE}>The whole workflow</option>
            {graph.nodes.map((n) => (
              <option key={n.id} value={n.id}>
                {kindLabel(n.kind)}: {nodeName(n)}
              </option>
            ))}
            {edge && <option value={edgeKey(edge.from, edge.to)}>A connection</option>}
          </Select>
        )}
      </Field>
      {node ? <NodeFields key={node.id} {...props} node={node} /> : edge ? <EdgeFields key={edgeKey(edge.from, edge.to)} {...props} edge={edge} /> : <WorkflowFields {...props} />}
    </aside>
  );
}

function WorkflowFields({ graph, description, issues, onDescription, onSelect }: InspectorProps) {
  const whole = issuesByPlace(issues).whole;
  return (
    <>
      <Field label="What it does" hint="A sentence a reviewer reads before it is published.">
        {(id, hintId) => <TextArea id={id} aria-describedby={hintId} rows={3} value={description} onChange={(e) => onDescription(e.target.value)} />}
      </Field>
      <Problems problems={whole} />
      <div className="wf-inspector-group">
        <span className="field-label">Steps</span>
        {graph.nodes.length === 0 ? (
          <p className="muted small">Nothing yet. Add a source and a bot from the building blocks.</p>
        ) : (
          <ul className="wf-outline">
            {graph.nodes.map((n) => (
              <li key={n.id}>
                <button type="button" className="wf-outline-item" onClick={() => onSelect({ node: n.id })}>
                  <span className="muted">{kindLabel(n.kind)}</span> {nodeName(n)}
                </button>
              </li>
            ))}
          </ul>
        )}
      </div>
    </>
  );
}

function NodeFields({ node: n, graph, issues, sources, engineer, onNode, onRemoveNode, onConnect, onSelect }: InspectorProps & { node: WorkflowNode }) {
  const set = (patch: Partial<Omit<WorkflowNode, "id" | "kind">>) => onNode(n.id, patch);
  const problems = issuesByPlace(issues).nodes.get(n.id) ?? [];
  const bot = sources.bots.find((b) => b.name === n.bot);
  const [to, setTo] = useState("");
  const [again, setAgain] = useState(false);
  const targets = graph.nodes.filter((x) => x.id !== n.id && !findEdge(graph, n.id, x.id));
  const mayRetry = n.kind === "bot" || n.kind === "person_approval";
  const touching = graph.edges.filter((e) => e.from === n.id || e.to === n.id);
  const names = new Map(graph.nodes.map((x) => [x.id, nodeName(x)]));
  return (
    <>
      <Field label="Node name">{(id) => <TextInput id={id} value={n.label ?? ""} maxLength={80} onChange={(e) => set({ label: e.target.value })} />}</Field>
      {engineer && (
        <p className="muted small">
          ID <code>{n.id}</code>
        </p>
      )}
      <fieldset className="wf-fieldset">
        <legend className="field-label">Role &amp; rule</legend>
        {n.kind === "source" && <SourceFields node={n} set={set} />}
        {n.kind === "bot" && (
          <>
            <Field label="Bot">
              {(id) => (
                <Select id={id} value={n.bot ?? ""} onChange={(e) => set({ bot: e.target.value, autonomy: undefined })}>
                  <option value="">Choose a bot</option>
                  {n.bot && !bot && <option value={n.bot}>{n.bot} (not in this crew)</option>}
                  {sources.bots.map((b) => (
                    <option key={b.name} value={b.name}>
                      {b.displayName || b.name}
                      {b.active ? "" : " (not active)"}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
            <Field label="What it does at this step">
              {(id) => <TextArea id={id} rows={3} maxLength={4000} value={n.instruction ?? ""} onChange={(e) => set({ instruction: e.target.value })} />}
            </Field>
          </>
        )}
        {n.kind === "connector_tool" && <ConnectorFields node={n} set={set} grants={sources.grants} />}
        {n.kind === "data_query" && (
          <>
            <Field label="Data it reads" hint="A dataset or table, such as finance.invoices.">
              {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={n.dataset ?? ""} onChange={(e) => set({ dataset: e.target.value })} />}
            </Field>
            <Field label="Query (optional)">{(id) => <TextArea id={id} rows={3} maxLength={8000} value={n.query ?? ""} onChange={(e) => set({ query: e.target.value })} />}</Field>
            {engineer && (
              <Field label="Connector" hint={`Left empty, it reads through ${DEFAULT_DATA_SERVER}.`}>
                {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={n.server ?? ""} onChange={(e) => set({ server: e.target.value })} />}
              </Field>
            )}
          </>
        )}
        {n.kind === "condition" && (
          <Field label="Question" hint="Each connection out of it says which answer it is for.">
            {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={n.question ?? ""} onChange={(e) => set({ question: e.target.value })} />}
          </Field>
        )}
        {n.kind === "person_approval" && (
          <>
            <Field label="Who signs off">
              {(id) => (
                <Select id={id} value={n.approver || "maintainers"} onChange={(e) => set({ approver: e.target.value })}>
                  <option value="maintainers">A crew maintainer</option>
                  <option value="requester">The person who asked</option>
                </Select>
              )}
            </Field>
            <Field label="What they are asked (optional)">
              {(id) => <TextArea id={id} rows={2} maxLength={4000} value={n.instruction ?? ""} onChange={(e) => set({ instruction: e.target.value })} />}
            </Field>
          </>
        )}
        {n.kind === "output" && (
          <Field label="Where the result goes">
            {(id) => (
              <Select id={id} value={n.target ?? ""} onChange={(e) => set({ target: e.target.value })}>
                <option value="">Choose</option>
                {OUTPUT_TARGETS.map((t) => (
                  <option key={t} value={t}>
                    {OUTPUT_LABEL[t]}
                  </option>
                ))}
              </Select>
            )}
          </Field>
        )}
      </fieldset>
      {n.kind === "bot" && (
        <div className="wf-inspector-group" role="group" aria-labelledby="wf-dial-label">
          <span id="wf-dial-label" className="field-label">
            Autonomy dial
          </span>
          <div className="wf-dial">
            {dialLevels(bot?.autonomy || "suggest").map((d) => {
              const on = (n.autonomy || bot?.autonomy || "suggest") === d.level;
              return (
                <button
                  key={d.level}
                  type="button"
                  className="wf-dial-level"
                  aria-pressed={on}
                  aria-disabled={!d.allowed || undefined}
                  title={d.why || undefined}
                  onClick={() => {
                    if (d.allowed) set({ autonomy: d.level === (bot?.autonomy || "suggest") ? undefined : d.level });
                  }}
                >
                  {d.label}
                </button>
              );
            })}
          </div>
          <p className="field-hint">
            {bot
              ? `${bot.displayName || bot.name} is set to ${bot.autonomy || "suggest"}. A step can lower that, never raise it.`
              : "Choose a bot to set how far it may go at this step."}
          </p>
        </div>
      )}
      <Problems problems={problems} />
      <div className="wf-inspector-group">
        <span className="field-label">Connections</span>
        <p className="muted small">{connectionsText(graph, n.id)}</p>
        {touching.length > 0 && (
          <ul className="wf-outline">
            {touching.map((e) => (
              <li key={edgeKey(e.from, e.to)}>
                <button type="button" className="wf-outline-item" onClick={() => onSelect({ edge: { from: e.from, to: e.to } })}>
                  {e.from === n.id ? `To ${names.get(e.to)}` : `From ${names.get(e.from)}`}
                  {edgeText(e) && <span className="muted"> · {edgeText(e)}</span>}
                </button>
              </li>
            ))}
          </ul>
        )}
        {n.kind !== "output" && (
          <form
            className="wf-connect"
            onSubmit={(e) => {
              e.preventDefault();
              if (!to) return;
              onConnect(n.id, to, again ? 2 : undefined);
              setTo("");
              setAgain(false);
            }}
          >
            <Field label="Connect to…">
              {(id) => (
                <Select id={id} value={to} onChange={(e) => setTo(e.target.value)}>
                  <option value="">Choose a step</option>
                  {targets.map((x) => (
                    <option key={x.id} value={x.id}>
                      {kindLabel(x.kind)}: {nodeName(x)}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
            {mayRetry && (
              <label className="wf-check">
                <input type="checkbox" checked={again} onChange={(e) => setAgain(e.target.checked)} /> Send work back for another try (a retry)
              </label>
            )}
            <Button type="submit" size="sm" disabled={!to}>
              Connect
            </Button>
          </form>
        )}
      </div>
      <Button variant="ghost" className="wf-remove" icon={<Trash2 size={16} />} onClick={() => onRemoveNode(n.id)}>
        Remove node
      </Button>
    </>
  );
}

function SourceFields({ node: n, set }: { node: WorkflowNode; set: (patch: Partial<Omit<WorkflowNode, "id" | "kind">>) => void }) {
  const source = n.trigger?.source ?? "";
  const match = n.match ?? {};
  const unused = MATCH_KEYS.filter((k) => !(k in match));
  return (
    <>
      <Field label="What starts it">
        {(id) => (
          <Select
            id={id}
            value={source}
            onChange={(e) => {
              const next = e.target.value;
              set({ trigger: next ? { source: next, ...(next === "schedule" ? { schedule: n.trigger?.schedule || "0 9 * * 1" } : {}) } : undefined });
            }}
          >
            <option value="">Choose</option>
            {TRIGGER_SOURCES.map((s) => (
              <option key={s} value={s}>
                {TRIGGER_LABEL[s]}
              </option>
            ))}
          </Select>
        )}
      </Field>
      {source === "schedule" && (
        <Field label="When" hint="Five fields: minute, hour, day of month, month, day of week. 0 9 * * 1 is Mondays at 09:00.">
          {(id, hintId) => (
            <TextInput id={id} aria-describedby={hintId} className="mono" value={n.trigger?.schedule ?? ""} onChange={(e) => set({ trigger: { ...n.trigger!, schedule: e.target.value } })} />
          )}
        </Field>
      )}
      {source !== "schedule" && source !== "manual" && (
        <div className="wf-inspector-group">
          <span className="field-label">Only work whose…</span>
          {Object.keys(match).length === 0 && <p className="muted small">It takes all of the source's work. Add a rule to take only some.</p>}
          {Object.entries(match).map(([k, v]) => (
            <div key={k} className="wf-match">
              <Field label={`${MATCH_LABEL[k] ?? k} is`}>{(id) => <TextInput id={id} value={v} onChange={(e) => set({ match: { ...match, [k]: e.target.value } })} />}</Field>
              <IconButton
                label={`Remove the ${MATCH_LABEL[k] ?? k} rule`}
                onClick={() => {
                  const rest = { ...match };
                  delete rest[k];
                  set({ match: rest });
                }}
              >
                <Trash2 size={16} />
              </IconButton>
            </div>
          ))}
          {unused.length > 0 && (
            <Field label="Add a rule">
              {(id) => (
                <Select
                  id={id}
                  value=""
                  onChange={(e) => {
                    if (e.target.value) set({ match: { ...match, [e.target.value]: "" } });
                  }}
                >
                  <option value="">Match on…</option>
                  {unused.map((k) => (
                    <option key={k} value={k}>
                      {MATCH_LABEL[k]}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
          )}
        </div>
      )}
    </>
  );
}

function ConnectorFields({ node: n, set, grants }: { node: WorkflowNode; set: (patch: Partial<Omit<WorkflowNode, "id" | "kind">>) => void; grants: { server: string; tool: string }[] }) {
  const servers = [...new Set(grants.map((g) => g.server))].sort();
  const tools = grants.filter((g) => g.server === n.server).map((g) => g.tool);
  const every = tools.includes("*");
  return (
    <>
      <Field label="Connector">
        {(id) => (
          <Select id={id} value={n.server ?? ""} onChange={(e) => set({ server: e.target.value, tool: undefined })}>
            <option value="">Choose a connector</option>
            {n.server && !servers.includes(n.server) && <option value={n.server}>{n.server} (not granted to the crew)</option>}
            {servers.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </Select>
        )}
      </Field>
      <Field label="Tool" hint={every ? "The crew may use every tool of this connector: type the tool's name." : undefined}>
        {(id, hintId) =>
          every || tools.length === 0 ? (
            <TextInput id={id} aria-describedby={hintId} className="mono" value={n.tool ?? ""} onChange={(e) => set({ tool: e.target.value })} />
          ) : (
            <Select id={id} value={n.tool ?? ""} onChange={(e) => set({ tool: e.target.value })}>
              <option value="">Choose a tool</option>
              {n.tool && !tools.includes(n.tool) && <option value={n.tool}>{n.tool} (not granted)</option>}
              {tools.map((t) => (
                <option key={t} value={t}>
                  {t}
                </option>
              ))}
            </Select>
          )
        }
      </Field>
    </>
  );
}

function EdgeFields({ edge: e, graph, issues, onEdge, onRemoveEdge, onSelect }: InspectorProps & { edge: WorkflowEdge }) {
  const from = graph.nodes.find((n) => n.id === e.from);
  const to = graph.nodes.find((n) => n.id === e.to);
  const problems = issuesByPlace(issues).edges.get(edgeKey(e.from, e.to)) ?? [];
  const set = (patch: Partial<Omit<WorkflowEdge, "from" | "to">>) => onEdge(e.from, e.to, patch);
  return (
    <>
      <p className="wf-edge-ends">
        <button type="button" className="link" onClick={() => onSelect({ node: e.from })}>
          {from ? nodeName(from) : e.from}
        </button>{" "}
        <span aria-hidden>→</span>
        <span className="sr-only">to</span>{" "}
        <button type="button" className="link" onClick={() => onSelect({ node: e.to })}>
          {to ? nodeName(to) : e.to}
        </button>
      </p>
      {from?.kind === "condition" && (
        <Field label="For which answer" hint={from.question ? `The question is: ${from.question}` : undefined}>
          {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={e.when ?? ""} onChange={(ev) => set({ when: ev.target.value })} />}
        </Field>
      )}
      <Field label="Label (optional)">{(id) => <TextInput id={id} value={e.label ?? ""} onChange={(ev) => set({ label: ev.target.value })} />}</Field>
      <label className="wf-check">
        <input type="checkbox" checked={!!e.retry} onChange={(ev) => set({ retry: ev.target.checked ? 2 : undefined })} /> Sends work back for another try (a retry)
      </label>
      {!!e.retry && (
        <Field label="How many more tries" hint={`Between 1 and ${MAX_RETRY}.`}>
          {(id, hintId) => (
            <TextInput
              id={id}
              aria-describedby={hintId}
              type="number"
              min={1}
              max={MAX_RETRY}
              value={e.retry}
              onChange={(ev) => {
                const count = Math.round(Number(ev.target.value));
                if (count >= 1 && count <= MAX_RETRY) set({ retry: count });
              }}
            />
          )}
        </Field>
      )}
      <label className="wf-check">
        <input type="checkbox" checked={!!e.onRequest} onChange={(ev) => set({ onRequest: ev.target.checked })} /> Only when a bot asks for it (on request)
      </label>
      <Problems problems={problems} />
      <Button variant="ghost" className="wf-remove" icon={<Trash2 size={16} />} onClick={() => onRemoveEdge(e.from, e.to)}>
        Remove connection
      </Button>
    </>
  );
}
