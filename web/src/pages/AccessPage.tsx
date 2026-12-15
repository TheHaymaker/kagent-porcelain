import { useState } from "react";
import { KeyRound, Plus, TriangleAlert } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import {
  AccessScope,
  AccessTokenKind,
  AccessTokenStatus,
  type AccessToken,
  type CrewRef,
} from "@/gen/workbench/v1/access_pb";
import { fullTime, relativeTime, type Tone } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { ConfirmDialog } from "@/ui/ConfirmDialog";
import { CopyButton } from "@/ui/CopyButton";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextInput } from "@/ui/Field";
import { PageHeader } from "@/ui/PageHeader";
import { RadioTiles } from "@/ui/RadioTiles";
import { EmptyState, ErrorState, Skeleton } from "@/ui/States";
import { Tabs } from "@/ui/Tabs";
import { useToast } from "@/ui/Toast";
import { RelativeTime } from "@/ui/RelativeTime";

type Client = "claude" | "cursor" | "vscode" | "other";

const CLIENTS: { key: Client; label: string }[] = [
  { key: "claude", label: "Claude Code" },
  { key: "cursor", label: "Cursor" },
  { key: "vscode", label: "VS Code" },
  { key: "other", label: "Other" },
];

const TOKEN = "<your token>";

/** What to paste into each client. Sign-in through wb where the client can run a helper; a token otherwise. */
export function clientSnippet(client: Client, endpoint: string): { where: string; text: string; note: string } {
  const headers = { Authorization: `Bearer ${TOKEN}`, "X-Workbench-Surface": "mcp" };
  switch (client) {
    case "claude":
      return {
        where: ".mcp.json in your project, or ~/.claude.json",
        text: JSON.stringify({ mcpServers: { workbench: { type: "http", url: endpoint, headersHelper: "wb token --header-json" } } }, null, 2),
        note: "Claude Code asks wb for a fresh sign-in each time, so nothing secret is saved in the file. Sign in once with the command below.",
      };
    case "cursor":
      return {
        where: ".cursor/mcp.json in your project, or ~/.cursor/mcp.json",
        text: JSON.stringify({ mcpServers: { workbench: { url: endpoint, headers } } }, null, 2),
        note: "Cursor can't ask wb for a sign-in, so it needs a personal token. Make one below and put it where the snippet says.",
      };
    case "vscode":
      return {
        where: ".vscode/mcp.json in your project",
        text: JSON.stringify({ servers: { workbench: { type: "http", url: endpoint, headers } } }, null, 2),
        note: "VS Code needs a personal token. Make one below and put it where the snippet says.",
      };
    default:
      return {
        where: "your client's HTTP MCP server settings",
        text: `URL: ${endpoint}\nHeader: Authorization: Bearer ${TOKEN}\nHeader: X-Workbench-Surface: mcp`,
        note: "Any client that speaks MCP over streamable HTTP works. Give it this address and a personal token as a bearer header.",
      };
  }
}

const SCOPE_LABEL: Record<number, string> = {
  [AccessScope.READ]: "Read only",
  [AccessScope.RUN]: "Can run bots",
};

const STATUS: Record<number, { label: string; tone: Tone }> = {
  [AccessTokenStatus.ACTIVE]: { label: "Working", tone: "success" },
  [AccessTokenStatus.EXPIRED]: { label: "Expired", tone: "neutral" },
  [AccessTokenStatus.REVOKED]: { label: "Revoked", tone: "neutral" },
};

function kindLabel(t: { kind: AccessTokenKind; crewName?: string }): string {
  return t.kind === AccessTokenKind.CI ? `CI key${t.crewName ? ` for ${t.crewName}` : ""}` : "Personal token";
}

function Snippet({ text, label }: { text: string; label: string }) {
  return (
    <div className="snippet">
      <pre tabIndex={0} aria-label={label}>
        <code>{text}</code>
      </pre>
      <CopyButton text={text} label="Copy" />
    </div>
  );
}

/**
 * "Editor and terminal" (P5.14, T5-26): how a person reaches Workbench from their own
 * coding agent or the terminal, the tools /mcp offers them, and the personal
 * tokens and CI keys that let a client in without a browser sign-in.
 */
export function AccessPage() {
  const toast = useToast();
  const origin = typeof window === "undefined" ? "" : window.location.origin;
  const endpoint = `${origin}/mcp`;
  const info = useRpc(async (signal) => api.access.getAccess({}, { signal }), []);
  const tokens = useRpc(async (signal) => (await api.access.listAccessTokens({}, { signal })).tokens, []);
  const calls = useRpc(async (signal) => (await api.access.listRecentCalls({ limit: 20 }, { signal })).calls, []);
  const [client, setClient] = useState<Client>("claude");
  const [creating, setCreating] = useState(false);
  const [made, setMade] = useState<{ token: AccessToken; secret: string }>();
  const [revoking, setRevoking] = useState<AccessToken>();

  const snippet = clientSnippet(client, endpoint);
  const keyCrews = info.data?.keyCrews ?? [];
  const maxDays = info.data?.maxDays || 90;
  const login = `wb auth login --server ${origin}${keyCrews[0] ? ` --crew ${keyCrews[0].slug}` : ""}`;

  return (
    <div className="page access">
      <PageHeader
        title="Use Workbench from your editor"
        description="Use Workbench from your own coding agent or the terminal. Whatever you connect can do what you can do here, and no more."
      />

      <section className="section card" aria-labelledby="access-endpoint">
        <h2 id="access-endpoint">Endpoint</h2>
        <p className="muted">Workbench speaks MCP over streamable HTTP at this address. Every request needs your sign-in or a token.</p>
        <Snippet text={endpoint} label="The /mcp address" />
      </section>

      <section className="section card" aria-labelledby="access-clients">
        <h2 id="access-clients">Connect a client</h2>
        <Tabs items={CLIENTS} value={client} onChange={setClient} label="Client" idPrefix="access-client" />
        <div id="access-client-panel" role="tabpanel" aria-labelledby={`access-client-tab-${client}`}>
          <p className="muted">Put this in {snippet.where}.</p>
          <Snippet text={snippet.text} label={`Settings for ${CLIENTS.find((c) => c.key === client)?.label}`} />
          <p className="muted small">{snippet.note}</p>
        </div>
      </section>

      <section className="section card" aria-labelledby="access-cli">
        <h2 id="access-cli">Command line</h2>
        <p className="muted">
          <code>wb</code> signs in with your company account in the browser and remembers it. {keyCrews[0] ? "The crew is where it works by default." : ""}
        </p>
        <Snippet text={login} label="Sign in with wb" />
        <p className="muted small">
          Then try <code>wb whoami</code>. <code>wb tokens create</code> makes a token from the terminal.
        </p>
      </section>

      <section className="section card" aria-labelledby="access-tools">
        <h2 id="access-tools">What your editor can do here</h2>
        <p className="muted">What your client can call here as you. A read-only token gets the tools marked Read only.</p>
        {info.error && !info.data ? (
          <ErrorState title="The tools didn't load" message={info.error} onRetry={info.reload} />
        ) : !info.data ? (
          <Skeleton shape="rows" count={2} label="Loading tools" />
        ) : (
          <div className="table-wrap" role="region" aria-labelledby="access-tools" tabIndex={0}>
            <table className="table access-tools" aria-labelledby="access-tools">
              <thead>
                <tr>
                  <th scope="col">Tool</th>
                  <th scope="col">What it does</th>
                  <th scope="col">Needs</th>
                </tr>
              </thead>
              <tbody>
                {info.data.tools.map((t) => (
                  <tr key={t.name}>
                    <th scope="row" className="mono">
                      {t.name}
                    </th>
                    <td>{t.description || t.title}</td>
                    <td>
                      <Badge tone={t.scope === AccessScope.RUN ? "warning" : "neutral"}>{SCOPE_LABEL[t.scope] ?? "Read only"}</Badge>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="section card" aria-labelledby="access-tokens">
        <div className="section-head">
          <div>
            <h2 id="access-tokens">Tokens and keys</h2>
            <p className="muted">
              For clients that can&rsquo;t sign in with a browser. A token acts as you; a CI key acts in one crew. They work on /mcp only and last {maxDays} days at
              most.
            </p>
          </div>
          <Button variant="primary" icon={<Plus size={16} />} onClick={() => setCreating(true)}>
            New token
          </Button>
        </div>
        {tokens.error && !tokens.data ? (
          <ErrorState title="Your tokens didn't load" message={tokens.error} onRetry={tokens.reload} />
        ) : !tokens.data ? (
          <Skeleton shape="rows" count={2} label="Loading tokens" />
        ) : tokens.data.length === 0 ? (
          <EmptyState icon={<KeyRound size={22} />} title="No tokens yet">
            <p>You only need one for a client that can&rsquo;t run wb, or for a pipeline.</p>
          </EmptyState>
        ) : (
          <div className="table-wrap" role="region" aria-labelledby="access-tokens" tabIndex={0}>
            <table className="table access-tokens" aria-labelledby="access-tokens">
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  <th scope="col">Kind</th>
                  <th scope="col">Scope</th>
                  <th scope="col">Status</th>
                  <th scope="col">Expires</th>
                  <th scope="col">Last used</th>
                  <th scope="col">
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {tokens.data.map((t) => {
                  const st = STATUS[t.status] ?? STATUS[AccessTokenStatus.ACTIVE]!;
                  return (
                    <tr key={t.id}>
                      <th scope="row">
                        {t.name} <span className="mono muted">{t.hint}…</span>
                      </th>
                      <td>{kindLabel(t)}</td>
                      <td>{SCOPE_LABEL[t.scope]}</td>
                      <td>
                        <Badge tone={st.tone}>{st.label}</Badge>
                      </td>
                      <td title={fullTime(t.expiresAt)}><RelativeTime at={t.expiresAt} /></td>
                      <td>{t.lastUsedAt ? relativeTime(t.lastUsedAt) : <span className="muted">Never</span>}</td>
                      <td>
                        {t.canRevoke && (
                          <Button size="sm" variant="ghost" onClick={() => setRevoking(t)} aria-label={`Revoke ${t.name}`}>
                            Revoke
                          </Button>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="section card" aria-labelledby="access-calls">
        <h2 id="access-calls">Recent calls</h2>
        <p className="muted">Your last calls to these tools. They are in Activity too.</p>
        {calls.error && !calls.data ? (
          <ErrorState title="Recent calls didn't load" message={calls.error} onRetry={calls.reload} />
        ) : !calls.data ? (
          <Skeleton shape="rows" count={2} label="Loading recent calls" />
        ) : calls.data.length === 0 ? (
          <p className="muted">Nothing yet. Calls show up here once a client connects.</p>
        ) : (
          <div className="table-wrap" role="region" aria-labelledby="access-calls" tabIndex={0}>
            <table className="table access-calls" aria-labelledby="access-calls">
              <thead>
                <tr>
                  <th scope="col">When</th>
                  <th scope="col">Tool</th>
                  <th scope="col">From</th>
                  <th scope="col">With</th>
                  <th scope="col">Result</th>
                </tr>
              </thead>
              <tbody>
                {calls.data.map((c, i) => (
                  <tr key={i}>
                    <td title={fullTime(c.time)}><RelativeTime at={c.time} /></td>
                    <td className="mono">{c.tool}</td>
                    <td>{c.surface === "wb" ? "wb" : "MCP client"}</td>
                    <td>{c.tokenName ? `${c.tokenKind === AccessTokenKind.CI ? "CI key" : "Token"} ${c.tokenName}` : "Your sign-in"}</td>
                    <td>{c.ok ? <Badge tone="success">Done</Badge> : <Badge tone="danger">Refused</Badge>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <NewTokenDialog
        open={creating}
        keyCrews={keyCrews}
        maxDays={maxDays}
        onClose={() => setCreating(false)}
        onMade={(result) => {
          setCreating(false);
          setMade(result);
          tokens.reload();
        }}
      />

      <Dialog
        open={!!made}
        onClose={() => setMade(undefined)}
        title="Copy your token now"
        footer={
          <Button variant="primary" onClick={() => setMade(undefined)}>
            Done
          </Button>
        }
      >
        {made && (
          <>
            <div className="banner banner-warning" role="note">
              <TriangleAlert size={18} aria-hidden />
              <span>This is the only time Workbench shows it. Anyone who has it can act as you within its scope, so keep it out of chats and code.</span>
            </div>
            <Snippet text={made.secret} label={`The secret of ${made.token.name}`} />
            <p className="muted small">
              {kindLabel(made.token)}, {SCOPE_LABEL[made.token.scope]?.toLowerCase()}, until {fullTime(made.token.expiresAt)}.
            </p>
          </>
        )}
      </Dialog>

      <ConfirmDialog
        open={!!revoking}
        title={`Revoke ${revoking?.name ?? "this token"}?`}
        confirmLabel="Revoke"
        tone="danger"
        onCancel={() => setRevoking(undefined)}
        onConfirm={async () => {
          if (!revoking) return;
          await api.access.revokeAccessToken({ id: revoking.id });
          toast(`${revoking.name} is revoked.`, "success");
          setRevoking(undefined);
          tokens.reload();
        }}
      >
        <p>Whatever uses it stops working straight away. This can&rsquo;t be undone; make a new one if you need it again.</p>
      </ConfirmDialog>
    </div>
  );
}

function NewTokenDialog({
  open,
  keyCrews,
  maxDays,
  onClose,
  onMade,
}: {
  open: boolean;
  keyCrews: CrewRef[];
  maxDays: number;
  onClose: () => void;
  onMade: (result: { token: AccessToken; secret: string }) => void;
}) {
  const [kind, setKind] = useState<"personal" | "ci">("personal");
  const [name, setName] = useState("");
  const [scope, setScope] = useState<"read" | "run">("read");
  const [crew, setCrew] = useState("");
  const [days, setDays] = useState(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();

  const close = () => {
    setKind("personal");
    setName("");
    setScope("read");
    setCrew("");
    setDays(0);
    setError(undefined);
    onClose();
  };
  const chosenCrew = crew || keyCrews[0]?.id || "";
  const ready = name.trim() !== "" && (kind === "personal" || chosenCrew !== "");
  const lifetimes = [7, 30, maxDays].filter((d, i, all) => d <= maxDays && all.indexOf(d) === i);

  const submit = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const resp = await api.access.createAccessToken({
        kind: kind === "ci" ? AccessTokenKind.CI : AccessTokenKind.PERSONAL,
        name,
        scope: scope === "run" ? AccessScope.RUN : AccessScope.READ,
        crew: kind === "ci" ? chosenCrew : "",
        days: days || maxDays,
      });
      if (resp.token) onMade({ token: resp.token, secret: resp.secret });
      close();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={open}
      onClose={close}
      title="New token"
      footer={
        <>
          <Button variant="ghost" onClick={close} disabled={busy}>
            Cancel
          </Button>
          <Button variant="primary" disabled={!ready} busy={busy} onClick={() => void submit()}>
            Make token
          </Button>
        </>
      }
    >
      {keyCrews.length > 0 && (
        <RadioTiles
          label="Kind"
          value={kind}
          onChange={setKind}
          tiles={[
            { id: "personal", title: "Personal token", description: "Acts as you, in all your crews. For your own tools." },
            { id: "ci", title: "CI key", description: "Works in one crew you maintain. For pipelines and shared automation." },
          ]}
        />
      )}
      {kind === "ci" && (
        <Field label="Crew" hint="The key stops working if you stop maintaining this crew.">
          {(id, hintId) => (
            <Select id={id} aria-describedby={hintId} value={chosenCrew} onChange={(e) => setCrew(e.target.value)}>
              {keyCrews.map((c) => (
                <option key={c.id} value={c.id}>
                  {c.name}
                </option>
              ))}
            </Select>
          )}
        </Field>
      )}
      <Field label="Name" hint="Where it will be used, such as “laptop” or “deploy pipeline”.">
        {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={name} maxLength={60} onChange={(e) => setName(e.target.value)} data-autofocus />}
      </Field>
      <RadioTiles
        label="Scope"
        value={scope}
        onChange={setScope}
        tiles={[
          { id: "read", title: "Read only", description: "Look at work items and boards. Changes nothing." },
          { id: "run", title: "Can run bots", description: "Also start bots and create goals, which spends budget." },
        ]}
      />
      <Field label="Lasts">
        {(id) => (
          <Select id={id} value={days || maxDays} onChange={(e) => setDays(Number(e.target.value))}>
            {lifetimes.map((d) => (
              <option key={d} value={d}>
                {d} days
              </option>
            ))}
          </Select>
        )}
      </Field>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </Dialog>
  );
}
