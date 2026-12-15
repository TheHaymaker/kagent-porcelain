import { useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { Bot, BookOpen, Cpu, LayoutPanelTop, MessageSquarePlus, Plug, Plus, Search, Sparkles, Workflow } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useMyCrews } from "@/crews/labels";
import { LibraryEntryKind, LibraryScope, type LibraryEntry } from "@/gen/workbench/v1/library_pb";
import { KIND_LABEL, KIND_SECTION, LIB_SCOPE_LABEL, VERSION_STATUS_LABEL, VERSION_STATUS_TONE, whoMayUse } from "@/library/logic";
import { personName } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button, ButtonLink } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea, TextInput } from "@/ui/Field";
import { PageHeader } from "@/ui/PageHeader";
import { PiecesGuide } from "@/ui/PiecesGuide";
import { EmptyState, ErrorBanner, Skeleton, States } from "@/ui/States";
import { TabPanel, Tabs } from "@/ui/Tabs";
import { RelativeTime } from "@/ui/RelativeTime";

const KINDS = [LibraryEntryKind.AGENT, LibraryEntryKind.SKILL, LibraryEntryKind.MCP_SERVER, LibraryEntryKind.WORKFLOW, LibraryEntryKind.APP_VIEW];
// The sections, with the two people open most first (P4.7). Bots sit before
// Agents, because most people looking for a helper want a bot (T5-20); bots
// are published from their own page, so they aren't in KINDS.
const SECTIONS = [
  LibraryEntryKind.UNSPECIFIED,
  LibraryEntryKind.MCP_SERVER,
  LibraryEntryKind.SKILL,
  LibraryEntryKind.BOT,
  LibraryEntryKind.AGENT,
  LibraryEntryKind.WORKFLOW,
  LibraryEntryKind.APP_VIEW,
];
const SCOPE_CHIPS: { scope: LibraryScope; label: string }[] = [
  { scope: LibraryScope.UNSPECIFIED, label: "All" },
  { scope: LibraryScope.PERSONAL, label: "Mine" },
  { scope: LibraryScope.CREW, label: "My crews" },
  { scope: LibraryScope.ORGANISATION, label: "Everyone" },
];

export function KindIcon({ kind, size = 18 }: { kind: LibraryEntryKind; size?: number }) {
  switch (kind) {
    case LibraryEntryKind.AGENT:
      return <Cpu size={size} />;
    case LibraryEntryKind.BOT:
      return <Bot size={size} />;
    case LibraryEntryKind.SKILL:
      return <BookOpen size={size} />;
    case LibraryEntryKind.MCP_SERVER:
      return <Plug size={size} />;
    case LibraryEntryKind.WORKFLOW:
      return <Workflow size={size} />;
    default:
      return <LayoutPanelTop size={size} />;
  }
}

function kindFrom(raw: string | null): LibraryEntryKind {
  const n = Number(raw);
  return SECTIONS.includes(n) ? (n as LibraryEntryKind) : LibraryEntryKind.UNSPECIFIED;
}

export function LibraryPage() {
  // ?kind= opens one section, such as Connectors from a connector's trail.
  const [search] = useSearchParams();
  const [kind, setKind] = useState<LibraryEntryKind>(() => kindFrom(search.get("kind")));
  const [scope, setScope] = useState<LibraryScope>(LibraryScope.UNSPECIFIED);
  const [query, setQuery] = useState("");
  const [createKind, setCreateKind] = useState<LibraryEntryKind>();
  const crews = useMyCrews();
  const crewNames = new Map((crews.data ?? []).map((c) => [c.id, c.name]));
  const entries = useRpc(async (signal) => (await api.library.listLibraryEntries({ kind, scope, query: query.trim() }, { signal })).entries, [kind, scope, query]);

  return (
    <div className="page">
      <PageHeader
        title="Library"
        description="Ready-made connectors, skills, agents and workflows your crews can use. Installing one asks a crew maintainer to approve it before anything changes."
        actions={
          <Button variant="primary" icon={<Plus size={16} />} onClick={() => setCreateKind(LibraryEntryKind.SKILL)}>
            New entry
          </Button>
        }
      />
      <PiecesGuide />
      <Tabs
        label="Library sections"
        idPrefix="library"
        value={String(kind)}
        onChange={(k) => setKind(Number(k) as LibraryEntryKind)}
        items={SECTIONS.map((k) => ({ key: String(k), label: KIND_SECTION[k] }))}
      />
      <div className="toolbar library-toolbar">
        <div className="scope-chips" role="group" aria-label="Who it's for">
          {SCOPE_CHIPS.map((c) => (
            <button key={c.scope} type="button" className={`chip ${scope === c.scope ? "is-on" : ""}`} aria-pressed={scope === c.scope} onClick={() => setScope(c.scope)}>
              {c.label}
            </button>
          ))}
        </div>
        <div className="search">
          <Search size={16} aria-hidden />
          <label htmlFor="library-search" className="sr-only">
            Search the Library
          </label>
          <input id="library-search" className="input" type="search" placeholder="Search the Library" value={query} onChange={(e) => setQuery(e.target.value)} />
        </div>
      </div>
      <TabPanel idPrefix="library" value={String(kind)}>
        {kind === LibraryEntryKind.AGENT && (
          <p className="muted small">
            Agents are the programs bots run on. Most people want{" "}
            <Button variant="link" onClick={() => setKind(LibraryEntryKind.BOT)}>
              Bots
            </Button>
            .
          </p>
        )}
        <States
          rpc={entries}
          loading={<Skeleton shape="cards" count={4} label="Loading the Library" />}
          errorTitle="The Library didn't load"
          isEmpty={(items) => items.length === 0}
          empty={
            !query && scope === LibraryScope.UNSPECIFIED && kind === LibraryEntryKind.MCP_SERVER ? (
              <NoConnectors onAdd={() => setCreateKind(LibraryEntryKind.MCP_SERVER)} />
            ) : (
              <EmptyState icon={<BookOpen size={22} />} title={query ? "Nothing matches" : "Nothing here yet"}>
                {query
                  ? "Try a different search, or another kind or scope."
                  : kind === LibraryEntryKind.BOT
                    ? "A bot is published to the Library from its own page."
                    : "Add an entry, or wait for lessons to be drafted into skills."}
              </EmptyState>
            )
          }
        >
          {(items) => (
            <ul className="card-grid">
              {items.map((e) => (
                <li key={e.id}>
                  <EntryTile entry={e} crewName={crewNames.get(e.scopeId)} />
                </li>
              ))}
            </ul>
          )}
        </States>
      </TabPanel>
      {createKind !== undefined && <CreateEntryDialog initialKind={createKind} onClose={() => setCreateKind(undefined)} crews={crews.data ?? []} />}
    </div>
  );
}

/** The Connectors tab before there are any (T5-2): what a connector is, and the two ways to get one. */
function NoConnectors({ onAdd }: { onAdd: () => void }) {
  return (
    <EmptyState
      icon={<Plug size={22} />}
      title="No connectors yet"
      action={
        <div className="lesson-actions">
          <ButtonLink to="/" variant="primary" icon={<MessageSquarePlus size={16} aria-hidden />}>
            Ask for a connector
          </ButtonLink>
          <Button icon={<Plus size={16} />} onClick={onAdd}>
            Add one that already runs
          </Button>
        </div>
      }
    >
      A connector lets bots reach another system. To get one built, describe it in New goal, for example: let bots read open orders from our ERP. A crew maintainer
      approves it before it's used.
    </EmptyState>
  );
}

function EntryTile({ entry, crewName }: { entry: LibraryEntry; crewName?: string }) {
  const latest = entry.latestPublished;
  return (
    <article className="card app-tile">
      <div className="app-tile-head">
        <span className={`app-icon kind-icon kind-${entry.kind}`} aria-hidden>
          <KindIcon kind={entry.kind} />
        </span>
        <div className="app-tile-title">
          <h2>
            <Link to={`/library/${entry.id}`} className="stretched">
              {entry.name}
            </Link>
          </h2>
          <span className="muted small">
            {KIND_LABEL[entry.kind]} · {personName(entry.author)} · updated <RelativeTime at={entry.updatedAt} />
          </span>
        </div>
      </div>
      {entry.description && <p className="app-tile-desc">{entry.description}</p>}
      <div className="lesson-badges">
        <Badge>
          {entry.kind === LibraryEntryKind.MCP_SERVER
            ? whoMayUse(entry.scope, crewName).label
            : `${LIB_SCOPE_LABEL[entry.scope]}${entry.scope === LibraryScope.CREW && crewName ? ` · ${crewName}` : ""}`}
        </Badge>
        {latest ? (
          <Badge tone={VERSION_STATUS_TONE[latest.status]}>
            {VERSION_STATUS_LABEL[latest.status]} {latest.semver}
          </Badge>
        ) : (
          <Badge>Not published yet</Badge>
        )}
        {entry.promotedFromLessonId && (
          <Badge tone="info" icon={<Sparkles size={12} />}>
            From a lesson
          </Badge>
        )}
      </div>
    </article>
  );
}

function CreateEntryDialog({ initialKind, onClose, crews }: { initialKind: LibraryEntryKind; onClose: () => void; crews: { id: string; name: string }[] }) {
  const navigate = useNavigate();
  const [kind, setKind] = useState<LibraryEntryKind>(initialKind);
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [target, setTarget] = useState("personal:");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [scopeKey, scopeId] = target.split(":", 2) as [string, string];
  const scope = scopeKey === "crew" ? LibraryScope.CREW : scopeKey === "org" ? LibraryScope.ORGANISATION : LibraryScope.PERSONAL;
  const connector = kind === LibraryEntryKind.MCP_SERVER;

  const create = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const { entry } = await api.library.createLibraryEntry({ kind, name: name.trim(), description: description.trim(), scope, scopeId });
      onClose();
      navigate(`/library/${entry!.id}?new=1`);
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open
      onClose={onClose}
      title="New Library entry"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} disabled={!name.trim()} onClick={() => void create()}>
            Create entry
          </Button>
        </>
      }
    >
      <p className="muted small">An entry holds versions. You write the first version next; it stays a draft until you submit it for review.</p>
      {error && <ErrorBanner message={error} />}
      <Field label="Kind">
        {(id) => (
          <Select id={id} value={kind} onChange={(e) => setKind(Number(e.target.value) as LibraryEntryKind)}>
            {KINDS.map((k) => (
              <option key={k} value={k}>
                {KIND_LABEL[k]}
              </option>
            ))}
          </Select>
        )}
      </Field>
      <Field label="Name" hint="Lowercase letters, digits and hyphens, e.g. invoice-triage.">
        {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={name} onChange={(e) => setName(e.target.value)} />}
      </Field>
      <Field label="What it does">{(id) => <TextArea id={id} rows={2} value={description} onChange={(e) => setDescription(e.target.value)} />}</Field>
      <Field
        label={connector ? "Who may use it" : "Who it's for"}
        hint={
          connector
            ? `${whoMayUse(scope).detail} You can change this until a version is sent for review.`
            : scope === LibraryScope.ORGANISATION
              ? "Publishing to the whole organisation is reviewed by the platform team."
              : "Publishing is still reviewed."
        }
      >
        {(id, hintId) => (
          <Select id={id} aria-describedby={hintId} value={target} onChange={(e) => setTarget(e.target.value)}>
            <option value="personal:">{connector ? whoMayUse(LibraryScope.PERSONAL).label : "Just me"}</option>
            {crews.map((c) => (
              <option key={c.id} value={`crew:${c.id}`}>
                {connector ? whoMayUse(LibraryScope.CREW, c.name).label : `Crew: ${c.name}`}
              </option>
            ))}
            <option value="org:">{connector ? whoMayUse(LibraryScope.ORGANISATION).label : "The whole organisation"}</option>
          </Select>
        )}
      </Field>
    </Dialog>
  );
}
