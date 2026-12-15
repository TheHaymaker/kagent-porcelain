import { BOTS_NEVER } from "@/lib/words";
import { useMemo, useState } from "react";
import { useNavigate } from "react-router";
import { create } from "@bufbuild/protobuf";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { ToolGrantSchema, type BotTemplate } from "@/gen/workbench/v1/bots_pb";
import type { Crew } from "@/gen/workbench/v1/crews_pb";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextInput } from "@/ui/Field";
import { ErrorBanner, Skeleton } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { agentInCrew, allowedSelection, AUTONOMY_LABEL, clampAutonomy, grantsOf, levelsWithin, rank, templateSummary, toolOptions, type Grant } from "./logic";
import { ToolPicker } from "./ToolPicker";

const NAME = /^[a-z][a-z0-9-]{1,38}[a-z0-9]$/;

/**
 * New bot from a template (ADR 0020 section 4): pick one of the seeds,
 * name it, choose its crew and how far it goes on its own within the crew's
 * ceiling, and pick its tools from the crew's grants. It is made with
 * CreateBot, as a draft, running as the template's Agent in the crew's
 * namespace.
 */
export function NewBotDialog({ open, onClose, crews, crewId: initialCrewId }: { open: boolean; onClose: () => void; crews: Crew[]; crewId?: string }) {
  const navigate = useNavigate();
  const toast = useToast();
  const templates = useRpc(async (signal) => api.bots.listBotTemplates({}, { signal }), [], { enabled: open });
  const [picked, setPicked] = useState<BotTemplate>();
  const [name, setName] = useState("");
  const [crewId, setCrewId] = useState(initialCrewId ?? "");
  const [autonomy, setAutonomy] = useState("suggest");
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [added, setAdded] = useState<Grant[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();

  const crew = useRpc(
    async (signal) => {
      const [detail, ceiling] = await Promise.all([
        api.crews.getCrew({ id: crewId }, { signal }),
        api.crews.getCrewPolicyCeiling({ crewId }, { signal }).catch(() => undefined),
      ]);
      return { crew: detail.crew, grants: detail.grants, ceiling: ceiling?.ceiling?.maxAutonomy ?? "" };
    },
    [crewId],
    { enabled: open && !!crewId },
  );
  const toolAutonomy = useMemo(() => templates.data?.toolAutonomy ?? {}, [templates.data]);
  const known = useMemo(() => [...(picked?.spec?.toolGrants ?? []).map((g) => ({ server: g.server, tools: [...g.tools] })), ...added], [picked, added]);
  const options = useMemo(() => toolOptions(crew.data?.grants ?? [], known, toolAutonomy), [crew.data, known, toolAutonomy]);
  const ceiling = crew.data?.ceiling ?? "";

  // When the template or the crew changes, start over: the template's level
  // within the crew's ceiling, and those of its tools the crew allows.
  const [shaped, setShaped] = useState("");
  const shapeKey = `${picked?.name ?? ""}|${crewId}|${crew.data ? "loaded" : ""}`;
  if (picked && crew.data && shaped !== shapeKey) {
    const level = clampAutonomy(picked.spec?.autonomy ?? "suggest", ceiling);
    setShaped(shapeKey);
    setAutonomy(level);
    setSelected(allowedSelection(options, picked.spec?.toolGrants ?? [], level));
  }

  const choose = (tpl: BotTemplate) => {
    setPicked(tpl);
    setName(tpl.name);
    setAdded([]);
    setError(undefined);
  };
  const changeAutonomy = (level: string) => {
    setAutonomy(level);
    // Tools above the new level go: the server refuses them.
    const kept = new Set(selected);
    for (const s of options) for (const t of s.tools) if (t.needs && rank(t.needs) > rank(level)) kept.delete(`${s.server}/${t.tool}`);
    setSelected(kept);
  };
  const close = () => {
    setPicked(undefined);
    setCrewId("");
    setShaped("");
    setError(undefined);
    onClose();
  };

  const submit = async () => {
    if (!picked?.spec) return;
    if (!NAME.test(name)) {
      setError("The name is 3 to 40 lowercase letters, digits and dashes, starting with a letter.");
      return;
    }
    if (!crew.data?.crew) {
      setError("Choose the crew the bot works for.");
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      const res = await api.bots.createBot({
        crewId,
        name,
        spec: {
          ...picked.spec,
          agent: agentInCrew(picked.spec.agent, crew.data.crew.namespace),
          autonomy,
          toolGrants: grantsOf(options, selected).map((g) => create(ToolGrantSchema, g)),
          // Which work a bot takes is computed now (decision 16); the old field is no longer written.
          triggers: [],
        },
      });
      toast("Bot created. It isn't turned on yet: turn it on, then give it work by making it an integration's default bot.", "success");
      close();
      if (res.bot) navigate(`/bots/${res.bot.id}`);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  // Why "Make the bot" is greyed out, said under it (T5-12).
  const blocked = !picked ? "Pick a template to continue." : !crewId ? "Choose a crew to continue." : "";
  const ceilingName = ceiling ? ceiling.charAt(0).toUpperCase() + ceiling.slice(1) : "Draft";
  return (
    <Dialog
      open={open}
      onClose={close}
      title="New bot"
      footer={
        <>
          {blocked && (
            <span id="new-bot-blocked" className="small muted dialog-footer-hint">
              {blocked}
            </span>
          )}
          <Button variant="ghost" onClick={close}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} disabled={!!blocked} aria-describedby={blocked ? "new-bot-blocked" : undefined} onClick={() => void submit()}>
            Make the bot
          </Button>
        </>
      }
    >
      <p className="muted small">Pick a template. You can change its name, tools and how far it goes on its own later. It arrives turned off: turn it on before an integration can send it work.</p>
      {templates.error && <ErrorBanner message={templates.error} onRetry={templates.reload} />}
      {templates.loading && !templates.data && <Skeleton lines={3} />}
      {templates.data && (
        <ul className="template-list" aria-label="Templates">
          {templates.data.templates.map((t) => (
            <li key={t.name}>
              <button type="button" className="template-card" aria-pressed={picked?.name === t.name} onClick={() => choose(t)}>
                <strong>{t.spec?.displayName || t.name}</strong>
                <span className="muted small">{templateSummary(t.name) ?? t.spec?.goal}</span>
              </button>
            </li>
          ))}
        </ul>
      )}
      {picked && (
        <>
          {error && <ErrorBanner message={error} />}
          {templateSummary(picked.name) && picked.spec?.goal && (
            <details>
              <summary className="small">Instructions</summary>
              <p className="small">{picked.spec.goal}</p>
            </details>
          )}
          <div className="form-row">
            <Field label="Name" hint="Lowercase letters, digits and dashes; unique in the crew.">
              {(id, hintId) => <TextInput id={id} value={name} onChange={(e) => setName(e.target.value)} aria-describedby={hintId} />}
            </Field>
            <Field label="Crew">
              {(id) => (
                <Select id={id} value={crewId} onChange={(e) => setCrewId(e.target.value)}>
                  <option value="">Choose a crew</option>
                  {crews
                    .filter((c) => !c.archived)
                    .map((c) => (
                      <option key={c.id} value={c.id}>
                        {c.name}
                      </option>
                    ))}
                </Select>
              )}
            </Field>
          </div>
          {crew.error && <ErrorBanner message={crew.error} onRetry={crew.reload} />}
          {crewId && crew.data && (
            <>
              <Field
                label="How far it goes on its own"
                hint={`The crew allows up to ${ceilingName}. ${BOTS_NEVER} A crew maintainer can raise the most a bot may do.`}
              >
                {(id, hintId) => (
                  <Select id={id} value={autonomy} onChange={(e) => changeAutonomy(e.target.value)} aria-describedby={hintId}>
                    {levelsWithin(ceiling).map((l) => (
                      <option key={l} value={l}>
                        {AUTONOMY_LABEL[l]}
                      </option>
                    ))}
                  </Select>
                )}
              </Field>
              <p className="small muted">
                It runs on the {picked.spec?.displayName || picked.name} template's agent, the program that does the thinking.
              </p>
              <ToolPicker
                options={options}
                selected={selected}
                onChange={setSelected}
                autonomy={autonomy}
                onAddTool={(server, tool) => {
                  setAdded((a) => [...a, { server, tools: [tool] }]);
                  setSelected((s) => new Set(s).add(`${server}/${tool}`));
                }}
              />
            </>
          )}
        </>
      )}
    </Dialog>
  );
}
