import { useState, type ReactNode } from "react";
import { Link, useParams } from "react-router";
import { Archive, ChevronDown, Copy, KeyRound, RefreshCw, Trash2, User, UserPlus, Users, Wrench } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { isPlatform } from "@/auth/roles";
import { NewBotDialog } from "@/bots/NewBotDialog";
import { DuplicateCrewDialog } from "@/crews/DuplicateCrewDialog";
import { CREW_ROLE_LABEL, memberName, PROVISION_LABEL, PROVISION_TONE } from "@/crews/labels";
import { CrewMemberKind, CrewProvisionState, CrewRole, type Crew, type CrewMember, type CrewToolGrant } from "@/gen/workbench/v1/crews_pb";
import { ReadinessKind } from "@/gen/workbench/v1/readiness_pb";
import { ReadinessPanel } from "@/readiness/ReadinessPanel";
import { CrewBotLimits } from "@/settings/CrewSettings";
import { fullTime, money, personName } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button, IconButton, ButtonLink } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import { Meter } from "@/ui/Meter";
import { DetailPending, ErrorBanner, Skeleton } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { AddIntegrationDialog } from "../integrations/AddIntegrationDialog";
import { CrewContents } from "./CrewContents";
import { CrewPolicy } from "./CrewPolicy";
import { CrewSessions } from "./CrewSessions";
import { CrewFlow } from "./CrewFlow";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { useConfirm } from "@/ui/useConfirm";
import { RelativeTime } from "@/ui/RelativeTime";

export function CrewDetailPage() {
  const { crewId = "" } = useParams();
  const { me } = useAuth();
  const toast = useToast();
  const confirm = useConfirm();
  const platform = isPlatform(me);
  const detail = useRpc(async (signal) => api.crews.getCrew({ id: crewId }, { signal }), [crewId]);
  const [budgetOpen, setBudgetOpen] = useState(false);
  const [grantsOpen, setGrantsOpen] = useState(false);
  const [addOpen, setAddOpen] = useState(false);
  const [duplicateOpen, setDuplicateOpen] = useState(false);
  const [newBotOpen, setNewBotOpen] = useState(false);
  const [addIntegrationOpen, setAddIntegrationOpen] = useState(false);
  const [added, setAdded] = useState(0);
  const [busy, setBusy] = useState<string>();

  if (!detail.data?.crew) return <DetailPending crumbs={[{ label: "Crews", to: "/crews" }, { label: "Crew" }]} what="crew" error={detail.error} onRetry={detail.reload} />;
  const crew = detail.data.crew;
  const maintainer = crew.callerRole === CrewRole.MAINTAINER || platform;
  const member = crew.callerRole !== CrewRole.UNSPECIFIED;

  const act = async (what: string, run: () => Promise<unknown>, done: string) => {
    setBusy(what);
    try {
      await run();
      toast(done, "success");
      detail.reload();
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(undefined);
    }
  };

  const groups = detail.data.members.filter((m) => m.kind === CrewMemberKind.GROUP);
  const people = detail.data.members.filter((m) => m.kind === CrewMemberKind.PERSON);

  return (
    <div className="page crew-detail">
      <Breadcrumbs items={[{ label: "Crews", to: "/crews" }, { label: crew.name }]} />
      <header className="page-header">
        <div className="app-detail-title">
          <span className="app-icon app-icon-lg" aria-hidden>
            <Users size={24} />
          </span>
          <div>
            <h1>{crew.name}</h1>
            <p className="page-desc">{crew.description}</p>
          </div>
        </div>
        <div className="page-actions">
          {member && <Badge tone={crew.callerRole === CrewRole.MAINTAINER ? "info" : "neutral"}>{`You're a ${CREW_ROLE_LABEL[crew.callerRole].toLowerCase()}`}</Badge>}
          <Badge tone={PROVISION_TONE[crew.provisionState]}>{PROVISION_LABEL[crew.provisionState]}</Badge>
          {crew.archived && <Badge>Archived</Badge>}
          {member && !crew.archived && (
            <ButtonLink to={`/crews/${crew.id}/secrets`} variant="ghost">
              <KeyRound size={16} aria-hidden />
              <span>Secrets</span>
            </ButtonLink>
          )}
          {maintainer && !crew.archived && (
            <ButtonLink to={`/crews/${crew.id}/factory`} variant="secondary">
              Set up a software factory
            </ButtonLink>
          )}
          {platform && !crew.archived && (
            <>
              <Button icon={<RefreshCw size={16} />} busy={busy === "provision"} onClick={() => void act("provision", () => api.crews.provisionCrew({ id: crew.id }), "Provisioning ran; every step is done.")}>
                Run set-up again
              </Button>
              <Button variant="ghost" icon={<Copy size={16} />} onClick={() => setDuplicateOpen(true)}>
                Duplicate
              </Button>
              <Button variant="ghost" icon={<Archive size={16} />} busy={busy === "archive"} onClick={async () => {
                  const yes = await confirm(`Archive ${crew.name}? Workbench stops granting anything through the crew at once, and its spending stops. Members can still read it.`, {
                    confirmLabel: "Archive crew",
                    tone: "danger",
                  });
                  if (yes) void act("archive", () => api.crews.archiveCrew({ id: crew.id }), `${crew.name} is archived.`);
                }}
              >
                Archive
              </Button>
            </>
          )}
        </div>
      </header>

      {crew.provisionState !== CrewProvisionState.READY && (
        <div className="banner banner-info" role="status">
          <RefreshCw size={18} aria-hidden />
          <span>
            {crew.provisionState === CrewProvisionState.FAILED
              ? `Setting up the crew's namespace and identities failed: ${crew.provisionError || "no reason given"}. A platform engineer can run it again.`
              : "The crew's namespace, service account and model key are still being set up. Bots can't run for the crew until that's done."}
          </span>
        </div>
      )}
      {platform && <DuplicateCrewDialog crew={crew} open={duplicateOpen} onClose={() => setDuplicateOpen(false)} />}
      <ReadinessPanel kind={ReadinessKind.CREW} id={crew.id} here={`/crews/${crew.id}`} />

      <CrewContents
        crew={crew}
        grants={detail.data.grants}
        member={member}
        maintainer={maintainer}
        refresh={added}
        onNewBot={() => setNewBotOpen(true)}
        onAddIntegration={() => setAddIntegrationOpen(true)}
      />

      <BudgetSection crew={crew} platform={platform} onChange={() => setBudgetOpen(true)} />

      <section aria-labelledby="members-title" className="section">
        <div className="section-head">
          <h2 id="members-title">Members</h2>
          {maintainer && !crew.archived && (
            <Button size="sm" icon={<UserPlus size={16} />} onClick={() => setAddOpen(true)}>
              Add member
            </Button>
          )}
        </div>
        <p className="muted small">Members see and steer the crew's conversations. Being a member never lets anyone approve: approvals go by role.</p>
        <div className="detail-grid">
          <MemberList title="Directory groups" icon={<Users size={16} />} members={groups} crewId={crew.id} canManage={maintainer && !crew.archived} onChanged={detail.reload} />
          <MemberList title="People" icon={<User size={16} />} members={people} crewId={crew.id} canManage={maintainer && !crew.archived} onChanged={detail.reload} />
        </div>
      </section>

      <GrantsSection grants={detail.data.grants} platform={platform && !crew.archived} onChange={() => setGrantsOpen(true)} />

      <CrewFlow
        crewId={crew.id}
        onAddIntegration={maintainer && !crew.archived ? () => setAddIntegrationOpen(true) : undefined}
        onNewBot={member && !crew.archived ? () => setNewBotOpen(true) : undefined}
      />

      <CrewBotLimits crewId={crew.id} />

      <CrewPolicy crewId={crew.id} canEdit={maintainer && !crew.archived} />

      <CrewSessions crew={crew} maintainer={maintainer} />

      <section aria-labelledby="about-title" className="section">
        <details className="version-detail">
          <summary>
            <h2 id="about-title" className="inline-h">
              Technical details
            </h2>{" "}
            <ChevronDown size={14} className="chev" aria-hidden />
          </summary>
          <dl className="kv">
            <div>
              <dt>Namespace</dt>
              <dd>
                <code>{crew.namespace}</code>
              </dd>
            </div>
            <div>
              <dt>Service account</dt>
              <dd className="wrap">{crew.gcpServiceAccount ? <code>{crew.gcpServiceAccount}</code> : "—"}</dd>
            </div>
            <div>
              <dt>Model key kept in</dt>
              <dd>{crew.litellmKeyRef ? <code>{crew.litellmKeyRef}</code> : "—"}</dd>
            </div>
            <div>
              <dt>Created</dt>
              <dd>
                {fullTime(crew.createdAt)} by {personName(crew.createdBy)}
              </dd>
            </div>
          </dl>
        </details>
      </section>

      <BudgetDialog crew={crew} open={budgetOpen} onClose={() => setBudgetOpen(false)} onSaved={detail.reload} />
      <GrantsDialog crewId={crew.id} grants={detail.data.grants} open={grantsOpen} onClose={() => setGrantsOpen(false)} onSaved={detail.reload} />
      <AddMemberDialog crewId={crew.id} open={addOpen} onClose={() => setAddOpen(false)} onSaved={detail.reload} />
      {newBotOpen && (
        <NewBotDialog
          open
          onClose={() => {
            setNewBotOpen(false);
            setAdded((n) => n + 1);
          }}
          crews={[crew]}
          crewId={crew.id}
        />
      )}
      <AddIntegrationDialog
        open={addIntegrationOpen}
        onClose={() => setAddIntegrationOpen(false)}
        platform={platform}
        crewId={crew.id}
        onAdded={() => setAdded((n) => n + 1)}
      />
    </div>
  );
}

function BudgetSection({ crew, platform, onChange }: { crew: Crew; platform: boolean; onChange: () => void }) {
  const budget = Number(crew.monthlyBudgetCents);
  const spent = Number(crew.spentCentsMtd);
  return (
    <section aria-labelledby="budget-title" className="section">
      <div className="section-head">
        <h2 id="budget-title">Budget</h2>
        {platform && !crew.archived && (
          <Button size="sm" variant="ghost" onClick={onChange}>
            Change budget
          </Button>
        )}
      </div>
      <div className="card stat">
        <span className="stat-label">Spent this month</span>
        <span className="stat-value">
          {money(crew.spentCentsMtd)}
          {budget > 0 && <span className="stat-of muted"> of {money(crew.monthlyBudgetCents)}</span>}
        </span>
        {budget > 0 ? (
          <>
            <Meter value={spent} max={budget} label="Crew budget used this month" />
            <span className="muted small">
              {spent >= budget
                ? "The budget is used up: the crew's bots stop until next month or a bigger budget."
                : `${money(budget - spent)} left. Bots stop when it runs out; people's own limits still apply.`}
            </span>
          </>
        ) : (
          <span className="muted small">No crew budget is set; only people's own limits apply.</span>
        )}
      </div>
      <BotSpendList crewId={crew.id} />
    </section>
  );
}

/** Each bot's spend this month (P0.7), from what the model gateway attributed to it, with its own cap. */
function BotSpendList({ crewId }: { crewId: string }) {
  const spend = useRpc(async (signal) => (await api.usage.listBotSpend({ crewId }, { signal })).bots, [crewId], { pollMs: 60000 });
  if (spend.error && !spend.data) return <ErrorBanner message={spend.error} onRetry={spend.reload} />;
  if (!spend.data) return <Skeleton shape="rows" count={3} label="Loading spend by bot" />;
  if (spend.data.length === 0) return <p className="muted small">The crew has no bots yet.</p>;
  return (
    <table className="table" aria-label="Spend by bot this month">
      <thead>
        <tr>
          <th scope="col">Bot</th>
          <th scope="col" className="num">
            This month
          </th>
          <th scope="col">Cap</th>
        </tr>
      </thead>
      <tbody>
        {spend.data.map((b) => (
          <tr key={b.botId}>
            <td>
              <Link to={`/bots/${b.botId}`}>{b.botName}</Link>
            </td>
            <td className="num">{money(b.spentCentsMtd)}</td>
            <td>
              {b.capCents > 0n ? money(b.capCents) : <span className="muted">None</span>}
              {b.atCap && (
                <>
                  {" "}
                  <Badge tone="warning">Cap reached</Badge>
                </>
              )}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function MemberList({
  title,
  icon,
  members,
  crewId,
  canManage,
  onChanged,
}: {
  title: string;
  icon: ReactNode;
  members: CrewMember[];
  crewId: string;
  canManage: boolean;
  onChanged: () => void;
}) {
  const toast = useToast();
  const confirm = useConfirm();
  return (
    <div className="card member-card">
      <h3 className="member-head">
        {icon} {title}
      </h3>
      {members.length === 0 && <p className="muted small">{title === "People" ? "No people yet." : "No directory groups yet."}</p>}
      <ul className="list compact">
        {members.map((m) => (
          <li key={`${m.kind}:${m.subject}`} className="list-row static">
            <span className="list-main">
              <span className="list-title">{memberName(m)}</span>
              <span className="list-sub">
                {m.kind === CrewMemberKind.PERSON && m.person?.email ? `${m.person.email} · ` : ""}added <RelativeTime at={m.addedAt} /> by {personName(m.addedBy)}
              </span>
            </span>
            <Badge tone={m.role === CrewRole.MAINTAINER ? "info" : "neutral"}>{CREW_ROLE_LABEL[m.role]}</Badge>
            {canManage && (
              <IconButton
                label={`Remove ${memberName(m)}`}
                onClick={async () => {
                  const yes = await confirm(`Remove ${memberName(m)} from the crew? They lose the crew's access at once. You can add them again.`, {
                    confirmLabel: "Remove",
                    tone: "danger",
                  });
                  if (!yes) return;
                  try {
                    await api.crews.removeCrewMember({ crewId, kind: m.kind, subject: m.subject });
                    toast(`Removed ${memberName(m)}.`, "success");
                    onChanged();
                  } catch (err) {
                    toast(friendlyError(err), "danger");
                  }
                }}
              >
                <Trash2 size={16} />
              </IconButton>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}

function GrantsSection({ grants, platform, onChange }: { grants: CrewToolGrant[]; platform: boolean; onChange: () => void }) {
  const byServer = new Map<string, string[]>();
  for (const g of grants) byServer.set(g.server, [...(byServer.get(g.server) ?? []), g.tool]);
  return (
    <section aria-labelledby="grants-title" className="section">
      <div className="section-head">
        <h2 id="grants-title">Tools the crew's bots may use</h2>
        {platform && (
          <Button size="sm" variant="ghost" icon={<Wrench size={16} />} onClick={onChange}>
            Change tools
          </Button>
        )}
      </div>
      {grants.length === 0 ? (
        <p className="muted">No tools yet. A platform engineer adds tools on the crew's page. Installing a connector from the Library doesn't add its tools.</p>
      ) : (
        <ul className="grant-list">
          {[...byServer.entries()].map(([server, tools]) => (
            <li key={server} className="grant">
              <code className="grant-server">{server}</code>
              <span className="grant-tools">
                {tools.includes("*") ? (
                  <Badge tone="info">Every tool</Badge>
                ) : (
                  tools.map((t) => (
                    <span key={t} className="tool-chip">
                      {t}
                    </span>
                  ))
                )}
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function BudgetDialog({ crew, open, onClose, onSaved }: { crew: Crew; open: boolean; onClose: () => void; onSaved: () => void }) {
  const [value, setValue] = useState(() => (Number(crew.monthlyBudgetCents) / 100).toString());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const save = async () => {
    const dollars = Number(value);
    if (!Number.isFinite(dollars) || dollars < 0) return setError("Enter an amount, or 0 for no crew budget.");
    setBusy(true);
    setError(undefined);
    try {
      await api.crews.setCrewBudget({ crewId: crew.id, monthlyCents: BigInt(Math.round(dollars * 100)) });
      onClose();
      onSaved();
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
      title="Crew budget"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} onClick={() => void save()}>
            Save budget
          </Button>
        </>
      }
    >
      {error && <ErrorBanner message={error} />}
      <Field label="Monthly budget (USD)" hint={`Spent so far this month: ${money(crew.spentCentsMtd)}. 0 means no crew budget.`}>
        {(id, hintId) => <TextInput id={id} aria-describedby={hintId} inputMode="decimal" value={value} onChange={(e) => setValue(e.target.value)} />}
      </Field>
    </Dialog>
  );
}

function GrantsDialog({ crewId, grants, open, onClose, onSaved }: { crewId: string; grants: CrewToolGrant[]; open: boolean; onClose: () => void; onSaved: () => void }) {
  const [text, setText] = useState(() => grants.map((g) => `${g.server}/${g.tool}`).join("\n"));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const save = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const next = text
        .split("\n")
        .map((l) => l.trim())
        .filter(Boolean)
        .map((l) => {
          const [server = "", tool = "*"] = l.split("/", 2);
          return { server: server.trim(), tool: tool.trim() || "*" };
        });
      await api.crews.setCrewToolGrants({ crewId, grants: next });
      onClose();
      onSaved();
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
      title="Tools the crew's bots may use"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} onClick={() => void save()}>
            Save tools
          </Button>
        </>
      }
    >
      <p className="muted small">Granting tools widens what the crew's bots can do. Calls still go through the approval policy and the crew's ceiling.</p>
      {error && <ErrorBanner message={error} />}
      <Field label="One per line: server/tool" hint="server/* grants every tool the server exposes.">
        {(id, hintId) => <TextArea id={id} aria-describedby={hintId} rows={6} className="mono" value={text} onChange={(e) => setText(e.target.value)} />}
      </Field>
    </Dialog>
  );
}

function AddMemberDialog({ crewId, open, onClose, onSaved }: { crewId: string; open: boolean; onClose: () => void; onSaved: () => void }) {
  const [kind, setKind] = useState<CrewMemberKind>(CrewMemberKind.GROUP);
  const [subject, setSubject] = useState("");
  const [role, setRole] = useState<CrewRole>(CrewRole.MEMBER);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const save = async () => {
    setBusy(true);
    setError(undefined);
    try {
      await api.crews.addCrewMember({ crewId, member: { kind, subject: subject.trim(), role } });
      setSubject("");
      onClose();
      onSaved();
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
      title="Add a member"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} disabled={!subject.trim()} onClick={() => void save()}>
            Add
          </Button>
        </>
      }
    >
      {error && <ErrorBanner message={error} />}
      <fieldset>
        <legend className="field-label">Add</legend>
        <label className="radio">
          <input type="radio" name="member-kind" checked={kind === CrewMemberKind.GROUP} onChange={() => setKind(CrewMemberKind.GROUP)} /> A directory group (everyone in it)
        </label>
        <label className="radio">
          <input type="radio" name="member-kind" checked={kind === CrewMemberKind.PERSON} onChange={() => setKind(CrewMemberKind.PERSON)} /> One person
        </label>
      </fieldset>
      <Field label={kind === CrewMemberKind.GROUP ? "Group name" : "Their Workbench ID or email"}>
        {(id) => <TextInput id={id} value={subject} onChange={(e) => setSubject(e.target.value)} placeholder={kind === CrewMemberKind.GROUP ? "finance-engineering" : "sam.ortiz@example.com"} />}
      </Field>
      <Field
        label="Role"
        hint="Maintainers add people, integrations and bots, set the crew's limits and approve connector deploys. Members use the crew's bots and conversations."
      >
        {(id, hintId) => (
          <Select id={id} aria-describedby={hintId} value={role} onChange={(e) => setRole(Number(e.target.value) as CrewRole)}>
            <option value={CrewRole.MEMBER}>Member</option>
            <option value={CrewRole.MAINTAINER}>Maintainer</option>
          </Select>
        )}
      </Field>
    </Dialog>
  );
}
