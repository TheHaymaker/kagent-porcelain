import { useState } from "react";
import { Link } from "react-router";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { IntegrationStatus } from "@/gen/workbench/v1/integrations_pb";
import { isNotSetUp, KIND_LABEL } from "@/integrations/logic";
import { Dialog } from "@/ui/Dialog";
import { Field, Select } from "@/ui/Field";
import { ErrorBanner, Loading } from "@/ui/States";
import { SendSample } from "./parts";

/**
 * The Work items page's way to try the whole path without a real source:
 * pick an integration the person manages and send a sample event through it
 * (the same as the integration page's "Send a sample event").
 */
export function SampleItemDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  return (
    <Dialog open={open} onClose={onClose} title="Send a sample work item">
      {open && <SampleItemForm />}
    </Dialog>
  );
}

function SampleItemForm() {
  const list = useRpc(async (signal) => {
    try {
      const all = (await api.integrations.listIntegrations({ page: { pageSize: 200 } }, { signal })).integrations;
      return { integrations: all.filter((i) => i.canManage && i.status !== IntegrationStatus.DISABLED), notSetUp: false };
    } catch (err) {
      if (isNotSetUp(err)) return { integrations: [], notSetUp: true };
      throw err;
    }
  }, []);
  const [chosen, setChosen] = useState("");

  if (list.error) return <ErrorBanner message={list.error} onRetry={list.reload} />;
  if (!list.data) return <Loading label="Loading integrations" />;
  if (list.data.notSetUp)
    return (
      <p>
        Integrations aren't set up on this deployment, so there is no integration to send a sample through. A platform engineer turns them on in Workbench's configuration.
      </p>
    );
  const integrations = list.data.integrations;
  if (integrations.length === 0)
    return (
      <p>
        A sample goes through an integration, and you don't manage one that's on. A crew's maintainers and platform engineers send samples from{" "}
        <Link to="/integrations">Integrations</Link>, on the integration's page.
      </p>
    );
  const selected = integrations.find((i) => i.id === chosen) ?? integrations[0]!;
  return (
    <div className="stack">
      <p className="small">
        The sample is marked as one in its title and payload, goes through the integration's address check, the routing rules and its default bot like a real
        delivery, and is recorded in the activity log. Nothing is sent to the source.
      </p>
      <Field label="Integration">
        {(id) => (
          <Select id={id} value={selected.id} onChange={(e) => setChosen(e.target.value)}>
            {integrations.map((i) => (
              <option key={i.id} value={i.id}>
                {i.name} ({KIND_LABEL[i.kind]}
                {i.defaultBot ? `, default bot ${i.defaultBot}` : ""})
              </option>
            ))}
          </Select>
        )}
      </Field>
      <SendSample key={selected.id} integration={selected} size="md" />
    </div>
  );
}
