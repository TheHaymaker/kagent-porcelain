import { useState } from "react";
import { ShieldCheck } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { ActionKind, type KindPolicy } from "@/gen/workbench/v1/approvals_pb";
import type { PolicyCeiling } from "@/gen/workbench/v1/crews_pb";
import { KIND_LABEL, personName } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea } from "@/ui/Field";
import { ErrorBanner, Skeleton } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { RelativeTime } from "@/ui/RelativeTime";

const groupLabel = (g: string) => g.replace(/[-_]/g, " ").replace(/\b\w/, (c) => c.toUpperCase());
/** "Production deploy" → "production deploy", but "IAM change" keeps its acronym. */
const lowerKind = (k: ActionKind) => KIND_LABEL[k].replace(/^[A-Z](?![A-Z])/, (c) => c.toLowerCase());

/** The crew's policy ceiling: what it adds to the organisation's approval policy for its own bots. */
export function CrewPolicy({ crewId, canEdit }: { crewId: string; canEdit: boolean }) {
  const ceiling = useRpc(async (signal) => (await api.crews.getCrewPolicyCeiling({ crewId }, { signal })).ceiling, [crewId]);
  const org = useRpc(async (signal) => (await api.approvals.getPolicy({}, { signal })).kinds, []);
  const [open, setOpen] = useState(false);
  const c = ceiling.data;
  const empty = c && c.deniedTools.length === 0 && c.extraRules.length === 0 && c.overrides.length === 0 && !c.askEveryCall;

  return (
    <section aria-labelledby="ceiling-title" className="section">
      <div className="section-head">
        <h2 id="ceiling-title">Approval rules</h2>
        {canEdit && c && (
          <Button size="sm" variant="ghost" onClick={() => setOpen(true)}>
            Edit approval rules
          </Button>
        )}
      </div>
      <div className="banner banner-info">
        <ShieldCheck size={18} aria-hidden />
        <span>
          These rules can only make the organisation's approval policy <strong>stricter</strong> for this crew's bots: block tools, make more calls ask
          first, or narrow who may approve. It can never let anyone approve something the organisation's policy wouldn't, and Workbench refuses
          rules that try.
        </span>
      </div>
      {ceiling.error && <ErrorBanner message={ceiling.error} onRetry={ceiling.reload} />}
      {!c && ceiling.loading && <Skeleton lines={3} />}
      {c && (
        <div className="card ceiling">
          {empty ? (
            <p className="muted">No extra rules: the crew's bots follow the organisation's policy as it is.</p>
          ) : (
            <dl className="ceiling-list">
              {c.askEveryCall && (
                <div>
                  <dt>Every call asks</dt>
                  <dd>Even routine steps wait for a person, and no answer is remembered.</dd>
                </div>
              )}
              {c.deniedTools.length > 0 && (
                <div>
                  <dt>Never allowed</dt>
                  <dd className="chips-inline">
                    {c.deniedTools.map((t) => (
                      <code key={t} className="tool-chip">
                        {t}
                      </code>
                    ))}
                  </dd>
                </div>
              )}
              {c.extraRules.map((r, i) => (
                <div key={`rule-${i}`}>
                  <dt>Also asks as {lowerKind(r.kind)}</dt>
                  <dd className="chips-inline">
                    {r.tools.map((t) => (
                      <code key={t} className="tool-chip">
                        {t}
                      </code>
                    ))}
                  </dd>
                </div>
              ))}
              {c.overrides.map((o) => (
                <div key={`o-${o.kind}`}>
                  <dt>{KIND_LABEL[o.kind]}</dt>
                  <dd>
                    {o.approverGroups.length > 0 ? <>Only {o.approverGroups.map(groupLabel).join(" or ")} may approve.</> : null}
                    {o.requesterMayDecide === false ? " The person who asked may not approve it themselves." : null}
                  </dd>
                </div>
              ))}
            </dl>
          )}
          {c.updatedBy && (
            <p className="muted small">
              Last changed <RelativeTime at={c.updatedAt} /> by {personName(c.updatedBy)}
            </p>
          )}
        </div>
      )}
      {c && org.data && (
        <CeilingDialog
          key={`${open}`}
          crewId={crewId}
          ceiling={c}
          org={org.data}
          open={open}
          onClose={() => setOpen(false)}
          onSaved={(next) => {
            ceiling.setData(next);
            setOpen(false);
          }}
        />
      )}
    </section>
  );
}

interface RuleDraft {
  kind: ActionKind;
  tools: string;
}

interface OverrideDraft {
  on: boolean;
  noRequester: boolean;
  groups: string[];
}

const lines = (text: string) =>
  text
    .split(/[\n,]/)
    .map((t) => t.trim())
    .filter(Boolean);

/**
 * Edits the ceiling. Choices are limited to what narrows: approver groups come
 * from the organisation's own list for each kind, and "requesters may decide"
 * can only be turned off. The server checks again and says why if not.
 */
export function CeilingDialog({
  crewId,
  ceiling,
  org,
  open,
  onClose,
  onSaved,
}: {
  crewId: string;
  ceiling: PolicyCeiling;
  org: KindPolicy[];
  open: boolean;
  onClose: () => void;
  onSaved: (c: PolicyCeiling) => void;
}) {
  const toast = useToast();
  const alwaysAsk = org.filter((k) => k.kind !== ActionKind.ORDINARY && k.kind !== ActionKind.UNSPECIFIED);
  const [denied, setDenied] = useState(ceiling.deniedTools.join("\n"));
  const [askEvery, setAskEvery] = useState(ceiling.askEveryCall);
  const [rules, setRules] = useState<RuleDraft[]>(ceiling.extraRules.map((r) => ({ kind: r.kind, tools: r.tools.join(", ") })));
  const [overrides, setOverrides] = useState<Record<number, OverrideDraft>>(() =>
    Object.fromEntries(
      alwaysAsk.map((k) => {
        const o = ceiling.overrides.find((x) => x.kind === k.kind);
        return [k.kind, { on: !!o, noRequester: o?.requesterMayDecide === false, groups: o?.approverGroups.length ? [...o.approverGroups] : [...k.approverGroups] }];
      }),
    ),
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();

  const save = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const response = await api.crews.setCrewPolicyCeiling({
        crewId,
        ceiling: {
          deniedTools: lines(denied),
          askEveryCall: askEvery,
          // Not edited here yet (the dial tiles come with the Bot detail
          // screen); keep what the crew has.
          maxAutonomy: ceiling.maxAutonomy,
          extraRules: rules.filter((r) => lines(r.tools).length > 0).map((r) => ({ kind: r.kind, tools: lines(r.tools) })),
          overrides: alwaysAsk
            .filter((k) => overrides[k.kind]?.on)
            .map((k) => ({
              kind: k.kind,
              approverGroups: overrides[k.kind]!.groups,
              ...(overrides[k.kind]!.noRequester ? { requesterMayDecide: false } : {}),
            })),
        },
      });
      toast("Approval rules saved.", "success");
      onSaved(response.ceiling!);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  const setOverride = (kind: ActionKind, patch: Partial<OverrideDraft>) => setOverrides((all) => ({ ...all, [kind]: { ...all[kind]!, ...patch } }));

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title="Edit approval rules"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} onClick={() => void save()}>
            Save ceiling
          </Button>
        </>
      }
    >
      <p className="muted small">Everything here only narrows the organisation's policy for this crew's bots.</p>
      {error && <ErrorBanner message={error} />}
      <label className="radio">
        <input type="checkbox" checked={askEvery} onChange={(e) => setAskEvery(e.target.checked)} /> Every call asks first, routine ones too
      </label>
      <Field label="Tools the crew's bots may never call" hint="One per line; * matches anything, e.g. cloudrun_delete_*">
        {(id, hintId) => <TextArea id={id} aria-describedby={hintId} rows={3} className="mono" value={denied} onChange={(e) => setDenied(e.target.value)} />}
      </Field>
      <fieldset className="ceiling-fieldset">
        <legend className="field-label">Tools that also ask first</legend>
        {rules.map((r, i) => (
          <div key={i} className="ceiling-rule">
            <Select aria-label="Ask as" value={r.kind} onChange={(e) => setRules((all) => all.map((x, j) => (j === i ? { ...x, kind: Number(e.target.value) as ActionKind } : x)))}>
              {alwaysAsk.map((k) => (
                <option key={k.kind} value={k.kind}>
                  {KIND_LABEL[k.kind]}
                </option>
              ))}
            </Select>
            <input
              className="input mono"
              aria-label="Tool patterns"
              placeholder="bigquery_create_*"
              value={r.tools}
              onChange={(e) => setRules((all) => all.map((x, j) => (j === i ? { ...x, tools: e.target.value } : x)))}
            />
            <Button size="sm" variant="ghost" onClick={() => setRules((all) => all.filter((_, j) => j !== i))}>
              Remove
            </Button>
          </div>
        ))}
        <Button size="sm" onClick={() => setRules((all) => [...all, { kind: alwaysAsk[0]?.kind ?? ActionKind.NEW_SPEND, tools: "" }])}>
          Add a rule
        </Button>
      </fieldset>
      <fieldset className="ceiling-fieldset">
        <legend className="field-label">Who may approve</legend>
        {alwaysAsk.map((k) => {
          const o = overrides[k.kind]!;
          return (
            <div key={k.kind} className="ceiling-override">
              <label className="radio">
                <input type="checkbox" checked={o.on} onChange={(e) => setOverride(k.kind, { on: e.target.checked })} /> Narrow approvers for <strong>{lowerKind(k.kind)}</strong>
              </label>
              {o.on && (
                <div className="ceiling-override-body">
                  <p className="muted small">The organisation lets {k.approverGroups.map(groupLabel).join(" or ") || "nobody"} approve this. Keep some of them:</p>
                  {k.approverGroups.map((g) => (
                    <label key={g} className="radio">
                      <input
                        type="checkbox"
                        checked={o.groups.includes(g)}
                        onChange={(e) => setOverride(k.kind, { groups: e.target.checked ? [...o.groups, g] : o.groups.filter((x) => x !== g) })}
                      />{" "}
                      {groupLabel(g)}
                    </label>
                  ))}
                  {k.requesterMayDecide ? (
                    <label className="radio">
                      <input type="checkbox" checked={o.noRequester} onChange={(e) => setOverride(k.kind, { noRequester: e.target.checked })} /> The person who asked may not approve it themselves
                    </label>
                  ) : (
                    <p className="muted small">
                      <Badge>Already</Badge> the person who asked can't approve this themselves.
                    </p>
                  )}
                </div>
              )}
            </div>
          );
        })}
      </fieldset>
    </Dialog>
  );
}
