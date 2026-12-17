import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { Plus, Users } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { isPlatform } from "@/auth/roles";
import { CREW_ROLE_LABEL, PROVISION_LABEL, PROVISION_TONE, slugify } from "@/crews/labels";
import { CrewMemberKind, CrewProvisionState, CrewRole, type Crew } from "@/gen/workbench/v1/crews_pb";
import { money } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import { Meter } from "@/ui/Meter";
import { PageHeader } from "@/ui/PageHeader";
import { PiecesGuide } from "@/ui/PiecesGuide";
import { EmptyState, ErrorBanner, Skeleton, States } from "@/ui/States";
import { Tabs } from "@/ui/Tabs";

export function CrewsPage() {
  const { me } = useAuth();
  const platform = isPlatform(me);
  const [scope, setScope] = useState<"mine" | "all">("mine");
  const [createOpen, setCreateOpen] = useState(false);
  const crews = useRpc(async (signal) => (await api.crews.listCrews({ mine: scope === "mine" }, { signal })).crews, [scope]);

  return (
    <div className="page">
      <PageHeader
        title="Crews"
        description="A crew is a team of people and the bots that work for them. Each crew has its own secrets, tools and budget, and its bots can only use what the crew has been given."
        actions={
          platform && (
            <Button variant="primary" icon={<Plus size={16} />} onClick={() => setCreateOpen(true)}>
              New crew
            </Button>
          )
        }
      />
      <PiecesGuide />
      {platform && (
        <Tabs
          label="Which crews"
          idPrefix="crews"
          value={scope}
          onChange={setScope}
          items={[
            { key: "mine", label: "My crews" },
            { key: "all", label: "All crews" },
          ]}
        />
      )}
      <div id="crews-panel" role={platform ? "tabpanel" : undefined} aria-labelledby={platform ? `crews-tab-${scope}` : undefined}>
        <States
          rpc={crews}
          loading={<Skeleton shape="cards" count={4} label="Loading crews" />}
          errorTitle="Crews didn't load"
          isEmpty={(list) => list.length === 0}
          empty={
            <EmptyState icon={<Users size={22} />} title="You're not in a crew yet">
              Ask a platform engineer to add you or your directory group.
            </EmptyState>
          }
        >
          {(list) => (
            <ul className="card-grid">
              {list.map((crew) => (
                <li key={crew.id}>
                  <CrewTile crew={crew} />
                </li>
              ))}
            </ul>
          )}
        </States>
      </div>
      <CreateCrewDialog open={createOpen} onClose={() => setCreateOpen(false)} />
    </div>
  );
}

function CrewTile({ crew }: { crew: Crew }) {
  const budget = Number(crew.monthlyBudgetCents);
  return (
    <article className="card app-tile crew-tile">
      <div className="app-tile-head">
        <span className="app-icon" aria-hidden>
          <Users size={18} />
        </span>
        <div className="app-tile-title">
          <h2>
            <Link to={`/crews/${crew.id}`} className="stretched">
              {crew.name}
            </Link>
          </h2>
          <span className="muted small">
            <code>{crew.namespace}</code>
          </span>
        </div>
        {crew.callerRole !== CrewRole.UNSPECIFIED && <Badge tone={crew.callerRole === CrewRole.MAINTAINER ? "info" : "neutral"}>{CREW_ROLE_LABEL[crew.callerRole]}</Badge>}
      </div>
      {crew.description && <p className="app-tile-desc">{crew.description}</p>}
      {crew.provisionState !== CrewProvisionState.READY && (
        <p>
          <Badge tone={PROVISION_TONE[crew.provisionState]}>{PROVISION_LABEL[crew.provisionState]}</Badge>
        </p>
      )}
      <div className="crew-budget">
        {budget > 0 ? (
          <>
            <span className="small">
              <strong>{money(crew.spentCentsMtd)}</strong> <span className="muted">of {money(crew.monthlyBudgetCents)} this month</span>
            </span>
            <Meter value={Number(crew.spentCentsMtd)} max={budget} label={`${crew.name} budget used this month`} />
          </>
        ) : (
          <span className="muted small">No crew budget · {money(crew.spentCentsMtd)} this month</span>
        )}
      </div>
    </article>
  );
}

function CreateCrewDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const navigate = useNavigate();
  const [name, setName] = useState("");
  const [slug, setSlug] = useState("");
  const [slugTouched, setSlugTouched] = useState(false);
  const [description, setDescription] = useState("");
  const [groups, setGroups] = useState("");
  const [template, setTemplate] = useState("");
  const templates = useRpc(async (signal) => (await api.crews.listCrewTemplates({}, { signal })).templates, []);
  const chosen = templates.data?.find((t) => t.name === template);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const effectiveSlug = slugTouched ? slug : slugify(name);

  const submit = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const members = groups
        .split(/[\n,]/)
        .map((g) => g.trim())
        .filter(Boolean)
        .map((subject) => ({ kind: CrewMemberKind.GROUP, subject, role: CrewRole.MEMBER }));
      const { crew } = await api.crews.createCrew({ name: name.trim(), slug: effectiveSlug, description: description.trim(), members, template });
      onClose();
      navigate(`/crews/${crew!.id}`);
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
      title="New crew"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} disabled={!name.trim() || !effectiveSlug} onClick={() => void submit()}>
            Create crew
          </Button>
        </>
      }
    >
      <p className="muted small">
        Workbench gives the crew its own space to run bots, its own cloud account and its own model key, so its spend is tracked.
        You'll be its first maintainer.
      </p>
      {error && <ErrorBanner message={error} />}
      <Field label="Name">{(id) => <TextInput id={id} value={name} onChange={(e) => setName(e.target.value)} placeholder="e.g. Finance Systems" />}</Field>
      <Field label="Short name" hint={<>Its namespace will be <code>crew-{effectiveSlug || "…"}</code>. Lowercase letters, digits and hyphens.</>}>
        {(id, hintId) => (
          <TextInput
            id={id}
            aria-describedby={hintId}
            value={effectiveSlug}
            onChange={(e) => {
              setSlugTouched(true);
              setSlug(e.target.value);
            }}
          />
        )}
      </Field>
      {(templates.data?.length ?? 0) > 0 && (
        <Field label="Start from" hint={chosen ? `${chosen.description} Bots: ${chosen.bots.join(", ")}.` : "A crew with no bots yet."}>
          {(id, hintId) => (
            <Select id={id} aria-describedby={hintId} value={template} onChange={(e) => setTemplate(e.target.value)}>
              <option value="">An empty crew</option>
              {templates.data?.map((t) => (
                <option key={t.name} value={t.name}>
                  {t.title}
                </option>
              ))}
            </Select>
          )}
        </Field>
      )}
      <Field label="What the crew looks after (optional)">{(id) => <TextArea id={id} rows={2} value={description} onChange={(e) => setDescription(e.target.value)} />}</Field>
      <Field label="Directory groups to add as members (optional)" hint="One per line. Everyone in a group is a member.">
        {(id, hintId) => <TextArea id={id} aria-describedby={hintId} rows={2} value={groups} onChange={(e) => setGroups(e.target.value)} placeholder="finance-engineering" />}
      </Field>
    </Dialog>
  );
}
