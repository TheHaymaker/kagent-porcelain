import { useState } from "react";
import { Link } from "react-router";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import type { App } from "@/gen/workbench/v1/apps_pb";
import { IntegrationKind, type Integration } from "@/gen/workbench/v1/integrations_pb";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import { ErrorBanner, Loading } from "@/ui/States";

/** A GitLab project the caller may link: theirs to manage, with a crew, feeding no app yet. */
export function linkable(i: Integration): boolean {
  return i.kind === IntegrationKind.GITLAB && i.canManage && !!i.crewId && !i.appId;
}

/** The app name the server would take from a project path, as a placeholder. */
export function nameFromProject(target: string): string {
  return (target.split("/").pop() ?? "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^[0-9-]+|-+$/g, "")
    .slice(0, 40)
    .replace(/-+$/, "");
}

/**
 * "Link a project" (P5.1): an existing GitLab project becomes an app of the
 * crew its integration belongs to. Workbench gives it an inbox and a board,
 * and never deploys it.
 */
export function LinkProjectDialog({ open, onClose, onLinked }: { open: boolean; onClose: () => void; onLinked: (app: App) => void }) {
  const projects = useRpc(
    async (signal) => (await api.integrations.listIntegrations({ kind: IntegrationKind.GITLAB }, { signal })).integrations.filter(linkable),
    [open],
    { enabled: open },
  );
  const [chosen, setChosen] = useState("");
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const list = projects.data ?? [];
  const project = list.find((p) => p.id === chosen) ?? list[0];

  const link = async () => {
    if (!project) return;
    setBusy(true);
    setError(undefined);
    try {
      const { app } = await api.apps.linkApp({ integrationId: project.id, name: name.trim(), description: description.trim() });
      setChosen("");
      setName("");
      setDescription("");
      if (app) onLinked(app);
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
      title="Link a project"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} disabled={!project} onClick={() => void link()}>
            Link project
          </Button>
        </>
      }
    >
      <p>
        An existing GitLab project becomes an app of its crew, with you as its contact. It gets an inbox of the project's issues and a board. Workbench
        doesn't deploy linked projects: their own pipeline does.
      </p>
      {error && <ErrorBanner message={error} />}
      {projects.error && <ErrorBanner message={projects.error} onRetry={projects.reload} />}
      {!projects.data && !projects.error && <Loading label="Loading projects" />}
      {projects.data && list.length === 0 && (
        <p className="muted">
          No project is ready to link. Connect the GitLab project under <Link to="/integrations">Integrations</Link> and give it a crew you maintain;
          it then shows up here.
        </p>
      )}
      {project && (
        <>
          <Field label="Project" hint="GitLab projects connected for a crew you maintain, not yet linked to an app.">
            {(id, hintId) => (
              <Select id={id} aria-describedby={hintId} value={project.id} onChange={(e) => setChosen(e.target.value)}>
                {list.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.target}
                  </option>
                ))}
              </Select>
            )}
          </Field>
          <Field label="App name (optional)" hint="3 to 40 lowercase letters, digits and dashes. Left empty, it is taken from the project.">
            {(id, hintId) => (
              <TextInput id={id} aria-describedby={hintId} value={name} onChange={(e) => setName(e.target.value)} placeholder={nameFromProject(project.target)} />
            )}
          </Field>
          <Field label="Description (optional)">
            {(id) => <TextArea id={id} rows={2} value={description} onChange={(e) => setDescription(e.target.value)} placeholder="One sentence on what the project is." />}
          </Field>
        </>
      )}
    </Dialog>
  );
}
