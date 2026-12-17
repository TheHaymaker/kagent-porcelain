# Operations

This doc is for the platform team that runs Workbench day to day. It has the health checks and what each prints, runbooks for routine tasks (backup, restore, key rotation, access, crews, sizing, version pins, token renewal), playbooks for the errors `up.sh` most often stops with, the smoke test's eight checks, where money is spent, and a first-week checklist for a new owner. How a deploy runs is in [Deploy pipeline](deploy-pipeline.md); what runs in the cluster is in [Cluster](cluster.md); the GCP resources are in [GCP setup map](gcp-setup-map.md); sign-in and secrets are in [Access and security](access-and-security.md).

Every command below is an `up.sh` phase. Run it from GitHub (Actions, "Deploy to GCP", pick the phase) or with `gh workflow run deploy.yaml -f phase=<phase>`. A few tasks need a setting the workflow does not pass; those say "local run" and follow [Run up.sh from a workstation](deploy-pipeline.md#run-upsh-from-a-workstation).

## Contents

- [Health checks](#health-checks)
- [Routine tasks](#routine-tasks)
  - [Back up the database and verify it](#back-up-the-database-and-verify-it)
  - [Restore from a backup](#restore-from-a-backup)
  - [Rotate gateway keys](#rotate-gateway-keys)
  - [Revoke the old direct Vertex AI keys](#revoke-the-old-direct-vertex-ai-keys)
  - [Add or remove a user or admin](#add-or-remove-a-user-or-admin)
  - [Narrow the allowed source ranges](#narrow-the-allowed-source-ranges)
  - [Add a crew](#add-a-crew)
  - [Add a model](#add-a-model)
  - [Resize, pause and resume](#resize-pause-and-resume)
  - [Update the kubectl, kagent and LiteLLM pins](#update-the-kubectl-kagent-and-litellm-pins)
  - [Renew the GitLab or Jira token](#renew-the-gitlab-or-jira-token)
- [When up.sh stops: playbooks](#when-upsh-stops-playbooks)
- [The smoke test's eight checks](#the-smoke-tests-eight-checks)
- [Costs and budgets](#costs-and-budgets)
- [First week for a new owner](#first-week-for-a-new-owner)

## Health checks

All of these are read-only unless noted. Most take a deploy hold, so they wake a paused workload pool (allow 3 to 5 minutes). `status` does not take a hold.

| Phase | What it prints | Use it when |
|---|---|---|
| `status` | Pods and Services in `kagent`, the web app and waker logs, PodDisruptionBudgets, pending pods, running GKE operations, node pools, requests and limits per node, `kubectl top`, the heaviest pods | First look at anything |
| `features-check` | The database image, applied migrations, extensions, tables, recent server errors, RemoteMCPServers, gateway pods, usage metering by payer, every ModelConfig and whether it is metered, each gateway key's spend, budget and reset date, the image-spend team, the bot pack per crew, ingest pods, the public address and allowlist rule count, skills pins. **Fails** if a ModelConfig in use calls a provider directly. | After every deploy |
| `controller-check` | Pods in `kagent` and recent events | The server is crash-looping or not ready |
| `db-check` | The `kagent-postgresql` Deployment, its pods, and their state (passwords filtered out) | The database pod is not ready |
| `gateway-check` | Gateway pods, `describe` of the pod, events in `workbench-system`, the previous and current container's last logs | Model calls fail, or `gateway` stopped |
| `gateway-models` | One capped call to each model alias with its price. Spends about a cent. | A model stopped answering |
| `web-check` | The sign-in handler through `workbench-web` and directly, nginx errors (last 30, no access lines), rejected sign-in tokens (reasons only) | People cannot sign in |
| `tools-check` | Each tool server's failed calls in the last 3 hours, `cloudrun-mcp` calls that changed something, preview services | An agent's tool calls fail |
| `approval-check` | Decided approvals in the last `APPROVAL_DAYS` matching `APPROVAL_MATCH`, their delivery entries, decided approvals not yet delivered, server log lines about delivery. Runs in a read-only transaction. | An approval was decided but nothing happened |
| `network-policy-check` | Enforcement state, Calico per node, spare room, every policy that would apply | Before `network-policy` or `SETUP_BROWSER` |
| `gitlab-check` | The token's user, scopes and expiry, and the groups it has Developer or higher in | Before and after renewing the token |
| `gitlab-find` | Groups and projects the token can see | Setting up GitLab |
| `integration-access` | Runs the server's `--check-integration-access=<INTEGRATION_ID>` in the controller | A crew's integration cannot reach its project |
| `vertex-models` | Which Vertex AI models the project can call | Adding a model |
| `image-spend-check` | The image-spend team and that an outsider key is refused with 403. Free. | After `image-spend` |
| `smoke` | The [eight checks](#the-smoke-tests-eight-checks). Only on an unexposed cluster. | After a change to approvals, push or audit, on a test cluster |

To use `kubectl` yourself after a run, the kubeconfig `up.sh` writes is at `deploy/gcp/.state/kubeconfig` (a local run) and holds an access token valid for about an hour.

## Routine tasks

### Back up the database and verify it

```bash
gh workflow run deploy.yaml -f phase=backup
```

`phase_backup` in [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh):

1. Makes the bucket `gs://<project>-workbench-backups` if missing (private, versioned).
2. Runs `pg_dumpall` in kagent's bundled PostgreSQL pod through `kubectl exec`, gzips it (`-9`), and retries up to 3 times. The dump must end with "PostgreSQL database cluster dump complete".
3. Uploads it as `postgres/kagent-postgresql-<UTC time>.sql.gz`.
4. Reads it back, compares it byte for byte with what it uploaded, and tests the gzip.
5. Prints the size, line count, number of databases, object generation and MD5.

It backs up kagent's database only, which holds kagent's tables and Workbench's `workbench` schema. It does **not** back up the gateway's database (`model-gateway-db` in `workbench-system`: LiteLLM keys, teams and spend), the deploy state bucket (versioned on its own), BigQuery, Firestore or GitLab. Run `backup` before any `workbench` deploy that changes migrations or the database image, and before `network-policy`. There is no schedule in the repo; set one up if you want regular backups (not confirmed in the repo).

If the pod is not ready it stops with "is the workload pool paused? run resume".

### Restore from a backup

There is no restore phase. No script in the repo restores a backup, and none has been tested. A restore replaces kagent's and Workbench's data, so do it only with the project owner's explicit go-ahead.

An outline, to be tried on a scratch database first:

1. List backups and pick one: `gcloud storage ls -l -a gs://<project>-workbench-backups/postgres/`.
2. Copy it down and check it: `gcloud storage cp <object>#<generation> . && gzip -t <file>`.
3. Restore into a scratch PostgreSQL on the same image (`workbench-postgres:<TAG>`, never a Debian pgvector image) and check the `workbench` schema and the counts you care about.
4. For the real database, stop writers first (scale `kagent-controller` and `workbench-ingest` to 0; note a later `workbench` run scales them back), then load the dump with `psql` as the database superuser inside the `kagent-postgresql` pod. `pg_dumpall` output recreates roles and databases, so loading it over existing ones gives errors; plan whether to drop the databases first. This is the destructive step.
5. Run `workbench` to put everything back, then `features-check`.

### Rotate gateway keys

Platform keys are rotated with `ROTATE_GATEWAY_KEYS=1`, which the workflow does not pass, so this is a local run. Each phase issues its own key: `gateway` (the lessons key), `model` (the agents' key `workbench-agents`), `builder`. Then `workbench` copies the new keys into `workbench-secrets`.

```bash
# local run, with deploy state restored first
ROTATE_GATEWAY_KEYS=1 deploy/gcp/up.sh gateway
ROTATE_GATEWAY_KEYS=1 deploy/gcp/up.sh model
ROTATE_GATEWAY_KEYS=1 deploy/gcp/up.sh builder
deploy/gcp/up.sh workbench
deploy/gcp/up.sh features-check
# save deploy state back to the bucket
```

Rotation deletes the old key in LiteLLM and issues a new one (`GATEWAY_KEY_PY`, `/key/delete` then `/key/generate`). Calls on the old key fail until each consumer has the new one, so do it in a quiet hour. Spend history for the old key stays in the gateway's database.

Crew keys are owned by the server, which re-issues one when the gateway no longer knows it (crew reconciler, every 10 minutes). A scripted way to rotate one crew's key is not in the repo (not confirmed in the repo). The LiteLLM master key (`litellm-master-key`) has no rotation step either; changing it means a new value in deploy state, the `model-gateway` Secret and `workbench-secrets`, which `secret_missing` will not do for you.

### Revoke the old direct Vertex AI keys

Before the gateway, agents called Vertex AI with an API key. `model` keeps that key and its Secrets for a rollback unless told otherwise.

1. Run `features-check` and confirm every ModelConfig in use is metered.
2. Local run: `REVOKE_DIRECT_KEYS=1 deploy/gcp/up.sh model`. It revokes the API keys named `workbench-gemini` and `workbench-vertex-key` and deletes the Secrets `workbench-gemini` and `workbench-vertex`.

This cannot be undone; after it, a rollback to direct calls needs a new key.

### Add or remove a user or admin

Access lists are full lists, not additions ([`docs/access.md`](../access.md)).

1. Edit the GitHub secret `WORKBENCH_USERS` (requesters) or `WORKBENCH_ADMINS` (all roles): comma-separated accounts or `@domain` entries. To clear `WORKBENCH_USERS`, set it to `none`. An empty secret keeps the saved list.
2. Dispatch `access`. It needs an exposed cluster and `WORKBENCH_ADMINS`. It validates the entries, updates who may open deployed apps through IAP (`app_access`, which removes only members it added itself, tracked in `app-access.members`), saves both lists to `expose.env`, and runs `workbench` so the server's sign-in list changes.
3. A new person also needs their own Google account to pass the OAuth consent screen; while the screen is in testing mode only listed test users can sign in (set by hand; check live).

Group-based roles (`workbench-platform`, `workbench-requesters`, `workbench-audit`, `workbench-approvers`) come from the server config written by `up.sh`. Details are in [Access and security](access-and-security.md).

### Narrow the allowed source ranges

Only `expose` writes the Cloud Armor rules; `access` does not.

1. Edit the GitHub secret `WORKBENCH_ALLOWED_RANGES` (comma-separated CIDRs). Include the ranges your own team uses, or you lock yourselves out of the web app. Deploys are not affected: they reach the GKE API, not the load balancer.
2. Dispatch `expose`. It updates rule 1000 of `workbench-allowlist` and leaves the default rule at deny-403. The Teams rule (900) is separate and admits only the bot's POST path.
3. Check: `features-check` prints the allowlist rule count. Try the web app from inside and outside the ranges.

The webhook path has its own policy, `workbench-ingest`, set from `WORKBENCH_INGEST_RANGES` the same way. [`docs/setup-checklist.md`](../setup-checklist.md) sections 1 and 6 cover both. Cloud Armor's per-rule limit on ranges is a GCP limit, not checked by `up.sh` (not confirmed in the repo).

### Add a crew

Crews are made in the web app, not by `up.sh`. Only platform engineers can create one ("only platform engineers create crews", `Service.Create` in [`server/internal/crew/crew.go`](../../server/internal/crew/crew.go)); the creator becomes a maintainer.

1. In the web app, create the crew: slug (2 to 40 lowercase letters, digits and dashes, starting with a letter), name, optional template and members.
2. The server provisions it ([`provision.go`](../../server/internal/crew/provision.go)): namespace `crew-<slug>`, a GCP service account in `CREW_PROJECT` bound to `crew-<slug>/crew`, a gateway key in `crew-<slug>/litellm-key` with the crew's budget (or `CREW_DEFAULT_BUDGET_USD`, $20), ModelConfigs, Substrate credential access, and copies of the bot pack's Harness, WorkerPool and RemoteMCPServers.
3. The crew page shows each step. A crew whose provisioning failed is still created and marked failed; provisioning again re-runs the idempotent steps. The reconciler also catches up every 10 minutes.
4. If bots' model calls are refused, run `crew-credentials` (rewrites the credential provider policy). To push the bot pack to crews, run `bots` (`BOT_CREWS` and `BOT_WORKER_REPLICAS` need a local run).

### Add a model

From [`deploy/gcp/README.md`](../../deploy/gcp/README.md): give the model an alias and a price in [`agents/model-gateway/litellm-config.yaml`](../../agents/model-gateway/litellm-config.yaml), add it to [`deploy/model/models.yaml`](../../deploy/model/models.yaml), merge, then run `images`, `gateway`, `model` and `workbench`. CI checks that every model `up.sh` may pick is in the LiteLLM config. A model without a price is metered at $0 and no budget stops it. Use `vertex-models` to see what the project can call; some models need Model Garden terms accepted in the console first (set by hand; check live).

### Resize, pause and resume

| Task | How |
|---|---|
| Pause the workload pool now | `pause` (resizes `workload` to 0 after waiting for running GKE operations) |
| Start it | `resume` (back to `WORKLOAD_NODES`), or just open the web app |
| Change the workload node count | Local run: `WORKLOAD_NODES=<n> up.sh resume` (sets the pool to n; `resize` only grows it), then `WORKLOAD_NODES=<n> up.sh workbench` so the waker starts the same number |
| Change the idle time | Local run: `IDLE_PAUSE=2h up.sh workbench` |
| Change machine types | Edit `SYSTEM_MACHINE` or the workload machine in `phase_resize`, merge, run `resize`. Changing a pool's machine type means a new pool; check `phase_resize` for how it replaces one before you rely on it. |

`up.sh status` shows reserved CPU and memory per node; use it before shrinking. A pause can be held up by PodDisruptionBudgets (also in `status`); the waker forces evictions after 2 minutes.

### Update the kubectl, kagent and LiteLLM pins

**kubectl.** `setup-kubectl` `version: v1.37.4` in [`.github/workflows/deploy.yaml`](../../.github/workflows/deploy.yaml). Keep it within one minor version of the cluster (the cluster is on the rapid channel, so it moves). Bump it, merge, run `status`.

**kagent and Substrate.** All of these move together:

| Pin | Where |
|---|---|
| `KAGENT_COMMIT`, `KAGENT_CHART_VERSION`, `SUBSTRATE_CHART_VERSION` | top of [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh) |
| kagent Go module | [`server/go.mod`](../../server/go.mod) (the up.sh comment says go.mod pins the same release) |
| `KAGENT_POSTGRES_IMAGE` digest | `up.sh`, and the `FROM` line in [`deploy/database/Dockerfile`](../../deploy/database/Dockerfile): they must name the same digest |
| atelet values | [`deploy/gcp/atelet-values.yaml`](../../deploy/gcp/atelet-values.yaml), if Substrate's chart changed |

Then: CI green, `backup`, `images`, `workbench` (which runs `kagent install` with the overlay; do not run `kagent` alone on a live cluster, it installs the stock controller), `features-check`, and a sign-in. If the PostgreSQL major version changes, the data directory does not carry over; that needs a dump and restore and is out of scope for a pin bump.

**LiteLLM.** Set the GitHub variable `LITELLM_IMAGE` to the new image by digest, run `gateway`, then `gateway-check`, `gateway-models` and `features-check`. Keys and spend are in the gateway's database and survive. To roll back, set the old digest and run `gateway` again.

### Renew the GitLab or Jira token

**GitLab.** Run `gitlab-check` to see the current token's user, scopes and expiry. Create the new token with the same scopes and access (set by hand in GitLab), then:

1. Update the GitHub secret `GITLAB_TOKEN`.
2. Run `gitlab-check` again to confirm the new token.
3. Run `tools`. It rewrites `workbench-tools/gitlab-mcp-token`. `gitlab-mcp` and `build-mcp` read the token file on every call (`FileToken` in [`tools/internal/gitlab/gitlab.go`](../../tools/internal/gitlab/gitlab.go)), so no restart is needed once the kubelet refreshes the mounted Secret.
4. Run `workbench` if the crews GitOps project is set, so `workbench-secrets` key `gitops-token` changes.

Tokens that crews connect for their own integrations are stored by the server per integration, not in `GITLAB_TOKEN`; renew those from the crew's integration settings (not confirmed in the repo).

**Jira.** Update `JIRA_TOKEN`, then run `tools` (rewrites `workbench-tools/jira-mcp-token`; `jira-mcp` also reads its token file per call) and `workbench` (rewrites `ingest-jira-token` for polling).

## When up.sh stops: playbooks

`die()` prints `error:` and the message in red and exits 1. The most common ones:

| Message starts with | Phase | Cause | Fix |
|---|---|---|---|
| `Cannot read the state bucket` | workflow, before up.sh | The deployer cannot list `gs://<project>-workbench-state` | Fix the deployer's storage permissions. Never work around it: a run without state makes new secrets. |
| `<file> is missing from the deploy state, but <ns>/<secret> already holds <key>` | any phase that makes secrets | The state file is gone but the cluster has the live value | Restore the file from the bucket (`gcloud storage ls -a gs://<project>-workbench-state/secrets/...` lists old generations; copy the right one back). Set `WORKBENCH_NEW_SECRETS=1` only if you mean to replace the live secret and everything that holds it. |
| `cannot tell whether <ns>/<name> already holds <key>` | same | The cluster could not be read | Check the cluster is up (`status`), then re-run. |
| `cannot enable APIs in <project>` / `billing is not enabled` | `check` | Service Usage API off, deployer lacks Owner or Service Usage Admin, or no billing | Turn on the API once in the console, fix the role, or link billing. |
| `the cluster does not serve <r>.certificates.k8s.io` | `infra` | The cluster was made without the beta certificate APIs | See [`deploy/gcp/README.md`](../../deploy/gcp/README.md), "If `infra` stops at the certificate APIs". |
| `image build <id> ended as <status>` | `images` | Cloud Build failed or timed out (3600 s) | `gcloud builds log <id>`. Fix and re-run `images`. |
| `no images for tag <TAG>` | `workbench` | No `images` run for this commit, or the `tag` input is wrong | Run `images` on this commit, or set `tag` to an earlier images run's short SHA. |
| `this checkout is shallow` / `has changes that are not committed` / `is not on the remote yet` | `images`, `builder` | `skills_pin` refuses an unreviewed skills commit | Use the workflow (full history), or commit and push `agents/skills` first. |
| `kagent install failed` | `kagent`, `workbench` | Helm or CLI error; the rendered chart, pods and logs are printed above | Read the output above the error. Common: a values change, a pending Helm operation, image pull errors. |
| `kagent's controller configuration does not turn off agents' built-in bash` | `workbench` | The overlay lost `disableBash: true` | Restore `runtimeDefaults.builtinTools.disableBash: true` in [`deploy/helm/values-workbench.yaml`](../../deploy/helm/values-workbench.yaml). Do not remove the check. |
| `SETUP_BROWSER is on, but the cluster does not enforce NetworkPolicy` / `only N of M nodes run Calico yet` | `workbench` | Setup browser asked for before Calico is on everywhere | Run `network-policy` (and again until it finishes), or unset `SETUP_BROWSER`. |
| `the cluster is public, so the smoke test's issuer is off` | `smoke` | Smoke tokens are refused on an exposed cluster | Run `smoke` on a test cluster, or `unexpose` first (takes the public sign-in down). |
| `the model gateway is not running` / `run up.sh workbench first (it makes the usage secret ...)` | `model`, `builder`, `image-spend`, `gateway` | Phases out of order, or the gateway is crash-looping | Run `workbench`, then `gateway`, then retry; `gateway-check` shows why the gateway is down. |
| `none of [<candidates>] answered through the model gateway` / `<model> did not answer` | `model` | Vertex AI refused every candidate (quota, region, model not enabled) | Errors are printed above. Run `gateway-models` and `vertex-models`; set `GEMINI_MODEL` (local run) to an alias that answers. |
| `ModelConfig workbench-gemini calls Vertex AI directly` | `builder` | `model` has not routed the agents through the gateway | Run `gateway` (if needed), then `model`, then `builder`. |
| `features-check: a ModelConfig in use calls a provider directly` | `features-check` | An unmetered ModelConfig is used by an agent template | The section "Usage metering" above names it. Run `model`; for a crew, the reconciler fixes it within 10 minutes. |
| `atelet cannot sign in to <registry> yet` | `builder` | Atelet's registry access is missing | Run `workbench` (it grants `ate-system/atelet` read on the `workbench` repo), then `builder`. |
| `the workload pool has N of M nodes Ready after 20 minutes` / `cannot reach the waker` | any held phase | The pool is stuck starting or draining, or the web pod is down | `status`: look at pending pods, running operations and PDBs. Spot capacity can be short; retry later or `resume`. |
| `a GKE operation is still running after 75 minutes` | `pause`, `resume`, `resize` | A long upgrade or node recreation | Wait. `gcloud container operations list --zone <zone>`. Re-run when it ends. |
| `node(s) have less than ...m CPU or ... Mi unreserved` | `network-policy` | Calico's pods would preempt Workbench's on tight nodes | Free room or grow the pool; `NETWORK_POLICY_TIGHT_OK=1` to go on anyway. |
| `the nodes are still being recreated after 75 minutes` | `network-policy` | GKE is still rolling nodes | Not a failure. Run the phase again later to check; it does not start the change twice. |
| `the load balancer did not get an address in 10 minutes` | `expose` | Ingress not reconciled | `kubectl -n kagent describe ingress workbench-web`. Re-run `expose`. |
| `GITLAB_TOKEN is not set` / `GET /user: HTTP 401` | GitLab phases, `tools` | Secret missing or token expired or revoked | [Renew the token](#renew-the-gitlab-or-jira-token). |
| `the Teams bot needs TEAMS_APP_PASSWORD (its client secret) once` | `workbench` | Teams vars set without the secret | Add the secret, or unset `TEAMS_BOT_APP_ID`. |
| `pg_dumpall failed (3 tries)` / `<pod> is not ready (is the workload pool paused? run resume)` | `backup` | Database pod not ready | `resume`, `db-check`, then retry. |
| `failed after retries` | any | A command failed 8 times with growing pauses | Usually a new IAM binding not yet visible. Wait a minute and re-run. |

### A state file is missing

If the save step of a run failed, or someone ran locally without saving, the bucket is behind the cluster. Every object has old generations (versioning is on):

```bash
gcloud storage ls -a gs://<project>-workbench-state/secrets/<file>
gcloud storage cp gs://<project>-workbench-state/secrets/<file>#<generation> \
  gs://<project>-workbench-state/secrets/<file>
```

Pick the generation that matches the live Secret. Do not read secret values into logs or tickets.

## The smoke test's eight checks

`smoke` runs [`server/cmd/workbench-smoke`](../../server/cmd/workbench-smoke/main.go) against the controller through a port-forward, with two test users (alice and bob) signed by the smoke key in deploy state and a scripted model (`workbench-mockllm`). It needs an unexposed cluster.

1. Both users sign in, each with their role.
2. Alice's conversation pauses at a production deploy request.
3. The pause becomes an approval.
4. Alice's own attempt to approve the request is refused (PermissionDenied).
5. Bob finds the approval in the inbox as one to decide, and approves it.
6. The decision reaches the task, and the task completes.
7. The audit trail records the request, the decision for alice, and the delivery.
8. The push notification arrives and alice is told.

On a failure `up.sh` prints warnings from the server's logs. The production deployer in the test config is `log`, so nothing is deployed.

## Costs and budgets

What costs money, from what the repo creates. Prices are not in the repo; use the GCP billing reports for actual numbers.

| Item | Size in the repo | Controls |
|---|---|---|
| GKE nodes | 1 x `e2-standard-2` always on, 2 x `e2-standard-4` (Spot) that pause after an idle hour; or 3 x `e2-standard-8` before `resize` | `resize`, `IDLE_PAUSE`, `WORKLOAD_NODES` |
| Load balancer, static IP, Cloud Armor policies, managed certificates | 1 each, after `expose` | `unexpose` turns off the public sign-in; it keeps the static IP, allowlist and keys for next time |
| Vertex AI | through the gateway only | gateway budgets (below) |
| Cloud Build | per `images` run, `E2_HIGHCPU_8` | how often you build |
| Artifact Registry | every image tag is kept in `workbench`; the connector MR repo deletes after `CONNECTOR_MR_KEEP_DAYS=7` | clean old tags by hand (no cleanup policy on `workbench` in the repo) |
| Buckets | state and backups versioned; build sources deleted after 7 days; evidence after 90 days | |
| BigQuery, Pub/Sub, Firestore, Cloud Run previews | small; previews are not metered by Workbench | |

Model spend caps, all monthly and reset on the first of the month (UTC):

| Key | Default cap | Change with |
|---|---|---|
| Platform agents (`workbench-agents`) | $100 | `AGENTS_BUDGET_USD` (local run of `model`) |
| Each crew | its own budget, else $20 | crew page, or `CREW_DEFAULT_BUDGET_USD` |
| Designer images (team `image-spend`) | $20 | `IMAGE_SPEND_USD` (local run of `image-spend`) |
| Lessons | none | `LESSONS_BUDGET_USD` |

Person and team limits only warn. GCP billing budgets and alerts are not created by `up.sh` (set by hand; check live). See [`docs/setup-checklist.md`](../setup-checklist.md), "Spending limits and spend that doesn't show", and [Cluster](cluster.md#how-budgets-work).

## First week for a new owner

1. Get access: GitHub repo admin (to dispatch and see the `deploy` environment), and a GCP role on the project. Read the `deploy` environment's protection rules (set by hand; check live).
2. List the variables and secrets in the `deploy` environment and the repository and compare with [the table](deploy-pipeline.md#variables-and-secrets-the-workflow-reads). Note anything unexpected.
3. Run `status`, `features-check`, `network-policy-check` and `gitlab-check`. Save the output. Note the GitLab token's expiry.
4. Run `backup` and confirm the object in `gs://<project>-workbench-backups/postgres/`.
5. Look at the state bucket: `gcloud storage ls -l gs://<project>-workbench-state/secrets/`. Do not download values you do not need.
6. Deploy something harmless end to end: `images` then `workbench` on the current commit. Watch the holds and rollouts in the log.
7. Do a local run once (restore, `status`, save) so you can do key rotation and budget changes when needed.
8. Read [`deploy/gcp/README.md`](../../deploy/gcp/README.md) and [`docs/setup-checklist.md`](../setup-checklist.md) for the steps still done by hand (OAuth consent, webhooks, Teams, GitOps, Calico, setup browser), and check which are done.
9. Agree who the one deployer is, and that nothing merges while a deploy runs ([Who merges and deploys](deploy-pipeline.md#who-merges-and-deploys)).
10. Set GCP billing alerts if none exist, and decide on a backup schedule.
