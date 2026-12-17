# The Workbench server

This guide is for engineers who change or debug the Go server in `server/`. It covers what the process is, every binary under `server/cmd`, a map of `server/internal`, configuration, the gRPC services and HTTP endpoints, background workers, the database and its migrations, how an approval travels end to end, and how to test. The API itself (every service and RPC, who may call it, and how clients reach it) is in [api.md](api.md). Facts here were checked against the code; each section links the file it comes from.

## Contents

1. [What the process is](#1-what-the-process-is)
2. [Binaries under server/cmd](#2-binaries-under-servercmd)
3. [Package map of server/internal](#3-package-map-of-serverinternal)
4. [Configuration](#4-configuration)
5. [gRPC services](#5-grpc-services)
6. [HTTP listeners and endpoints](#6-http-listeners-and-endpoints)
7. [Background workers](#7-background-workers)
8. [The database and migrations](#8-the-database-and-migrations)
9. [How an approval flows end to end](#9-how-an-approval-flows-end-to-end)
10. [Testing](#10-testing)
11. [Recipes](#11-recipes)

## 1. What the process is

The Workbench server is kagent's controller with Workbench compiled in. One process serves kagent's API and Workbench's, uses one database and writes one audit stream ([`server/cmd/workbench/main.go`](../../server/cmd/workbench/main.go), package comment). The design decision is [ADR 0001](../adr/0001-embed-kagent.md).

kagent is a Go library dependency (`github.com/kagent-dev/kagent/go` in [`server/go.mod`](../../server/go.mod)). `run` in `main.go` builds Workbench's parts and hands them to kagent's `app.Run` through `app.Options`:

| `app.Options` field | What Workbench passes | Where |
|---|---|---|
| `Authenticator` | `identity.Authenticator`: bearer tokens from company OIDC, linked Microsoft identities, personal tokens and CI keys, and the server's own loopback delegation tokens | [`internal/identity/identity.go`](../../server/internal/identity/identity.go) |
| `Authorizer` | `authz.Authorizer`: kagent's `CollectionAuthorizer`, roles from directory groups | [`internal/authz/authz.go`](../../server/internal/authz/authz.go) |
| `ExtraMigrations` | Workbench's goose migrations in schema `workbench`, tracking table `workbench_migrations` | [`server/migrations/migrations.go`](../../server/migrations/migrations.go) |
| `GRPCServices` | `api.Server.Register`: the 26 `workbench.v1` services | [`internal/api/api.go`](../../server/internal/api/api.go) |
| `MethodPolicies` | `api.MethodPolicies()`: an access mode for every Workbench method | `api.go` |
| `MCPExtensions` | `mcptools.Tools.Register`: Workbench's tools on kagent's `/mcp` endpoint | [`internal/mcptools/mcptools.go`](../../server/internal/mcptools/mcptools.go) |
| `SetupWithManager` | Workbench's background workers, added to kagent's controller-runtime manager | `main.go`, `run` |

Next to `app.Run`, `run` starts up to three more HTTP listeners in the same `errgroup`: the hooks listener, the Teams messaging listener and the preview proxy (section 6).

Two things `run` changes in kagent's own configuration before starting:

- `keepConversations` sets `sessions.idleTtl` to 0 when the file does not set it, so kagent never deletes idle sessions that Workbench still links to (`main.go`).
- `openDB` opens a second pool on kagent's read/write database login with `search_path` set to `workbench`. Workbench's `store` package uses this pool (`main.go`, `openDB`).

In a cluster the process runs as kagent's controller Deployment, named `kagent-controller` by `deploy/gcp/up.sh` (`phase_workbench`, `phase_smoke`). The image is built from [`server/Dockerfile`](../../server/Dockerfile), which stamps the kagent version (`KAGENT_VERSION`, default `v1.0.1`) and Substrate version into the binary because kagent's controller refuses to start when the chart's harness images belong to another release.

### Startup order in `run`

Reading `run` top to bottom is the quickest way to learn how the parts connect. In order it:

1. Loads and validates kagent's controller config and Workbench's config (`--check-config` returns here).
2. Reads `identity.internalKeyFile`, opens the database pool, builds the authorizer and authenticator.
3. Dials kagent over loopback (`kagent.Dial`) with delegation tokens minted by the authenticator.
4. Builds audit, notifications (SMTP, Teams webhook, FCM), the app registry and its deployer, the approval service, the component validator and the usage meter.
5. Builds crew provisioning and the model gateway client (`crewProvisioner`), crews and bots (`newCrewsAndBots`), lessons (`newLessons`), the work-ledger conductor, ingestion (`setupIngest`), integrations (`setupIntegrations`) and bot runners (`botRunnables`).
6. Builds `api.Server`, then optional parts that hang off it: preview proxy, evidence bucket, readiness, auto-create and default seeding, crew secrets, schedules, access tokens, MCP tools, images, the setup browser, connectors, the Library, the bot library, workflows, hooks, Teams messaging, write-back and the Review panel.
7. Calls `app.Run` and the extra listeners.

Most parts are optional: a missing config section leaves the field nil, and the matching RPCs answer `Unimplemented`, `Unavailable` or `FailedPrecondition` (see the comments on each field of `api.Server` in `api.go`).

## 2. Binaries under server/cmd

| Binary | What it is | Entry point | Built by |
|---|---|---|---|
| `workbench` | The server (sections 1 to 9). Also has one-shot operator modes, listed below. | [`cmd/workbench/main.go`](../../server/cmd/workbench/main.go) | `server/Dockerfile` default `CMD=workbench` |
| `workbench-ingest` | Only the work-ingestion webhook receivers, for the always-on node pool. Reads the `ingest` section of the same `workbench.yaml`, needs no database, publishes to Pub/Sub and tells the waker to start the paused pool. Serves only `/hooks/ingest/*` and `/healthz`. | [`cmd/workbench-ingest/main.go`](../../server/cmd/workbench-ingest/main.go) | `CMD=workbench-ingest` in [`deploy/gcp/cloudbuild.yaml`](../../deploy/gcp/cloudbuild.yaml) |
| `workbench-mockllm` | A scripted OpenAI-compatible model (kagent's `mockllm` library) for the smoke test. It always answers by calling `workbench_request_promotion`, so the test gets a real production-deploy pause without a real model. Script: [`cmd/workbench-mockllm/script.json`](../../server/cmd/workbench-mockllm/script.json). | [`cmd/workbench-mockllm/main.go`](../../server/cmd/workbench-mockllm/main.go) | `CMD=workbench-mockllm` in `cloudbuild.yaml` |
| `workbench-smoke` | The end-to-end smoke test, run from a workstation through a port-forward (section 10). Subcommands `keys`, `run`, `chat`. | [`cmd/workbench-smoke/main.go`](../../server/cmd/workbench-smoke/main.go) | `go run`, from `deploy/gcp/up.sh smoke` |
| `library-seed` | Imports the skills in `agents/skills` into the Library as organisation entries through `LibraryService`, optionally submitting each for review. `--dry-run` needs no server. | [`cmd/library-seed/main.go`](../../server/cmd/library-seed/main.go) | `go run` by hand |
| `wb` | The command-line client: device-flow sign-in, gRPC-Web (default) or native gRPC, approvals, apps, audit, usage, chat over A2A, personal tokens, work through `/mcp`, and `wb call` for any method. It decides nothing itself. User guide: [docs/cli.md](../cli.md). | [`cmd/wb/main.go`](../../server/cmd/wb/main.go) | `go build ./cmd/wb` |

### Flags of `workbench`

From `main` in `cmd/workbench/main.go`:

| Flag | Default | Purpose |
|---|---|---|
| `--config` | `/etc/kagent/controller.yaml` | kagent's controller configuration, exactly as kagent documents it |
| `--workbench-config` | `/etc/workbench/workbench.yaml` | Workbench's configuration |
| `--check-config` | off | Load and validate both files, then exit. CI runs this against the example files. |
| `--check-integration-access <id>` | | Print what a GitLab integration's stored token may do on its project (scopes, project role), never the token, then exit. Run in the server pod. ([`access.go`](../../server/cmd/workbench/access.go)) |
| `--add-bot-tools <spec>` | | Grant bots tools or turn handoff on, audited as `workbench-deploy`: `<bot id>:<server>:<tool>[,<tool>...][;...]` or `<bot id>:+handoff`. ([`addtools.go`](../../server/cmd/workbench/addtools.go)) |
| `--set-bot-status <spec>` | | Pause or resume a bot: `<bot id>:<paused\|active>[:<reason>]`. Retiring is not offered. ([`setstatus.go`](../../server/cmd/workbench/setstatus.go)) |
| `--add-crew-tools <spec>` | | Widen crews' tool grants, same shape as `--add-bot-tools` without handoff. Nothing is removed. ([`crewtools.go`](../../server/cmd/workbench/crewtools.go)) |

The operator modes open the database and the services the way `run` does, so they must run where the server's config and secrets are mounted (the server pod).

### Flags and environment of the other binaries

| Binary | Flags | Environment |
|---|---|---|
| `workbench-ingest` | `--workbench-config` (default `$WORKBENCH_CONFIG` or `/etc/workbench/workbench.yaml`), `--listen` (default `$LISTEN_ADDR` or `:8090`), `--waker-url` (default `$WAKER_URL`, else `ingest.wakerUrl`) | Google default credentials for Pub/Sub |
| `workbench-mockllm` | none | `LISTEN_ADDR` (default `:8080`) |
| `workbench-smoke run` | `-api` (default `http://localhost:8083`), `-agent`, `-key`, `-issuer`, `-audience`, `-requester-group`, `-approver-group`, `-timeout` (3m) | none |
| `library-seed` | `--skills`, `--api`, `--plaintext`, `--token-file`, `--submit`, `--dry-run` | none |
| `wb` | `--server`, `--transport grpc-web\|grpc`, `--json`, per-command flags | `WB_CONFIG_DIR`, `WB_TOKEN` and `WB_SERVER` (a personal token or CI key for `/mcp` commands; [`cmd/wb/work.go`](../../server/cmd/wb/work.go)) |

## 3. Package map of server/internal

One line per package, grouped by concern. Each package's own doc comment (top of its main file) is the authority. Rules live in the domain packages; `api` and `mcptools` only translate between the wire and the domain.

### Identity and authorization

| Package | Purpose |
|---|---|
| [`identity`](../../server/internal/identity/identity.go) | The authenticator. Verifies company OIDC tokens, linked-issuer tokens (Teams, Microsoft `oid`), personal tokens (`wbp_`) and CI keys (`wbk_`), and mints and verifies HMAC delegation tokens for loopback calls. Defines `Caller`. |
| [`authz`](../../server/internal/authz/authz.go) | Roles from directory groups: requester, approver, platform engineer, auditor. Implements kagent's `CollectionAuthorizer` (what requesters may do with kagent resources, limited to `agentNamespaces`). |
| [`accesstoken`](../../server/internal/accesstoken/accesstoken.go) | Issues, lists, revokes and checks personal tokens and crew CI keys. They act as their person, within a scope (`read` or `run`), and work on `/mcp` only. |
| [`kagent`](../../server/internal/kagent/kagent.go) | The loopback client into kagent's own API (sessions, A2A tasks, schedules, inventory) as a given principal with delegation tokens, so kagent's own checks apply. |

### Approvals, human-in-the-loop and policy

| Package | Purpose |
|---|---|
| [`policy`](../../server/internal/policy/policy.go) | Classifies a tool call into an action kind (`ordinary`, `production_deploy`, `iam_change`, `data_deletion`, `new_spend`, `bot_change`, `workflow_change`, `data_sharing`, `connector_deploy`, `workflow_publish`, `library_publish`) and says who may decide it. `toolservers.json` is a byte-identical copy of `tools/policy/table.json`. Holds the reviewer-bot risk rules (`review.go`). |
| [`hitl`](../../server/internal/hitl/hitl.go) | Reads and writes kagent's human-in-the-loop A2A extension (`https://kagent.dev/extensions/hitl/v1`): pause requests, `ask_user` questions, decisions. |
| [`approval`](../../server/internal/approval/approval.go) | The approval service: turns pauses into approvals, routes them, takes decisions from any surface, delivers them back to the paused task with retries. `actions.go` covers approvals with no pause behind them; `review.go` covers the crew's approval-reviewer bot. |

### Crews, bots, the Library and lessons

| Package | Purpose |
|---|---|
| [`crew`](../../server/internal/crew/crew.go) | Crews: members, roles (member, maintainer), namespace, service identity, LiteLLM gateway key and budget, tool grants, policy ceiling, allowed models, start policy, shared sessions. `provision.go` and `credentials.go` do the Kubernetes and Substrate side. |
| [`bot`](../../server/internal/bot/bot.go) | Bots: a kagent Agent plus goal, routing targets, schedules, heartbeat, milestones, memory scope and tools. Applies each bot's Agent in its crew's namespace (`agents.go`), runs and tracks bot sessions (`runs.go`), handles self-change requests (`changes.go`). |
| [`bot/heartbeat`](../../server/internal/bot/heartbeat/heartbeat.go) | Plain-code checks of what a bot watches (GitLab, Jira); starts a model session only when something changed. |
| `bot/pack`, `bot/templates` | Embedded copies of `agents/bots` and `agents/bots/seeds`, because the server image is built from `server/` alone. |
| [`botlib`](../../server/internal/botlib/botlib.go) | The bot library: publish a crew's bot to the Library, use, copy, pin and follow versions. |
| [`autocreate`](../../server/internal/autocreate/autocreate.go) | Creates crews and bots that routing names but Workbench lacks, when someone presses Create; seeds the default crews and each person's "My work" crew; crew templates and duplication. `autocreate/defaults` embeds a copy of `agents/crews/defaults.yaml`. |
| [`library`](../../server/internal/library/library.go) | The Library: agents, skills, MCP servers, workflows, app views and bots as digest-pinned OCI artifacts; publish is a `library_publish` approval; install opens a GitOps merge request. |
| [`lesson`](../../server/internal/lesson/lesson.go) | The learning loop: `lesson_propose` and `memory_recall`, scopes, pgvector recall, consolidation, promotion into Library skills, crew conventions. |
| [`workflow`](../../server/internal/workflow/workflow.go) | Crew workflow graphs: drafts, publish (a `workflow_publish` approval), runs as work-ledger goals, scheduled triggers (`run.go`). |
| [`components`](../../server/internal/components/components.go) | Validates and stores A2UI surfaces against the Workbench catalogue (`catalog.json`, a copy of `catalogue/catalog.json` that CI compares). |

### Work ledger, audit and evidence

| Package | Purpose |
|---|---|
| [`ledger`](../../server/internal/ledger/ledger.go) | The conductor and work ledger: goals split into tasks, each run as its own kagent session, done only when an independent check passes. Boards (`board.go`), dependency graphs, phase templates (`phases.go`), the Review panel (`panel.go`). |
| [`audit`](../../server/internal/audit/audit.go) | Records events into the hash-chained `audit_event` table and exports them to BigQuery (`bigquery.go`). |
| [`evidence`](../../server/internal/evidence/evidence.go) | Reads the screenshots checks cite, from the `work.evidenceBucket` Cloud Storage bucket. |
| [`readiness`](../../server/internal/readiness/readiness.go) | Says what an integration, crew, bot or the routing rules still need before work can run, and where each fix is. |

### Ingestion, write-back, messaging and notifications

| Package | Purpose |
|---|---|
| [`ingest`](../../server/internal/ingest/item.go) | Turns GitLab, Jira, Cloud Monitoring, Grafana and Teams events into work items: receivers, the queue (Pub/Sub or in-memory), the consumer that routes by rules and starts bots, the dispatcher, the Jira poller, handoffs, dry-run routing. |
| [`writeback`](../../server/internal/writeback/config.go) | Posts bot results back to the source: GitLab notes, Jira comments, Teams replies; reads pipeline state for bots. |
| [`messaging`](../../server/internal/messaging/messaging.go) | Channel-neutral chat: the same conversation as the web app, over a messaging channel. |
| [`messaging/teams`](../../server/internal/messaging/teams/transport.go) | The Microsoft Teams channel: Bot Framework transport, request verification, Adaptive Card rendering. |
| [`notify`](../../server/internal/notify/notify.go) | Stores every notice for the in-app list and sends the chosen ones by email (SMTP), Teams and FCM mobile push. |

### Integrations, connectors and the setup browser

| Package | Purpose |
|---|---|
| [`integration`](../../server/internal/integration/service.go) | Connects a Jira project, GitLab project or alert source from the app: parses pasted URLs, seals credentials, adds webhooks, pollers, import, repo routing (`.workbench/routing.yaml`), setup runs, the GitLab Connect OAuth flow (`connect.go`) and the guided setup browser pods (`browserrun.go`, `browserkube.go`). |
| [`connector`](../../server/internal/connector/connector.go) | Takes a crew's connector (an MCP server built from the scaffold) from a test copy in its own namespace to an approved GitOps deploy. |

### Apps, previews, images and usage

| Package | Purpose |
|---|---|
| [`registry`](../../server/internal/registry/registry.go) | The app catalogue, environments and promotion to production; `cloudrun.go` deploys to Cloud Run, `LogDeployer` only records. |
| [`preview`](../../server/internal/preview/preview.go) | The preview proxy: serves an app's IAP-protected test version on an origin of its own so the web app can frame it; signs tickets and service JWTs. |
| [`images`](../../server/internal/images/images.go) | The Designer's image tool through the model gateway's image-spend key; keeps images for the conversation's requester. |
| [`usage`](../../server/internal/usage/usage.go) | Meters spend reported by the model gateway and enforces limits and crew budgets. |
| [`schedule`](../../server/internal/schedule/schedule.go) | Changes kagent scheduled runs as the person and audits each change. |

### Storage, configuration and helpers

| Package | Purpose |
|---|---|
| [`store`](../../server/internal/store/store.go) | The only package that writes SQL. One file per area (approvals, crews, work, ingest, library and so on). `ErrNotFound` and `ErrConflict` are the errors the API maps to status codes. |
| [`config`](../../server/internal/config/config.go) | Workbench's configuration file: types, defaults and `Validate`. |
| [`duration`](../../server/internal/duration/duration.go) | Lets config files write durations as `"30s"`. |
| [`api`](../../server/internal/api/api.go) | The gRPC handlers for every `workbench.v1` service (see [api.md](api.md)). |
| [`mcptools`](../../server/internal/mcptools/mcptools.go) | Workbench's tools on kagent's `/mcp` (section 6). |
| [`hooks`](../../server/internal/hooks/hooks.go) | The internal HTTP listener: kagent push notifications, gateway usage reports, ingest receivers, health. |
| [`testdb`](../../server/internal/testdb/testdb.go) | A fresh, migrated schema per database test (section 10). |

## 4. Configuration

The server reads two files. kagent's file stays exactly what kagent documents; Workbench's own settings sit in a second file ([`internal/config/config.go`](../../server/internal/config/config.go), package comment).

| File | Example | Loaded by |
|---|---|---|
| kagent controller config (`--config`) | [`deploy/controller.example.yaml`](../../deploy/controller.example.yaml) | kagent's `kconfig.Load`, then `keepConversations`, `DefaultController`, `Validate` (`run` in `main.go`) |
| Workbench config (`--workbench-config`) | [`deploy/workbench.example.yaml`](../../deploy/workbench.example.yaml) | `config.Load`: strict YAML (unknown keys are errors), then `Config.Validate` |

With Helm, kagent's chart generates the controller file ([`deploy/helm/values-workbench.yaml`](../../deploy/helm/values-workbench.yaml)). How the files and secrets are mounted in the cluster is a platform topic.

### What the server takes from kagent's file

- `server.bindAddress` (`:8083` in the example): kagent's gRPC, gRPC-Web and `/mcp` port. Workbench dials it on loopback (`kagent.Dial`), and fetches kagent's push signing keys from `http://<loopback>/.well-known/jwks.json` (`hooks.RemoteKeys` in `run`).
- `database.readWrite.urlFile` and `.role`: Workbench's own pool (`openDB`). kagent's owner login runs the migrations, Workbench's included.
- `database.schema` (`kagent`): kagent's tables. Workbench's are in `workbench`.
- `push.*`: kagent signs push notifications with this key; Workbench verifies them.

### Sections of the Workbench file

Every section is a field of `config.Config`. Defaults are set in `Config.Validate`; the example file comments each one.

| Section | Turns on | Notes and defaults |
|---|---|---|
| `publicUrl`, `publicExposure` | Links in notifications, OAuth redirect | |
| `identity.issuers`, `identity.internalKeyFile` | Sign-in | Required. Issuer kinds `company` and `linked`; `jwksFile` is for test issuers; `emailGroups` grants groups by verified email ([`identity.Issuer`](../../server/internal/identity/identity.go)). |
| `authorization` | Roles | `platformGroups` and `agentNamespaces` are required ([`authz.Config`](../../server/internal/authz/authz.go)). |
| `approvals`, `defaultApproverGroup` | Approval policy | One of them is required. Without `approvals`, `policy.Default(defaultApproverGroup)` is used. |
| `hooks` | Hooks listener | `bindAddress` default `:8090`. `callbackUrl` must end in `/hooks/a2a` and then needs `pushIssuer`. `usageSecretFile` verifies gateway usage reports. |
| `production` | Promotions | `deployer: cloudrun` with `cloudRun.project` and `.region`; anything else becomes `log` (recorded, nothing deployed). |
| `audit.bigQuery` | BigQuery export | `interval` default 30s. |
| `notifications` | Email, Teams webhook, FCM | SMTP auth from env `SMTP_USERNAME`, `SMTP_PASSWORD` (`smtpAuth`). |
| `redeliverInterval` | Decision redelivery | Default 5s. |
| `crews` | Crew provisioning | `kubernetes`, `gcpProject`, `liteLLM` (gateway URL, master key, `agentModel`, `models`, `hiddenModels`), budgets, `syncInterval` (10m), `botPrerequisites`, `botAgents`, `seedDefaults`, `credentialProvider`. `gcpProject` and `liteLLM` need `kubernetes: true`. |
| `work` | Work ledger | `phaseAgents` (planner and builder together, or neither), `reportAgent`, `maxAttempts`, `sweepInterval` (30s), `evidenceBucket`. |
| `ingest` | Work ingestion | `routingRulesFile`, `queue: pubsub` (else in-memory, lost on restart), `wakerUrl`, `integrationKeyFile`, per-source secrets, Jira polling ([`ingest/config.go`](../../server/internal/ingest/config.go)). |
| `integrations` | Integrations page | Needs `ingest.integrationKeyFile`. `credentialKeyFile`, `allowedHosts`, `allowInsecure` (tests only), `gitlabConnect`, `setupBrowser` (needs `crews.kubernetes`). |
| `writeBack` | Replies to sources | GitLab and Jira credentials ([`writeback/config.go`](../../server/internal/writeback/config.go)). |
| `messaging` | Teams chat | `bindAddress` default `:8091`, `defaultAgent`, `streamInterval`, `teams.*`. |
| `preview` | Preview proxy | `bindAddress` default `:8092`, `origin`, `servicePrefix`, `idToken` (`jwt` default, `metadata`, `none`), `audience`, `sessionTtl`. |
| `library` | The Library | OCI `repository`, `reviewerGroups`, `gitops.gitlab`, `pathTemplate`, `reconcileInterval` (30s), `inMemory` (development only) ([`library/config.go`](../../server/internal/library/config.go)). |
| `lessons` | Learning loop | `gateway` (embedding and chat models), `consolidateInterval` (1h), `promoteAfter`, `similarity`. |
| `images` | Designer images | `gateway`, `apiKeyFile`, `model`, `priceUsd` (0 to 1), `agents` (namespace/name). |
| `bots` | Bot runs | `run: true` to run bots at all; `heartbeatTick` (30s), `trackInterval` (1m), read-only GitLab and Jira credentials for heartbeats. |
| `connectors` | Connector test copies and deploys | Needs `crews.kubernetes` ([`connector/config.go`](../../server/internal/connector/config.go)). |

Every `*File` setting names a mounted secret file; the server reads it with `readSecret` and trims whitespace. Never put the value itself in the YAML.

### Environment variables the server reads

| Variable | Read by | Effect |
|---|---|---|
| `WORKBENCH_CREATED_CREW_BUDGET_CENTS` | `config.CrewsConfig.CreatedCrewBudget` | Overrides `crews.createdCrewBudgetCents` (default 2000) for crews made by Create |
| `SMTP_USERNAME`, `SMTP_PASSWORD` | `smtpAuth` in `main.go` | SMTP plain auth; unset means no auth (an allowlisted relay) |
| `KUBECONFIG` and in-cluster config | controller-runtime `ctrlconfig.GetConfig` in `crewProvisioner` | The cluster crews are provisioned in |
| Google application default credentials | `googleClients` in `main.go` | Cloud Run, IAM, Pub/Sub, BigQuery, GCS, FCM, Artifact Registry calls |
| `WORKBENCH_TEST_DATABASE_URL` | `testdb.New` | Database tests only |

kagent's own controller may read further environment variables; those are kagent's (not confirmed in the repo).

## 5. gRPC services

Workbench's 26 services are defined in [`proto/workbench/v1`](../../proto/workbench/v1) and all implemented by the single `api.Server` type. `Register` adds them to kagent's gRPC server through `guardedRegistrar`, which wraps every method with `authorizeRPC` (section 2 of [api.md](api.md) explains the checks). The table maps each service to its handler file; the RPCs and their rules are in [api.md](api.md).

| Service | Proto | Handler file(s) in `server/internal/api` | Domain package |
|---|---|---|---|
| `IdentityService` | `identity.proto` | `identity.go` | `identity`, `store` |
| `ApprovalService` | `approvals.proto` | `approvals.go` | `approval` |
| `AppService` | `apps.proto` | `apps.go` | `registry`, `crew`, `preview` |
| `AuditService` | `audit.proto` | `audit.go` | `audit`, `store` |
| `NotificationService` | `notifications.proto` | `notifications.go` | `notify`, `store` |
| `UsageService` | `usage.proto` | `usage.go`, `budget.go` | `usage`, `crew` |
| `ComponentService` | `components.proto` | `components.go` | `components` |
| `CrewService` | `crews.proto` | `crews.go`, `crewtemplates.go`, `duplicate.go`, `autocreate.go` | `crew`, `autocreate` |
| `WorkService` | `work.proto` | `work.go` | `ledger` |
| `WorkItemService` | `ingest.proto` | `ingest.go`, `reviewpanel.go`, `routing.go` | `ingest`, `ledger` |
| `AccessService` | `access.proto` | `access.go` | `accesstoken` |
| `LibraryService` | `library.proto` | `library.go` | `library` |
| `LessonService` | `lessons.proto` | `lessons.go` | `lesson` |
| `BotService` | `bots.proto` | `bots.go`, `botlibrary.go` | `bot`, `botlib` |
| `IntegrationService` | `integrations.proto` | `integrations.go`, `integration_setups.go`, `integration_setup_browser.go` | `integration` |
| `ScheduleService` | `schedules.proto` | `schedules.go` | `schedule` |
| `ReadinessService` | `readiness.proto` | `readiness.go` | `readiness` |
| `PreferenceService` | `preferences.proto` | `preferences.go` | `store` |
| `SearchService` | `search.proto` | `search.go` | reuses the List handlers |
| `FleetGraphService` | `graph.proto` | `graph.go`, `goalgraph.go` | `store`, `ledger` |
| `CrewSecretService` | `secrets.proto` | `secrets.go` | `integration.Sealer`, `store` |
| `SettingsService` | `settings.proto` | `settings.go` | `crew` |
| `EvidenceService` | `evidence.proto` | `evidence.go` | `evidence` |
| `WorkflowService` | `workflows.proto` | `workflows.go` | `workflow` |
| `EstimateService` | `estimates.proto` | `estimates.go` | `ledger`, `store` |
| `ImageService` | `images.proto` | `images.go` | `images` |

kagent's own services (sessions, agents, A2A, scheduled runs and others) are served on the same port. Their authorization goes through `authz.Authorizer.Check` and `Scope`.

## 6. HTTP listeners and endpoints

The server process has up to four listeners. Only kagent's port and the messaging listener are meant to be reached from outside the cluster, through the web tier's nginx ([`web/nginx/templates/default.conf.template`](../../web/nginx/templates/default.conf.template)).

| Listener | Default address | Config | Routes |
|---|---|---|---|
| kagent's server | `:8083` | controller `server.bindAddress` | gRPC and gRPC-Web for kagent and `workbench.v1`; `/mcp`; `/.well-known/jwks.json` (kagent's push keys); other kagent routes |
| Hooks | `:8090` | `hooks.bindAddress` | `POST /hooks/a2a`, `POST /hooks/usage`, `POST /hooks/ingest/...`, `POST /hooks/teams/notify`, `GET /healthz`, `GET /readyz` |
| Messaging | `:8091` | `messaging.bindAddress`, only with `messaging.teams` | `POST /bot/teams/messages`, `GET /healthz` |
| Preview proxy | `:8092` | `preview.bindAddress`, only with `preview` | `/_workbench/preview/open` (ticket exchange), `GET /healthz` (no cookie), everything else proxied to the app's test version |

### Hooks routes

From `hooks.Handler.ServeMux` ([`internal/hooks/hooks.go`](../../server/internal/hooks/hooks.go)) and `ingest.Receivers.Mount` ([`internal/ingest/receivers.go`](../../server/internal/ingest/receivers.go)):

| Route | Caller | Authentication | What it does |
|---|---|---|---|
| `POST /hooks/a2a` | kagent push notifications | Bearer JWT signed by kagent's push key, issuer `hooks.pushIssuer`, audience `hooks.callbackUrl` (`verifyPush`) | Reads the task back from kagent and runs `approval.Service.Sync`, then `ledger.Conductor.ObserveSession`. Returns 503 on failure so kagent retries. |
| `POST /hooks/usage` | Model gateway | `X-Workbench-Signature` HMAC of the body with `hooks.usageSecretFile` | Records usage reports in the meter. |
| `POST /hooks/ingest/gitlab`, `/jira`, `/cloudmonitoring`, `/grafana` | Sources set up with server-wide secrets | `X-Gitlab-Token`; `X-Hub-Signature: sha256=`; token or basic auth; Grafana signature headers | Normalises and publishes a work item. Mounted only when that source's secret is configured. |
| `POST /hooks/ingest/<source>/{key}` | Integrations made in the app | The key names integration and generation; the secret is derived from `ingest.integrationKeyFile` | Same, per integration. |
| `POST /hooks/teams/notify` | An external notifier | `messaging.teams.notifySecretFile` | Sends a Teams notification. Mounted only with that file. |
| `GET /healthz` | Probes | none | Always 200. |
| `GET /readyz` | Probes | none | 200 when the database answers a ping. |

The hooks listener is never exposed outside the cluster (package comment). `workbench-ingest` serves the same ingest receivers on the always-on pool, so webhooks are accepted while the workload pool sleeps.

### The /mcp tools

kagent serves `/mcp`; Workbench adds its tools in `MCPExtensions`. There are two kinds of caller ([`internal/mcptools/mcptools.go`](../../server/internal/mcptools/mcptools.go), [`person.go`](../../server/internal/mcptools/person.go)):

- **Agent runtimes.** kagent's runtime binding names the conversation and requester; tool arguments never do. `Tools.runtime` refuses any other caller.
- **People with a personal token or CI key** (`wb`, other MCP clients). The `gate` middleware lets a token reach only `initialize`, `ping`, `tools/list` and `tools/call` on person-facing tools its scope allows, and records each call.

| Group | Tools | Registered in |
|---|---|---|
| Apps and components | `workbench_show`, `workbench_register_app`, `workbench_record_deployment`, `workbench_request_promotion`, `workbench_get_app`, `workbench_get_requester`, `workbench_list_apps` | `mcptools.go`, `ledger.go` |
| Work ledger | `work_plan`, `work_report`, `work_board` | `ledger.go` |
| Library and lessons | `library_search`, `library_offers`, `lesson_propose`, `memory_recall` | `library.go`, `lessons.go` |
| Workflows | `workflow_blocks`, `workflow_draft` | `workflows.go` |
| Bots | `bot_options`, `bot_draft`, `bot_request_change`, `bot_milestone` | `botdraft.go`, `bots.go` |
| Approval reviewer | `approval_review_get`, `approval_review_decide` | `review.go` |
| Work items | `work_items_list`, `workbench_reply_to_work_item`, `work_item_start`, `work_item_ignore`, `work_item_handoff` | `workitems.go`, `handoff.go` |
| Reports and images | `report_schedule`, `report_make_dashboard`, `design_make_image` | `reports.go`, `dashboard.go`, `images.go` |
| Connectors | `connector_test_copy`, `connector_try_tool`, `connector_status`, `connector_request_deploy`, `connector_share`, `connector_list` | `connectors.go` |
| Integration setup | `integration_setup_offer` | `setup.go` |
| Person-facing (tokens allowed) | `workbench_whoami`, `list_work_items`, `read_board` (scope `read`); `create_goal`, `start_bot` (scope `run`) | `person.go`, `person_work.go` |

Which agents may call which tools is decided by each Agent's tool list in `agents/` and by the policy; this server does not keep a per-agent allowlist beyond that (the connector tools and images check the agent themselves).

## 7. Background workers

Workers are controller-runtime `Runnable`s added in `SetupWithManager` (`run` in `main.go`). A worker whose `NeedLeaderElection` returns true runs on the elected replica only.

| Worker | Package | Added when | Interval (default) | Leader only |
|---|---|---|---|---|
| `approval.Redeliver` | `approval` | always | `redeliverInterval` (5s) | yes |
| `approval.ReviewSweep` | `approval` | always | 1m; escalates reviewer-bot requests older than 30m | yes |
| `ledger.Sweeper` | `ledger` | always | `work.sweepInterval` (30s) | yes |
| `crew.GatewayReconciler` | `crew` | crew provisioning has keys, bot prerequisites, credentials or bot Agents | `crews.syncInterval` (10m); then `bots.SyncAgents` | yes (controller-runtime's default for a runnable that does not say) |
| `ingest.Consumer` | `ingest` | `ingest` set | queue-driven | no: the queue hands each message to one consumer, so every replica pulls |
| `ingest.Dispatcher` | `ingest` | `ingest` set | 15s; at most `DefaultMaxSessions` (5) sessions per integration | yes |
| `ingest.JiraPoller` | `ingest` | `ingest.jira.pollJql` set | `pollInterval` (5m), 2m overlap | yes |
| `integration.Pollers` | `integration` | `integrations` set | 5m | yes |
| `integration.RepoRoutingSyncer` | `integration` | `integrations` set | 5m | yes |
| `integration.BrowserReaper` | `integration` | `integrations.setupBrowser` set | 1m | yes (controller-runtime's default) |
| `workflow.Scheduler` | `workflow` | `library` set | 1m | yes |
| `library.Reconciler` | `library` | `library` set | `library.reconcileInterval` (30s) | yes |
| `lesson.Consolidator` | `lesson` | always | `lessons.consolidateInterval` (1h) | yes |
| `heartbeat.Scheduler` | `bot/heartbeat` | `bots.run: true` | `bots.heartbeatTick` (30s); a bot's own heartbeat is at least 1m | yes |
| `bot.Tracker` | `bot` | `bots.run: true` | `bots.trackInterval` (1m) | yes |
| `audit.BigQueryExporter` | `audit` | `audit.bigQuery` set | `interval` (30s) | yes |

Two jobs run outside the manager: default crew seeding starts in a goroutine at every start (`server.Missing.Seed`), and each person's "My work" crew is seeded in the background on their first sign-in (`links.Seen` calls `server.Missing.MyWork`). Both run only when `seedDefaults` says so (`crews.seedDefaults`, else on when crews are provisioned on a real cluster).

kagent's own controllers and its scheduled-run executor also run in the same manager. `authz.controlPlane` lets kagent's in-process control plane through, or every scheduled run would fail with "permission denied".

## 8. The database and migrations

### Two schemas, one database

| Schema | Owner | Contents | Migrated by |
|---|---|---|---|
| `kagent` (controller `database.schema`) | kagent | kagent's sessions, tasks and other records | kagent's built-in migration tracks |
| `workbench` | the owner role (`kagent_owner` in the example) | Workbench's tables: people, approvals, apps, crews, bots, work items, the audit chain, the Library, lessons, integrations and so on | kagent's runner, as `ExtraMigrations`, after kagent's own tracks |

Both use kagent's two logins. The owner login applies migrations; the read/write login serves queries. [`deploy/database/grants.sql`](../../deploy/database/grants.sql) is run once by a database administrator: it creates the `workbench` schema, installs pgvector (lessons need it), grants the read/write role DML on future tables, and documents the `REVOKE UPDATE, DELETE, TRUNCATE ON workbench.audit_event` that makes the audit trail append-only. `deploy/gcp/up.sh` reapplies that revoke after each deploy (`phase_workbench`).

### How migrations are numbered and applied

- Files live in [`server/migrations`](../../server/migrations), embedded with `//go:embed *.sql` ([`migrations.go`](../../server/migrations/migrations.go)).
- Each file is a goose migration named `NNNNNN_short_name.sql`, with `-- +goose Up` and `-- +goose Down` sections. Use `-- +goose StatementBegin` and `StatementEnd` around `DO $$ ... $$` blocks (see `000006_lessons.sql`).
- The version is the six-digit prefix. Applied versions are recorded in `workbench.workbench_migrations`.
- They run when the server starts: kagent's runner applies its own tracks, then Workbench's, so one run leaves the whole database at one version. The test helper uses the same runner (`migrations.RunUp` in `testdb.New`).
- The current files are `000001` to `000041` and `000044`. `000042` and `000043` are not present on this branch. Why they were skipped is not recorded in the repo, and whether the runner would accept a lower number added after `000044` was applied is not confirmed in the repo (goose's default is to refuse such out-of-order files). Take the next number above the highest file; do not fill the gap.

### Adding a migration

1. Create `server/migrations/<next number>_<what>.sql` with an Up and a Down section.
2. Only add. The standing rule for parallel work is "Migrations only add things (no deletes or rewrites of existing data)" ([`docs/plan/parallel-lanes.md`](../plan/parallel-lanes.md)). Commit `b1a0bff` ("Make migration 000044 add only") is an example.
3. Put any schema comment in the file: the migrations are the schema's documentation.
4. Add the store methods in `server/internal/store`, never SQL elsewhere.
5. Run the database tests (section 10). `testdb.New` applies every migration to a fresh schema, so a broken file fails fast.

### Number clashes between parallel branches

Two branches can pick the same next number. The rule in [`docs/plan/parallel-lanes.md`](../plan/parallel-lanes.md) ("Migrations" bullet) is: take the next free number when the PR opens, and the person merging renumbers at merge if two collide. Git history shows this in practice, for example `c4afff7` "P1.19: renumber the review panel migration to 000028" and `1bc5cc0` "Number the generated_image migration 000037, the next free version". When you rebase onto a branch that took your number, rename your file to the next free one and update any comment in other files that names it.

### Rolling back

Each migration has a Down section. `deploy/gcp/up.sh db-rollback` exists (`phase_db_rollback`); what it does is a platform topic. Do not restore over or delete live data.

## 9. How an approval flows end to end

An approval is how a person allows something an agent or bot asked to do. Most begin as a kagent human-in-the-loop pause; some (bot changes, Library publishes, connector deploys, workflow publishes) have no pause and run an `Applier` when allowed.

### A paused tool call

1. **The agent pauses.** kagent pauses a task whose tool call needs approval and records the request in the task's status message under the HITL extension ([`internal/hitl/hitl.go`](../../server/internal/hitl/hitl.go)).
2. **Workbench hears about it**, in one of two ways:
   - kagent posts a push notification to `POST /hooks/a2a`. `hooks.Handler.push` verifies the JWT and calls `approval.Service.Sync` as the system principal ([`internal/hooks/hooks.go`](../../server/internal/hooks/hooks.go)). Push callbacks are registered by `Sync`, `SyncSession` and the conductor with `kagent.Loopback.Watch`.
   - A client lists a session's approvals (`ListSessionApprovals`), which calls `SyncSession` and reads every paused task ([`internal/api/approvals.go`](../../server/internal/api/approvals.go)). This read-time path is what the smoke test checks.
3. **Observe.** `Sync` reads the task from kagent as the requester and calls `Observe` ([`internal/approval/approval.go`](../../server/internal/approval/approval.go)). A non-paused state supersedes pending approvals for the task. An `ask_user` question becomes an "input needed" notice, not an approval.
4. **Classify and route** (`observePause`). Each tool call is classified by `policy.Policy.Classify`; the crews that own the session add their ceilings (`ceilings`, via `crew.Service.SessionCeilings`), which can only make a kind stricter or deny a tool. The approval's kind is the strictest of its calls. `route` narrows the organisation's routing by every crew ceiling: the requester may decide only if every policy allows it, and approver groups are only those every policy names. Everyone who steered the session is excluded from deciding.
5. **Store.** `store.CreateApproval` is keyed by the request's fingerprint, so the same pause observed twice is one approval. An `approval.requested` audit event is written.
6. **Short cuts.** A call a crew ceiling denies is refused at once (`refuseDenied`). A production deploy for an app the requester does not own is refused (`notOwnersPromotion`). An `ordinary` call with a remembered answer is answered at once (`applyRemembered`), unless a ceiling asks on every call.
7. **Announce.** `announce` notifies the requester and everyone in the approver groups, plus named approvers.
8. **Decide.** A decider calls `ApprovalService.Decide` (web, `wb`), presses a Teams card (`messaging/actions.go`), or, for reviewable kinds, the reviewer bot calls `approval_review_decide`. `approval.Service.Decide` refuses if the approval is not pending, if the reviewer bot still has it, if the caller asked for or steered it, or if `Routing().MayDecide` says no. Only the requester may remember an answer, and never for an always-ask kind. Refusing an always-ask kind needs a reason.
9. **Record and side effects.** `store.Decide` saves it; an `approval.decided` audit event names decider and requester. An approved production deploy is promoted before the task resumes (`Promoter.Promote`, the registry). `Decided` hooks run (the Library uses one). An approval with no task runs its `Applier`.
10. **Deliver.** `deliver` sends the decision into the paused task: `tryDeliver` re-reads the task, checks it still waits for this exact request (fingerprint), builds `hitl.ToolApprovalResponse` and sends it with `kagent.Loopback.Send` as the requester, with the decider as actor. On success it writes `approval.delivered` and marks the approval delivered.
11. **Retry.** On failure the attempt is audited once per distinct error and retried with backoff by the leader-elected `Redeliver` worker. If kagent cannot find the task for an hour (`missingTaskGrace`), Workbench stops and records `approval.delivery_stale`.

### Approvals with no pause

`approval.Service.RequestAction` ([`actions.go`](../../server/internal/approval/actions.go)) opens an approval routed like any other of its kind; when it is allowed, the `Applier` registered for that kind in `approvals.Appliers` runs (`run` registers `bot_change` to bots, `connector_deploy` to connectors, `workflow_publish` to workflows). `RequestPromotion` and `RequestLibraryPublish` ([`library.go`](../../server/internal/approval/library.go)) are the same idea for promotions and Library versions.

### The approval reviewer bot

For `data_sharing`, `connector_deploy` and `workflow_publish`, `RequestReview` ([`review.go`](../../server/internal/approval/review.go)) hands the approval to the crew's `approval-reviewer` bot first. `BotDecide` lets it approve only what `policy.Assess` calls routine, re-assessed at decision time; anything else, and every escalation, goes to a crew maintainer who is not the requester (or the policy's approver group when the requester is the only maintainer). `ReviewSweep` escalates anything the bot has not decided within 30 minutes. A maintainer can `Reverse` an approval the bot gave.

To see the whole path work against a live cluster, run the smoke test (section 10); its eight checks follow this flow.

## 10. Testing

### What CI runs

From the `server` job in [`.github/workflows/ci.yaml`](../../.github/workflows/ci.yaml), in `server/`:

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test -race ./...     # with WORKBENCH_TEST_DATABASE_URL set to a pgvector Postgres 16
go build -o bin/workbench ./cmd/workbench
bin/workbench --config controller.yaml --workbench-config workbench.yaml --check-config
```

It also runs `deploy/database/grants.sql` twice on a scratch database, and checks that `deploy/gcp/audit-schema.json` matches `audit.TableSchema` in `internal/audit/bigquery.go`. The `api` job runs `buf lint`, `buf breaking` and checks `catalogue/catalog.json` equals `server/internal/components/catalog.json`.

### Unit tests

Most packages have `_test.go` files that use fakes (for example `crew/fake.go`, `integration/fake_test.go`, `audit.Memory`). They need nothing beyond Go:

```sh
cd server
go test ./...
```

### Database tests

Tests that call `testdb.New(t)` skip unless `WORKBENCH_TEST_DATABASE_URL` is set ([`internal/testdb/testdb.go`](../../server/internal/testdb/testdb.go)). `New` creates a schema named `wbtest_<random>`, migrates it with kagent's runner exactly as the server does, returns a `store.Store` on it, and drops the schema when the test ends. Packages that use it include `store`, `api`, `approval`, `audit`, `ingest`, `mcptools`, `registry`, `crew`, `bot`, `ledger`, `library`, `lesson` and `workflow`.

The database needs pgvector, because migration `000006` installs or uses the `vector` extension. CI uses `pgvector/pgvector:pg16`. Locally:

```sh
docker run -d --name wb-pg -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=workbench_test \
  -p 5432:5432 pgvector/pgvector:pg16
cd server
WORKBENCH_TEST_DATABASE_URL='postgres://postgres:postgres@localhost:5432/workbench_test?sslmode=disable' \
  go test -race ./...
```

The test role must be able to create schemas (and the extension, when it is not installed yet).

### The smoke test

`workbench-smoke` checks a deployed Workbench end to end through the same APIs a client uses ([`cmd/workbench-smoke/main.go`](../../server/cmd/workbench-smoke/main.go)):

1. `keys -dir DIR` writes a test issuer's `signing-key.json` and `jwks.json`. The server trusts the issuer because its config lists it with `jwksFile`.
2. `run` signs tokens for two test users (a requester and an approver) and checks, in order: both sign in with the right roles; the requester's conversation with the smoke agent pauses on a production deploy (from `workbench-mockllm`); the pause becomes an approval found through `ListSessionApprovals`; the requester cannot decide it; the approver approves it from the inbox; the task resumes and completes; the audit trail has the request, the decision and the delivery; kagent's push notification arrives and the requester is told.
3. `chat` runs one turn against a real model.

`deploy/gcp/up.sh smoke` (`phase_smoke`) applies [`deploy/smoke/smoke.yaml.tmpl`](../../deploy/smoke/smoke.yaml.tmpl) (the mock model and smoke agent), port-forwards `svc/kagent-controller` to `localhost:18083`, and runs `go run ./cmd/workbench-smoke run`. It refuses to run while the cluster is publicly exposed, because the smoke issuer is then off. On failure it prints recent controller warnings and the mock model's log.

### The CLI's tests

`cmd/wb` tests run a fake issuer and a fake server (kagent's `SessionService`, A2A and Workbench services behind a bearer check), so `go test ./cmd/wb` needs no network ([`cmd/wb/commands_test.go`](../../server/cmd/wb/commands_test.go)).

## 11. Recipes

### Run the server's config check locally

```sh
cd server
go build -o bin/workbench ./cmd/workbench
bin/workbench --config ../deploy/controller.example.yaml \
  --workbench-config ../deploy/workbench.example.yaml --check-config
```

The example controller file names secret files under `secrets/` relative to itself (paths are resolved by kagent's `ResolveControllerPaths`). CI copies both examples into a scratch directory and creates `secrets/database-owner-url`, `secrets/database-readwrite-url` and an ED25519 `secrets/push-private-key.pem` first (the `server` job), so do the same locally. `--check-config` returns right after `config.Load`, before any Workbench secret file is read (`run` in `main.go`).

### Add an RPC

1. Add the method and messages to the right file in `proto/workbench/v1`. Name it with a verb prefix that matches what it does: `MethodPolicies` derives kagent's access mode from the prefix (`accessFor` in `api.go`: `Get`, `List`, `Verify`, `Watch`, `Export`, `Parse`, `Check` read; `Create`, `Request`, `Register`, `Link`, `Import` create; `Delete`, `Unlink`, `Forget`, `Archive` delete; anything else update).
2. Run `buf lint` and `buf generate` from the repository root ([api.md](api.md), section on generation).
3. Implement the method on `*api.Server` in the service's handler file. Get the caller with `s.caller(ctx)`, put the rule in the domain package, and map errors with `toStatus` (or the package's own mapper such as `crewStatus`, `botErr`).
4. A new service also needs its `Unimplemented...Server` embedded in `api.Server`, a `Register...Server` call in `Register`, and its `ServiceDesc` in `MethodPolicies`. A method missing from `MethodPolicies` is closed by kagent's interceptor, never open.
5. Add a test next to the handler (`api/*_test.go` use `testdb` and a fake caller through `callerFrom`).

### Add a background worker

Implement `Start(ctx) error` and, if only one replica should run it, `NeedLeaderElection() bool { return true }`. Add it with `m.Add` in `SetupWithManager` in `main.go`, or append it to `ingestion.workers` if it belongs with ingestion or integrations.

### Find who may call something

Start at the handler in `server/internal/api`, then follow the call into the domain service: the permission check and its error message ("only the crew's maintainers ...") are there. [api.md](api.md) lists the rule per RPC.
