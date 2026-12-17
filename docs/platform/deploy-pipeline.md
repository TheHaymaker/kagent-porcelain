# Deploy pipeline

This doc is for the platform team that deploys Workbench to Google Cloud. It follows a deploy from start to finish: the GitHub Actions workflow and its inputs, every variable and secret it reads, how deploy state is saved and restored, each phase of [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh) in order, the images Cloud Build makes, and how to ship one change or roll one back. The GCP resources these steps create are listed in [GCP setup map](gcp-setup-map.md). Who can sign in and how secrets are held is in [Access and security](access-and-security.md). Day-to-day runbooks are in [Operations](operations.md), and what ends up running in the cluster is in [Cluster](cluster.md).

## Contents

- [The shape of a deploy](#the-shape-of-a-deploy)
- [Start a deploy: trigger and inputs](#start-a-deploy-trigger-and-inputs)
- [What the workflow job does](#what-the-workflow-job-does)
- [Variables and secrets the workflow reads](#variables-and-secrets-the-workflow-reads)
- [Settings the workflow does not pass](#settings-the-workflow-does-not-pass)
- [Pin a deploy to a commit or image tag](#pin-a-deploy-to-a-commit-or-image-tag)
- [How deploy state is saved and restored](#how-deploy-state-is-saved-and-restored)
- [The up.sh phases in order](#the-upsh-phases-in-order)
- [Cloud Build and the images](#cloud-build-and-the-images)
- [Deploy one change](#deploy-one-change)
- [Roll back](#roll-back)
- [Who merges and deploys](#who-merges-and-deploys)
- [Run up.sh from a workstation](#run-upsh-from-a-workstation)

## The shape of a deploy

Every deploy is one run of [`.github/workflows/deploy.yaml`](../../.github/workflows/deploy.yaml), which runs one phase of [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh). `up.sh` does all the work with `gcloud`, `kubectl`, `helm` and `go`. There is no Terraform. Each phase is meant to be re-run: it creates what is missing and updates what is there.

```
workflow_dispatch (phase, tag, ...)
  -> service account key from a GitHub secret
  -> restore deploy/gcp/.state/secrets from gs://<project>-workbench-state
  -> deploy/gcp/up.sh <phase>
  -> save deploy/gcp/.state/secrets back to the bucket
  -> delete the key file
```

CI ([`.github/workflows/ci.yaml`](../../.github/workflows/ci.yaml)) is separate. It runs on pushes to `main` and on pull requests. It never deploys.

## Start a deploy: trigger and inputs

The deploy workflow has one trigger, `workflow_dispatch`. Nothing deploys on push or merge. Start it from the Actions tab ("Deploy to GCP") or with `gh`:

```bash
gh workflow run deploy.yaml --ref <branch-or-tag> -f phase=workbench
gh run watch
```

The ref you dispatch from decides which `up.sh`, Helm chart and manifests run, and (unless you set `tag`) which images are used.

| Input | Default | Meaning |
|---|---|---|
| `phase` | `check` | Which `up.sh` phase to run. The choice list in the workflow matches the `case` statement at the end of `up.sh` one for one. |
| `project_id` | `gen-lang-client-0163423705` | GCP project. Also names the state bucket (`gs://<project_id>-workbench-state`) and the concurrency group. |
| `region` | `us-central1` | Region for Artifact Registry, Cloud Build and Vertex AI. The cluster zone is `<region>-a` (`ZONE` in `up.sh`). |
| `tag` | empty | Image tag. Empty means the dispatched commit's short SHA. Set it to reuse images that an earlier `images` run built (see [Pin a deploy](#pin-a-deploy-to-a-commit-or-image-tag)). |
| `secret_name` | `GCP_SA_KEY_B64` | Name of the GitHub secret that holds the deployer's service account key. |

## What the workflow job does

One job, `up`, on `ubuntu-latest`, in the GitHub environment `deploy`, with `timeout-minutes: 120` and `permissions: contents: read`. Its concurrency group is `deploy-<project_id>` with `cancel-in-progress: false`, so a second run for the same project waits for the first to finish instead of cancelling it. Any protection rules on the `deploy` environment (required reviewers, branch limits) are set in GitHub's settings (set by hand; check live).

| Step | What it does |
|---|---|
| Checkout | `actions/checkout` with `fetch-depth: 0`. Full history is needed by `skills_pin` in `up.sh`, which finds the last commit that changed `agents/skills`. |
| Service account key | Reads `secrets[inputs.secret_name]`, falling back to `GCP_SA_KEY_B64`, then `GCP_SA_KEY_JSON`. Accepts raw JSON or base64. Writes it under `$RUNNER_TEMP` with umask 077, checks it is a `service_account` key, prints the account's `client_email`, and sets `GOOGLE_APPLICATION_CREDENTIALS`. |
| gcloud | `google-github-actions/setup-gcloud@v2`, then `gcloud auth activate-service-account` with the key. |
| Tools | `setup-go` (version from `server/go.mod`), `setup-helm@v4`, `setup-kubectl@v4` pinned to `v1.37.4` (the workflow notes that "latest" can fall back to an old kubectl), and `pyyaml`. |
| Restore deploy state | Skipped for `check`. See [How deploy state is saved and restored](#how-deploy-state-is-saved-and-restored). |
| `up.sh <phase>` | Exports `TAG` only if the `tag` input is set, then runs `deploy/gcp/up.sh <phase>` with the environment in the next section. |
| Save deploy state | Runs when the phase is not `check` and the restore step succeeded, even if `up.sh` failed (`always()`). |
| Remove the key file | Always runs. |

## Variables and secrets the workflow reads

These are the only settings that reach `up.sh` from GitHub. In the workflow, `vars.X` and `secrets.X` resolve the `deploy` environment's value first and the repository's value second, so a repository-level variable or secret also reaches the deploy job. Names only here; the values live in GitHub (set by hand; check live).

| Name | Kind | Needed by | What it does in `up.sh` |
|---|---|---|---|
| `GCP_SA_KEY_B64` (or the name in `secret_name`, or `GCP_SA_KEY_JSON`) | secret | every phase | The deployer service account key. Its roles are listed in [Access and security](access-and-security.md). |
| `WORKBENCH_ADMINS` | secret | `expose`, `access` (required there) | Comma-separated accounts or `@domain` entries with every role. Saved to `expose.env`; an empty value on a later run keeps the saved list, `none` clears it ([`docs/access.md`](../access.md)). |
| `WORKBENCH_USERS` | secret | `expose`, `access` (optional) | Accounts that may sign in as requesters only. Same keep/clear rules. |
| `WORKBENCH_ALLOWED_RANGES` | secret | `expose` (required) | Source CIDRs the Cloud Armor policy `workbench-allowlist` admits; everything else gets 403. |
| `WORKBENCH_GOOGLE_CLIENT_ID` | variable or secret | `expose`, `workbench`, `tools` (optional) | Web OAuth client for Google sign-in through Identity Platform (`authProvider: google`). Also an accepted token audience, and used with `IAP_OAUTH_CLIENT_SECRET` for IAP's OAuth settings. |
| `IAP_OAUTH_CLIENT_SECRET` | secret | `tools` (optional) | With `WORKBENCH_GOOGLE_CLIENT_ID`, sets IAP's OAuth client for preview services. Without it `tools` warns that IAP sign-in may fail outside a Workspace organization. |
| `WORKBENCH_CLI_CLIENT_ID` | variable | `workbench`, `expose` (optional) | "TVs and Limited Input" OAuth client for the `workbench` CLI's device sign-in. Written to the server config and saved in `expose.env`. |
| `WORKBENCH_CLI_CLIENT_SECRET` | secret | same (optional) | That client's secret. Saved in `expose.env`. |
| `WORKBENCH_INGEST_RANGES` | secret | `expose` (optional) | Source CIDRs for the Cloud Armor policy `workbench-ingest` on the webhook path. Unset admits all sources there (webhooks still check their own secrets). |
| `GITLAB_TOKEN` | secret | `gitlab-*`, `tools`, `connector-ci` (required there); `workbench` (optional) | GitLab API token. Written to `workbench-tools/gitlab-mcp-token`, and to `workbench-secrets` key `gitops-token` when `GITLAB_GITOPS_PROJECT` is set. If unset on a `workbench` run, the live value is carried over (`carry_secret`). |
| `GITLAB_BASE_URL` | variable | GitLab phases | Default `https://gitlab.com`. |
| `GITLAB_GITOPS_PROJECT` | variable | `workbench` | The crews GitOps project path. The workflow falls back to `thehaymaker-workbench/crews-gitops`. |
| `CREW_PROJECT` | variable | `workbench`, `platform` | GCP project where crews' service accounts are made. Defaults to `PROJECT_ID`. `platform` grants the server `roles/iam.serviceAccountAdmin` there. |
| `TEAMS_BOT_APP_ID`, `TEAMS_TENANT_ID` | variables | `workbench`, `expose` (optional) | Turn on the Teams bot. |
| `TEAMS_APP_PASSWORD` | secret | `workbench` (required once Teams is on) | The bot's client secret; carried over from the cluster when unset. `up.sh` dies without it on the first Teams run. |
| `JIRA_BASE_URL`, `JIRA_USER`, `JIRA_ALLOWED_PROJECTS` | variables | `tools` | With `JIRA_TOKEN`, all four deploy `jira-mcp`; otherwise it is skipped with a note. |
| `JIRA_POLL_JQL` | variable | `workbench` | With `JIRA_BASE_URL` and `JIRA_USER`, turns on Jira polling for work ingestion. |
| `JIRA_TOKEN` | secret | `tools`, `workbench` | Jira API token. Stored as `workbench-secrets` key `ingest-jira-token` for polling. |
| `LITELLM_IMAGE` | variable | `gateway` | LiteLLM image, pinned by digest. Default `ghcr.io/berriai/litellm-non_root:main-stable` when unset. |
| `CONNECTOR_REPOSITORY` | variable | `workbench`, `connector-ci` | Artifact Registry repo for reviewed connector builds. Workflow default `connectors`. |
| `CONNECTOR_MR_REPOSITORY` | variable | same | Repo for merge-request builds. Workflow default `connectors-mr`. Must differ from `CONNECTOR_REPOSITORY`. |
| `NETWORK_POLICY_TIGHT_OK` | variable | `network-policy` | `1` lets the phase go on when some nodes have little spare room for Calico. |
| `SETUP_BROWSER` | variable | `workbench` | Turns on the guided setup browser. Needs NetworkPolicy enforced on every node. |
| `SETUP_BROWSER_SIGN_IN_HOSTS` | variable | `workbench` | Extra host names (comma-separated, `*.` allowed) the setup browser may sign in to. |
| `SETUP_BROWSER_HEADLESS` | variable | `workbench` | `true` runs the setup browser headless. A one-off test switch from #255; leave it unset, because Cloudflare refused a headless browser (#250). |

Settings saved by an earlier run are read back from deploy state too: `expose.env` (host, access lists, client ids), `platform.env`, `gitlab.env` and `teams.env` under `deploy/gcp/.state/secrets/`. That is why the access lists survive a run with empty secrets.

## Settings the workflow does not pass

`up.sh` reads many more environment variables than the workflow passes. From GitHub these keep their defaults. To change one you either run `up.sh` from a workstation ([below](#run-upsh-from-a-workstation)) or add it to the `env:` block of the "up.sh" step in the workflow. The ones you are most likely to need:

| Setting | Default | Used by |
|---|---|---|
| `ROTATE_GATEWAY_KEYS` | unset | `1` issues new platform gateway keys (`model`, `gateway`, `builder`) |
| `REVOKE_DIRECT_KEYS` | unset | `1` makes `model` revoke the agents' old direct Vertex AI keys |
| `AGENTS_BUDGET_USD` | `100` | platform agents' gateway key |
| `CREW_DEFAULT_BUDGET_USD` | `20` | crews with no budget of their own |
| `LESSONS_BUDGET_USD` | `none` | the lessons key |
| `IMAGE_SPEND_USD` | `20` | `image-spend` team cap |
| `WORKBENCH_NEW_SECRETS` | unset | `1` lets `up.sh` replace a live secret whose state file is missing |
| `GEMINI_MODEL`, `GEMINI_CANDIDATES`, `MODEL_LIST`, `BOT_HIDDEN_MODELS`, `CREW_AGENT_MODEL` | see [Cluster](cluster.md#models-and-modelconfigs) | `model`, `workbench` |
| `ANALYST_DATASETS`, `ANALYST_BQ_LOCATION`, `ANALYST_MAX_BYTES_BILLED` | none | `builder` (Analyst) |
| `BOT_CREWS`, `BOT_WORKER_REPLICAS`, `BOTS_WAIT` | | `bots`, `workbench` |
| `WORKLOAD_NODES`, `IDLE_PAUSE` | `2`, `1h` | `resize`, `workbench`, `resume` |
| `DEPLOY_HOLD_TTL`, `DEPLOY_HOLD_WAIT` | `90m`, `20` minutes | every phase that takes a deploy hold |
| `NETWORK_POLICY_WAIT` | `75` minutes | `network-policy` |
| `CONNECTOR_MR_KEEP_DAYS`, `CONNECTOR_CI_POOL`, `CONNECTOR_CI_PROVIDER` | `7`, `gitlab-connectors`, `gitlab` | `workbench`, `connector-ci` |
| `GITLAB_GROUP`, `GITLAB_SAMPLE_NAME` | `thehaymaker-workbench` | `gitlab-*` |
| `INTEGRATION_ID`, `APPROVAL_MATCH`, `APPROVAL_DAYS` | | `integration-access`, `approval-check` |
| `CLUSTER`, `ZONE`, `NAMESPACE` | `workbench-dev`, `<region>-a`, `kagent` | everything |
| `BUNDLED_POSTGRES_IMAGE`, `KAGENT_POSTGRES_IMAGE` | `workbench-postgres:<TAG>`, kagent's `postgres:18-alpine` digest | `kagent`, `workbench`, `db-rollback` |
| `MODEL_PROVIDER`, `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `VERTEX_FAMILIES`, `AUDIT_DATASET`, `AUDIT_TABLE`, `JIRA_FLAVOR`, `TEAMS_LINK_AUDIENCE` | | rarely changed |

The header comment of `up.sh` (lines 1 to 125) lists the rest.

## Pin a deploy to a commit or image tag

`TAG` decides which images a deploy uses. In `up.sh` it defaults to `git rev-parse --short HEAD` of the checkout, so dispatching the workflow from a ref uses images tagged with that ref's short SHA. Those images must already exist: `images` builds them, and `require_images` in the `workbench` phase dies with "no images for tag ..." if `workbench-server`, `workbench-web`, `workbench-mockllm` or the bundled Postgres image is missing.

Two ways to pin:

1. **Dispatch from the commit.** Push a branch or tag at the exact commit and dispatch `images`, then the other phases, from that ref. Scripts, chart and images all match. A naming convention for such branches is not in the repo (not confirmed in the repo).
2. **Set the `tag` input.** Scripts and chart come from the dispatched ref, images from the tag. Use it to re-run phases on a newer script without rebuilding, or to go back to older images. Only the four images above are checked up front (and the setup-browser images, by digest, when `SETUP_BROWSER` is on); the tool, waker and ingest images are assumed to exist under the same tag, so a tag from a run that did not build them fails later at image pull.

The skills image is pinned separately by commit, not by `TAG`: `skills_pin` in `up.sh` uses the last commit that changed `agents/skills` and refuses a shallow checkout, uncommitted changes, or a commit not yet on the remote.

## How deploy state is saved and restored

`up.sh` keeps generated secrets and saved settings under `deploy/gcp/.state/` (git-ignored). On a runner that directory starts empty, so the workflow restores it from the state bucket before the phase and saves it after.

| What | Where |
|---|---|
| Bucket | `gs://<project_id>-workbench-state`, uniform access, public access prevention on, object versioning on |
| Synced folder | `deploy/gcp/.state/secrets` only. `.state/kubeconfig` and other temp files are rebuilt every run. |
| Restore | `gcloud storage rsync -r $STATE_BUCKET/secrets deploy/gcp/.state/secrets`. Creates the bucket the first time. Any error other than "not found" or "matched no objects" fails the run before `up.sh` starts. |
| Save | `gcloud storage rsync -r deploy/gcp/.state/secrets $STATE_BUCKET/secrets`, no delete, so a file removed locally stays in the bucket. `unexpose` deletes the bucket's `expose.env` itself. |

The restore step fails hard on purpose. The workflow's message says it: if the bucket cannot be read, "new secrets would replace the live ones". Files kept there include `internal-key`, `usage-secret`, `integration-credential-key`, `push-private-key.pem`, `smoke/`, `litellm-master-key`, `gateway-db-password`, `gateway-key`, `image-key`, `browser-api-key`, `ingest/` (webhook secrets), `app-access.members`, and the saved settings files `expose.env`, `platform.env`, `gitlab.env`, `teams.env`.

### The secret_missing guard

`secret_missing FILE NS SECRET KEY` in `up.sh` (between the `BEGIN secret_missing` and `END secret_missing` markers, tested by [`deploy/gcp/test_secret_missing.sh`](../../deploy/gcp/test_secret_missing.sh)) runs before `up.sh` generates any secret. It returns "missing, make one" only when the state file is absent and the cluster Secret does not already hold that key. If the cluster already has a value and the state file is gone, it stops:

```
error: <file> is missing from the deploy state, but <ns>/<secret> already holds <key>. Restore deploy/gcp/.state/secrets (the state bucket keeps earlier versions) instead of replacing a live secret, or set WORKBENCH_NEW_SECRETS=1 ...
```

If it cannot tell (the cluster cannot be read), it also stops. Restore the earlier object version from the bucket rather than setting `WORKBENCH_NEW_SECRETS=1`; a new `internal-key`, `usage-secret` or push key breaks things that already hold the old one. See [Operations](operations.md#a-state-file-is-missing).

## The up.sh phases in order

Most phases run `check` first. `all` runs only `check`, `infra`, `images`, `kagent`, `workbench` and `smoke`; the header comment's "every phase in order" is not what the code does. A fresh project needs the order below. After that, run only the phases your change touches.

Phases marked "hold" call `deploy_hold`, which asks the waker not to pause the workload pool while the phase runs and waits for its nodes (see [Cluster](cluster.md#node-pools-and-the-waker)).

| # | Phase | Creates or changes | Checks | Re-run | Time and risk |
|---|---|---|---|---|---|
| 1 | `check` | Enables `serviceusage`, `cloudresourcemanager`, `cloudbilling`; makes `.state` | Tools on PATH (`gcloud`, `kubectl`, `helm`, `go`, `openssl`, `python3`), an active gcloud account, the project is readable, billing is on; prints the account's roles | Yes | Seconds. Read-mostly. |
| 2 | `infra` | Enables container, Artifact Registry, Cloud Build, IAM, Run, BigQuery, Logging APIs; AR repo `workbench`; the GKE cluster if missing (zonal, rapid channel, 3 x `e2-standard-8`, Workload Identity, `--enable-kubernetes-unstable-apis` for `clustertrustbundles` and `podcertificaterequests` v1beta1) | Both certificate APIs are served (Substrate needs them) | Yes; an existing cluster is left alone | 5 to 10 minutes the first time. |
| 3 | `images` | Submits [`deploy/gcp/cloudbuild.yaml`](../../deploy/gcp/cloudbuild.yaml) with `_REGISTRY` and `_TAG`, then the skills image | Polls the build every 15 s; dies if it ends other than SUCCESS | Yes; rebuilds and re-pushes the tag | Up to the build's 3600 s timeout. No cluster change. |
| 4 | `kagent` (hold) | Builds the kagent CLI at `KAGENT_COMMIT`, grants `ate-system/atelet` read on the `workbench` repo, runs `kagent install` with stock values (charts kagent 1.0.1, Substrate 1.0.0) | Shows rendered Helm, pods and logs on failure; waits 10 min for the controller | Yes | Several minutes. Replaces the controller with stock kagent until `workbench` runs again, so run `workbench` straight after on a live cluster. |
| 5 | `workbench` (hold) | Generates first-time secrets; Secrets `workbench-secrets`, `workbench-push-signing`, `workbench-ingest`; preview IAP grants; connector registries; Helm release `workbench`; moves the DB image if needed; applies `grants.sql`; re-runs `kagent install` with [`deploy/helm/values-workbench.yaml`](../../deploy/helm/values-workbench.yaml) so the controller is `workbench-server:<TAG>`; crew credential policy; restarts the server when its config hash changes; revokes UPDATE/DELETE/TRUNCATE on `workbench.audit_event` | `require_images`; access lists and sign-in hosts are valid; built-in bash is off in kagent's config; NetworkPolicy is enforced if `SETUP_BROWSER` is on; waits for the controller and ingest rollouts | Yes. This is the phase you run for most changes. | 5 to 15 minutes. A database image move restarts Postgres (Recreate strategy). Run `backup` first. |
| 6 | `smoke` (hold) | Applies [`deploy/smoke/smoke.yaml.tmpl`](../../deploy/smoke/smoke.yaml.tmpl): `workbench-mockllm`, ModelConfig `workbench-smoke`, RemoteMCPServer `workbench-api`; runs `go run ./cmd/workbench-smoke run` through a port-forward | The eight checks in [Operations](operations.md#the-smoke-tests-eight-checks) | Yes | A few minutes. Refuses to run on an exposed cluster. |
| 7 | `platform` (hold) | GSA `workbench-server` with Workload Identity; Pub/Sub topics and subscriptions; BigQuery `workbench_audit.events`; AR `workbench-library`; IAM on `CREW_PROJECT`; writes `platform.env` | Audit table schema migrates by adding NULLABLE columns only | Yes | A few minutes. Run `workbench` after, so the server picks it up. |
| 8 | `gateway` (hold) | Namespace `workbench-system`; LiteLLM and its Postgres; secrets `litellm-master-key`, `gateway-db-password`; Vertex AI access for the gateway; the lessons key; the agents key if it exists | `usage-secret` exists (run `workbench` first); rollouts (5 min DB, 10 min gateway); an embedding call answers | Yes; keys are kept unless `ROTATE_GATEWAY_KEYS=1` | About 10 minutes. Then run `workbench` so the server gets the keys. |
| 9 | `model` (hold) | The agents' gateway key (`workbench-gateway-key`, `AGENTS_BUDGET_USD`); ModelConfig `workbench-gemini` and check agent `workbench-gemini-check`; a `workbench-model-<alias>` ModelConfig per answering model on `MODEL_LIST` | The gateway is running; picks the first of `GEMINI_CANDIDATES` that answers (3 tries); a real chat check if not exposed | Yes | A few minutes, plus a few small real model calls. |
| 10 | `expose` (hold) | Static IP `workbench-web`, host `<ip-with-dashes>.sslip.io`; Cloud Armor `workbench-allowlist` and `workbench-ingest`; Identity Platform authorized domains; browser API key `workbench-web-browser`; writes `expose.env`; runs `workbench`; IAP access for listed people | Needs `WORKBENCH_ADMINS` and `WORKBENCH_ALLOWED_RANGES`; waits 10 min for the load balancer address | Yes | Certificate takes 15 to 60 minutes to go active. Prints console steps that must be done by hand (OAuth consent, client, provider). |
| 11 | `tools` (hold) | Namespace `workbench-tools` and its tool servers; build and preview service accounts and grants; bucket `<project>-workbench-build-sources`; Firestore; IAP service agent; `jira-mcp` if configured | Needs `gitlab.env` and `GITLAB_TOKEN`; waits 3 min per rollout | Yes | A few minutes. |
| 12 | `builder` (hold) | Builder, Verifier, Analyst, Designer, Agent builder, Concierge, Connector builder agents; evidence bucket; skills image; bot pack | Needs `model`, a gateway-routed `workbench-gemini`, the gateway, `gitlab-mcp`, `browser-mcp`; atelet can pull from the registry | Yes | A few minutes. |
| - | `gitlab-setup`, `gitlab-republish`, `gitlab-sample` | GitLab group, templates, crews GitOps project via [`deploy/gitlab/setup.py`](../../deploy/gitlab/setup.py); writes `gitlab.env` | Needs `GITLAB_TOKEN` | Yes | Changes GitLab, not GCP. Run before `tools`. |
| - | `connector-ci` | Workload Identity pool `gitlab-connectors` so connector pipelines push to the two connector repos | Dies if the pool holds project roles | Yes | Small. |
| - | `image-spend` (hold) | LiteLLM team `image-spend` with `IMAGE_SPEND_USD`, the Designer's image key | Gateway serves the image model behind the image guard | Yes | Not part of `gateway`; run by hand. `image-spend-proof` makes two paid images (about $0.07). |
| - | `resize` | Spot pools `always-on` and `workload`, removes `default-pool` | | Yes | Drains nodes. See [Cluster](cluster.md#node-pools-and-the-waker). |
| - | `network-policy` (hold) | Turns on Calico NetworkPolicy enforcement | Spare room per node | Yes; does not start the change twice | GKE recreates every node; up to `NETWORK_POLICY_WAIT=75` minutes. Quiet window, `backup` first. Never part of `all`. |
| - | `access`, `unexpose`, `pause`, `resume`, `backup`, `db-rollback`, `down` | See [Operations](operations.md) | | | |
| - | Read-only: `status`, `db-check`, `features-check`, `controller-check`, `gateway-check`, `approval-check`, `web-check`, `tools-check`, `network-policy-check`, `gitlab-find`, `gitlab-check`, `integration-access`, `vertex-models`, `gateway-models`, `image-spend-check` | Print diagnostics | | Yes | `gateway-models` spends about a cent. |

For a brand-new project the order is: `check`, `infra`, `images`, `kagent`, `workbench`, `smoke`, `platform`, `workbench`, `gateway`, `workbench`, `model`, `resize`, `workbench`, `expose`, `gitlab-setup`, `tools`, `builder`, then the optional ones. The "then run `workbench`" steps matter: `workbench` is the phase that writes the server's config from what the others made.

## Cloud Build and the images

`images` submits [`deploy/gcp/cloudbuild.yaml`](../../deploy/gcp/cloudbuild.yaml) asynchronously (machine `E2_HIGHCPU_8`, timeout 3600 s) and `build_wait` polls it. Every image goes to `us-central1-docker.pkg.dev/<project>/workbench/<name>:<TAG>`.

| Image | Built from | Runs as |
|---|---|---|
| `workbench-server` | `server/` | kagent controller in `kagent` (the overlay swaps kagent's controller image for it) |
| `workbench-mockllm` | `server/` | scripted model for `smoke` |
| `workbench-ingest` | `server/` | webhook receivers, Deployment `workbench-ingest` |
| `workbench-web` | `web/` | nginx plus the SPA, Deployment `workbench-web` |
| `gitlab-mcp`, `cloudrun-mcp`, `artifactregistry-mcp`, `build-mcp`, `bigquery-mcp`, `jira-mcp` | `tools/` | tool servers in `workbench-tools` |
| `browser-mcp` | `tools/`, target `browser` | Verifier and Designer browser |
| `setup-browser`, `setup-egress` | `tools/` | guided setup browser and its egress proxy in `workbench-setup` |
| `waker` | `tools/` | sidecar in `workbench-web` |
| `workbench-postgres` | [`deploy/database/Dockerfile`](../../deploy/database/Dockerfile) | kagent's bundled PostgreSQL with pgvector |

That is 15 images. The skills image `workbench-skills:<skills commit>` is a separate build, [`deploy/gcp/skills-cloudbuild.yaml`](../../deploy/gcp/skills-cloudbuild.yaml) from `agents/image/skills.Dockerfile` (600 s), started by `skills_image` in both `images` and `builder`.

CI builds the ten tool images with Docker on every pull request (`tool-images` job in `ci.yaml`) but pushes nothing.

## Deploy one change

1. Merge the change once CI is green (see [Who merges and deploys](#who-merges-and-deploys)).
2. Back up if the change touches the database, migrations, or the Postgres image: dispatch `backup`.
3. Dispatch `images` from the merged commit.
4. Dispatch the phase that owns what changed:

| Changed | Phase |
|---|---|
| `server/`, `web/`, `deploy/helm/`, `deploy/routing/`, migrations, `deploy/database/` | `workbench` |
| `tools/` tool servers, `deploy/tools/` | `tools` (and `workbench` if the server's config changed) |
| `agents/model-gateway/`, `deploy/gateway/` | `gateway`, then `workbench` |
| `deploy/model/` | `model` |
| `deploy/agents/`, `agents/skills/`, `agents/bots/` | `builder` (or `bots`) |
| `tools/internal/waker` | `workbench` (the waker is part of the web Deployment) |
| `deploy/gcp/up.sh` only | the phase whose function changed |

5. Check: `features-check` (fails if a ModelConfig in use is unmetered), `status`, and sign in to the web app. `smoke` only runs on an unexposed cluster.

## Roll back

There is no single rollback command. Pick the layer that changed.

**Application images.** Dispatch `workbench` (and `tools` if tool servers changed) from the last good ref, or from the current ref with `tag` set to the last good short SHA. The images for that tag must still be in Artifact Registry. Helm upgrades the release and `kagent install` puts the old `workbench-server` back.

**Database schema.** Migrations in [`server/migrations`](../../server/migrations) are goose files with Up and Down sections, run forward by the server at start (kagent's `ExtraMigrations`). Nothing in `up.sh` runs a Down migration. Whether an older server starts against a database that a newer one already migrated is not confirmed in the repo; check before rolling back across a migration. Restoring a backup over kagent's data is a manual and destructive step; see [Operations](operations.md#restore-from-a-backup).

**Database image.** `db-rollback` moves kagent's bundled PostgreSQL back to kagent's own `postgres:18-alpine` image (`KAGENT_POSTGRES_IMAGE`): it sets the Recreate strategy, changes the image, waits up to 15 minutes for ready, prints the version and databases, and restarts the controller. It does not touch schemas or data. A later `workbench` run moves it back to `workbench-postgres` unless you set `BUNDLED_POSTGRES_IMAGE`.

**Gateway.** Set `LITELLM_IMAGE` to the earlier digest and run `gateway`. Keys and spend live in the gateway's own database and are kept.

**GitHub-side config.** Change the variable or secret back and re-run the phase that reads it.

## Who merges and deploys

The working rule in [`docs/plan/parallel-lanes.md`](../plan/parallel-lanes.md) (lines 9 and 32) is that one deploy session is the only one that merges and deploys, on green CI, and builders never merge or deploy. Keep that: one named deployer at a time. The deploy concurrency group stops two runs for the same project overlapping, but it does not stop a merge landing while a deploy runs. Do not merge while a deploy is running, so the commit being deployed is the one you think it is. That rule is not written in the repo (not confirmed in the repo); it is the team's practice.

## Run up.sh from a workstation

Needed for settings the workflow does not pass. Use the same deployer account or one with the same roles.

```bash
export PROJECT_ID=gen-lang-client-0163423705 REGION=us-central1
gcloud auth login            # or activate the deployer key
mkdir -p deploy/gcp/.state/secrets
gcloud storage rsync -r gs://$PROJECT_ID-workbench-state/secrets deploy/gcp/.state/secrets
export TAG=<short sha of images to use>   # else your checkout's HEAD
# export any secrets the phase needs (GITLAB_TOKEN, WORKBENCH_ADMINS, ...)
ROTATE_GATEWAY_KEYS=1 deploy/gcp/up.sh gateway
gcloud storage rsync -r deploy/gcp/.state/secrets gs://$PROJECT_ID-workbench-state/secrets
rm -rf deploy/gcp/.state/secrets
```

Always restore first and save after. Skipping the restore trips the `secret_missing` guard at best. Skipping the save leaves the bucket behind the cluster, and the next workflow run trips it. Do not run from a workstation while a workflow run is going: they share the state bucket and the cluster, and the concurrency group does not cover your workstation.
