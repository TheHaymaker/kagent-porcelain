import { useRef, useState } from "react";
import { Link, useNavigate } from "react-router";
import { AlertTriangle, Bot as BotIcon, Plus, Upload } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { BotStatus } from "@/gen/workbench/v1/bots_pb";
import type { Crew } from "@/gen/workbench/v1/crews_pb";
import { personName, relativeTime } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea } from "@/ui/Field";
import { PageHeader } from "@/ui/PageHeader";
import { PiecesGuide } from "@/ui/PiecesGuide";
import { EmptyState, ErrorBanner, Skeleton, States } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { NewBotDialog } from "@/bots/NewBotDialog";
import { templateSummary } from "@/bots/logic";
import { BOT_STATUS_LABEL, BOT_STATUS_TONE } from "@/work/logic";
import { NONE } from "@/lib/words";

const STATUSES = [BotStatus.ACTIVE, BotStatus.PAUSED, BotStatus.DRAFT, BotStatus.RETIRED];

export function BotsPage() {
  const [status, setStatus] = useState<BotStatus>(BotStatus.UNSPECIFIED);
  const [crew, setCrew] = useState("");
  const [mine, setMine] = useState(false);
  const [importOpen, setImportOpen] = useState(false);
  const [newOpen, setNewOpen] = useState(false);
  const crews = useRpc(async (signal) => (await api.crews.listCrews({}, { signal })).crews, []);
  const bots = useRpc(async (signal) => (await api.bots.listBots({ status, crewId: crew, mine, page: { pageSize: 200 } }, { signal })).bots, [status, crew, mine], {
    pollMs: 30000,
  });
  const crewName = (id: string) => crews.data?.find((c) => c.id === id)?.name ?? id;
  const filtered = status !== BotStatus.UNSPECIFIED || !!crew || mine;
  const clearFilters = () => {
    setStatus(BotStatus.UNSPECIFIED);
    setCrew("");
    setMine(false);
  };

  return (
    <div className="page">
      <PageHeader
        title="Bots"
        description="A bot is a helper with one job, like sorting new issues. It works for a crew, uses only the tools the crew allows, and asks before it changes its own setup."
        actions={
          <>
            <Button variant="primary" icon={<Plus size={16} />} onClick={() => setNewOpen(true)}>
              New bot
            </Button>
            <Button icon={<Upload size={16} />} onClick={() => setImportOpen(true)}>
              Import a bot
            </Button>
          </>
        }
      />
      <PiecesGuide />
      <div className="filters" role="search" aria-label="Filter bots">
        <Field label="Status">
          {(id) => (
            <Select id={id} value={status} onChange={(e) => setStatus(Number(e.target.value) as BotStatus)}>
              <option value={BotStatus.UNSPECIFIED}>Any status</option>
              {STATUSES.map((s) => (
                <option key={s} value={s}>
                  {BOT_STATUS_LABEL[s]}
                </option>
              ))}
            </Select>
          )}
        </Field>
        <Field label="Crew">
          {(id) => (
            <Select id={id} value={crew} onChange={(e) => setCrew(e.target.value)}>
              <option value="">All crews</option>
              {crews.data?.map((c) => (
                <option key={c.id} value={c.id}>
                  {c.name}
                </option>
              ))}
            </Select>
          )}
        </Field>
        <label className="radio filters-check">
          <input type="checkbox" checked={mine} onChange={(e) => setMine(e.target.checked)} /> Only bots I own
        </label>
      </div>
      <States
        rpc={bots}
        loading={<Skeleton shape="rows" count={5} label="Loading bots" />}
        errorTitle="Bots didn't load"
        isEmpty={(items) => items.length === 0}
        empty={
          filtered ? (
            <EmptyState
              icon={<BotIcon size={22} />}
              title="No bots match these filters"
              action={
                <Button variant="secondary" onClick={clearFilters}>
                  Clear filters
                </Button>
              }
            />
          ) : (
            <EmptyState
              icon={<BotIcon size={22} />}
              title="No bots yet"
              action={
                <Button variant="primary" icon={<Plus size={16} />} onClick={() => setNewOpen(true)}>
                  New bot
                </Button>
              }
            >
              Start from a template. Bots arrive switched off, so nothing runs until you turn them on.
            </EmptyState>
          )
        }
      >
        {(items) => (
          <div className="table-wrap">
            <table className="table bots-table">
              <thead>
                <tr>
                  <th scope="col">Bot</th>
                  <th scope="col">Status</th>
                  <th scope="col">Crew</th>
                  <th scope="col">Last check</th>
                  <th scope="col">Last run</th>
                  <th scope="col">Owner</th>
                </tr>
              </thead>
              <tbody>
                {items.map((b) => (
                  <tr key={b.id}>
                    <td>
                      <Link to={`/bots/${b.id}`} className="table-title">
                        {b.spec?.displayName || b.name}
                      </Link>
                      <span className="muted small table-sub">{templateSummary(b.spec?.agent ?? "") ?? b.spec?.goal}</span>
                    </td>
                    <td>
                      <Badge tone={BOT_STATUS_TONE[b.status]}>{BOT_STATUS_LABEL[b.status]}</Badge>
                    </td>
                    <td>{b.crewId ? crewName(b.crewId) : <span className="muted">{NONE}</span>}</td>
                    <td>{b.lastHeartbeatAt ? relativeTime(b.lastHeartbeatAt) : <span className="muted">{b.spec?.heartbeat ? "Not yet" : "Doesn't check"}</span>}</td>
                    <td>{b.lastRunAt ? relativeTime(b.lastRunAt) : <span className="muted">Never</span>}</td>
                    <td>{personName(b.owner)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </States>
      <NewBotDialog open={newOpen} onClose={() => setNewOpen(false)} crews={crews.data ?? []} />
      <ImportBotDialog open={importOpen} onClose={() => setImportOpen(false)} crews={crews.data ?? []} />
    </div>
  );
}

/** A minimal bot definition, shaped like the seeds in agents/bots/seeds. */
const EXAMPLE_BOT = `apiVersion: workbench.dev/v1
kind: Bot
metadata:
  name: ticket-triager
  displayName: Ticket triager
spec:
  goal: Triage new tickets, suggest a priority and an owner, and say why.
  agent: crew-pilot/ticket-triager
  memoryScope: bot
`;

/**
 * Splits a definition error into its lead line and the problems the server
 * lists under it, one per "- " line.
 */
function definitionProblems(message: string): { lead: string; problems: string[] } {
  const [lead, ...rest] = message.split("\n- ");
  return { lead: (lead ?? "").trim(), problems: rest.map((p) => p.trim()).filter(Boolean) };
}

function ImportProblems({ message }: { message: string }) {
  const { lead, problems } = definitionProblems(message);
  if (problems.length === 0) return <ErrorBanner message={message} />;
  return (
    <div className="banner banner-danger" role="alert">
      <AlertTriangle size={18} aria-hidden />
      <div>
        <p>{lead.replace(/:$/, ".")} Fix these, then import again:</p>
        <ul className="import-problems">
          {problems.map((p) => (
            <li key={p} className="mono small">
              {p}
            </li>
          ))}
        </ul>
      </div>
    </div>
  );
}

function ImportBotDialog({ open, onClose, crews }: { open: boolean; onClose: () => void; crews: Crew[] }) {
  const navigate = useNavigate();
  const toast = useToast();
  const [document, setDocument] = useState("");
  const [crewId, setCrewId] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const fileRef = useRef<HTMLInputElement>(null);

  const submit = async () => {
    if (!document.trim()) {
      setError("Paste an exported bot, or choose its file.");
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      const res = await api.bots.importBot({ crewId, document });
      toast("Imported as a draft. Check it, then activate it.", "success");
      onClose();
      setDocument("");
      if (res.bot) navigate(`/bots/${res.bot.id}`);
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
      title="Import a bot"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} onClick={() => void submit()}>
            Import as draft
          </Button>
        </>
      }
    >
      <p className="muted small">
        An exported bot carries its definition and lesson references, never memory, transcripts or credentials. It arrives as a draft you own; nothing runs until
        you activate it.
      </p>
      {error && <ImportProblems message={error} />}
      <Field label="Crew">
        {(id) => (
          <Select id={id} value={crewId} onChange={(e) => setCrewId(e.target.value)}>
            <option value="">The crew in the document</option>
            {crews.map((c) => (
              <option key={c.id} value={c.id}>
                {c.name}
              </option>
            ))}
          </Select>
        )}
      </Field>
      <details className="import-example">
        <summary>See an example</summary>
        <p className="muted small">
          The least a bot needs: <code>apiVersion</code> <code>workbench.dev/v1</code>, <code>kind</code> <code>Bot</code>, a <code>metadata.name</code>, a{" "}
          <code>spec.goal</code> and the kagent Agent it runs as in <code>spec.agent</code>, as namespace/name.
        </p>
        <pre className="mono small">{EXAMPLE_BOT}</pre>
        <Button size="sm" variant="ghost" onClick={() => setDocument(EXAMPLE_BOT)}>
          Use this example
        </Button>
      </details>
      <Field label="Exported bot" hint="YAML or JSON, as Export produces it.">
        {(id, hintId) => (
          <TextArea id={id} rows={8} value={document} onChange={(e) => setDocument(e.target.value)} aria-describedby={hintId} className="mono" spellCheck={false} />
        )}
      </Field>
      <div>
        <input
          ref={fileRef}
          type="file"
          accept=".yaml,.yml,.json,text/yaml,application/json"
          className="sr-only"
          aria-label="Choose an exported bot file"
          onChange={(e) => {
            const file = e.target.files?.[0];
            if (file) void file.text().then(setDocument);
          }}
        />
        <Button size="sm" variant="ghost" icon={<Upload size={14} />} onClick={() => fileRef.current?.click()}>
          Choose a file
        </Button>
      </div>
    </Dialog>
  );
}
