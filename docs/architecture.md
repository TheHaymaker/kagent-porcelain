# Architecture overview and review

As of the code at `cc34d61` (Nov 2026). What Workbench is, how its parts fit,
how an approval flows, and where the design is strong or still exposed. The
[PRD](prd.md) says why; [status.md](status.md) says what is built and tested;
the [ADRs](adr/) record each decision. This page ties them together.

## What it is

A self-service app builder for people who are not engineers. Someone signs in
with their company account and describes an app in plain language. An agent
builds it in an isolated sandbox; the requester, or a designated approver,
signs off on the risky steps. The result is a running app on Cloud Run and an
audit trail of everything that happened.

It is built on [kagent](https://github.com/kagent-dev/kagent), embedded as a
library rather than run alongside it ([ADR 0001](adr/0001-embed-kagent.md)).

## The big picture

```
 Requester / Approver (browser)
        │  HTTPS, Google Identity Platform ID token as bearer
        ▼
 web/ (React + Vite, served by nginx)  ── proxies /api/ ──┐
                                                          ▼
┌──────────── Workbench server: one Go process (server/) ─────────────┐
│ kagent's controller via app.Run(), with every extension hook filled │
│  Authenticator   → internal/identity (multi-issuer OIDC, links)     │
│  Authorizer      → internal/authz    (groups → 4 roles)             │
│  ExtraMigrations → workbench schema in kagent's Postgres            │
│  GRPCServices    → 7 workbench.v1 services (proto/)                 │
│  MCPExtensions   → workbench_* tools on kagent's /mcp               │
│  Workers         → approval redelivery, BigQuery audit export       │
│  + :8090 hooks listener (kagent push notifications, usage)          │
└───────────────┬──────────────────────────────────┬──────────────────┘
                │ A2A sessions, HITL pauses        │ approved prod deploys only
                ▼                                  ▼
  Builder agent in a Substrate sandbox      Cloud Run (production)
   ├─ model: LiteLLM gateway → Claude on Vertex (agents/)
   │         or Gemini on Vertex (deploy/agents, on the test cluster)
   └─ tools: workbench_* + tools/ MCP servers
            (GitLab, Cloud Build, Cloud Run preview, Artifact Registry, BigQuery)
```

## The parts

| Area | What it does | Where |
|---|---|---|
| Server | kagent's controller compiled together with Workbench's parts: one API, one database, one audit stream. It reaches kagent only through kagent's public gRPC API over loopback, so every internal call passes the same authorization checks a client's would. | `server/cmd/workbench/main.go`, `server/internal/kagent` |
| Identity | Bearer tokens from configured OIDC issuers. Microsoft identities (for the Teams bot) resolve only through a link to a company identity. Roles can be granted by verified email, because Identity Platform tokens carry no groups. Loopback calls use HMAC tokens that live two minutes. | `internal/identity`, [ADR 0004](adr/0004-identity.md), [ADR 0005](adr/0005-public-exposure.md) |
| Authorization | Directory groups map to four roles: requester, approver, platform, auditor. Implemented as kagent's `CollectionAuthorizer`. | `internal/authz` |
| Approvals | The core of the product; see below. | `internal/approval`, `internal/policy`, `internal/hitl` |
| App registry | Apps move from building to preview to live, with preview and production environments and their deployments. `Promote` deploys the previewed image digest to production with credentials the agent never holds. | `internal/registry` |
| Components (A2UI) | Agents never send HTML. They call `workbench_show` with A2UI messages, which the server checks against a catalogue of twelve components, stores and returns in the stream. Every surface renders the same catalogue. | `catalogue/`, `internal/components`, [ADR 0003](adr/0003-components.md) |
| Audit, usage, notifications | Append-only `audit_event` exported to BigQuery; per-person and per-team spend limits; notifications in-app, by email, Teams webhook and FCM. | `internal/audit`, `internal/usage`, `internal/notify` |
| Tool servers | Five Go MCP servers that act only on preview resources (a preview project, `wb_` datasets) with their own workload identity. Inputs are validated, logs redacted, and every tool is classified for always-ask. | `tools/` |
| Agent pack | The Claude Code builder: Harness, AgentTemplate, reviewer subagent, six skills shipped as an OCI plugin, egress credential injection, and the LiteLLM model gateway. A separate tools-only Gemini builder is what runs on the test cluster. | `agents/`, `deploy/agents/` |
| Scaffolds | Three starter apps the builder copies: FastAPI, Streamlit on BigQuery, React + Express, each with CI, IAM notes and tests. | `scaffolds/` |
| Web | React app: home, conversation (A2A over gRPC-Web, activity panel, inline approvals), approvals inbox, apps, schedules, audit, usage, settings. Mock mode swaps only the transport. | `web/src` |
| Deploy | `deploy/gcp/up.sh` brings up GKE, Substrate and stock kagent, swaps in the Workbench controller image through kagent's own Helm chart (not forked), and runs the smoke test. | `deploy/`, `.github/workflows/deploy.yaml` |

## How an approval flows

From [ADR 0002](adr/0002-approvals.md) and `internal/approval`:

1. The agent calls a gated tool and kagent pauses the task with a HITL
   `tool_approval_request`.
2. Workbench learns of the pause from kagent's signed push notification to
   the hooks listener, or when a client lists the session.
   `approval.Service.Observe` is idempotent, keyed by a fingerprint of the
   pause.
3. `policy.Classify` puts each call in one of five kinds, least to most
   severe: ordinary, new spend, data deletion, IAM change, production deploy.
   The approval takes its most severe call's kind, and `Route` decides who may
   approve it.
4. A client calls `ApprovalService.Decide`; clients never answer kagent's
   pause themselves. Workbench sends the answer into the paused task as the
   conversation's owner and records who really decided.
5. A requester can never approve their own production deploy or IAM change.
   That is checked in `policy.MayDecide`, by a CHECK constraint on `approval`,
   and again in `registry.Promote`.
6. No agent tool deploys to production. `workbench_request_promotion` only
   asks. On approval Workbench deploys the exact previewed digest, and a
   unique index allows one production deployment per approval.
7. Answers for the four risky kinds are never remembered: only "once".

## Strengths

- **The embedding is clean.** Only kagent's documented `app.Options` hooks
  are used, kagent is pinned to v1.0.1, and kagent's chart is not forked.
  Upgrades should stay manageable.
- **Production rights are enforced in more than one place** (code, database,
  promotion) and kept apart from the agent's credentials. That is the right
  shape for letting non-engineers ship apps.
- **Thin clients and a server-owned catalogue** make Teams and mobile new
  renderers, not rewrites. The server already supports linked identities,
  FCM and Teams webhooks.
- **Credentials stay out of the sandbox.** Model keys go through the
  gateway, git credentials are injected at egress, and tool servers use their
  own identity.
- **The documentation is honest** about what is tested, built, or run on a
  cluster.

## Risks and gaps

In rough order of importance.

1. **Sandbox code can call risky preview tools directly.** The sandbox can
   reach the tool servers over the network, so it can call
   `cloudrun_set_iam_invoker`, `bigquery_delete_table` and similar without
   kagent's pause. Production is safe; preview-level IAM changes, deletions
   and spend are not. The planned fix (a short-lived token minted when an
   approval is granted, bound to the call and checked by the tool server) is
   not built. It should land before the pilot with five to ten requesters.
2. **Gating is per server, not per tool, under the Claude harness.** The
   Claude pack gates only `cloudrun-mcp`, so BigQuery's deletion and spend
   tools are never paused today. The Gemini template does split Cloud Run's
   read-only tools from the ones that change things.
3. **The always-ask rules are written twice.** `server/internal/policy`
   (`Default`) and `tools/policy` each hold their own glob patterns, and the
   server does not import the tools package. They already differ: the
   server's IAM rule is `*iam*`, `*_grant_*`, `*_revoke_*`, `*set_policy*`;
   the tools package uses `*_iam_*`. A test asserting that every tool-server
   tool gets the expected kind from the server's policy would catch drift.
4. **There are two builders.** The Claude pack in `agents/` has never run;
   the Gemini builder on the test cluster is a different, tools-only agent
   with its own prompt. Their behaviour and assumptions can drift apart.
5. **Unproven paths.**
   - A request through GitLab to a Cloud Run preview has not run end to end.
   - The A2UI DataPart spike has not run, so components reach clients only
     as tool results.
   - Nothing reports gateway usage to the server yet, so spend limits have no
     real data behind them.
   - The web container image has never been built.
6. **kagent's library API is alpha.** Pinning is the right mitigation;
   expect breaking changes on upgrade and take them through the test cluster.
7. **One process does several jobs.** The API, the hooks listener and the
   workers share a process. Workers are leader-elected through
   controller-runtime, which is fine at this scale; confirm the hooks
   listener behaves correctly with more than one replica.
