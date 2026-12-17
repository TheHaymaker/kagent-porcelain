# Deploy to a GKE test cluster

`up.sh` takes an empty GCP project to a running, verified Workbench. Run it
phase by phase the first time, so a failure points at one layer:

```sh
export PROJECT_ID=my-workbench-test   # a throwaway project with billing
deploy/gcp/up.sh check       # tools, credentials, project
deploy/gcp/up.sh infra       # APIs, Artifact Registry, GKE cluster
deploy/gcp/up.sh images      # Cloud Build: server, web, scripted model, tool servers
deploy/gcp/up.sh kagent      # stock kagent + Substrate (PRD phase 1)
deploy/gcp/up.sh workbench   # Workbench in place of kagent's controller
deploy/gcp/up.sh smoke       # end-to-end smoke test
```

`up.sh all` runs them in order. `up.sh down` deletes the cluster.

## Needs

- `gcloud` signed in to an account that can create resources in the project
  (Owner on a test project is simplest), `kubectl`, `helm`, Go 1.27+
  (`GOTOOLCHAIN=auto` fetches it), `openssl`, `python3` with PyYAML.
- No Docker: images are built by Cloud Build.
- No GKE auth plugin: the script writes its kubeconfig from a short-lived
  `gcloud` access token, refreshed at the start of every phase.

## What each phase does

| Phase | Creates | Checks |
|---|---|---|
| `infra` | APIs; Artifact Registry repo `workbench`; GKE Standard cluster on the rapid channel, 3 × e2-standard-8, Workload Identity, with `certificates.k8s.io/v1beta1` ClusterTrustBundle and PodCertificateRequest | the cluster serves both certificate APIs Substrate needs |
| `images` | fifteen images tagged with the git commit (`deploy/gcp/cloudbuild.yaml`), among them `workbench-ingest`, `jira-mcp` and `browser-mcp` | Cloud Build succeeds |
| `kagent` | kagent CLI built at the pinned commit; `kagent install`: CRDs, PodCertificate controller, bundled PostgreSQL (with pgvector: `BUNDLED_POSTGRES_IMAGE`), Substrate, kagent | the controller rolls out |
| `workbench` | generated secrets (in `.state/secrets`, git-ignored); the Workbench chart (config, hooks Service, web app); database grants; kagent's chart again with `deploy/helm/values-workbench.yaml` | the Workbench controller rolls out, migrations apply |
| `platform` | see [below](#crews-ingestion-audit-library-lessons-and-teams) | |
| `gateway` | the model gateway (LiteLLM and its database) in `workbench-system`; Workbench's own keys (lessons, and the platform agents' once `model` made it), attributed to Workbench, with their budgets | an embedding through the gateway |
| `model` | the platform agents' gateway key and ModelConfig `workbench-gemini` through the gateway; keeps the old direct key unused until `REVOKE_DIRECT_KEYS=1` ([Usage and limits](#usage-and-limits)) | a model answers through the gateway; a real-model chat |
| `smoke` | the scripted model and smoke agent (`deploy/smoke`) | the eight checks in `server/cmd/workbench-smoke` |
| `bots` | the crew bot pack (`agents/bots`: AgentTemplates, Agents, ConfigMap `workbench-bot-prompts`) in every active crew's `crew-<slug>` namespace; `builder` runs it too | per crew, which Agents exist and are Ready; a crew without ModelConfig `workbench-gemini`, Harness `kagent-default` or a bot's RemoteMCPServers is skipped (or just that bot), with the reason |
| `network-policy` | only when the cluster does not enforce NetworkPolicy yet: the NetworkPolicy add-on, then enforcement (Calico); GKE recreates every node. Never part of `all` ([Network policy enforcement](#network-policy-enforcement)) | every node runs Calico; workloads not fully available afterwards |

`bots` finds crews in Workbench's database (not archived) whose namespace
carries the provisioner's `workbench.dev/crew` label, renders `agents/bots`
with `kubectl kustomize`, moves every object into the crew's namespace and
applies it; `BOT_CREWS=<slug>` limits it to some crews. A bot shows up in
Workbench only once its seed is imported into the crew (BotService.ImportBot
with `agents/bots/seeds/<name>.bot.yaml`, as written: a `crew-pilot/` or
bare agent lands in the crew's namespace, and an agent in any other
namespace is refused). `features-check` lists each crew's bot
AgentTemplates and Agents and whether they are Ready, and what the server
copied into it.

The server (`crews.botPrerequisites`, set by `workbench`) copies what the
pack needs from kagent's namespace into every crew's: the Harness
`kagent-default`, the Substrate WorkerPool it runs on, and the
RemoteMCPServers `workbench-api` (made by `smoke`), `gitlab-mcp` and
`build-mcp` (made by `tools`) and, where they exist, `cloudrun-mcp` and
`jira-mcp`. It does so when a crew is provisioned, at start, and every
`crews.syncInterval` (10 minutes), so run `bots` after `workbench`, `smoke`
and `tools` and a sync. Each crew's WorkerPool runs its own worker pods
(`BOT_WORKER_REPLICAS`, default as many as kagent's pool). The copies call
the same services and ask for the same Actor JWT audiences; actor traffic
leaves through Substrate's egress gateway whatever the namespace, so no
NetworkPolicy or EgressPolicy is added.

## The smoke test

It signs in as two test users through a test issuer whose public key is
mounted from a Secret (`identity.issuers[].jwksFile`): alice, a requester,
and bob, an approver. Alice asks the smoke agent to promote an app. kagent
pauses the call, Workbench turns the pause into an approval, alice is
refused, bob approves, the decision reaches the task and it completes. The
audit trail must name bob deciding for alice, and kagent's push notification
must reach Workbench, which then tells alice the task finished.

The production deployer is `log` here: the promotion is recorded but nothing
is deployed. The real Cloud Run promotion is exercised by the full builder
run, which needs a production project, GitLab and a model.

## If `infra` stops at the certificate APIs

Substrate needs `ClusterTrustBundle` and `PodCertificateRequest`. If the
cluster's Kubernetes version does not serve them as `v1beta1`, list what it
offers with `kubectl api-resources --api-group certificates.k8s.io`, and see
kagent's `scripts/kind/kind-config.yaml` for the feature gates its
development clusters enable.

## Letting the Verifier through IAP

Test versions sit behind IAP, so the Verifier (requirement 31, ADR 0016)
needs an identity IAP lets through. `up.sh tools` sets it up: it creates the
Google service account `wb-verifier`, lets browser-mcp's Kubernetes service
account act as it, deploys browser-mcp with that annotation, and runs
cloudrun-mcp with `CLOUDRUN_IAP=true` and
`CLOUDRUN_VERIFIER_SERVICE_ACCOUNT=wb-verifier@$PROJECT_ID.iam.gserviceaccount.com`.

The other tool servers get their Google roles as Kubernetes identities
(`principal://…/sa/<name>`) with no Google service account. That is not
enough here: IAP needs a Google-signed **ID token**, and the GKE metadata
server issues one only for a pod whose Kubernetes service account is linked
to a Google service account.

`wb-verifier` needs no project role. Access is per test version, the same
binding a requester gets: `roles/iap.httpsResourceAccessor` on the service's
IAP resource, which cloudrun-mcp adds on every deploy;
`cloudrun_share_preview` can remove it or give it back. For a test version
deployed before that, grant it by hand:

```sh
gcloud iap web add-iam-policy-binding --project "$PROJECT_ID" \
  --resource-type=cloud-run --service=wb-preview-<app> --region="$REGION" \
  --member "serviceAccount:wb-verifier@$PROJECT_ID.iam.gserviceaccount.com" \
  --role roles/iap.httpsResourceAccessor
```

browser-mcp sends the token only to the one preview origin a browser
session opened (`BROWSER_IAP_ID_TOKEN=true`). The audience defaults to that
origin; if IAP refuses it on your setup, set `BROWSER_IAP_AUDIENCE` to the
audience IAP expects (the IAP OAuth client ID).

The preview pane in the app passes IAP the same way, as the server's own
account (`workbench-server`). It holds no project-wide IAP role:
cloudrun-mcp gives it `roles/iap.httpsResourceAccessor` on each test version
it deploys (set by `up.sh tools`), and `up.sh workbench` does the same for
the ones already there. `up.sh workbench` serves test versions
on `https://preview.<Workbench's host>` (its own Google-managed
certificate, `workbench-preview`, takes 15-60 minutes the first time). It
is on once both `expose` and `platform` have run.

What the server sends IAP is a JWT signed as its own account whose audience
is the one test version's address (IAP on a Cloud Run service refuses a
Google ID token for that address: "Invalid JWT audience"). To sign it the
account holds `roles/iam.serviceAccountTokenCreator` on itself, which
`up.sh workbench` grants. When IAP still refuses, the server logs IAP's
reason ("preview: the test version's sign-in (IAP) refused the proxy").
The other way through, `preview.idToken: metadata` with `preview.audience`
set to IAP's OAuth client ID, sends an ID token that is good for every test
version behind that client, so it is not the default.

jira-mcp is deployed by `up.sh tools` when `JIRA_BASE_URL`, `JIRA_USER`,
`JIRA_TOKEN` (an API token of the bot account) and `JIRA_ALLOWED_PROJECTS`
are set; otherwise it is skipped and says so.

## Crews, ingestion, audit, Library, lessons and Teams

The Kiro Crew additions (ADRs 0007–0016) need cloud resources the first
phases do not make. After `workbench` (and `gitlab-setup`, `tools`):

```sh
deploy/gcp/up.sh platform    # service account, Pub/Sub, BigQuery, Artifact Registry, crew IAM
deploy/gcp/up.sh gateway     # model gateway for crews' keys and lessons
deploy/gcp/up.sh workbench   # configures what platform and gateway made
deploy/gcp/up.sh expose      # or this, on a public cluster: adds the Cloud Armor rules
```

`workbench` configures only what exists, so a cluster that never ran
`platform` keeps its earlier configuration.

| Part | What `up.sh` does |
|---|---|
| Server identity | Google service account `workbench-server`, which kagent's controller service account acts as (Workload Identity). Every role below is granted to it. |
| Crews (0007) | Workbench chart `crews.rbac`: a ClusterRole for namespaces, and service accounts, Secrets and kagent ModelConfigs (get, create, update), and for the bots' Agents the server applies itself (P1.29) ConfigMaps (get, create, update) and kagent Agents and AgentTemplates (get, create, update, delete; it deletes only a retired bot's, labelled `workbench.dev/managed-by=workbench-server`), and a ValidatingAdmissionPolicy that lets the server create or change only `crew-*` namespaces. Service Account Admin on `CREW_PROJECT` (default: this project; use a separate one to contain it). The LiteLLM master key from `gateway` is mounted as `crews.liteLLM.masterKeyFile`; each crew's key carries its budget and its namespace gets ModelConfig `workbench-gemini` through the gateway (`crews.liteLLM.agentModel`). |
| Ingestion (0009) | Pub/Sub topic `workbench-work-items`, subscription `workbench-work-items-consumer` (retry 10 s–10 min, 20 deliveries, never expires), dead-letter topic `workbench-work-items-dead` kept in `…-dead-hold`. Webhook secrets generated in `.state/secrets/ingest`. Routing rules from `deploy/routing/rules.yaml` (ConfigMap). The receivers run apart, see below. |
| Audit (0013) | BigQuery dataset `workbench_audit`, table `events` (day-partitioned) from `deploy/gcp/audit-schema.json`; on an existing table the missing columns (`prev_hash`, `hash`) are added in place. The server account is a dataset writer. |
| Library (0012) | Artifact Registry repository `workbench-library` (server: writer); GitLab project `<group>/crews-gitops` (made by `gitlab-setup`), configured once `GITLAB_TOKEN` is set for a `workbench` run, which stores it in the cluster as `gitops-token`. Organisation entries are reviewed by `workbench-platform`. |
| Lessons (0011) | pgvector: the bundled PostgreSQL runs `BUNDLED_POSTGRES_IMAGE` (default `workbench-postgres`, which `images` builds from `deploy/database/Dockerfile`: kagent's own `postgres:18-alpine` image with pgvector compiled in, so an existing database keeps its user and collation; an older cluster is moved to it, and `db-rollback` returns it to kagent's image) and `deploy/database/grants.sql` installs the extension in `extensions`. The gateway serves `text-embedding-005` and `gemini-2.5-flash` (`agents/model-gateway/litellm-config.yaml`) on Vertex AI in `REGION`; `gateway` mints Workbench's own key for them. |
| Teams (0015) | With `TEAMS_BOT_APP_ID`, `TEAMS_TENANT_ID` and `TEAMS_APP_PASSWORD`: `messaging.teams`, the linked Microsoft issuer, the messaging listener's Service, and on a public cluster a Cloud Armor rule (priority 900) that lets `POST /bot/teams/messages` through from anywhere; the server checks every request's Bot Framework signature. |

### Webhooks while the workload pool is paused

The server runs on the workload pool, which the waker pauses after an idle
hour, so a webhook posted to the server then would fail, and GitLab does
not retry. The receivers therefore also run on their own:
`workbench-ingest` (`server/cmd/workbench-ingest`) is the same receiver code
with only a Pub/Sub publisher, no database, on the always-on pool. It
authenticates a delivery, publishes it, answers 202, and calls the waker,
which starts the pool; Pub/Sub holds the item until the server's consumer
takes it. The waker is now reachable in the cluster as Service
`workbench-waker` (port 8081, only from the server and the receivers).

On a public cluster the Ingress sends `/hooks/ingest/` (and nothing else)
to `workbench-ingest`, which serves only those paths and `/healthz`; the
hooks listener (push notifications, usage reports) stays cluster-internal.
That backend has its own Cloud Armor policy, `workbench-ingest`: the
sources' egress ranges from `WORKBENCH_INGEST_RANGES`, or any address when
it is not set (each delivery is still authenticated by its secret).

### Usage and limits

The Usage page shows spend that the model gateway reported: its callback
(`agents/model-gateway/workbench_usage.py`) posts each call to the hooks
listener, signed with `usage-secret`, and Workbench keeps the calls whose
gateway key names a person or a crew (or a conversation Workbench watches).
Since phase 0 of ADR 0019 (`docs/adr/0019-model-choice.md`, "Phase 0, as built") every
agent's model calls go through the gateway with such a key:

| Who calls | ModelConfig | Gateway key (alias, Secret) | Billed to | Monthly budget at the gateway |
|---|---|---|---|---|
| The builder, its planner, tester and reviewer, the check agent | `workbench-gemini` in `NAMESPACE` (`deploy/model/gemini.yaml.tmpl`): provider `OpenAI`, the gateway's `/v1`, model = a gateway alias | `workbench-agents`, `NAMESPACE/workbench-gateway-key` | Workbench (`workbench-system`) | `AGENTS_BUDGET_USD`, default $100 |
| A crew's bots | `workbench-gemini` in `crew-<slug>`, written by the server (`crews.liteLLM.agentModel`) | `crew-<slug>`, `crew-<slug>/litellm-key` | the crew | the crew's budget, else `CREW_DEFAULT_BUDGET_USD` (default $20; `crews.defaultMonthlyBudgetCents`) |
| An agent or bot on another model of the organisation's list (ADR 0019; `deploy/model/models.yaml`, or `MODEL_LIST`) | `workbench-model-<alias>`, one per model that answers: in `NAMESPACE` written by `up.sh model`, in `crew-<slug>` by the server (`crews.liteLLM.models`) | the same keys as the two rows above | the same | the same |
| Lessons (embeddings, merges) | none (the server calls the gateway) | `workbench:lessons`, `workbench-secrets/gateway-key` | Workbench | `LESSONS_BUDGET_USD`, default none |

- **Limits bite at the gateway.** Each key has LiteLLM's `max_budget` with
  `budget_duration: 1mo`, which resets on the first of the calendar month
  (UTC), the month the Usage page counts. Once a key's spend reaches it,
  the gateway answers every call with HTTP 422 before calling the provider:
  `Budget has been exceeded! Key=crew-payments (sk-...abcd) Current cost:
  20.04, Max budget: 20.0`. The agent's run fails with that message. Raise
  the crew's budget (crew page, or `UsageService.SetLimit`) and its key's
  budget follows at once; the next call goes through.
- **The server keeps crews' keys in line.** On provisioning, on a budget
  change, on archiving (an archived crew's key may spend $0) and every 10
  minutes (`crews.syncInterval`) for every crew: the key's budget, a key
  issued again if the gateway lost it, and the crew's `workbench-gemini`
  ModelConfig pointed at the gateway (a hand-written one that called a
  provider directly is replaced).
- **The deploy keeps Workbench's keys in line.** `model`, `builder` and
  `gateway` keep each key and set its metadata, models and budget; they
  issue a key only when there is none, the gateway no longer knows it, or
  `ROTATE_GATEWAY_KEYS=1`. Keys are issued inside the gateway's pod with its
  master key, never on a command line, and masked in Actions logs.
- **Provider keys stay in the gateway.** Agents reach Vertex AI only through
  the gateway's own Workload Identity. The Vertex AI API key the agents used
  before (`workbench-vertex-key`) and the `workbench-gemini` Secret are kept,
  unused, so a rollback still works; `REVOKE_DIRECT_KEYS=1 up.sh model`
  revokes the key and deletes the Secrets once the gateway has proved itself.
- Person and team limits (`UsageService.SetLimit`) are still checked by
  Workbench only: it warns the person, but nothing refuses their calls,
  because builds run on the platform agents' key, which is Workbench's.
- kagent's install default `default-model-config` (Ollama, no model) is
  left as kagent's chart makes it; no agent uses it. `workbench-smoke` is
  the scripted in-cluster model, with nothing to meter.
- Cloud Run previews and other cloud costs are not metered.

`up.sh features-check` (section "Usage metering") shows this month's usage
by payer, calls that used tokens but cost $0 (the gateway has no price for
the model, so no budget stops it), the limits, every ModelConfig in every
namespace (through the gateway or not, and how many agent templates use
it), each gateway key's spend, budget and reset date, and the reporter's
recent warnings. After this change it should say, for a deployed cluster:

```
  modelconfig kagent/default-model-config (Ollama ...): calls the provider directly, not metered, but no agent template uses it (kagent's install default)
  modelconfig kagent/workbench-gemini (OpenAI gemini-3-flash...): through the gateway with key Secret workbench-gateway-key, metered (used by 5 agent templates)
  modelconfig kagent/workbench-smoke (OpenAI workbench-smoke): scripted test model in the cluster, no provider: nothing to meter
  workbench-agents             $0.42, budget $100.00, resets 2027-01-01, pays: workbench-system
  workbench:lessons            $0.01, no budget, resets 2027-01-01, pays: workbench-system
```

and no `Workbench refused ... with HTTP 400` line: that was the lessons key,
which named no one (its metadata was only `workbench: lessons`), so
Workbench refused its calls. `gateway` now sets `person_id:
workbench-system` on it. A refusal still possible (a key minted by hand)
names the key's alias in the warning.

To roll out on an existing cluster: `images`, `workbench` (server, RBAC),
`gateway` (new aliases, lessons key fixed), `model` (agents through the
gateway, old key kept for a rollback), `builder`, then `workbench` once more so crews
get `crews.liteLLM.agentModel` with the agents' model.

The default model is the first of `GEMINI_CANDIDATES` that answers
(`gemini-3.8-flash` first). To add a model to the list: give it an alias and
a price in `agents/model-gateway/litellm-config.yaml`, add it to
`deploy/model/models.yaml`, then run `gateway`, `model` and `workbench`.
The bot form then offers it, and every crew gets its ModelConfig on the
server's next pass (`crews.syncInterval`).

### By hand

- Point each source at `https://<host>/hooks/ingest/<source>` with the
  secret `up.sh workbench` prints the path of: a GitLab group webhook
  (pipeline, merge request and issue events, secret token), a Jira webhook (HMAC
  secret), a Cloud Monitoring webhook channel (`?auth_token=`), a Grafana
  contact point (HMAC secret).
- The Teams bot: register the Azure Bot and package the app
  (`deploy/teams/README.md`).
- Pin `LITELLM_IMAGE` by digest once a release has been tried.

## Afterwards

```sh
export KUBECONFIG=deploy/gcp/.state/kubeconfig
kubectl -n kagent port-forward svc/workbench-web 8080:80    # the web app
kubectl -n kagent port-forward svc/kagent-ui 8081:8080      # kagent's own UI
```

The web app needs `OIDC_CLIENT_ID` (and `OIDC_ISSUER`, default Google) set
before `up.sh workbench` for real sign-in.

### The waker and deploy runs

A `backup` run once started 8 seconds before the waker began a pause. GKE
runs one operation per cluster at a time, so it refused the wake-up while
the shrink ran, and the shrink stalled for an hour: the platform's
disruption budgets in `ate-system` (`ate-api-server`, `ate-idp-server`,
ALLOWED DISRUPTIONS 0) never let the drain through. Those budgets belong to
the platform and we leave them as they are; instead a run holds off pauses:

- Every phase that uses the cluster (all but `infra`, `images`, `resize`,
  `pause`, `resume`, `status`, `down` and the GitLab-only phases) takes a
  **deploy hold** right after writing the kubeconfig: `POST /hold` on the
  waker's own listener, loopback 8082 in the web pod (not the Service),
  through a port-forward. While any hold is current the waker starts no
  pause and starts the pool if it is paused or pausing.
- The run then waits up to `DEPLOY_HOLD_WAIT` minutes (20) for the workload
  pool's nodes to be Ready, and otherwise stops with the waker's view
  (`GET /hold`), its log and the running cluster operations.
- A hold lasts `DEPLOY_HOLD_TTL` (90m, at most 4h), is renewed every 10
  minutes while the run lasts, and is released when it exits; a run that
  dies leaves one that expires by itself. The idle hour counts from the
  release.
- The waker also starts no pause while GKE reports the cluster or the pool
  busy (`RECONCILING`, an operation running), and logs why.
- A waker image from before holds is only told about the run, as before.

## Network policy enforcement

The cluster is created without network policy enforcement, so the
NetworkPolicies already in it are stored but do nothing. Connector test
copies, deployed connectors and the setup agent's streaming browser need them
to bite. `up.sh network-policy` turns enforcement on, and only when it is
missing:

| The cluster | What the phase does |
|---|---|
| Autopilot, or Standard with GKE Dataplane V2 (`ADVANCED_DATAPATH`) | nothing: it always enforces |
| Standard, add-on and enforcement on | nothing to change; waits until every node runs Calico |
| Standard, add-on on, enforcement off | enforcement on the nodes |
| Standard, neither (this cluster) | the add-on (`--update-addons=NetworkPolicy=ENABLED`), then enforcement (`--enable-network-policy`) |

Run `network-policy-check` first: it changes nothing and shows the
cluster's setting, its maintenance window, the node pools and their surge
settings, the regional CPU quota, each node's Calico and spare room, whether
kagent's namespace has the label Substrate's API policy needs, and every
NetworkPolicy that will apply. Then, in a quiet window:

1. `backup`.
2. `network-policy`. It takes a deploy hold (a paused workload pool is
   started), stops if a node has less than 300m CPU or 128 Mi spare (Calico's
   documented footprint; `NETWORK_POLICY_TIGHT_OK=1`, a GitHub variable, goes
   on anyway), enables the add-on, then enforcement, and waits up to
   `NETWORK_POLICY_WAIT` (75) minutes for every node to carry
   `projectcalico.org/ds-ready=true`.
3. `smoke` and `features-check`.

**What restarts.** Enabling the add-on changes the control plane only.
Enabling enforcement makes GKE recreate every node of every pool, a pool at
a time, with each pool's upgrade settings (here surge: one extra node, none
taken away first): a new node starts, the old one is drained, so every pod
in the cluster restarts once on a new node. The web app is unavailable for a minute
or two while the single always-on node is replaced; the bundled PostgreSQL
restarts with its disk. Expect roughly 10 minutes a node, so 30 to 45 minutes
for the three nodes. A node that runs a pod whose disruption budget allows no
eviction (Substrate's `ate-api-server` and `ate-idp-server` in `ate-system`)
can hold for up to an hour before GKE evicts anyway, so the whole change can
take up to about three hours. If the phase's wait runs out, GKE carries on by
itself: run `network-policy` again later, which only checks.

**Maintenance window.** GKE recreates the nodes for this change only inside
a maintenance window (and not during an exclusion), if one is set; the check
prints it. To do it now, upgrade each pool to the version it already runs:

```sh
gcloud container clusters upgrade workbench-dev --zone us-central1-a \
  --node-pool <pool> --cluster-version <the pool's version, from the check>
```

**What starts applying.** Every NetworkPolicy in the cluster, among them:

- Workbench's chart, in kagent's namespace: `workbench-hooks`,
  `workbench-preview` and `workbench-messaging` on the controller (the
  Workbench server), `workbench-waker` on the web app. Once any of them
  selects the controller, only what they list reaches it: 8083 (API, A2A,
  health) from anywhere, hooks 8090 from its own namespace and the model
  gateway, messaging and preview from the web app. Anything else, such as a
  scraper on kagent's metrics port 8443, is refused.
- `default-deny-ingress` in `workbench-connector-drafts`, and each connector's
  own policy (callers in; out only to DNS and public 443, no metadata
  server).
- The model gateway (`model-gateway`, `model-gateway-db` in
  `workbench-system`): in from `ate-system` (Substrate's egress gateway, which
  carries every agent's model calls), `workbench-system` and the Workbench
  server.
- Substrate's own, from its chart and controller: `ate-system` denies all
  ingress but what its components need (its API only from namespaces
  labelled `ate.dev/api-access=true`, which `kagent install` sets on
  kagent's namespace), and every WorkerPool (kagent's and each crew's) gets
  a policy admitting only Substrate's router.

None of them limits egress except connectors', so Workload Identity and
outbound calls are unaffected.

**Rolling back.** `network-policy-off` turns enforcement off
(`--no-enable-network-policy`; the nodes are recreated again, same time as
above), waits until no node runs Calico, then disables the add-on. To lift
one policy that blocks something without recreating nodes, delete it
(`kubectl -n <namespace> delete networkpolicy <name>`); the next deploy
puts back the ones that up.sh or a chart applies.

