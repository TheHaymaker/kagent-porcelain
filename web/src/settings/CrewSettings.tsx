import { useState } from "react";
import { Lock } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { StartRole, type CrewSettings } from "@/gen/workbench/v1/settings_pb";
import { useWorkspace } from "@/layout/Workspace";
import { fullTime, money, personName } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { ConfirmDialog } from "@/ui/ConfirmDialog";
import { Field, Select } from "@/ui/Field";
import { RadioTiles } from "@/ui/RadioTiles";
import { Skeleton, States } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { botsAbove, botsLabel, START_CHOICES, toggledModels } from "./logic";

/**
 * The crew part of Settings (P5.13): how far its bots may go on their own,
 * who may start them, the models they may run on (P0.11), the rules nobody
 * can change, and the model gateway.
 */
export function CrewSettingsSection() {
  const { crewId, crews } = useWorkspace();
  const crew = crews.find((c) => c.id === crewId);
  const rpc = useRpc(async (signal) => (await api.settings.getCrewSettings({ crewId }, { signal })).settings, [crewId], { enabled: !!crewId });
  if (!crewId) return null;
  return (
    <section className="section card" aria-labelledby="crew-settings-title">
      <h2 id="crew-settings-title">Crew: {crew?.name ?? "your crew"}</h2>
      <States rpc={rpc} loading={<Skeleton lines={4} label="Loading crew settings" />} errorTitle="Crew settings didn't load">
        {(s) => (s ? <CrewSettingsBody key={s.crewId} settings={s} reload={rpc.reload} /> : null)}
      </States>
    </section>
  );
}

/**
 * The same limits on the crew's own page, as "Bot limits" (T5-4), for the
 * crew the page shows rather than the one the rail has chosen.
 */
export function CrewBotLimits({ crewId }: { crewId: string }) {
  const rpc = useRpc(async (signal) => (await api.settings.getCrewSettings({ crewId }, { signal })).settings, [crewId]);
  return (
    <section className="section" aria-labelledby="bot-limits-title">
      <h2 id="bot-limits-title">Bot limits</h2>
      <p className="muted small">The most the crew's bots may do on their own, who may start them and the models they may use.</p>
      <States rpc={rpc} loading={<Skeleton lines={4} label="Loading bot limits" />} errorTitle="Bot limits didn't load">
        {(s) => (s ? <CrewSettingsBody key={s.crewId} settings={s} reload={rpc.reload} /> : null)}
      </States>
    </section>
  );
}

function CrewSettingsBody({ settings: initial, reload }: { settings: CrewSettings; reload: () => void }) {
  const [s, setS] = useState(initial);
  const [lowering, setLowering] = useState<string>();
  const [busy, setBusy] = useState(false);
  const toast = useToast();
  const readOnly = !s.callerMayEdit;

  const setCeiling = async (level: string) => {
    setBusy(true);
    try {
      const res = await api.settings.setCrewAutonomyCeiling({ crewId: s.crewId, maxAutonomy: level });
      if (res.settings) setS(res.settings);
      toast("Autonomy ceiling saved.", "success");
    } catch (err) {
      toast(friendlyError(err), "danger");
      reload();
    } finally {
      setBusy(false);
      setLowering(undefined);
    }
  };
  const pickCeiling = (level: string) => {
    if (level === s.maxAutonomy || busy) return;
    if (botsAbove(s.autonomy, level) > 0) setLowering(level);
    else void setCeiling(level);
  };
  const setStart = async (part: "singleItem" | "bulk", role: StartRole) => {
    const next = { singleItem: s.startPolicy?.singleItem ?? StartRole.MEMBERS, bulk: s.startPolicy?.bulk ?? StartRole.MAINTAINERS, [part]: role };
    setBusy(true);
    try {
      const res = await api.settings.setCrewStartPolicy({ crewId: s.crewId, startPolicy: next });
      if (res.settings) setS(res.settings);
      toast("Saved who may start the crew's bots.", "success");
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(false);
    }
  };

  const toggleModel = async (name: string, on: boolean) => {
    setBusy(true);
    try {
      const res = await api.settings.setCrewAllowedModels({ crewId: s.crewId, models: toggledModels(s.models, name, on) });
      if (res.settings) setS(res.settings);
      toast("Saved the models the crew's bots may use.", "success");
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(false);
    }
  };
  const stranded = s.models.filter((m) => !m.allowed && m.bots > 0);

  return (
    <>
      <h3>How far bots may go on their own</h3>
      <p className="muted">The highest autonomy any of the crew's bots may be set to.{readOnly && " Only the crew's maintainers change it."}</p>
      <RadioTiles
        label="Autonomy ceiling"
        value={s.maxAutonomy}
        readOnly={readOnly}
        onChange={pickCeiling}
        tiles={s.autonomy.map((t) => ({
          id: t.level,
          title: t.title,
          description: (
            <>
              {t.description} <span className="muted small">{botsLabel(t.bots)} set to this.</span>
            </>
          ),
        }))}
      />
      {s.updatedBy && (
        <p className="muted small">
          Last changed by {personName(s.updatedBy)} {fullTime(s.updatedAt)}
        </p>
      )}

      <h3>Who may start bots</h3>
      <div className="form-row">
        <Field label="On one work item">
          {(id) => (
            <Select id={id} disabled={readOnly || busy} value={s.startPolicy?.singleItem ?? StartRole.MEMBERS} onChange={(e) => void setStart("singleItem", Number(e.target.value))}>
              {START_CHOICES.map((c) => (
                <option key={c.role} value={c.role}>
                  {c.label}
                </option>
              ))}
            </Select>
          )}
        </Field>
        <Field label="On many items at once" hint="Never every member: bulk starts are for maintainers at least.">
          {(id) => (
            <Select id={id} disabled={readOnly || busy} value={s.startPolicy?.bulk ?? StartRole.MAINTAINERS} onChange={(e) => void setStart("bulk", Number(e.target.value))}>
              {START_CHOICES.filter((c) => c.role !== StartRole.MEMBERS).map((c) => (
                <option key={c.role} value={c.role}>
                  {c.label}
                </option>
              ))}
            </Select>
          )}
        </Field>
      </div>

      {s.models.length > 0 && (
        <>
          <h3 id="crew-models-title">Models bots may use</h3>
          <p className="muted">
            The organisation's model list. Untick a model to keep this crew's bots off it; the model gateway then refuses it for the crew's key too.
            {readOnly && " Only the crew's maintainers change it."}
          </p>
          <ul className="list compact" aria-labelledby="crew-models-title">
            {s.models.map((m) => (
              <li key={m.name} className="list-row static">
                <label className="list-main">
                  <span className="list-title">
                    <input
                      type="checkbox"
                      checked={m.allowed}
                      disabled={readOnly || busy || m.isDefault}
                      onChange={(e) => void toggleModel(m.name, e.target.checked)}
                    />{" "}
                    {m.name}
                  </span>
                  <span className="list-sub">
                    {m.isDefault ? "The default: a bot that names no model runs on it, so it is always allowed. " : ""}
                    {botsLabel(m.bots)} on it.
                  </span>
                </label>
                <Badge>{m.family}</Badge>
              </li>
            ))}
          </ul>
          {stranded.length > 0 && (
            <p role="status">
              <Badge tone="warning">Can't run</Badge> {botsLabel(stranded.reduce((n, m) => n + m.bots, 0))} set to {stranded.map((m) => m.name).join(", ")} can't run
              until someone changes their model or allows it again.
            </p>
          )}
        </>
      )}

      <h3>Rules nobody can change</h3>
      <ul className="list compact" aria-label="Rules nobody can change">
        {s.lockedRules.map((r) => (
          <li key={r.id} className="list-row static">
            <Lock size={16} className="muted" aria-hidden />
            <span className="list-main">
              <span className="list-title">{r.title}</span>
              <span className="list-sub">{r.description}</span>
            </span>
          </li>
        ))}
      </ul>

      <h3>Model gateway</h3>
      <p>
        <Badge tone={s.gateway?.enforced ? "success" : "warning"}>{s.gateway?.enforced ? "Metered" : "Not metered"}</Badge>{" "}
        {s.gateway?.summary}
        {s.gateway && s.gateway.monthlyBudgetCents > 0n && <> Budget: {money(s.gateway.monthlyBudgetCents)} a month.</>}
      </p>

      <ConfirmDialog
        open={!!lowering}
        title="Lower the autonomy ceiling?"
        confirmLabel="Lower it"
        tone="danger"
        onConfirm={() => (lowering ? setCeiling(lowering) : undefined)}
        onCancel={() => setLowering(undefined)}
      >
        <p>
          {botsLabel(botsAbove(s.autonomy, lowering ?? s.maxAutonomy))} set higher will keep that setting but can't run until someone lowers it.
        </p>
      </ConfirmDialog>
    </>
  );
}
