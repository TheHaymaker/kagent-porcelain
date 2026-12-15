import { useState } from "react";
import { Link } from "react-router";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import type { Bot } from "@/gen/workbench/v1/bots_pb";
import { Button } from "@/ui/Button";
import { Select } from "@/ui/Field";
import { useToast } from "@/ui/Toast";

/**
 * "Make it the default bot" for a bot that nothing sends work (T5-5): one of
 * the crew's integrations the person may change hands this bot the work no
 * routing rule claims. It sets the integration's default bot, as the
 * integration's own page does.
 */
export function MakeDefaultBot({ bot, onDone }: { bot: Bot; onDone: () => void }) {
  const toast = useToast();
  const list = useRpc(async (signal) => (await api.integrations.listIntegrations({ crewId: bot.crewId }, { signal })).integrations, [bot.crewId], {
    enabled: !!bot.crewId,
  });
  const [picked, setPicked] = useState("");
  const [busy, setBusy] = useState(false);
  if (!bot.crewId || !list.data) return null;
  const mine = list.data.filter((i) => i.canManage && i.defaultBot !== bot.name);
  if (mine.length === 0) {
    return list.data.length === 0 ? (
      <p className="small muted">
        This crew has no integrations yet. <Link to="/integrations">Add one</Link> to send it work.
      </p>
    ) : null;
  }
  const target = mine.find((i) => i.id === picked) ?? mine[0]!;
  const save = async () => {
    setBusy(true);
    try {
      await api.integrations.updateIntegration({ id: target.id, updateMask: ["default_bot"], defaultBot: bot.name });
      toast(`It's now the default bot of ${target.name}.`, "success");
      onDone();
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="stack">
      <div className="row-actions">
        {mine.length > 1 && (
          <Select aria-label="Integration" value={target.id} onChange={(e) => setPicked(e.target.value)}>
            {mine.map((i) => (
              <option key={i.id} value={i.id}>
                {i.name}
              </option>
            ))}
          </Select>
        )}
        <Button size="sm" busy={busy} onClick={() => void save()}>
          {mine.length > 1 ? "Make it the default bot" : `Make it the default bot of ${target.name}`}
        </Button>
      </div>
      {target.defaultBot && (
        <p className="small muted">
          {target.name} sends its work to {target.defaultBot} now. This bot would take over.
        </p>
      )}
    </div>
  );
}
