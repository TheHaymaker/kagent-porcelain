# Cluster

This doc is for the platform team that runs Workbench's GKE cluster. It covers what runs where: namespaces and workloads, the Helm releases and their values, the node pools and the waker that pauses them, NetworkPolicy and egress, resource sizes, the model gateway (LiteLLM) with its keys and budgets, and the database. How these get deployed is in [Deploy pipeline](deploy-pipeline.md). The GCP resources around the cluster (IAM, buckets, Pub/Sub, BigQuery, Cloud Armor) are in [GCP setup map](gcp-setup-map.md), and sign-in and secrets in [Access and security](access-and-security.md). Runbooks are in [Operations](operations.md).

## Contents

- [The cluster itself](#the-cluster-itself)
- [Namespaces and what runs in them](#namespaces-and-what-runs-in-them)
- [Helm releases and their values](#helm-releases-and-their-values)
- [Node pools and the waker](#node-pools-and-the-waker)
- [NetworkPolicy, Calico and egress](#networkpolicy-calico-and-egress)
- [Resource sizes](#resource-sizes)
- [The model gateway](#the-model-gateway)
- [Models and ModelConfigs](#models-and-modelconfigs)
- [The database](#the-database)

## The cluster itself

Made by the `infra` phase of [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh) (`phase_infra`).

| Setting | Value |
|---|---|
| Name | `workbench-dev` (`CLUSTER`) |
| Location | zonal, `us-central1-a` (`ZONE`, from `REGION`) |
| Release channel | rapid |
| Workload Identity | on, pool `<project>.svc.id.goog` |
| Extra APIs | `--enable-kubernetes-unstable-apis` for `certificates.k8s.io/v1beta1` `clustertrustbundles` and `podcertificaterequests`. Substrate needs both; `infra` dies if either is not served. |
| Initial pool | `default-pool`, 3 x `e2-standard-8`. The `resize` phase replaces it with two Spot pools (below). |

Whether the live cluster has been resized and has NetworkPolicy enforcement on is live state (set by hand; check live). `up.sh status` and `up.sh network-policy-check` print both.

## Namespaces and what runs in them

| Namespace | Made by | What runs there |
|---|---|---|
| `kagent` | `kagent install` (kagent's chart) and the `workbench` Helm release | Controller Deployment `kagent-controller`, running the `workbench-server` image; bundled PostgreSQL Deployment `kagent-postgresql`; `workbench-web` (nginx, SPA, waker sidecar); `workbench-ingest` (webhook receivers); the platform agents (Builder and its helpers, Verifier, Analyst, Designer, Agent builder, Concierge, Connector builder and reviewer); `workbench-mockllm` while the smoke test is applied; ModelConfigs; RemoteMCPServers. Other kagent chart components keep kagent's defaults (not confirmed in the repo; `up.sh status` lists them). |
| `ate-system` | Substrate's charts, via `kagent install` | Substrate's runtime: the `atelet` DaemonSet (signs in as `ate-system/atelet` and pulls the skills image), the credential provider, and the egress gateway that agent traffic leaves through. |
| `workbench-system` | `gateway` phase | LiteLLM Deployment `model-gateway`, its StatefulSet `model-gateway-db`. |
| `workbench-tools` | `tools` phase | Tool servers `gitlab-mcp`, `build-mcp`, `cloudrun-mcp`, `artifactregistry-mcp`, `browser-mcp`, `bigquery-mcp` (from `builder`), `jira-mcp` (when Jira is set). Their RemoteMCPServers live in `kagent`. |
| `workbench-setup` | `workbench` Helm release, when `SETUP_BROWSER` is on | Egress proxy Deployment `setup-egress`; guided setup browser pods that the server creates at run time (up to `setupBrowser.maxBrowsers`, default 5). |
| `workbench-connector-drafts` | `workbench` Helm release, when both connector repos are set | Connector test copies. Restricted Pod Security; default-deny ingress. |
| `crew-<slug>` | The server, when a platform engineer creates a crew | The crew's service account `crew`, gateway key Secret `litellm-key`, ModelConfigs, copies of the bot pack's Harness, WorkerPool and RemoteMCPServers, and the crew's bots. A ValidatingAdmissionPolicy (`workbench-crew-namespaces`) limits the server's writes to `crew-*` namespaces. |
| `workbench-builders` | not made by `up.sh` | Listed in `authorization.agentNamespaces` in the server config, but nothing creates it. |

Crew provisioning is in [`server/internal/crew/provision.go`](../../server/internal/crew/provision.go) (`Provisioner.Plan` lists the steps in plain words). Every step is idempotent, and the crew reconciler ([`server/internal/crew/crew.go`](../../server/internal/crew/crew.go), default every 10 minutes) re-runs what is missing.

## Helm releases and their values

### kagent and Substrate

`up.sh` does not call `helm install` for kagent. It builds the kagent CLI from source at `KAGENT_COMMIT` (kagent v1.0.1) and runs `kagent install` with a CLI config it writes to `deploy/gcp/.state/kagent-cli.yaml` (`kagent_install`). The CLI installs:

| Chart | Version | Values |
|---|---|---|
| kagent | `KAGENT_CHART_VERSION=1.0.1` | `kagent` phase: a stock values file with only the push issuer. `workbench` phase: [`deploy/helm/values-workbench.yaml`](../../deploy/helm/values-workbench.yaml) then `.state/kagent-workbench.yaml` (later wins). |
| Substrate | `SUBSTRATE_CHART_VERSION=1.0.0` | defaults |
| Substrate atelet | Substrate's version | [`deploy/gcp/atelet-values.yaml`](../../deploy/gcp/atelet-values.yaml): GKE's kubelet credential provider paths, so atelet can pull `*.pkg.dev` images |

The CLI config also sets `bundledPostgresImage` to `BUNDLED_POSTGRES_IMAGE` and a default model provider (Ollama with a placeholder key, which nothing calls).

What the Workbench overlay changes in kagent's chart:

| Value | Set to | Why |
|---|---|---|
| `controller.image` | `<region>-docker.pkg.dev/<project>/workbench/workbench-server:<TAG>` | Workbench is a build of kagent's controller with its own services |
| `controller.serviceAccount.annotations` | `iam.gke.io/gcp-service-account: workbench-server@...` when `platform` has run | Workload Identity |
| `controller.push.signing.secretName` | `workbench-push-signing` | push notification signing key |
| `controller.volumes` / `volumeMounts` | ConfigMap `workbench-config` at `/etc/workbench`; Secret `workbench-secrets` at `/var/run/secrets/workbench`; Secret `workbench-ingest` (optional) at `/var/run/secrets/workbench-ingest` | server config and credentials |
| `controller.envFrom` | Secret `workbench-smtp` (optional) | mail delivery, if someone creates it (set by hand; check live) |
| `config.sessions.idleTtl` | `0s` | |
| `config.runtimeDefaults.builtinTools` | `disableBash: true`, `disableFileSearch: true` | agents get no shell. `bash_off_check` in `workbench` dies if kagent's config does not say so. |
| `config.server.auth.mode` | `insecure` | ignored: Workbench's own authenticator replaces kagent's |
| `config.push` | issuer `https://workbench-dev.<project>.invalid`, `allowHttp`, `allowPrivateNetworks` | push to in-cluster receivers |
| `ui.externalUrl` | empty | |

The `workbench` phase also stamps `workbench.dev/config-sha256` on the controller's pod template. kagent's chart does not restart the controller when `workbench-config` changes, so a changed hash is what rolls it.

### The Workbench chart

[`deploy/helm/workbench`](../../deploy/helm/workbench) (chart version 0.1.0), release `workbench` in `kagent`:

```bash
helm upgrade --install workbench deploy/helm/workbench -n kagent \
  -f deploy/gcp/.state/workbench-values.yaml \
  --set-file routingRules=deploy/routing/rules.yaml
```

`up.sh` writes `workbench-values.yaml` in `phase_workbench` from what earlier phases saved. Main values and where they come from:

| Value | Source | Notes |
|---|---|---|
| `config` (becomes `workbench.yaml` in ConfigMap `workbench-config`) | `up.sh` | authorization groups `workbench-platform`, `workbench-requesters`, `workbench-audit`; `defaultApproverGroup: workbench-approvers`; `agentNamespaces: [kagent, workbench-builders]`; hooks callback `http://workbench-hooks.kagent.svc...:8090/hooks/a2a`; the production deployer is `log` (records, does not deploy); identity issuers; crews; ingest; gateway; preview |
| `routingRules` | [`deploy/routing/rules.yaml`](../../deploy/routing/rules.yaml) | becomes `routing-rules.yaml` in the same ConfigMap |
| `hooks.port` | 8090 | Service `workbench-hooks` in front of the controller |
| messaging port | 8091 | Service for the Teams bot path |
| preview port | 8092 | preview proxy, when `preview.enabled` |
| `ingest` | replicas 1, port 8090 | Deployment `workbench-ingest` |
| `crews` | `rbac`, `restrictNamespaces`, `credentialProvider` | ClusterRole `workbench-crews`, Role `workbench-crew-credentials` in `ate-system`, the crew namespace admission policy |
| `connectors.drafts.namespace` | `workbench-connector-drafts` | |
| `setupBrowser` | `maxBrowsers: 5`, egress replicas 2, `gitlabHosts`, `dnsAddresses`, `blockedRanges` | images pinned by digest by `up.sh` |
| `web` | replicas 2 (1 when the waker is on), `nodeSelector`/`tolerations` for the always-on pool, `waker` block | |
| `web.gke` | BackendConfig timeout 3600 s, health check `/healthz`, Cloud Armor policy | when exposed |

Templates and the objects they make:

| Template | Objects |
|---|---|
| `config.yaml` | ConfigMap `workbench-config` |
| `hooks.yaml` | Service `workbench-hooks`; NetworkPolicy `workbench-hooks` |
| `web.yaml` | ConfigMap `workbench-web-config`; Deployment, ServiceAccount and Service `workbench-web` (:80 to nginx :8080); waker sidecar; ClusterRole `workbench-waker` (list nodes, list and delete pods); Service and NetworkPolicy `workbench-waker`; BackendConfig; ManagedCertificates `workbench-web` and `workbench-preview`; Ingress (`/hooks/ingest/` to `workbench-ingest`, `/` to `workbench-web`, and the preview host) |
| `ingest.yaml` | Deployment, ServiceAccount, Service, BackendConfig `workbench-ingest` |
| `messaging.yaml`, `preview.yaml` | Services and NetworkPolicies that admit only `workbench-web` |
| `crews-rbac.yaml` | ClusterRole `workbench-crews`; Role `workbench-crew-credentials`; ValidatingAdmissionPolicy `workbench-crew-namespaces` |
| `connector-drafts.yaml` | Namespace, Role, `default-deny-ingress` |
| `setup-browser.yaml` | Namespace `workbench-setup` (restricted), Role, LimitRange, ResourceQuota, Deployment and Service `setup-egress` (:3128), five NetworkPolicies |

CI renders the chart with the example values and with every option on, and asserts the Ingress paths, certificates, setup-browser policies and quota ("Helm" job in [`.github/workflows/ci.yaml`](../../.github/workflows/ci.yaml)).

### Kustomize, not Helm

The gateway ([`deploy/gateway`](../../deploy/gateway), base [`agents/model-gateway`](../../agents/model-gateway)), the tool servers ([`deploy/tools/*.yaml.tmpl`](../../deploy/tools)), the agents ([`deploy/agents`](../../deploy/agents), [`deploy/model/gemini.yaml.tmpl`](../../deploy/model/gemini.yaml.tmpl)) and the bot pack ([`agents/bots`](../../agents/bots)) are rendered by `up.sh` with `kubectl kustomize` or placeholder substitution and applied with `kubectl apply`. They are not Helm releases, so `helm list` does not show them.

## Node pools and the waker

After `up.sh resize` (`phase_resize`):

| Pool | Machine | Nodes | Disk | Spot | Taint and label | Runs |
|---|---|---|---|---|---|---|
| `always-on` | `e2-standard-2` | 1 | 30 GB | yes | taint `components.gke.io/gke-managed-components=true:NoSchedule`; label `workbench.dev/always-on=true` | GKE's own pods (DNS, metrics), `workbench-web` with the waker, `workbench-ingest` |
| `workload` | `e2-standard-4` | `WORKLOAD_NODES=2` (1 while `default-pool` still exists) | 50 GB | yes | none | everything else: controller, database, gateway, tools, agents |

`resize` also deletes a legacy pool named `system`, drains and deletes `default-pool`, and creates the custom role `workbenchNodePoolResizer` (`container.clusters.get`, `container.clusters.update`, `container.operations.get`) for the Workload Identity principal `kagent/workbench-web`, which the waker uses. Both pools are Spot, so GKE can preempt the always-on node too; the web app is then down until GKE replaces it.

### The waker

[`tools/internal/waker/waker.go`](../../tools/internal/waker/waker.go), a sidecar in `workbench-web`, turned on by `waker_values` in `up.sh` when both pools exist.

- After `IDLE_PAUSE` (default `1h`) with no requests, it resizes the workload pool to 0. It does not pause while the pool is PROVISIONING, RECONCILING or STOPPING. Pod evictions are forced after 2 minutes. Activity is debounced over 2 minutes.
- The next request to the web app starts the pool again. The page says it takes "about 3 to 5 minutes". The ingest receivers report activity through the `workbench-waker` Service on port 8081.
- **Deploy holds.** Phases that use the cluster call `deploy_hold`: a port-forward to the waker's loopback-only hold listener (127.0.0.1:8082, `/hold`), TTL `DEPLOY_HOLD_TTL=90m` (the waker caps a hold at 4 h), renewed every 10 minutes and released when the phase exits. The phase then waits up to `DEPLOY_HOLD_WAIT=20` minutes for the workload nodes to be Ready.
- `up.sh pause` and `up.sh resume` resize the pool by hand, after waiting for running GKE operations (up to 75 minutes).

## NetworkPolicy, Calico and egress

NetworkPolicy objects do nothing unless the cluster enforces them. On GKE Standard that means Calico (`--enable-network-policy`), which `up.sh network-policy` turns on. `up.sh network-policy-check` prints the state: `autopilot`, `dataplane-v2`, `enforced`, `addon-only`, `nodes-only` or `off`, how many nodes run Calico (label `projectcalico.org/ds-ready=true`), spare room per node, and every policy that would apply. The live state is not in the repo (set by hand; check live).

Turning it on recreates every node. GKE does about one node at a time (roughly 10 minutes each in the README's notes), and the phase waits up to `NETWORK_POLICY_WAIT=75` minutes; run it again to keep checking. Nodes with less than 300m CPU or 128 Mi memory unreserved are marked tight and stop the phase unless `NETWORK_POLICY_TIGHT_OK=1`. With a maintenance window that blocks node upgrades, [`deploy/gcp/README.md`](../../deploy/gcp/README.md) has a workaround. `network-policy-off` refuses while the setup browser or its namespace exists.

Policies in the repo:

| Policy | Namespace | Effect |
|---|---|---|
| `workbench-hooks` | `kagent` | controller port 8083 open; hooks port 8090 only from `kagent` and from the model gateway |
| `workbench-waker` | `kagent` | waker port only from the controller and `workbench-ingest` |
| messaging, preview | `kagent` | only from `workbench-web` |
| gateway ingress ([`agents/model-gateway/gateway.yaml`](../../agents/model-gateway/gateway.yaml)) | `workbench-system` | port 4000 only from `ate-system`, `workbench-system` and the kagent controller |
| `model-gateway-db` ([`deploy/gateway/postgres.yaml`](../../deploy/gateway/postgres.yaml)) | `workbench-system` | only from `model-gateway` |
| `default-deny-ingress` | `workbench-connector-drafts` | nothing in |
| default-deny, `setup-browser-from-server` (8080), `setup-browser-egress`, `setup-egress-from-browsers`, `setup-egress-out` | `workbench-setup` | browsers talk only to the server and the egress proxy; the proxy reaches DNS and port 443 on public addresses, not the chart's `blockedRanges` |

`workbench-tools` has no NetworkPolicy of its own. Treat the tool servers' Services as cluster-internal and keep untrusted workloads out of the cluster; the owner's private security list covers this in more detail.

**The setup browser needs enforcement.** `phase_workbench` dies with "SETUP_BROWSER is on, but the cluster does not enforce NetworkPolicy" (or "only N of M nodes run Calico yet") until every node runs Calico, because the policies are all that keep that browser off the rest of the cluster.

**Agent egress.** Agents run in Substrate sandboxes. Their traffic leaves through Substrate's egress gateway in `ate-system`, and kagent adds each bound RemoteMCPServer's origin to the agent's allowed egress (comment on `BotPrerequisites` in [`provision.go`](../../server/internal/crew/provision.go)). Substrate's credential provider injects model keys on the way out; `crew_credential_policy` in `up.sh` (also run by the `crew-credentials` and `bots` phases) writes which namespaces' Secrets it may use, because `kagent install` resets that policy to kagent alone.

## Resource sizes

Requests and limits as set in the repo. "default" means the upstream chart's value (not confirmed in the repo).

| Workload | CPU request | Memory request | Memory limit | Source |
|---|---|---|---|---|
| `workbench-web` nginx | 50m | 64Mi | 128Mi | `web.yaml` |
| waker sidecar | 10m | 16Mi | 64Mi | `web.yaml` |
| `workbench-ingest` | 10m | 24Mi | 64Mi | `ingest.yaml` |
| `kagent-controller` (workbench-server) | default | default | default | kagent chart |
| `kagent-postgresql` | default | default | default | kagent chart |
| `model-gateway` (LiteLLM, 1 worker, 1 replica) | 250m | 768Mi | 1536Mi | `deploy/gateway/kustomization.yaml` |
| `model-gateway-db` (`postgres:16-alpine`, 5Gi PVC) | 50m | 128Mi | 512Mi | `deploy/gateway/postgres.yaml` |
| `gitlab-mcp`, `build-mcp`, `cloudrun-mcp`, `artifactregistry-mcp`, `bigquery-mcp` | 20m | 32Mi | 256Mi | `deploy/tools/*.tmpl` |
| `jira-mcp` | 20m | 32Mi | 128Mi | `deploy/tools/jira.yaml.tmpl` |
| `browser-mcp` | 100m | 384Mi | 1536Mi | `deploy/tools/tools.yaml.tmpl` |
| `setup-egress` (x2) | 50m | 64Mi | 256Mi (CPU limit 500m) | `setup-browser.yaml` |
| setup browser pods | LimitRange default 50m / 64Mi | | max 1 CPU / 2Gi | `setup-browser.yaml` |

The `workbench-setup` ResourceQuota is computed from `maxBrowsers` and egress replicas; with the defaults it is 7 pods, `limits.cpu` 6000m, `limits.memory` 10752Mi, `limits.ephemeral-storage` 1408Mi (asserted in CI).

`up.sh status` prints reserved CPU and memory per node, `kubectl top`, and the heaviest pods.

## The model gateway

Every model call goes through LiteLLM in `workbench-system`, so it is metered and capped per key. `features-check` fails if a ModelConfig in use calls a provider directly.

| Part | Detail |
|---|---|
| Image | `LITELLM_IMAGE`, default `ghcr.io/berriai/litellm-non_root:main-stable`; pin it by digest in the GitHub variable |
| Config | [`agents/model-gateway/litellm-config.yaml`](../../agents/model-gateway/litellm-config.yaml): the model aliases, `master_key` and `database_url` from env, callbacks `workbench_usage.usage_reporter` and `workbench_images.image_guard` |
| Provider | Vertex AI in `REGION` (`VERTEX_PROJECT`, `VERTEX_REGION`); the pod's Workload Identity principal `workbench-system/model-gateway` has `roles/aiplatform.user` |
| Usage reports | The callback posts each call's cost to the server at `WORKBENCH_USAGE_URL` (hooks `/usage`), signed with `usage-secret`. The server's Usage page reads those. |
| Secrets | `model-gateway` (master key, database URL, usage secret), `model-gateway-db` (DB password). The generated values are in deploy state (`litellm-master-key`, `gateway-db-password`). |
| Database | StatefulSet `model-gateway-db`, user and database `litellm`. Holds keys, teams and spend. It is not backed up by `up.sh backup`. |

### Keys

| Key (alias) | Who uses it | Secret | Budget | Made by |
|---|---|---|---|---|
| `workbench-agents` | platform agents (Builder and helpers, check agent, Concierge and so on) | `kagent/workbench-gateway-key`, key `api-key` | `AGENTS_BUDGET_USD=100` a month | `model` (`agents_gateway_key`), kept up by `gateway` |
| `workbench:lessons` | the server's lessons (embeddings `text-embedding-005`, chat `gemini-3.5-flash-lite`) | deploy state `gateway-key`, then `workbench-secrets` key `gateway-key` | `LESSONS_BUDGET_USD=none` | `gateway` |
| `workbench:designer-images` | Designer's image calls (`gemini-nano-banana-3`) | `workbench-secrets` key `image-key` | team `image-spend`, `IMAGE_SPEND_USD=20` a month | `image-spend` |
| one per crew | the crew's bots | `crew-<slug>/litellm-key` | the crew's own budget, else `CREW_DEFAULT_BUDGET_USD=20` | the server's crew provisioner |

`GATEWAY_KEY_PY` in `up.sh` runs inside the gateway pod: `/key/update` keeps an existing key and sets its budget; with `ROTATE_GATEWAY_KEYS=1` it calls `/key/delete` then `/key/generate`. Crew keys are issued with the models the crew may call.

### How budgets work

Two layers.

1. **At the gateway (hard stop).** Each key has LiteLLM's `max_budget` and `budget_duration: 1mo` ([`server/internal/crew/clients.go`](../../server/internal/crew/clients.go), `budgetFields`). LiteLLM resets spend on the first of each month (UTC) and refuses a call once spend reaches the cap, before it reaches Vertex AI. [`deploy/gcp/README.md`](../../deploy/gcp/README.md) records the answer as HTTP 422 "Budget has been exceeded". Lowering a budget below what was already spent refuses the next call (`SetBudget`). Image calls are capped by the `image-spend` team, and the image guard refuses image calls from keys outside it (`image-spend-check` proves an outsider gets 403).
2. **In Workbench.** The server stores limits per `person`, `team`, `crew`, `bot` and `maker` and checks them against metered spend ([`server/internal/usage/usage.go`](../../server/internal/usage/usage.go)). A bot at its own cap is refused a new start (`AllowBot`). Person and team limits only warn: builds run on the platform agents' key, so nothing at the gateway stops a person's spend ([`deploy/gcp/README.md`](../../deploy/gcp/README.md), "Usage and limits").

A crew budget set on the crew page is stored as a Workbench limit and pushed to the crew's gateway key at once (`SyncKey` in [`server/internal/api/budget.go`](../../server/internal/api/budget.go)). The crew reconciler also re-applies every crew's key budget every 10 minutes, re-issues a key the gateway lost, sets an archived crew's key to $0, and points the crew's `workbench-gemini` ModelConfig back at the gateway if someone changed it.

Calls to a model the gateway has no price for cost $0, so no budget stops them. `features-check` lists such calls. Cloud Run previews and other cloud costs are not metered at all.

## Models and ModelConfigs

| Setting | Default | Meaning |
|---|---|---|
| `GEMINI_CANDIDATES` | `gemini-3.8-flash gemini-3.5-flash-lite gemini-3-flash-preview` | `model` picks the first that answers through the gateway |
| `GEMINI_MODEL` | the pick | model for ModelConfig `workbench-gemini` (platform agents) |
| `MODEL_LIST` | names in [`deploy/model/models.yaml`](../../deploy/model/models.yaml): `gemini-3.8-flash`, `gemini-3.5-flash-lite`, `gemini-4-neon`, `gpt-oss-120b` | each answering model gets ModelConfig `workbench-model-<alias>`; stale ones are removed unless an AgentTemplate uses them |
| `BOT_HIDDEN_MODELS` | `claude-opus-5-5, gemini-2.5-flash` | not offered to bots |
| `CREW_AGENT_MODEL` | else the lessons chat model | crews' default model |

ModelConfigs that call the gateway carry the label `workbench.dev/metering`. The smoke test's `workbench-smoke` is labelled `scripted`. `up.sh vertex-models` lists what Vertex AI models the project can call.

## The database

Workbench shares kagent's database and logins. kagent's chart runs a bundled PostgreSQL as Deployment `kagent-postgresql` in `kagent`. Its storage is set by kagent's chart (not confirmed in the repo).

### The image, and the no-Debian-pgvector rule

Lessons need pgvector, which kagent's stock `postgres:18-alpine` lacks. [`deploy/database/Dockerfile`](../../deploy/database/Dockerfile) builds `workbench-postgres` `FROM` the exact digest of kagent's image (`KAGENT_POSTGRES_IMAGE` in `up.sh`) and compiles pgvector 0.8.7 in. The `workbench` phase moves an older database to it (`db_recreate` sets the Recreate strategy, then the image changes).

Never put a Debian-based pgvector image (such as `pgvector/pgvector`) on this database. kagent's alpine image created the data directory with the postgres user as uid 70 and musl collation; a Debian image differs in both, so the data directory would be owned by the wrong user and text indexes could sort differently. The `up.sh` header and the Dockerfile both say so. CI's server tests use `pgvector/pgvector:pg16`, which is fine because that is a throwaway database.

### Roles, schemas and grants

| Role | Owner of | Used for |
|---|---|---|
| `kagent_owner` | schema `workbench` and its tables | runs migrations |
| `kagent_readwrite` | | the server's queries |

[`deploy/database/grants.sql`](../../deploy/database/grants.sql), applied by every `workbench` run through `psql` in the database pod (CI runs it twice to prove it is idempotent):

- creates schema `workbench` owned by `kagent_owner`;
- installs `vector` in schema `extensions` if it is not installed, and grants USAGE on its schema to both roles;
- grants USAGE on `workbench` to `kagent_readwrite`;
- sets default privileges so tables `kagent_owner` creates in `workbench` get SELECT, INSERT, UPDATE, DELETE, and sequences USAGE, SELECT, for `kagent_readwrite`.

After the controller rollout, `workbench` runs `REVOKE UPDATE, DELETE, TRUNCATE ON workbench.audit_event FROM kagent_readwrite`, so the audit trail is append-only by privilege as well as by trigger.

### Migrations

[`server/migrations`](../../server/migrations): goose SQL files embedded in the server, tracking table `workbench_migrations` in schema `workbench`. kagent's migration runner applies them as `ExtraMigrations` when the controller starts ([`server/cmd/workbench/main.go`](../../server/cmd/workbench/main.go), around line 560), before it serves. Files are `000001` to `000041` and `000044` (42 files); `000042` and `000043` are not in the tree. Each has Up and Down sections, but nothing runs Down. To see what has been applied: `up.sh db-check` or `up.sh features-check`.

New migrations take the next free number. Parallel branches that pick the same number clash; renumber before merging.
