/**
 * A crew's workflows (P6.3): each drawing with where it stands, and New
 * workflow, which names one and opens it on the canvas.
 */
import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { Plus, Trash2, Workflow as WorkflowIcon } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { WorkflowStatus, type Workflow } from "@/gen/workbench/v1/workflows_pb";
import { graphOf } from "@/library/workflow";
import { Badge } from "@/ui/Badge";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { Button, IconButton } from "@/ui/Button";
import { ConfirmDialog } from "@/ui/ConfirmDialog";
import { Dialog } from "@/ui/Dialog";
import { Field, TextArea, TextInput } from "@/ui/Field";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, Skeleton, States } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { STATUS_LABEL, STATUS_TONE } from "./PublishPanel";
import { RelativeTime } from "@/ui/RelativeTime";

const NAME = /^[a-z][a-z0-9-]{1,38}[a-z0-9]$/;

export function WorkflowsPage() {
  const { crewId = "" } = useParams();
  const toast = useToast();
  const crew = useRpc(async (signal) => (await api.crews.getCrew({ id: crewId }, { signal })).crew, [crewId]);
  const list = useRpc(async (signal) => (await api.workflows.listWorkflows({ crewId }, { signal })).workflows, [crewId]);
  const [creating, setCreating] = useState(false);
  const [removing, setRemoving] = useState<Workflow>();

  const newButton = (
    <Button variant="primary" icon={<Plus size={16} />} onClick={() => setCreating(true)}>
      New workflow
    </Button>
  );
  return (
    <div className="page">
      <Breadcrumbs items={[{ label: "Crews", to: "/crews" }, { label: crew.data?.name ?? "Crew", to: `/crews/${crewId}` }, { label: "Routing & control flow" }]} />
      <PageHeader
        title="Workflows"
        description="How the crew's work moves between its bots, connectors and people, drawn as a graph. A workflow runs once it is published and approved."
        actions={newButton}
      />
      <States
        rpc={list}
        loading={<Skeleton shape="rows" count={3} label="Loading workflows" />}
        errorTitle="The crew's workflows didn't load"
        isEmpty={(workflows) => workflows.length === 0}
        empty={
          <EmptyState icon={<WorkflowIcon size={22} />} title="No workflows yet" action={newButton}>
            Draw the first one: where work comes in, which bots take it, and where a person signs off.
          </EmptyState>
        }
      >
        {(workflows) => (
          <ul className="list" aria-label="Workflows">
            {workflows.map((w) => {
              const g = graphOf(w.manifest);
              return (
                <li key={w.id} className="list-row static">
                  <span className="list-main">
                    <Link className="list-title" to={`/crews/${crewId}/workflows/${w.id}`}>
                      {w.name}
                    </Link>
                    <span className="list-sub">
                      {w.description || "No description yet"} · {g.nodes.length} {g.nodes.length === 1 ? "node" : "nodes"} · saved <RelativeTime at={w.updatedAt} />
                    </span>
                  </span>
                  {w.changed && <Badge tone="warning">Draft has changed</Badge>}
                  <Badge tone={STATUS_TONE[w.status]}>{STATUS_LABEL[w.status]}</Badge>
                  {w.status === WorkflowStatus.DRAFT && (
                    <IconButton label={`Delete ${w.name}`} onClick={() => setRemoving(w)}>
                      <Trash2 size={16} />
                    </IconButton>
                  )}
                </li>
              );
            })}
          </ul>
        )}
      </States>
      <NewWorkflowDialog crewId={crewId} open={creating} onClose={() => setCreating(false)} />
      <ConfirmDialog
        open={!!removing}
        title={`Delete ${removing?.name ?? "the workflow"}?`}
        confirmLabel="Delete workflow"
        tone="danger"
        onCancel={() => setRemoving(undefined)}
        onConfirm={async () => {
          if (!removing) return;
          try {
            await api.workflows.deleteWorkflow({ id: removing.id });
          } catch (err) {
            throw new Error(friendlyError(err), { cause: err });
          }
          toast(`Deleted ${removing.name}.`, "success");
          setRemoving(undefined);
          list.reload();
        }}
      >
        The drawing is removed. It was never published, so nothing that runs changes.
      </ConfirmDialog>
    </div>
  );
}

function NewWorkflowDialog({ crewId, open, onClose }: { crewId: string; open: boolean; onClose: () => void }) {
  const navigate = useNavigate();
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const create = async () => {
    if (!NAME.test(name)) {
      setError("Name it in lower-case letters, digits and hyphens, 3 to 40 characters, starting with a letter.");
      return;
    }
    setBusy(true);
    setError("");
    try {
      const { workflow } = await api.workflows.saveWorkflow({ crewId, name, manifest: { description: description.trim(), nodes: [], edges: [] } });
      if (workflow) navigate(`/crews/${crewId}/workflows/${workflow.id}`);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title="New workflow"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} onClick={() => void create()}>
            Create and open
          </Button>
        </>
      }
    >
      <Field label="Name" hint="Lower-case letters, digits and hyphens, such as issue-to-change. It can't be changed later.">
        {(id, hintId) => <TextInput id={id} aria-describedby={hintId} className="mono" value={name} onChange={(e) => setName(e.target.value)} />}
      </Field>
      <Field label="What it does" hint="A sentence a reviewer reads before it is published. You can write it later.">
        {(id, hintId) => <TextArea id={id} aria-describedby={hintId} rows={2} value={description} onChange={(e) => setDescription(e.target.value)} />}
      </Field>
      {error && (
        <div className="banner banner-danger" role="alert">
          <span>{error}</span>
        </div>
      )}
    </Dialog>
  );
}
