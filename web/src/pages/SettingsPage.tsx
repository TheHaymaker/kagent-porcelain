import { useEffect, useState } from "react";
import { Link2, Trash2 } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { REMEMBER_LABEL, describeCall, humanGroup } from "@/approvals/logic";
import { Channel, NotificationKind, type Preference } from "@/gen/workbench/v1/notifications_pb";
import { fullTime, personName } from "@/lib/format";
import { humanToolName } from "@/lib/tools";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, Skeleton, States } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { CrewSettingsSection } from "@/settings/CrewSettings";
import { MODE_HINT, useWorkspace } from "@/layout/Workspace";
import { useConfirm } from "@/ui/useConfirm";

const KINDS: { kind: NotificationKind; label: string }[] = [
  { kind: NotificationKind.APPROVAL_NEEDED, label: "Someone needs my approval" },
  { kind: NotificationKind.INPUT_NEEDED, label: "Someone in a conversation has a question" },
  { kind: NotificationKind.APPROVAL_DECIDED, label: "My request was approved or refused" },
  { kind: NotificationKind.TASK_FINISHED, label: "A goal finished" },
  { kind: NotificationKind.TASK_FAILED, label: "A goal stopped with a problem" },
  { kind: NotificationKind.APP_PROMOTED, label: "An app went live" },
  { kind: NotificationKind.LIMIT_REACHED, label: "I'm near a spending limit" },
];
const CHANNELS: { channel: Channel; label: string }[] = [
  { channel: Channel.IN_APP, label: "In Workbench" },
  { channel: Channel.EMAIL, label: "Email" },
  { channel: Channel.TEAMS, label: "Teams" },
  { channel: Channel.MOBILE_PUSH, label: "Phone" },
];

export function SettingsPage() {
  const { me } = useAuth();
  const { mode } = useWorkspace();
  return (
    <div className="page settings">
      <PageHeader title="Settings" />
      <section className="section card" aria-labelledby="you-title">
        <h2 id="you-title">You</h2>
        <p>
          <strong>{personName(me?.person)}</strong> <span className="muted">{me?.person?.email}</span>
        </p>
        <div className="chips">
          {me?.groups.map((g) => (
            <Badge key={g}>{humanGroup(g)}</Badge>
          ))}
        </div>
        <p className="muted small">
          You're in {mode === "maker" ? "Maker" : "Engineer"} mode. {MODE_HINT} Switch at the top of the menu.
        </p>
      </section>
      {/* How far a crew's bots may go is an engineer's setting; Maker mode keeps this page to the person's own choices. */}
      {mode === "engineer" && <CrewSettingsSection />}
      <Identities />
      <Remembered />
      <Preferences />
    </div>
  );
}

function Identities() {
  const list = useRpc(async (signal) => (await api.identity.listLinkedIdentities({}, { signal })).identities, []);
  const toast = useToast();
  const confirm = useConfirm();
  return (
    <section className="section card" aria-labelledby="ids-title">
      <h2 id="ids-title">Linked accounts</h2>
      <p className="muted">Accounts that act as you in Workbench — for example in Microsoft Teams or on your phone. To link one, sign in to Workbench from that app.</p>
      <States
        rpc={list}
        loading={<Skeleton lines={2} label="Loading linked accounts" />}
        errorTitle="Linked accounts didn't load"
        isEmpty={(items) => items.length === 0}
        empty={<p className="muted small">No linked accounts.</p>}
      >
        {(items) => (
          <ul className="list compact">
            {items.map((id) => (
              <li key={`${id.issuer}/${id.subject}`} className="list-row static">
                <Link2 size={16} className="muted" aria-hidden />
                <span className="list-main">
                  <span className="list-title">{id.displayHint || id.issuer}</span>
                  <span className="list-sub">Linked {fullTime(id.linkedAt)}</span>
                </span>
                <Button
                  size="sm"
                  variant="ghost"
                  icon={<Trash2 size={16} />}
                  aria-label={`Unlink ${id.displayHint || id.issuer}`}
                  onClick={async () => {
                    const yes = await confirm(`Unlink ${id.displayHint || id.issuer}? You can no longer sign in to Workbench with it. You can link it again later.`, {
                      confirmLabel: "Unlink",
                      tone: "danger",
                    });
                    if (!yes) return;
                    try {
                      await api.identity.unlinkIdentity({ issuer: id.issuer, subject: id.subject });
                      toast(`Unlinked ${id.displayHint || id.issuer}.`, "success");
                      list.reload();
                    } catch (err) {
                      toast(friendlyError(err), "danger");
                    }
                  }}
                >
                  Unlink
                </Button>
              </li>
            ))}
          </ul>
        )}
      </States>
    </section>
  );
}

function Remembered() {
  const list = useRpc(async (signal) => (await api.approvals.listRememberedAnswers({}, { signal })).answers, []);
  const toast = useToast();
  // Maker mode names each step in plain words, not by its tool.
  const maker = useWorkspace().mode === "maker";
  const stepName = (tool: string) => (maker ? describeCall(tool, undefined) : humanToolName(tool));
  return (
    <section className="section card" aria-labelledby="rem-title">
      <h2 id="rem-title">Remembered answers</h2>
      <p className="muted">When you choose “Always” on an approval, it's kept here. Forget one to be asked again.</p>
      <States
        rpc={list}
        loading={<Skeleton lines={2} label="Loading remembered answers" />}
        errorTitle="Remembered answers didn't load"
        isEmpty={(items) => items.length === 0}
        empty={<EmptyState title="Nothing remembered" />}
      >
        {(items) => (
          <ul className="list compact">
            {items.map((a) => (
              <li key={a.id} className="list-row static">
                <span className="list-main">
                  <span className="list-title">
                    {a.approved ? "Allow" : "Refuse"} “{stepName(a.toolName)}”
                  </span>
                  <span className="list-sub">
                    {REMEMBER_LABEL[a.scope]} · {fullTime(a.createdAt)}
                  </span>
                </span>
                <Button
                  size="sm"
                  variant="ghost"
                  aria-label={`Forget the answer for “${stepName(a.toolName)}”`}
                  onClick={async () => {
                    try {
                      await api.approvals.forgetRememberedAnswer({ id: a.id });
                      toast("Forgotten. Workbench asks again next time.", "success");
                      list.reload();
                    } catch (err) {
                      toast(friendlyError(err), "danger");
                    }
                  }}
                >
                  Forget
                </Button>
              </li>
            ))}
          </ul>
        )}
      </States>
    </section>
  );
}

function Preferences() {
  const prefs = useRpc(async (signal) => (await api.notifications.getPreferences({}, { signal })).preferences, []);
  const [draft, setDraft] = useState<Map<NotificationKind, Set<Channel>>>(new Map());
  const [saving, setSaving] = useState(false);
  const toast = useToast();
  useEffect(() => {
    if (prefs.data) setDraft(new Map(prefs.data.map((p) => [p.kind, new Set(p.channels)])));
  }, [prefs.data]);

  const toggle = (kind: NotificationKind, channel: Channel) =>
    setDraft((prev) => {
      const next = new Map(prev);
      const set = new Set(next.get(kind) ?? []);
      if (set.has(channel)) set.delete(channel);
      else set.add(channel);
      next.set(kind, set);
      return next;
    });

  const save = async () => {
    setSaving(true);
    try {
      const preferences: Omit<Preference, "$typeName">[] = KINDS.map(({ kind }) => ({ kind, channels: [...(draft.get(kind) ?? [])] }));
      await api.notifications.setPreferences({ preferences });
      toast("Notification settings saved.", "success");
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setSaving(false);
    }
  };

  return (
    <section className="section card" aria-labelledby="prefs-title">
      <h2 id="prefs-title">Notifications</h2>
      {/* Not drawn until loaded: an unticked table could be saved over the real settings. */}
      <States rpc={prefs} loading={<Skeleton lines={4} label="Loading notification settings" />} errorTitle="Notification settings didn't load">
        {() => (
          <>
            <div className="table-wrap">
              <table className="table prefs">
                <caption className="sr-only">Where to tell you about each kind of event</caption>
                <thead>
                  <tr>
                    <th scope="col">Tell me when…</th>
                    {CHANNELS.map((c) => (
                      <th key={c.channel} scope="col">
                        {c.label}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {KINDS.map(({ kind, label }) => (
                    <tr key={kind}>
                      <th scope="row">{label}</th>
                      {CHANNELS.map((c) => (
                        <td key={c.channel}>
                          <input
                            type="checkbox"
                            aria-label={`${label}: ${c.label}`}
                            checked={draft.get(kind)?.has(c.channel) ?? false}
                            onChange={() => toggle(kind, c.channel)}
                          />
                        </td>
                      ))}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <div>
              <Button variant="primary" busy={saving} onClick={() => void save()}>
                Save
              </Button>
            </div>
          </>
        )}
      </States>
    </section>
  );
}
