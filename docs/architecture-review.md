# Architecture review

14 Dec 2026, at `a6fdfc5` (475 commits after the first review at `cc34d61`).
An outside read of the design, with ranked risks. For how the system is
deployed, see [architecture.md](architecture.md); for what is built, see
[status.md](status.md) (dated 3 Dec, and behind the code in places; see
"Documentation drift" below).

## What changed

Workbench started as a way for one person to ask for an app and get one
behind an approval. It is now a platform for teams of agents, with two ways
in, and the app builder is one of several agents:

- **Makers** (non-engineers) talk to the **Concierge**, now the default
  agent. It starts goals whose deliverable is an app, a report, a connector
  or a change.
- **Engineers** reach the same crews through GitLab and Jira issues, the
  `wb` CLI, and a public `/mcp` endpoint for their own coding agents.

The original design (kagent embedded as a library, approvals as kagent HITL
pauses, one A2UI catalogue) still holds. Around it, the server grew from about
9k to about 80k lines of Go, from 7 to 22 gRPC services, and from 1 to 29 migrations.

```
 Makers (web, Teams)               Engineers (GitLab/Jira issues, wb CLI, own agents via /mcp)
        │                                    │ webhooks
        ▼                                    ▼
   Concierge ──starts goals──┐     workbench-ingest ─► Pub/Sub ─► consumer
                             │       (dedupe → routing: repo .workbench/routing.yaml,
                             ▼        central rules, integration's default bot → Triage)
  ┌──────────── Workbench server (kagent controller + Workbench) ─────────────┐
  │ crews ─ own ─► bots, integrations, lessons, library entries, goals       │
  │ ledger: goal → tasks → one kagent session each → independent check      │
  │ approvals (policy, routing, remembered answers, reviewer bot)            │
  │ usage/budgets, audit hash chain, messaging (Teams), library, lessons     │
  └───────────┬─────────────────────────────────────────┬────────────────────┘
              │ sessions in crew-<slug> namespaces       │ approved promotion only
              ▼                                          ▼
   agents: builder (+planner/tester/reviewer),     Cloud Run production
   Analyst, Designer, Connector builder, Verifier,
   bots (CI watcher, MR reviewer, Implementer, ...)
   all via the LiteLLM gateway on a per-payer key
              │ MCP
              ▼
   gitlab, build, cloudrun, artifactregistry, bigquery, jira, browser MCP servers
```

## The new parts

| Concept | What it is | Where | State |
|---|---|---|---|
| Crew (ADR 0007) | A team workspace with its own namespace `crew-<slug>`, GCP service account, gateway key with a budget, tool grants, and a policy ceiling that can only tighten the organisation's policy. Membership never grants approval rights. | `internal/crew`, `crews.proto` | Built, tested; provisioning against fakes |
| Bot (ADR 0010, 0020) | A kagent Agent plus a record: an owner in a crew, a goal, schedules, a heartbeat and explicit tool grants. Merge, deploy, IAM and delete tools are always forbidden. A change to a bot needs someone else's approval (`bot_change`). | `internal/bot`, `botlib`, `agents/bots/` (13 seeds) | Built, tested |
| Work ledger (ADR 0008) | Goals and tasks in tables. Each task runs as its own kagent session and is done only when an independent check passes. | `internal/ledger`, `work.proto` | Built; no real CI checks reader yet |
| Ingestion (ADR 0009, 0017) | GitLab, Jira, Cloud Monitoring, Grafana and Teams events become one `WorkItem`, then are routed to a bot. Each integration has its own webhook address and secret and sealed credentials. | `internal/ingest`, `integration`, `writeback`, `cmd/workbench-ingest` | Built, tested against fakes |
| Lessons (ADR 0011) | Scoped rules stored with pgvector. A rule that keeps recurring becomes a skill draft. | `internal/lesson` | Built |
| Library (ADR 0012) | A registry of agents, skills, MCP servers, workflows, app views and bots. Publishing needs approval; installing opens a GitOps merge request. | `internal/library` | Built; OCI and GitLab clients not run for real |
| Messaging (ADR 0015) | Chat on other surfaces through an identity link; Teams first. | `internal/messaging` | Built; not run against a real Azure Bot |
| Verifier (ADR 0016) | An agent that checks a running preview through browser-mcp. | `tools/cmd/browser-mcp`, ledger verifier kind | Built and deployed |
| Audit chain (ADR 0013) | `audit_event` is hash-chained, with a "Verify integrity" check. | `internal/audit` | Built |
| Fleet, presets, autonomy (ADR 0021) | A fleet graph, goal presets, and a per-bot autonomy setting (suggest, draft, ready). | `api/graph.go`, bot settings | Mostly built |

## How work flows

1. A webhook reaches `workbench-ingest`, which has no database access and
   only publishes to Pub/Sub.
2. The consumer dedupes the event, checks the integration, and routes it:
   first by the repo's `.workbench/routing.yaml` (which may route only to the
   owning crew), then by the central rules, then to the integration's default
   bot, usually Triage, which hands each item on once.
3. Crew, bot and person budgets are checked. The bot's session starts in the
   crew's namespace, as the bot's owner, on the crew's gateway key.
4. The bot replies or opens a draft MR, with an attribution line. Larger
   work becomes a goal on the board.
5. People approve, merge and promote. No bot can merge, approve or deploy.

## Approvals now

- New kinds: `bot_change`, `library_publish`, `workflow_change`,
  `data_sharing`, `connector_deploy`, `workflow_publish`.
- A crew's ceiling feeds into classification and can only tighten it.
- An **approval reviewer bot** may decide the last three kinds when the fixed
  rules call them routine, acting as `bot:<id>`. A database constraint limits
  `bot:` deciders to those kinds, and a maintainer can reverse its decisions.
  Nothing calls `RequestReview` outside tests yet, so the path exists but
  is unused.
- **The production rule still holds.** A requester cannot approve their own
  production deploy or IAM change: `policy.MayDecide`, the CHECK on
  `approval`, and `registry.Promote` are all unchanged.

## Strengths

- **The core held up under a large expansion.** The embedding, the approval
  pause, and "Workbench alone reaches production" are intact. New features
  were built on them rather than around them.
- **Defaults that tighten.** Crew ceilings only narrow policy; bots can never
  merge, approve, deploy or touch IAM; bot export carries no memory or
  credentials; library installs go through a merge request, never applied
  straight to the cluster.
- **Secrets are handled carefully.** Crew and integration secrets are sealed
  with AES-GCM and can never be read back. Webhooks are checked in constant
  time. The model key moved out of agents into the gateway.
- **Multiple replicas are safe.** Every background worker is leader-elected.
  Usage inserts and bot runs are idempotent or locked. The Pub/Sub consumer
  relies on dedupe keys.
- **Budgets are hard stops** at the gateway and are checked before every bot
  run and ledger task.

## Risks

Ranked by severity, then by effort to fix. File references are at `a6fdfc5`.

### 1. Tool servers trust whoever reaches them (high)

The tool servers do not authenticate callers (`architecture.md` §10). They
take attribution from a caller-supplied `X-User-Id`
(`tools/internal/mcpx/mcpx.go`), and `deploy/tools/` has no NetworkPolicy.
The approval proof planned in ADR 0002 is still not built. Any pod in the
cluster, including code an agent runs in a sandbox that has a shell, can call
`cloudrun_set_iam_invoker`, `bigquery_delete_table` and the rest with no
approval and with forged attribution.

This mattered less when one builder without a shell was the only agent.
Today crews, bots and the Library make "code that reaches the tool servers"
a much larger set. Fix in this order: NetworkPolicies, then verify Substrate
actor JWTs (the audiences are already set in `remotemcpservers.yaml`), then
the approval token.

### 2. `cloudrun_share_preview` can be approved by a remembered answer (high, small fix)

The tool sits in the Gemini builder's gated binding
(`deploy/agents/builder-gemini.yaml.tmpl:94`), so kagent pauses it. But the
server's IAM rule (`*iam*`, `*_grant_*`, `*_revoke_*`, `*set_policy*`,
`server/internal/policy/policy.go:122`) doesn't match it, so it is classified
as ordinary. Ordinary approvals accept remembered answers
(`internal/approval/approval.go:175`). After one "allow and remember", the
builder, or text injected into its context, can grant access to a preview to
any group or domain the tool server allows, with no further pause.
`tools/policy` already classes `*_share_*` as an IAM change. Add the pattern
to the server's policy and see risk 7.

### 3. Prompt injection from issues into bots that write code (medium)

`workItemPrompt` (`internal/bot/runs.go:380`) wraps the issue body in
`<<<work-item … work-item>>>` without escaping it, and puts the title
outside the markers. An outside reporter can close the markers and add
instructions. Triage can route the item to the Implementer, which holds
`gitlab_commit_files` and `gitlab_create_branch`. gitlab-mcp has no protected
paths, so a changed `.gitlab-ci.yml` on a branch runs a pipeline with any
unprotected CI variables. Escape or strip the marker in the body, move the
title inside, and have gitlab-mcp refuse CI-config paths unless a person
approves.

### 4. Engineers' coding agents hold a full user token (medium)

`wb token` gives an MCP client the same bearer token used for every RPC
(`docs/cli.md`). The surface header is self-declared. A coding agent with a
shell can run `wb call ApprovalService/Decide` and decide other people's
approvals with the user's approver rights, indistinguishable from the person.
Workbench's own `/mcp` tools are safe (they require a runtime binding); the
gap is the token itself. Issue `/mcp`-only tokens with their own audience,
and refuse approval decisions from them.

### 5. Bot `http_alert` heartbeats can reach internal URLs (medium)

The only check on the URL is an `http(s)://` prefix
(`internal/bot/heartbeat/heartbeat.go:259`). The server's plain HTTP client
fetches it (`cmd/workbench/bots.go:61`), and a configured JSON field from the
response goes into the bot's prompt. Anyone who can edit a bot, or publish a
library bot version, can read internal services one field at a time. Reuse
the SSRF-guarded client that integrations already use.

### 6. Library bot updates skip each crew's consent (medium)

A new published version overwrites the goal, schedules, triggers and
heartbeat of every crew's unpinned copy (`internal/botlib/botlib.go:329-375`).
Tool grants are only narrowed, but the bot keeps running with the crew's
grants and owner, and no `bot_change` approval is asked of that crew. Either
pin by default or treat a version change as a `bot_change` for each crew
using it.

### 7. The always-ask rules are written twice and have drifted (medium; the cause of 2)

`server/internal/policy` and `tools/policy` are in separate Go modules with
different patterns, and the only drift test is a hand-written list that omits
`cloudrun_share_preview` and every jira and browser tool. Generate the
server's rules from `tools/policy`, or test every registered tool-server tool
against the server's classifier.

### 8. The Claude builder pack is stale and collides by name (medium)

`agents/agenttemplates.yaml` has not changed since the first review. It still
binds `bigquery-mcp` ungated, so deletion and spend calls never pause there.
It defines `workbench-builder` in the same namespace as the Gemini builder,
so whichever is applied last wins. Library agent manifests accept any
`requireApproval` and any harness, with only the install merge request as a
check (`internal/library/manifest.go`). Retire or update the pack, rename
one of the two, and lint manifests for ungated always-ask tools.

### 9. Smaller items

- The reviewer bot's owner may be the requester (`internal/bot/runs.go:607`).
  This is unused today; check it before anything calls `RequestReview`.
- The audit chain uses SHA-256 with no key. A database owner can rewrite it;
  only outside anchors would catch that (ADR 0013 plans KMS signing).
- Crew membership uses the groups from a person's last sign-in outside the
  ledger API (`status.md`).
- The on-call investigator is granted `jira_search`; the tool is
  `jira_search_issues` (`agents/bots/agenttemplates.yaml:140`).

## Not yet proven against real systems

Almost every integration added since November (GitLab and Jira ingestion,
Pub/Sub, Teams, Library OCI pushes, crew provisioning, the gateway usage
reporter) is tested against fakes. Most database tests are skipped without
`WORKBENCH_TEST_DATABASE_URL`; CI provides one, but it is worth confirming
those tests actually run there. Other gaps:

- The A2UI DataPart spike has still not run.
- There is no preview proxy on its own origin.
- Verifier screenshots are not stored anywhere a browser can load them.

## Documentation drift

The code has moved faster than the documentation:

- `status.md` is dated 3 Dec. It still lists the retired ticket triager and
  calls the Concierge unbuilt. It says the web image was never built, but
  Cloud Build builds it.
- ADR 0020 and 0021 say "nothing here is built"; much of both is.
- `docs/plan/two-users-build.md` marks built items "todo".
- ADR 0018 is cited by 0019–0021 but does not exist, and two ADRs are
  numbered 0019.

## The first review's risks, now

| Risk at `cc34d61` | Now |
|---|---|
| Sandbox code can call always-ask tools directly | Open, and broader (risk 1) |
| Claude harness gates whole servers; BigQuery tools never pause | Open in the Claude pack (risk 8). New bots and agents list tools explicitly on the default harness, which does enforce the list |
| Always-ask rules written twice | Open, and has caused a real gap (risks 2, 7) |
| Two builders drifting | Worse: one has 13 commits since, the other none, and they share a name (risk 8) |
| Unproven paths | Partly fixed: a real app went from a request to a Cloud Run preview on 16 Nov; the web image is built in Cloud Build. The DataPart spike and a live gateway usage reporter are still open |
| Hooks listener and workers with several replicas | Fixed |

## Recommended next steps

1. Add `*_share_*` to the server's IAM rule (risk 2).
2. Add NetworkPolicies for `workbench-tools`, then actor-JWT verification on
   the tool servers (risk 1).
3. Escape work-item markers and protect CI-config paths in gitlab-mcp
   (risk 3).
4. Make one source of truth for always-ask classification (risk 7).
5. Issue `/mcp`-scoped tokens, and route `http_alert` through the
   SSRF-guarded client (risks 4, 5).
6. Bring `status.md` and the ADR status lines up to date.
