# `wb`, the command-line client, and MCP from your own coding agent

`wb` is a thin client over Workbench's API (ADR 0014). It signs in with your
company account through the device flow, then lists and decides approvals,
shows apps, audit and usage, chats with an agent, and calls any
`workbench.v1` method. It also hands MCP clients a token for Workbench's
`/mcp` endpoint (ADR 0005, amendment of 3 Dec 2026).

## Install

```sh
cd server && go install ./cmd/wb    # or: go build -o ~/bin/wb ./cmd/wb
```

## Sign in

```sh
wb login --server https://workbench.example.com
```

If the deployment publishes a CLI client (`web.runtimeConfig.cli` in the
Helm chart, or `WORKBENCH_CLI_CLIENT_ID` for `deploy/gcp/up.sh expose`), that
is all. Otherwise your platform team gives you the issuer and client:

```sh
wb login --server https://workbench.example.com \
  --issuer https://accounts.google.com \
  --client-id 1234-abc.apps.googleusercontent.com --client-secret GOCSPX-…   # Google
wb login --server https://workbench.example.com \
  --issuer https://login.microsoftonline.com/<tenant>/v2.0 \
  --client-id <app id> --scopes "openid email profile offline_access"       # Entra
```

`wb` prints a URL and a code; open it on any device, sign in, and `wb`
finishes by asking Workbench who you are. Settings and tokens live in
`~/.config/workbench` (macOS: `~/Library/Application Support/workbench`,
or `$WB_CONFIG_DIR`), readable only by you. `wb logout` deletes the tokens.

`wb auth login`, `wb auth logout`, `wb auth status` and `wb auth token` are
the same commands under one name. `wb auth login --crew platform` also
remembers the crew you mostly work in, so commands that take `--crew` use it
when you leave the flag out.

If sign-in succeeds but Workbench refuses the token, the server does not
trust that client yet: the issuer in `identity.issuers` must list the CLI's
client ID among its `audiences` (see `deploy/workbench.example.yaml`).

## Use

```sh
wb whoami
wb approvals list                      # pending approvals you may decide
wb approvals list --view mine          # approvals on your own conversations
wb approvals show apr_123
wb approvals approve apr_123 --reason "checked the diff"
wb approvals refuse apr_123 --reason "not on a Friday"
wb apps list --mine
wb apps show app_123
wb audit list --type approval. --since 7d
wb audit list --surface wb,mcp --since 24h        # what was done from wb or an MCP client
wb usage summary --by model --since 30d
wb chat "why is the shop pipeline red?"           # new conversation with the default agent
wb chat --session <id> "try again with the fix"   # continue one
wb call                                           # list every workbench.v1 method
wb call ApprovalService/GetPolicy
wb call AppService/ListApps --json '{"mine": true}'
echo '{"id":"apr_123"}' | wb call ApprovalService/GetApproval --json -
```

### Your crews' work

```sh
wb items list --status unrouted        # what came in for your crews, as the Inbox shows it
wb items start wi_123 --bot triage     # start a bot on an item (spends the crew's budget)
wb board --crew platform               # a crew's goals and tasks
wb board --goal goal_123
wb goals create --title "Weekly no-show report" --description "One table per office" \
  --crew platform --bot analyst        # give the goal to one bot
wb goals create --title "Expense tracker" --plan builder --auto-start
```

These four go through `/mcp` (the tools `list_work_items`, `start_bot`,
`read_board` and `create_goal`), so they also work in a pipeline with a
[personal token or CI key](#personal-tokens-and-ci-keys) and no sign-in:

```sh
export WB_SERVER=https://workbench.example.com
export WB_TOKEN="$WORKBENCH_CI_KEY"    # from your CI's secret store
wb items list --status unrouted --json
```

Each is allowed exactly as for you in the web app: your crews only, the
crew's own rule for who may start bots, and for a CI key its one crew.
`start` and `create` need a token with the `run` scope. `--crew` defaults to
the crew from `wb auth login --crew`; a token says its own crews.

Every event in `wb audit list` and on the Activity screen has a surface. A
person's act shows where they were: `web`, `mobile`, `teams`, `mcp` (their
own MCP client) or `wb`. A bot's or Workbench's own act shows what set it
off: `webhook`, `schedule` or `handoff`, or `system` when nothing outside
Workbench did.

Add `--json` to any command for the raw response. `wb chat` opens the
conversation the web app shows too; when the agent stops for an approval or
a question, decide it with `wb approvals` or answer it in the web app.

`--transport grpc` speaks native gRPC instead of gRPC-Web, for a
port-forward to the server (`kubectl -n workbench port-forward
svc/kagent-controller 8083` and `--server http://localhost:8083`).

## Personal tokens and CI keys

Some clients cannot sign in with a browser: a pipeline, or an MCP client
with no headers helper. Make them a token, in the web app under
**Editor and terminal** or here:

```sh
wb tokens create --name laptop                          # acts as you, read only
wb tokens create --name "deploy pipeline" --scope run --ci --crew platform --days 30
wb tokens list
wb tokens revoke tok_123
```

`wb tokens create` prints the secret once, alone on standard output, so
`wb tokens create --name ci --ci > key.txt` keeps it off the screen.
Workbench stores only a hash and cannot show it again.

- A **personal token** (`wbp_…`) acts as you in all your crews.
- A **CI key** (`wbk_…`) works in one crew. Only that crew's maintainers
  make one, and it stops working if its maker stops maintaining the crew.
- The scope is `read`, or `run` to also use tools that start work and
  spend budget. A call to a tool outside the scope is refused and recorded.
- Both last 90 days at most and are checked on every request, so a revoked
  one is refused at once.
- Both work on `/mcp` only, and only for the tools that screen lists. The
  rest of Workbench (the web app's API, `wb approvals`, `wb chat`) needs a
  sign-in.

Send one as `Authorization: Bearer <secret>`. Every call made with one is
on the Activity screen, with the token's name.

## Claude Code and other MCP clients

Workbench serves MCP at `https://<host>/mcp` (streamable HTTP). Every
request needs `Authorization: Bearer <token>`; the token is the one `wb`
holds, and it expires after about an hour, so let the client ask `wb` for a
fresh one rather than pasting it.

Claude Code, in `.mcp.json` or `~/.claude.json`:

```json
{
  "mcpServers": {
    "workbench": {
      "type": "http",
      "url": "https://workbench.example.com/mcp",
      "headersHelper": "wb token --header-json"
    }
  }
}
```

`wb token --header-json` prints `{"Authorization": "Bearer …",
"X-Workbench-Surface": "mcp"}` and refreshes the token when needed. For a
client without a headers helper, pass a token for this session only:

```sh
claude mcp add --transport http workbench https://workbench.example.com/mcp \
  --header "Authorization: Bearer $(wb token)" --header "X-Workbench-Surface: mcp"
```

Other clients (Cursor, VS Code, Gemini CLI) take the same URL and header in
their HTTP MCP server settings.

What you get: Workbench's tools for people, `list_work_items`, `read_board`,
`start_bot`, `create_goal` and `workbench_whoami` (the **Editor and terminal**
screen lists them with the scope each needs), and, when signed in rather
than holding a token, kagent's tools, `list_agents`, `invoke_agent` (send work to a
crew agent and read its answer) and `list_sessions`, plus sandboxes, each
allowed exactly as for you in the web app. Actions that need approval still
stop for one. Requests come from your own network, so they must pass the
deployment's Cloud Armor policy like the web app.
