# Workbench

A stakeholder workspace built on [kagent](https://github.com/kagent-dev/kagent).
A person signs in with their company account, asks for an app in plain
language, watches an agent build it in a sandbox, approves the steps that
matter, and gets a running app with a record of everything that happened.

Start with [docs/README.md](docs/README.md), the index to the developer docs
and the platform and infra docs, including the
[Google Cloud setup map](docs/platform/gcp-setup-map.md). The
[PRD](docs/prd.md) says what the product is for.
[docs/architecture.md](docs/architecture.md) and [docs/status.md](docs/status.md)
were written during the build and are partly out of date.

```
                ┌─────────── web (React) ── later: Teams bot, iOS/Android
                │  gRPC-Web + A2A, bearer token, same origin (/api)
                ▼
┌──────────────────────── Workbench server (one Go process) ────────────────────────┐
│ kagent core (app.Run) ─ sessions, A2A gateway, HITL, checkpoints, schedules,      │
│                         sandboxes, Substrate, kagent gRPC API, /mcp               │
│  + identity    bearer tokens, company OIDC + linked Microsoft identities          │
│  + authz       directory groups → requester / approver / platform / auditor       │
│  + workbench.v1 gRPC  Identity, Approval, App, Audit, Notification, Usage,        │
│                       Component                                                   │
│  + /mcp tools  workbench_show, _register_app, _record_deployment,                 │
│                _request_promotion, _get_app                                       │
│  + hooks :8090 kagent push notifications (JWT-verified), gateway usage            │
│  + workers     decision redelivery, BigQuery audit export                         │
└───────────────┬───────────────────────────────────────────────┬───────────────────┘
                │ PostgreSQL: kagent schema + workbench schema  │ production deploys
                ▼                                               ▼ (approved only)
   platform agents and crew bots (Gemini, on kagent) ──► tools/: GitLab, Cloud Run
   via model gateway (LiteLLM → Vertex AI)                 preview, Artifact Registry,
                                                           BigQuery, build, Jira, browser
                                                           MCP servers
```

## Repository

| Path | What |
|---|---|
| [`proto/workbench/v1`](proto/workbench/v1) | The API every surface uses (buf, lint-clean) |
| [`catalogue/`](catalogue) | The A2UI v0.9.1 component catalogue shared by every surface, with examples |
| [`server/`](server) | The Workbench server: kagent's controller as a library, plus Workbench's parts |
| [`web/`](web) | The requester web app (React, Vite); runs fully in mock mode |
| [`tools/`](tools) | GCP and GitLab MCP tool servers, preview-only, with kagent manifests |
| [`agents/`](agents) | The crew bot pack, crew templates, skills, prompts, the skills image and model gateway config (the platform agents' templates are in [`deploy/agents`](deploy/agents)) |
| [`scaffolds/`](scaffolds) | Golden paths: FastAPI on Cloud Run, Streamlit on BigQuery, React + Express, Python MCP server |
| [`deploy/`](deploy) | Example configuration, Helm overlay on kagent's chart, Workbench chart, database grants |
| [`docs/`](docs) | PRD, architecture and tech stack, decision records, status |

## The approval model in one paragraph

An agent's risky tool call pauses as a kagent HITL request. Workbench
classifies it (production deploy, IAM change, data deletion, new spend, or
ordinary), routes it to whoever may decide, and shows it on every surface
through `ApprovalService`. When someone decides, Workbench sends the answer
into the paused task, recording who really decided. A requester can never
approve their own production deploy; that rule is enforced in code, in a
database constraint, and again at promotion. Production is only ever reached
by Workbench itself deploying an approved, previewed image digest. Details and
known gaps: [ADR 0002](docs/adr/0002-approvals.md).

## Develop

Go 1.27+ (`GOTOOLCHAIN=auto` fetches it), Node 22, PostgreSQL 16 for
database tests, `buf` for the API.

```sh
# Server
cd server
WORKBENCH_TEST_DATABASE_URL=postgres://postgres@localhost:5432/workbench_test go test ./...
go build -o bin/workbench ./cmd/workbench
bin/workbench --config ../deploy/controller.example.yaml \
              --workbench-config ../deploy/workbench.example.yaml --check-config

# Web app, no backend needed
cd web && npm ci && npm run dev        # mock mode: see web/README.md

# Regenerate API code after editing proto/
buf lint && buf generate
```

## Deploy

Workbench is deployed to Google Cloud by [`deploy/gcp/up.sh`](deploy/gcp/up.sh),
one phase at a time, through the `deploy` GitHub workflow
([`.github/workflows/deploy.yaml`](.github/workflows/deploy.yaml)). The
platform docs cover it end to end:

- [Deploy pipeline](docs/platform/deploy-pipeline.md): the workflow, its
  variables and secrets, each phase, and how to roll back.
- [Google Cloud setup map](docs/platform/gcp-setup-map.md): every Google Cloud
  resource the system needs and how to check it.
- [Cluster](docs/platform/cluster.md), [access and security](docs/platform/access-and-security.md)
  and [operations](docs/platform/operations.md).
