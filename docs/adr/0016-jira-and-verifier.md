# ADR 0016: jira-mcp for write-back, and a Verifier that uses the preview

Status: proposed (Dec 2026). Built and tested offline; not yet deployed.

## Context

Two requirements of the Kiro Crew addendum need tools Workbench does not
have.

- **Requirement 28, write-back.** A bot's result goes back where the work
  came from, saying which bot acted and which person directed it. GitLab
  write-back reuses gitlab-mcp. For Jira, `tools/` had nothing. The open
  question was our own server beside gitlab-mcp, or Atlassian's hosted MCP
  server behind an EgressPolicy; we chose our own.
- **Requirement 31, the Verifier.** A task counts as done only when an
  independent check passes. For a requester's app that check should be what
  the requester does: open the test version, follow the phase's "You can
  try" steps from `PLAN.md`, and see the result. ADR 0006 left the Verifier
  out because it needed "a service identity allowed through IAP, and an
  HTTP or browser tool".

## Decision

### jira-mcp

A seventh tool server, built exactly like gitlab-mcp: `tools/cmd/jira-mcp`,
`tools/internal/jira`, the shared `mcpx` wrapper (caller identity, audit
line, redacted errors), the token re-read from a mounted Secret file, a
Deployment, Service and RemoteMCPServer in `tools/deploy`, and a
RemoteMCPServer in `agents/`. It speaks Jira REST v2, which Jira Cloud and
Data Center both serve; `JIRA_FLAVOR` picks basic auth and token-paginated
search (Cloud) or a bearer PAT and offset search (Data Center).

Six tools: `jira_get_issue`, `jira_search_issues`, `jira_add_comment`,
`jira_link_issues`, `jira_update_fields`, `jira_transition_issue`. Tool
names must be `<server>_<verb>_<noun>`, so "search" and "transition" became
`jira_search_issues` and `jira_transition_issue`.

- **Confined to projects.** Keys are checked against `JIRA_ALLOWED_PROJECTS`
  before any call, and the fetched issue's project again. JQL is wrapped as
  `project in (…) AND (<filter>) ORDER BY <order>`, its parentheses and
  quotes must balance, and results outside the projects are dropped.
- **Attribution.** Every comment the bot writes (including those on links,
  transitions and assignee suggestions) ends with "Posted by <bot>
  (Workbench bot), directed by <person>". The person is the forwarded
  `X-User-Id`, else the `directed_by` argument; the bot is the `bot`
  argument or `JIRA_BOT_NAME`. These are the same pair the audit trail
  records; both are caller-asserted and used for attribution only.
- **Allowlisted fields.** `jira_update_fields` has arguments for labels,
  components, story points (a configured custom field) and the original
  estimate, and nothing else; there is no generic field map. An assignee is
  posted as a suggestion comment unless `JIRA_ALLOW_ASSIGN=true`.
- **Never deletes.** There is no delete tool, and the bot account should
  not hold Delete permissions.
- **Transitions ask.** `tools/policy` gains a class, `workflow_change`
  (`*_transition_*`, and `jira_update_fields` when it is given an
  assignee). **Amended (integration):** the server policy has the matching
  kind, `workflow_change` (the same patterns; the assignee rule uses a
  `notEmpty` condition), and `ACTION_KIND_WORKFLOW_CHANGE` on the wire. It
  always asks, is never remembered, and by default the requester or an
  approver decides. kagent's `requireApproval` is still what makes a call
  pause at all, and it is per server, so agents bind jira-mcp with
  `requireApproval: true`; what changed is that reads and comments are now
  ordinary calls, which a person can answer once ("always"), while
  transitions and reassignments are classified, routed and asked every
  time. `JIRA_ALLOWED_TRANSITIONS` can narrow transitions further.

Agents reach jira-mcp through its RemoteMCPServer, whose origin kagent
infers; no EgressPolicy grants Jira itself to an agent, so the token never
leaves the jira-mcp pod.

### browser-mcp

A headless Chromium, driven from Go with chromedp (Chrome DevTools
Protocol), rather than Playwright: it keeps the tool servers one Go module
with one more dependency (`chromedp` and `cdproto`, pure Go), instead of a
Node runtime and a second language. Its image is the `browser` stage of
`tools/Dockerfile`, on chromedp's headless-shell image.

Tools: `browser_open_page`, `browser_click_element`, `browser_fill_field`,
`browser_read_text`, `browser_take_screenshot`, `browser_wait_for`,
`browser_close_session`. Elements are found the way a person finds them, by
a button's text or a field's label, with CSS selectors as a fallback.
Screenshots come back as base64 PNG with a `sha256:` reference to cite as
evidence.

**Origins.** `BROWSER_ALLOWED_ORIGINS` lists patterns
(`https://wb-preview-*.europe-west1.run.app`). A session is pinned to the
one origin it opened first. Two layers enforce it: request interception
fails every request to another origin (and reports it under `blocked`), and
a dead proxy with only the allowed patterns bypassing it covers what
interception cannot see (pop-ups, workers, WebSockets). Downloads are
refused and file inputs cannot be filled, so the browser can neither bring
files in nor take them out.

**Sessions** are in-memory (each its own browser process and profile), so
browser-mcp runs one replica; idle sessions close after ten minutes.

### The Verifier's identity

browser-mcp runs as a Google service account, `wb-verifier`, through
Workload Identity. With `BROWSER_IAP_ID_TOKEN=true` it gets a Google ID
token from the metadata server and sends it as a bearer token to the
session's origin only. IAP lets it in when it holds
`roles/iap.httpsResourceAccessor` on that preview: cloudrun-mcp grants it on
every deploy when `CLOUDRUN_VERIFIER_SERVICE_ACCOUNT` is set, the same
binding it gives the requester, and `cloudrun_share_preview` accepts that
one service account (and no other) so access can be removed and given back.
The service account needs no project role. `deploy/gcp/README.md` has the
setup.

The other tool servers use Kubernetes identities directly, without a Google
service account. The Verifier cannot: the metadata server issues ID tokens
only to a pod linked to a Google service account.

### Two ways to run the browser

- **browser-mcp (the default).** A tool server in `workbench-tools`, bound
  to the Verifier Agent. It holds the identity, so it is the way through
  IAP.
- **SandboxTemplate `workbench-verifier-browser`.** The same image in a
  disposable kagent sandbox, egress limited to the preview origins
  (EgressPolicy `workbench-previews`). The Verifier writes a script of the
  same actions and runs `browser-mcp -run steps.json -out DIR`. A sandbox
  has no Google identity, and EgressPolicy injects only a Secret or an Actor
  JWT (and only for an exact origin), so this path cannot pass IAP today.
  It is there for the addendum's "browser in a SandboxTemplate" and for
  checks that do not cross IAP; it becomes the stronger isolation once kagent
  can inject a Google ID token or the preview proxy (requirement 32) fronts
  previews on an origin the gateway can authenticate to.

### The Verifier agent

`agents/verifier.yaml` (AgentTemplate and Agent `workbench-verifier`) with
`agents/prompts/verifier.md`. It is its own Agent, not a Shared subagent:
under the Claude harness a local subagent cannot have tools (ADR 0006), and
the work ledger runs each check as its own task Session. Workbench starts it
with the `task_id`, project, phase and preview URL. It reads `PLAN.md`
(`gitlab_get_file`), turns the phase's "You can try" line into concrete
steps judged against the phase's Checks, does them in the browser, takes a
screenshot per result, and answers with one JSON object:

```json
{"task_id": "...", "verdict": "pass|fail|inconclusive", "phase": "...", "url": "...",
 "steps": [{"step": "...", "expected": "...", "result": "pass|fail|blocked", "observed": "...", "evidence": ["sha256:..."]}],
 "evidence": [{"ref": "sha256:...", "kind": "screenshot", "caption": "...", "url": "..."}],
 "summary": "..."}
```

`task_id`, `verdict`, `steps` and `evidence` map onto the work ledger's
`RecordVerification`; `summary` is for the requester.

## Consequences

- Bots can close the loop on Jira tickets with a visible, attributed trail,
  and cannot delete or rewrite arbitrary fields.
- A phase can be checked against the running app, not only its code, and
  the board can show the screenshots.
- New always-ask class (`workflow_change`) in `tools/policy`, matched by the
  server's `workflow_change` kind (amended). The gating is still a
  per-server `requireApproval`, which pauses reads too, but reads can be
  answered once and remembered.
- The Verifier binds gitlab-mcp for `PLAN.md`. The Claude harness does not
  enforce `tools:` selection, so its write tools are reachable; the prompt
  forbids writes, and gitlab-mcp reaches `main` only through a merge request.
- Screenshot evidence is returned inline (base64) and, optionally, kept in
  the pod's `BROWSER_ARTIFACT_DIR`; durable storage for the board is the
  ledger's job.
- browser-mcp is one replica with in-memory sessions; a restart drops open
  sessions, and the Verifier starts again from `browser_open_page`.
- `up.sh images` builds jira-mcp and browser-mcp; `up.sh tools` deploys
  browser-mcp as `wb-verifier` (created there, with Workload Identity),
  passes it to cloudrun-mcp, and deploys jira-mcp when Jira is configured.
- Not done: the IAP audience for Cloud Run's direct IAP
  integration is assumed to be the preview origin and is configurable if
  not; nothing here ran against real Jira, IAP or a cluster.
