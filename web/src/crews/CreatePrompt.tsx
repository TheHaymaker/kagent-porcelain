import { useState } from "react";
import { Plus } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import type { CreateOffer } from "@/gen/workbench/v1/common_pb";
import type { CreateMissingResponse } from "@/gen/workbench/v1/crews_pb";
import { Button } from "@/ui/Button";
import { useToast } from "@/ui/Toast";
import { createdMessage, createQuestion } from "./createOffer";

/**
 * Asks before Workbench makes a crew or bot a routing rule, handoff or
 * integration names but does not exist (P1.24), on a readiness check or on
 * the waiting work item. Create is disabled, with the server's reason, for
 * someone who may not press it; the server checks again.
 */
export function CreatePrompt({
  offer,
  workItemId,
  crewName,
  onCreated,
}: {
  offer: CreateOffer;
  /** The waiting item: Create then routes it again and starts it. */
  workItemId?: string;
  crewName?: string;
  onCreated?: (res: CreateMissingResponse) => void;
}) {
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const create = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const res = await api.crews.createMissing(workItemId ? { workItemId } : { crew: offer.crew, bot: offer.bot, rule: offer.rule });
      toast(
        createdMessage({ newCrew: res.newCrew, bots: res.bots, skipped: res.skipped, crewSlug: res.crew?.slug ?? offer.crew, started: res.item?.status === "started" }),
        "success",
      );
      onCreated?.(res);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="create-prompt" data-testid="create-prompt">
      <p>{createQuestion(offer, crewName)}</p>
      <Button variant="primary" size="sm" icon={<Plus size={14} />} busy={busy} disabled={!offer.canCreate} onClick={() => void create()}>
        Create
      </Button>
      {!offer.canCreate && offer.whyNot && <p className="small muted">{offer.whyNot}</p>}
      {error && (
        <p className="small" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}
