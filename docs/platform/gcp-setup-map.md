# Google Cloud setup map

This is for the platform and infra engineers who run Workbench on Google
Cloud. It lists every Google Cloud resource, API, identity and role binding
the system needs, which script phase or workflow step makes it (or that a
person makes it by hand), and a read-only command that shows it. The source
of truth is [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh), run phase by phase
by the [`deploy` workflow](../../.github/workflows/deploy.yaml); every row
below names the phase and function. Access control, sign-in and secrets are
covered in more depth in [access-and-security.md](access-and-security.md).

## Contents

- [Before you start: names used in this map](#before-you-start-names-used-in-this-map)
- [1. Project and billing](#1-project-and-billing)
- [2. APIs](#2-apis)
- [3. The deploy identity](#3-the-deploy-identity)
- [4. Service accounts, roles and Workload Identity](#4-service-accounts-roles-and-workload-identity)
- [5. Custom IAM role](#5-custom-iam-role)
- [6. Workload Identity Federation for GitLab CI](#6-workload-identity-federation-for-gitlab-ci)
- [7. Artifact Registry](#7-artifact-registry)
- [8. Cloud Build](#8-cloud-build)
- [9. GKE](#9-gke)
- [10. Networking and edge](#10-networking-and-edge)
- [11. IAP, OAuth clients and Identity Platform](#11-iap-oauth-clients-and-identity-platform)
- [12. Cloud Run](#12-cloud-run)
- [13. Pub/Sub](#13-pubsub)
- [14. Firestore](#14-firestore)
- [15. BigQuery](#15-bigquery)
- [16. Cloud Storage](#16-cloud-storage)
- [17. API keys](#17-api-keys)
- [18. Vertex AI and Model Garden](#18-vertex-ai-and-model-garden)
- [19. Logging and monitoring](#19-logging-and-monitoring)
- [20. Set by hand, not by the scripts](#20-set-by-hand-not-by-the-scripts)
- [21. Order of operations for a new project](#21-order-of-operations-for-a-new-project)
- [22. Verify everything](#22-verify-everything)

## Before you start: names used in this map

The defaults live at the top of [`up.sh`](../../deploy/gcp/up.sh) and in the
workflow's inputs ([`deploy.yaml`](../../.github/workflows/deploy.yaml)).

| Name | Default | Where it is set |
| --- | --- | --- |
| `PROJECT_ID` | `gen-lang-client-0163423705` | workflow input `project_id`; required by up.sh |
| `REGION` | `us-central1` | workflow input `region`; up.sh default |
| `ZONE` | `${REGION}-a`, so `us-central1-a` | up.sh default |
| `CLUSTER` | `workbench-dev` | up.sh default |
| `NAMESPACE` | `kagent` (kagent and the Workbench server) | up.sh default |
| `TAG` | the commit's short SHA | workflow input `tag`, else `git rev-parse --short HEAD` |
| `CREW_PROJECT` | `PROJECT_ID` | GitHub variable `CREW_PROJECT` (`load_platform`) |
| `REGISTRY` | `${REGION}-docker.pkg.dev/${PROJECT_ID}/workbench` | up.sh |
| Project number | read at run time (`gc projects describe ... projectNumber`) | used in Workload Identity principals and service agents |

The commands in this map assume these shell variables:

```sh
export P=gen-lang-client-0163423705 REGION=us-central1 ZONE=us-central1-a CLUSTER=workbench-dev
export N=$(gcloud projects describe "$P" --format='value(projectNumber)')
export KUBECONFIG=deploy/gcp/.state/kubeconfig   # written by any up.sh phase; or see 9.5
```

"Set by" names the up.sh phase (the argument to `up.sh`, which is also the
workflow's `phase` input) and the function that does the work. In `up.sh`
the helper `gc` is `gcloud --project "$PROJECT_ID" --quiet`, so every `gc`
call acts on `PROJECT_ID` unless it names another project.

Several commands below print allowlist ranges, email addresses or hostnames.
Run them in your own terminal. Do not paste their output into this public
repository, an issue or an Actions log.

## 1. Project and billing

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| Project `PROJECT_ID` | Holds everything below (one project; crews' service accounts may live in `CREW_PROJECT`) | By hand (not in the repo) | `gcloud projects describe "$P"` |
| Billing account linked | GKE, Cloud Build and Artifact Registry need it; `check` stops if billing is off | By hand. `check` (`phase_check`) only reads it | `gcloud billing projects describe "$P" --format='value(billingEnabled)'` |
| Service Usage API on | Without it up.sh cannot enable anything; on some new projects it starts off | `check` tries `gc services enable serviceusage...`; if that fails, turn it on once in the console (`phase_check` error text) | `gcloud services list --enabled --project "$P" --filter=config.name=serviceusage.googleapis.com` |
| Regional CPU quota | The node pools must fit. `resize` creates the new workload pool with one node while the old pool still exists for this reason | Google default (set by hand if raised; check live) | `gcloud compute regions describe "$REGION" --project "$P" --format=json \| python3 -c 'import json,sys;print([q for q in json.load(sys.stdin)["quotas"] if q["metric"]=="CPUS"])'` (the same read `network-policy-check` does in `np_report`) |

## 2. APIs

Every `gc services enable` in [`up.sh`](../../deploy/gcp/up.sh), by the
phase that runs it. A phase re-enables what it needs, so the same API
appears more than once.

| API | What it's for | Enabled by (phase, function) |
| --- | --- | --- |
| `serviceusage.googleapis.com` | Enabling other APIs; IAP's service identity | `check` (`phase_check`) |
| `cloudresourcemanager.googleapis.com` | Project IAM policy reads and writes | `check` (`phase_check`) |
| `cloudbilling.googleapis.com` | The billing check | `check` (`phase_check`) |
| `container.googleapis.com` | GKE | `infra` (`phase_infra`) |
| `artifactregistry.googleapis.com` | Image repositories | `infra`; again in `platform`, `tools`, `connector-ci`, and `workbench` (`connector_registry`) |
| `cloudbuild.googleapis.com` | Platform image builds; build-mcp's app builds | `infra`; again in `tools` |
| `iam.googleapis.com` | Service accounts, roles, Workload Identity pools | `infra`; again in `platform`, `connector-ci` |
| `run.googleapis.com` | Cloud Run test versions | `infra`; again in `tools` |
| `bigquery.googleapis.com` | Audit export; the Analyst | `infra`; again in `platform` |
| `logging.googleapis.com` | Cloud Logging reads by build-mcp, cloudrun-mcp and `tools-check` | `infra`; again in `tools` |
| `pubsub.googleapis.com` | Work-ingestion queue | `platform` (`phase_platform`) |
| `aiplatform.googleapis.com` | Vertex AI, called only by the model gateway | `gateway` (`phase_gateway`) |
| `compute.googleapis.com` | Static IP, Cloud Armor, load balancer | `expose` (`phase_expose`) |
| `identitytoolkit.googleapis.com` | Identity Platform configuration and the browser sign-in path | `expose` (`phase_expose`) |
| `apikeys.googleapis.com` | The browser API key; revoking old keys | `expose`; `model` with `REVOKE_DIRECT_KEYS=1` |
| `iamcredentials.googleapis.com` | The server signs the preview JWT as itself (`signJwt`); GitLab CI token exchange | `workbench` (`phase_workbench`, only when the live preview is on); `connector-ci` |
| `sts.googleapis.com` | Token exchange for GitLab CI's federated tokens | `connector-ci` (`phase_connector_ci`) |
| `firestore.googleapis.com` | Data for test versions | `tools` (`phase_tools`) |
| `iap.googleapis.com` | IAP in front of test versions | `tools` (`phase_tools`) |
| `securetoken.googleapis.com` | Identity Platform token refresh; named as an API target on the browser key | Not enabled by up.sh (not confirmed in the repo; Identity Platform turns it on; check live) |
| `storage.googleapis.com` | Buckets (state, backups, build sources, evidence) | Not enabled by up.sh; on by default in new projects (check live) |
| `developerconnect.googleapis.com` | Only read by `gitlab-find` if someone enabled it | Never enabled by up.sh (`phase_gitlab_find` says so if it is off) |

Check:

```sh
gcloud services list --enabled --project "$P" --format='value(config.name)' | sort
```

## 3. The deploy identity

The `deploy` workflow signs in with a **service account JSON key** kept as a
GitHub Actions secret, then runs `up.sh` with gcloud as that account. Every
resource in this map is created as that identity.

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| Deploy service account (name not in the repo) | Runs every up.sh phase | By hand (not in the repo; check live) | `check` prints "roles held by <account>" (`phase_check`) |
| Key in secret `GCP_SA_KEY_B64` (default), or the secret named by the workflow input `secret_name`; fallback `GCP_SA_KEY_JSON` | The key, as JSON or base64 of JSON. Written to `$RUNNER_TEMP/gcp-sa-key.json` (mode 600), checked to be a service account key, used for `gcloud auth activate-service-account`, deleted at the end | By hand in GitHub: repository or `deploy` environment secrets ([`deploy.yaml`](../../.github/workflows/deploy.yaml), steps "Service account key", "Sign gcloud in", "Remove the key file") | The workflow's "Service account key" step prints the service account's email |
| GitHub environment `deploy` | Holds the secrets and variables the job reads (`environment: deploy`) | By hand in GitHub | Repository Settings > Environments |
| Concurrency group `deploy-<project_id>` | One deploy per project at a time, never cancelled | [`deploy.yaml`](../../.github/workflows/deploy.yaml) | - |

### Roles the deploy identity needs

The repo does not list them. [`deploy/gcp/README.md`](../../deploy/gcp/README.md)
says "Owner on a test project is simplest", and `phase_check`'s error text
names "Owner or Service Usage Admin". The comment in `phase_images` notes
that streaming build logs needs Viewer on the default logs bucket, "which an
Editor account lacks", so up.sh waits on the build instead of streaming.

If you replace Owner with narrower roles, this is what up.sh does, mapped to
the predefined role that covers it. The mapping is derived from the
commands; it is not tested in the repo.

| up.sh does | Predefined role that covers it |
| --- | --- |
| `services enable`; IAP `generateServiceIdentity` | `roles/serviceusage.serviceUsageAdmin` |
| `projects add/remove-iam-policy-binding` (many phases) | `roles/resourcemanager.projectIamAdmin` |
| GKE cluster and node pool create, update, resize, delete; all `kubectl` calls (its kubeconfig uses the gcloud access token) | `roles/container.admin`, plus `roles/iam.serviceAccountUser` on the node pools' service account |
| Artifact Registry repositories, IAM, cleanup policies; `images describe` | `roles/artifactregistry.admin` |
| `builds submit` and `builds describe` | `roles/cloudbuild.builds.editor`, plus write access to the source bucket `gcloud builds submit` uses |
| Create service accounts; set their IAM policy | `roles/iam.serviceAccountAdmin` |
| Create the custom role `workbenchNodePoolResizer` | `roles/iam.roleAdmin` |
| Workload Identity pool and provider for GitLab | `roles/iam.workloadIdentityPoolAdmin` |
| Pub/Sub topics, subscriptions, their IAM | `roles/pubsub.admin` |
| BigQuery dataset, table, schema migration, dataset access lists | `roles/bigquery.admin` (or `dataOwner` on the datasets plus `bigquery.user`) |
| Buckets (state, backups, build sources, evidence), their IAM and lifecycle | `roles/storage.admin` |
| Static IP, Cloud Armor policies and rules | `roles/compute.loadBalancerAdmin` and `roles/compute.securityAdmin` |
| Identity Platform admin API (`initializeAuth`, authorized domains) | `roles/identitytoolkit.admin` |
| API keys create, update, delete, get key string | `roles/serviceusage.apiKeysAdmin` |
| Firestore `(default)` database | `roles/datastore.owner` |
| `iap settings set`; `iap web add-iam-policy-binding` | `roles/iap.admin` |
| `run services list/describe` (workbench, tools-check) | `roles/run.viewer` |
| `logging read` (tools-check) | `roles/logging.viewer` |
| Billing check | `roles/billing.viewer` on the billing account (optional: `check` carries on without it) |

### Recommendation: Workload Identity Federation instead of a key

**Recommendation, not built.** A JSON key is a long-lived credential that
works from anywhere. GitHub Actions can instead get a short-lived Google
token through Workload Identity Federation, so no key exists:

1. Create a Workload Identity pool and an OIDC provider for
   `https://token.actions.githubusercontent.com`, with an attribute
   condition that accepts only this repository and the `deploy` environment.
2. Grant `roles/iam.workloadIdentityUser` on the deploy service account to
   that pool's principal set for the repository.
3. In [`deploy.yaml`](../../.github/workflows/deploy.yaml), replace the
   "Service account key" and "Sign gcloud in" steps with the
   `google-github-actions/auth` action configured with the provider and the
   service account, and add `id-token: write` to the job's `permissions`.
   Check the action's current documentation for its inputs.
4. Delete the key and the `GCP_SA_KEY_B64` secret.

up.sh itself needs no change: it uses whatever account gcloud is signed in
as. The repo already does the same thing for GitLab CI (section 6).

## 4. Service accounts, roles and Workload Identity

Workload Identity is on for the cluster (`--workload-pool
${PROJECT_ID}.svc.id.goog`, section 9). Pods get Google credentials in two
ways:

- **A Google service account (GSA)** that a Kubernetes service account (KSA)
  may act as (`roles/iam.workloadIdentityUser` on the GSA, and the KSA
  annotated `iam.gke.io/gcp-service-account`). Used where something needs a
  Google-signed ID token or JWT (IAP), or a stable email.
- **The KSA's own principal**, granted roles directly, with no GSA:
  `principal://iam.googleapis.com/projects/<N>/locations/global/workloadIdentityPools/<PROJECT_ID>.svc.id.goog/subject/ns/<namespace>/sa/<ksa>`
  (`wi_principal` in up.sh). Most tool servers work this way.

### 4.1 Google service accounts

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| `workbench-server@PROJECT_ID.iam.gserviceaccount.com` | The Workbench server (kagent's controller): Pub/Sub, audit export, Library pushes, crew service accounts, preview proxy, evidence reads | `platform` (`phase_platform`) | `gcloud iam service-accounts describe workbench-server@$P.iam.gserviceaccount.com` |
| `wb-verifier@PROJECT_ID.iam.gserviceaccount.com` | browser-mcp opens test versions through IAP as this account (it needs an ID token, which the metadata server mints only for a GSA) | `tools` (`phase_tools`) | `gcloud iam service-accounts describe wb-verifier@$P.iam.gserviceaccount.com` |
| `wb-analyst@PROJECT_ID.iam.gserviceaccount.com` | bigquery-mcp, read-only, for the Analyst agent | `builder` (`apply_analyst`) | `gcloud iam service-accounts describe wb-analyst@$P.iam.gserviceaccount.com` |
| `workbench-builds@PROJECT_ID.iam.gserviceaccount.com` | The identity app builds run as (build-mcp passes it as the build's `serviceAccount`) | `tools` (`phase_tools`) | `gcloud iam service-accounts describe workbench-builds@$P.iam.gserviceaccount.com` |
| `workbench-preview@PROJECT_ID.iam.gserviceaccount.com` | Runtime identity of every test version on Cloud Run (Firestore only) | `tools` (`phase_tools`) | `gcloud iam service-accounts describe workbench-preview@$P.iam.gserviceaccount.com` |
| `crew-<slug>@CREW_PROJECT.iam.gserviceaccount.com` (slug shortened with a hash past 30 characters) | One per crew; its `crew` KSA in `crew-<slug>` acts as it. Holds no roles until someone grants them | The Workbench server at run time, when a crew is provisioned ([`server/internal/crew/provision.go`](../../server/internal/crew/provision.go) `Provision`, `ServiceAccountID`; [`clients.go`](../../server/internal/crew/clients.go) `GCPIAM`) | `gcloud iam service-accounts list --project "$CREW_PROJECT" --filter='email ~ ^crew-'` |
| `workbench-vertex@PROJECT_ID.iam.gserviceaccount.com` (legacy) | Was bound to the agents' old direct Vertex AI key; unused since the gateway (ADR 0019 phase 0). [`docs/architecture.md`](../architecture.md) calls it safe to delete | An earlier up.sh; no current phase creates it (check live) | `gcloud iam service-accounts list --project "$P" --filter='email ~ ^workbench-vertex'` |
| Compute Engine default `N-compute@developer.gserviceaccount.com` | The node pools' service account: `infra` and `resize` create pools without `--service-account` | GCP default | `gcloud container node-pools list --cluster $CLUSTER --zone $ZONE --project $P --format='value(name,config.serviceAccount)'` |
| Cloud Build's default service account | Runs the platform image builds (`cloudbuild.yaml` names no `serviceAccount`) and pushes to `workbench` | GCP default; which account it is depends on the project (not confirmed in the repo; check live) | `gcloud builds list --region $REGION --project $P --limit 1 --format='value(serviceAccount)'` |

### 4.2 Role bindings, by holder

Every grant up.sh makes. "Project" means a project-level binding on
`PROJECT_ID` unless another project is named.

| Holder | Role | On | Set by | How to check |
| --- | --- | --- | --- | --- |
| `workbench-server` GSA | `roles/iam.workloadIdentityUser` for `serviceAccount:PROJECT_ID.svc.id.goog[kagent/<controller KSA>]` (KSA read from the `kagent-controller` Deployment, default `kagent-controller`) | the `workbench-server` GSA | `platform` (`phase_platform`, `controller_ksa`) | `gcloud iam service-accounts get-iam-policy workbench-server@$P.iam.gserviceaccount.com` |
| `workbench-server` | `roles/iam.serviceAccountTokenCreator` (it signs the preview JWT as itself) | the `workbench-server` GSA itself | `workbench` (`phase_workbench`, only when the live preview is on) | same command |
| `workbench-server` | `roles/pubsub.publisher` | topic `workbench-work-items` | `platform` | `gcloud pubsub topics get-iam-policy workbench-work-items --project $P` |
| `workbench-server` | `roles/pubsub.subscriber` | subscription `workbench-work-items-consumer` | `platform` | `gcloud pubsub subscriptions get-iam-policy workbench-work-items-consumer --project $P` |
| `workbench-server` | BigQuery `WRITER` (Data Editor) in the dataset's access list | dataset `workbench_audit` | `platform` | `bq show --format=prettyjson $P:workbench_audit` (see `access`) |
| `workbench-server` | `roles/artifactregistry.writer` | repository `workbench-library` | `platform` | `gcloud artifacts repositories get-iam-policy workbench-library --location $REGION --project $P` |
| `workbench-server` | `roles/iam.serviceAccountAdmin` (to create crew GSAs and set their IAM policy) | project `CREW_PROJECT` | `platform` | `gcloud projects get-iam-policy "$CREW_PROJECT" --flatten='bindings[].members' --filter='bindings.members:workbench-server@' --format='value(bindings.role)'` |
| `workbench-server` | `roles/storage.objectViewer` | bucket `PROJECT_ID-workbench-evidence` | `builder` (`apply_verifier`) | `gcloud storage buckets get-iam-policy gs://$P-workbench-evidence` |
| `workbench-server` | `roles/iap.httpsResourceAccessor` | each Cloud Run service `wb-preview-*` (per service, never project-wide) | `workbench` (`phase_workbench`) for services already there; cloudrun-mcp on every later deploy (`CLOUDRUN_PREVIEW_PROXY_SERVICE_ACCOUNT`) | `gcloud iap web get-iam-policy --resource-type=cloud-run --service=wb-preview-<app> --region=$REGION --project $P` |
| `wb-verifier` GSA | `roles/iam.workloadIdentityUser` for `serviceAccount:PROJECT_ID.svc.id.goog[workbench-tools/browser-mcp]` | the `wb-verifier` GSA | `tools` (`phase_tools`) | `gcloud iam service-accounts get-iam-policy wb-verifier@$P.iam.gserviceaccount.com` |
| `wb-verifier` | `roles/storage.objectCreator` (create only) | bucket `PROJECT_ID-workbench-evidence` | `builder` (`apply_verifier`) | `gcloud storage buckets get-iam-policy gs://$P-workbench-evidence` |
| `wb-verifier` | `roles/iap.httpsResourceAccessor` | each `wb-preview-*` service | cloudrun-mcp on deploy (`CLOUDRUN_VERIFIER_SERVICE_ACCOUNT`); by hand for older services ([`deploy/gcp/README.md`](../../deploy/gcp/README.md), "Letting the Verifier through IAP") | `gcloud iap web get-iam-policy --resource-type=cloud-run --service=wb-preview-<app> --region=$REGION --project $P` |
| `wb-analyst` GSA | `roles/iam.workloadIdentityUser` for `serviceAccount:PROJECT_ID.svc.id.goog[workbench-tools/bigquery-mcp]` | the `wb-analyst` GSA | `builder` (`apply_analyst`) | `gcloud iam service-accounts get-iam-policy wb-analyst@$P.iam.gserviceaccount.com` |
| `wb-analyst` | `roles/bigquery.jobUser` | project | `builder` (`apply_analyst`) | `gcloud projects get-iam-policy $P --flatten='bindings[].members' --filter='bindings.members:wb-analyst@' --format='value(bindings.role)'` |
| `wb-analyst` | BigQuery `READER` (Data Viewer) | each dataset in `ANALYST_DATASETS` (never `workbench_audit`; up.sh refuses it) | `builder` (`apply_analyst`). `ANALYST_DATASETS` is not passed by the workflow, so a workflow run grants none | `bq show --format=prettyjson $P:<dataset>` |
| `workbench-builds` GSA | `roles/logging.logWriter` | project | `tools` (`grant_project`) | `gcloud projects get-iam-policy $P --flatten='bindings[].members' --filter='bindings.members:workbench-builds@' --format='value(bindings.role)'` |
| `workbench-builds` | `roles/artifactregistry.writer` | repository `builds` | `tools` | `gcloud artifacts repositories get-iam-policy builds --location $REGION --project $P` |
| `workbench-builds` | `roles/storage.objectViewer` | bucket `PROJECT_ID-workbench-build-sources` | `tools` | `gcloud storage buckets get-iam-policy gs://$P-workbench-build-sources` |
| `workbench-preview` GSA | `roles/datastore.user` | project | `tools` | `gcloud projects get-iam-policy $P --flatten='bindings[].members' --filter='bindings.members:workbench-preview@' --format='value(bindings.role)'` |
| `crew-<slug>` GSA | `roles/iam.workloadIdentityUser` for `serviceAccount:<CREW_PROJECT>.svc.id.goog[crew-<slug>/crew]` | the crew's GSA | The server ([`clients.go`](../../server/internal/crew/clients.go) `AllowWorkloadIdentity`) | `gcloud iam service-accounts get-iam-policy crew-<slug>@$CREW_PROJECT.iam.gserviceaccount.com` |
| KSA `workbench-tools/build-mcp` (principal) | `roles/cloudbuild.builds.editor`, `roles/logging.viewer` | project | `tools` (`grant_project`) | `gcloud projects get-iam-policy $P --flatten='bindings[].members' --filter='bindings.members:sa/build-mcp' --format='value(bindings.role)'` |
| KSA `workbench-tools/build-mcp` | `roles/storage.objectCreator` | bucket `PROJECT_ID-workbench-build-sources` | `tools` | `gcloud storage buckets get-iam-policy gs://$P-workbench-build-sources` |
| KSA `workbench-tools/build-mcp` | `roles/iam.serviceAccountUser` | the `workbench-builds` GSA | `tools` | `gcloud iam service-accounts get-iam-policy workbench-builds@$P.iam.gserviceaccount.com` |
| KSA `workbench-tools/cloudrun-mcp` (principal) | `roles/run.admin`, `roles/logging.viewer`, `roles/iap.admin` | project | `tools` | `gcloud projects get-iam-policy $P --flatten='bindings[].members' --filter='bindings.members:sa/cloudrun-mcp' --format='value(bindings.role)'` |
| KSA `workbench-tools/cloudrun-mcp` | `roles/iam.serviceAccountUser` | the `workbench-preview` GSA | `tools` | `gcloud iam service-accounts get-iam-policy workbench-preview@$P.iam.gserviceaccount.com` |
| KSA `workbench-tools/cloudrun-mcp` | `roles/artifactregistry.reader` (Cloud Run checks the deployer may read the image) | repository `builds` | `tools` | `gcloud artifacts repositories get-iam-policy builds --location $REGION --project $P` |
| KSA `workbench-tools/artifactregistry-mcp` (principal) | `roles/artifactregistry.reader` | repository `builds` | `tools` | same command |
| KSA `kagent/workbench-ingest` (principal) | `roles/pubsub.publisher` | topic `workbench-work-items` | `platform` | `gcloud pubsub topics get-iam-policy workbench-work-items --project $P` |
| KSA `kagent/workbench-web` (principal; the waker runs in the web pod) | `projects/PROJECT_ID/roles/workbenchNodePoolResizer` (section 5) | project | `resize` (`phase_resize`) | `gcloud projects get-iam-policy $P --flatten='bindings[].members' --filter='bindings.members:sa/workbench-web' --format='value(bindings.role)'` |
| KSA `workbench-system/model-gateway` (principal) | `roles/aiplatform.user` | project | `gateway` (`phase_gateway`) | `gcloud projects get-iam-policy $P --flatten='bindings[].members' --filter='bindings.members:sa/model-gateway' --format='value(bindings.role)'` |
| KSA `ate-system/atelet` (principal; Substrate's node agent) | `roles/artifactregistry.reader` (pulls the skills image) | repository `workbench` | `kagent` and `workbench` (`kagent_install`, `atelet_registry_access`) | `gcloud artifacts repositories get-iam-policy workbench --location $REGION --project $P` |
| Node pools' service accounts | `roles/artifactregistry.reader` | repositories `CONNECTOR_REPOSITORY` and `CONNECTOR_MR_REPOSITORY` | `workbench` (`connector_registry`, when both are set) | `gcloud artifacts repositories get-iam-policy connectors --location $REGION --project $P` |
| Everyone in `WORKBENCH_ADMINS` and `WORKBENCH_USERS` (`user:` or `domain:`) | `roles/iap.httpsResourceAccessor`, unconditional | project (so every test version) | `access` and `expose` (`app_access`); removes only members it added itself (list kept in state file `app-access.members`) | `gcloud projects get-iam-policy $P --flatten='bindings[].members' --filter='bindings.role=roles/iap.httpsResourceAccessor' --format='value(bindings.members)'` |
| Pub/Sub service agent `service-N@gcp-sa-pubsub.iam.gserviceaccount.com` | `roles/pubsub.publisher` | topic `workbench-work-items-dead` | `platform` | `gcloud pubsub topics get-iam-policy workbench-work-items-dead --project $P` |
| Pub/Sub service agent | `roles/pubsub.subscriber` | subscription `workbench-work-items-consumer` | `platform` | `gcloud pubsub subscriptions get-iam-policy workbench-work-items-consumer --project $P` |
| IAP service agent `service-N@gcp-sa-iap.iam.gserviceaccount.com` | `roles/run.invoker` | project | `tools` (after creating the agent with `generateServiceIdentity`) | `gcloud projects get-iam-policy $P --flatten='bindings[].members' --filter='bindings.members:gcp-sa-iap' --format='value(bindings.role)'` |
| GitLab CI principal set, `attribute.reviewed/true` | `roles/artifactregistry.writer` | repository `CONNECTOR_REPOSITORY` | `connector-ci` (section 6) | `gcloud artifacts repositories get-iam-policy connectors --location $REGION --project $P` |
| GitLab CI principal set, `attribute.reviewed/false` | `roles/artifactregistry.writer` | repository `CONNECTOR_MR_REPOSITORY` | `connector-ci` | `gcloud artifacts repositories get-iam-policy connectors-mr --location $REGION --project $P` |

Per-person IAP access to one test version (`roles/iap.httpsResourceAccessor`
on that service) is granted at run time by cloudrun-mcp to the requester,
and to others only through the approval-gated `cloudrun_share_preview`
([ADR 0005](../adr/0005-public-exposure.md), amendment of 16 Nov 2026).

**Crews in a separate project.** When `CREW_PROJECT` differs from
`PROJECT_ID`, the server writes the crew's Workload Identity member as
`serviceAccount:<CREW_PROJECT>.svc.id.goog[...]`
([`clients.go`](../../server/internal/crew/clients.go) `AllowWorkloadIdentity`),
but the cluster's pool is `PROJECT_ID.svc.id.goog`. Read that way, a crew in
a separate project would not get working Workload Identity. The live system
uses one project, so this is not exercised (not confirmed in the repo; test
before you split projects).

### 4.3 Kubernetes service accounts and what they map to

| Namespace/KSA | Google identity | Annotation | Made by |
| --- | --- | --- | --- |
| `kagent/<controller KSA>` (default `kagent-controller`) | GSA `workbench-server` | `iam.gke.io/gcp-service-account` set in `kagent-workbench.yaml` by `phase_workbench` when `platform` has run | kagent's chart |
| `kagent/workbench-ingest` | own principal | none (chart value `ingest.serviceAccountAnnotations` empty) | Workbench chart ([`ingest.yaml`](../../deploy/helm/workbench/templates/ingest.yaml)) |
| `kagent/workbench-web` | own principal (waker) | none | Workbench chart ([`web.yaml`](../../deploy/helm/workbench/templates/web.yaml)) |
| `workbench-tools/build-mcp`, `cloudrun-mcp`, `artifactregistry-mcp` | own principals | none | [`deploy/tools/tools.yaml.tmpl`](../../deploy/tools/tools.yaml.tmpl) (`tools`) |
| `workbench-tools/browser-mcp` | GSA `wb-verifier` | yes | [`tools.yaml.tmpl`](../../deploy/tools/tools.yaml.tmpl) |
| `workbench-tools/bigquery-mcp` | GSA `wb-analyst` | yes | [`bigquery.yaml.tmpl`](../../deploy/tools/bigquery.yaml.tmpl) (`builder`) |
| `workbench-tools/gitlab-mcp`, `jira-mcp` | none in Google Cloud | none | `tools` |
| `workbench-system/model-gateway` | own principal | removed by [`deploy/gateway/kustomization.yaml`](../../deploy/gateway/kustomization.yaml) (the base names an example GSA) | `gateway` |
| `ate-system/atelet` | own principal | none | Substrate's chart; [`atelet-values.yaml`](../../deploy/gcp/atelet-values.yaml) points it at GKE's credential provider |
| `crew-<slug>/crew` | GSA `crew-<slug>` | yes | the server |

Check: `kubectl get sa -A -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name,GSA:.metadata.annotations.iam\\.gke\\.io/gcp-service-account | grep -v '<none>'`

Note: [`tools/README.md`](../../tools/README.md) ("Credentials and Google
IAM") suggests one GSA per tool server (`wb-cloudrun-mcp`,
`wb-artifactregistry-mcp`, `wb-bigquery-mcp`) for a production layout. The
test deployment does not do that: build-mcp, cloudrun-mcp and
artifactregistry-mcp use their KSA principals, and bigquery-mcp uses
`wb-analyst`.

## 5. Custom IAM role

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| `projects/PROJECT_ID/roles/workbenchNodePoolResizer`, title "Workbench node pool resizer", permissions `container.clusters.get`, `container.clusters.update`, `container.operations.get` | Lets the waker pause and start the `workload` node pool | `resize` (`phase_resize`). Created once; not updated if it exists | `gcloud iam roles describe workbenchNodePoolResizer --project $P` |

Bound to `kagent/workbench-web`'s principal (section 4.2). It is the only
custom role.

## 6. Workload Identity Federation for GitLab CI

Connector projects' GitLab pipelines push images with short-lived tokens,
no keys and no service account ([`up.sh`](../../deploy/gcp/up.sh)
`phase_connector_ci`; [`scaffolds/python-mcp-server/IAM.md`](../../scaffolds/python-mcp-server/IAM.md)).

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| Pool `gitlab-connectors` (global; `CONNECTOR_CI_POOL`) | Trusts GitLab's tokens | `connector-ci` | `gcloud iam workload-identity-pools describe gitlab-connectors --location global --project $P` |
| Provider `gitlab` (`CONNECTOR_CI_PROVIDER`): issuer `https://auth.gcp.gitlab.com/oidc/<top-level group>`; condition `assertion.namespace_path == "<GITLAB_GROUP>/apps"`; maps `google.subject`, `attribute.project_path`, `attribute.namespace_path`, and `attribute.reviewed` = "true" only for a protected ref that is not a merge-request pipeline | Only projects directly in the apps group; reviewed vs merge request decided from the token, not the CI file | `connector-ci` (create or update) | `gcloud iam workload-identity-pools providers describe gitlab --location global --workload-identity-pool gitlab-connectors --project $P` |
| No project-level roles for the pool | A project role would reach both repositories whatever the CI file says; the phase stops if any exist | `connector-ci` (check) | `gcloud projects get-iam-policy $P --format=json \| grep -c workloadIdentityPools/gitlab-connectors` should print 0 |
| Repository grants (section 4.2) | reviewed builds to `CONNECTOR_REPOSITORY`, merge requests to `CONNECTOR_MR_REPOSITORY` | `connector-ci` | see section 7 |
| GitLab side: Google Cloud IAM integration and `CONNECTOR_*` CI variables on `<GITLAB_GROUP>/apps`; merge requests updating connector projects' CI | Not Google Cloud; done by [`deploy/gitlab/connector_ci.py`](../../deploy/gitlab/connector_ci.py) with a GitLab token holding Owner or Maintainer on the group | `connector-ci` | GitLab group settings |

The header comment of `up.sh` describes `connector-ci` as making "build
accounts and buckets"; the function itself makes neither (it says "with no
keys and no service account"). The function is right.

## 7. Artifact Registry

All Docker repositories in `REGION`.

| Item | What it's for | Set by | Reader and writer bindings | How to check |
| --- | --- | --- | --- | --- |
| `workbench` | Platform images (section 8) and `workbench-skills:<commit>` | `infra` (`phase_infra`) | Writer: Cloud Build's default account (implicit; not granted by up.sh; check live). Reader: `ate-system/atelet` principal. Nodes pull through the node service account's own project access (not granted by up.sh; check live) | `gcloud artifacts repositories describe workbench --location $REGION --project $P`; `gcloud artifacts repositories get-iam-policy workbench --location $REGION --project $P` |
| `builds` | Images of apps the builder builds; deployed to Cloud Run by digest | `tools` (`phase_tools`) | Writer `workbench-builds`; readers `cloudrun-mcp` and `artifactregistry-mcp` principals | `gcloud artifacts repositories get-iam-policy builds --location $REGION --project $P` |
| `workbench-library` | The Library: digest-pinned agents, skills, MCP servers, workflows, app views (ADR 0012) | `platform` (`phase_platform`) | Writer `workbench-server` | `gcloud artifacts repositories get-iam-policy workbench-library --location $REGION --project $P` |
| `CONNECTOR_REPOSITORY` (workflow default `connectors`) | Connector images from reviewed default-branch builds | `workbench` (`connector_registry`) when both connector variables are set and `platform` has run | Readers: every node pool's service account. Writer: GitLab CI principal set `attribute.reviewed/true` (`connector-ci`) | `gcloud artifacts repositories get-iam-policy connectors --location $REGION --project $P` |
| `CONNECTOR_MR_REPOSITORY` (workflow default `connectors-mr`) | Unreviewed merge-request builds. Cleanup policy `delete-unreviewed`: delete any tag state older than `CONNECTOR_MR_KEEP_DAYS` (7) days | `workbench` (`connector_registry`) | Readers: node pools' service accounts. Writer: GitLab CI principal set `attribute.reviewed/false` | `gcloud artifacts repositories describe connectors-mr --location $REGION --project $P --format='yaml(cleanupPolicies)'` |

The two connector repositories must have different names; `connector_registry`
and `phase_connector_ci` both stop otherwise. No cleanup policy is set on
`workbench`, `builds` or `workbench-library`, so images accumulate
([`docs/architecture.md`](../architecture.md) notes this for `builds`).

## 8. Cloud Build

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| [`deploy/gcp/cloudbuild.yaml`](../../deploy/gcp/cloudbuild.yaml), machine `E2_HIGHCPU_8`, timeout 3600 s, substitutions `_REGISTRY`, `_TAG` | Builds every platform image in parallel and pushes to `workbench` | `images` (`phase_images`: `gc builds submit --region $REGION --async`, then `build_wait`) | `gcloud builds list --region $REGION --project $P --limit 5` |
| Images built (15): `workbench-server`, `workbench-mockllm`, `workbench-ingest`, `workbench-web`, `gitlab-mcp`, `cloudrun-mcp`, `artifactregistry-mcp`, `build-mcp`, `bigquery-mcp`, `jira-mcp`, `browser-mcp`, `setup-browser`, `setup-egress`, `waker`, `workbench-postgres` | All tagged `TAG` | `images` | `gcloud artifacts docker images list $REGION-docker.pkg.dev/$P/workbench --include-tags --filter="tags:$TAG"` |
| [`deploy/gcp/skills-cloudbuild.yaml`](../../deploy/gcp/skills-cloudbuild.yaml), timeout 600 s, substitution `_IMAGE` | The platform agents' skills image `workbench-skills:<last commit that changed agents/skills>`, built once per skills commit and pinned by digest | `images` and `builder` (`skills_image`, `skills_pin`; needs full git history) | `gcloud artifacts docker images list $REGION-docker.pkg.dev/$P/workbench/workbench-skills --include-tags` |
| App builds and checks by build-mcp | Run as `workbench-builds`, `logging: CLOUD_LOGGING_ONLY`, tagged `workbench`, sources staged in `PROJECT_ID-workbench-build-sources` | At run time ([`tools/internal/build/build.go`](../../tools/internal/build/build.go)) | `gcloud builds list --region $REGION --project $P --filter='tags=workbench'` |
| `require_images` | `workbench` stops before changing anything if the server, web, mockllm or postgres image for `TAG` is missing | `workbench` | - |
| Triggers, repository connections, Developer Connect | None. No Cloud Build trigger or connection is created by the repo. `gitlab-find` only lists GitLab connections someone made by hand in Developer Connect or Cloud Build (2nd gen) | - | `deploy/gcp/up.sh gitlab-find` (read-only) |

Cloud Build's default source bucket for `gcloud builds submit` is created by
gcloud on first use (not in the repo).

## 9. GKE

### 9.1 The cluster

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| Cluster `workbench-dev`, zonal `us-central1-a`, **Standard** (Substrate's node agent needs privileged pods; Autopilot cannot run it) | Runs everything | `infra` (`phase_infra`), only if it does not exist | `gcloud container clusters describe $CLUSTER --zone $ZONE --project $P --format='yaml(currentMasterVersion,releaseChannel,workloadIdentityConfig,networkConfig.datapathProvider,addonsConfig.networkPolicyConfig,networkPolicy,endpoint)'` |
| `--release-channel rapid` | Kubernetes new enough for Substrate's certificate APIs | `infra` | same |
| `--workload-pool PROJECT_ID.svc.id.goog` | Workload Identity (section 4) | `infra` | `workloadIdentityConfig.workloadPool` in the same output |
| `--enable-kubernetes-unstable-apis certificates.k8s.io/v1beta1/clustertrustbundles,certificates.k8s.io/v1beta1/podcertificaterequests` | Substrate projects pod identities with these beta APIs, which GKE serves only if asked at creation | `infra`; `infra` then checks both are served and stops if not | `kubectl api-resources --api-group certificates.k8s.io -o name` |
| Initial pool `default-pool`: `--machine-type e2-standard-8 --num-nodes 3` | The first nodes; replaced by `resize` | `infra` | `gcloud container node-pools list --cluster $CLUSTER --zone $ZONE --project $P` |
| Not set at creation: private nodes or endpoint, master authorized networks, a node service account, Dataplane V2, network policy | The control plane endpoint is public and nodes use the Compute Engine default account (derived from the create flags; check live) | - | `gcloud container clusters describe $CLUSTER --zone $ZONE --project $P --format='yaml(privateClusterConfig,masterAuthorizedNetworksConfig)'` |
| Deleting the cluster | `down` (`phase_down`) deletes only the cluster; registry, images, buckets and everything else stay | `down` | - |

If `infra` stops at the certificate APIs, see [`deploy/gcp/README.md`](../../deploy/gcp/README.md),
"If `infra` stops at the certificate APIs".

### 9.2 Node pools after `resize`

`resize` (`phase_resize`) moves the cluster to two Spot pools, deletes the
legacy `system` pool if present, then cordons, drains and deletes
`default-pool`. Run `workbench` or `expose` afterwards so the web app gets
the waker.

| Pool | Shape | Purpose | Set by | How to check |
| --- | --- | --- | --- | --- |
| `always-on` | 1 × `e2-standard-2`, `--spot`, 30 GB `pd-balanced`, `--workload-metadata GKE_METADATA`, taint `components.gke.io/gke-managed-components=true:NoSchedule`, label `workbench.dev/always-on=true` | GKE's own pods, the web app with the waker, the ingest receivers. Pods find it by label, so the pool can be replaced | `resize` | `gcloud container node-pools describe always-on --cluster $CLUSTER --zone $ZONE --project $P` |
| `workload` | `WORKLOAD_NODES` (default 2) × `e2-standard-4`, `--spot`, 50 GB `pd-balanced`, `GKE_METADATA` (created with 1 node while `default-pool` still exists, then grown) | Everything else; paused to 0 after `IDLE_PAUSE` (default `1h`) | `resize`; `pause` and `resume` scale it by hand (`resize_workload`) | `gcloud container node-pools describe workload --cluster $CLUSTER --zone $ZONE --project $P`; `kubectl get nodes -L cloud.google.com/gke-nodepool` |

### 9.3 The waker

The waker runs as a container in the web pod (`waker_values`, rendered only
when both pools exist). Its settings: `project` `PROJECT_ID`, `location`
`ZONE`, `cluster`, `pool: workload`, `nodes: WORKLOAD_NODES`, `idle:
IDLE_PAUSE`. It resizes the pool through the GKE API as the `workbench-web`
KSA with `workbenchNodePoolResizer` (section 5), and drains pods with the
`workbench-waker` ClusterRole. Deploy runs take a hold on it so it does not
pause under them (`deploy_hold`, `DEPLOY_HOLD_TTL=90m`, `DEPLOY_HOLD_WAIT=20`
minutes; [`deploy/gcp/README.md`](../../deploy/gcp/README.md), "The waker
and deploy runs"). `IDLE_PAUSE` and `WORKLOAD_NODES` are not passed by the
workflow, so a workflow run uses the defaults.

Check: `kubectl -n kagent get deploy workbench-web -o jsonpath='{.spec.template.spec.containers[*].name}'` (lists `waker` when it is on); `deploy/gcp/up.sh status`.

### 9.4 NetworkPolicy enforcement (Calico)

The cluster is created **without** network policy enforcement, so every
NetworkPolicy in it is stored but does nothing until this is done.

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| NetworkPolicy add-on (`--update-addons=NetworkPolicy=ENABLED`), then `--enable-network-policy` | Calico on every node, so the chart's, the gateway's, connectors', the setup browser's and Substrate's policies bite. GKE recreates every node of every pool | `network-policy` (`phase_network_policy`), by hand in a quiet window after `backup`; never part of `all`. Stops if a node has less than 300m CPU or 128 Mi spare unless `NETWORK_POLICY_TIGHT_OK=1`; waits up to `NETWORK_POLICY_WAIT` (75) minutes | `deploy/gcp/up.sh network-policy-check` (read-only); `kubectl get nodes -L projectcalico.org/ds-ready` |
| Turning it off | `--no-enable-network-policy`, then the add-on disabled; refused while the setup browser is on | `network-policy-off` | same |
| Maintenance window | GKE recreates nodes for this change only inside a window, if one is set | GCP setting (none set by the repo) | `np_report` prints it; README gives the `gcloud container clusters upgrade ... --cluster-version <same version>` workaround |

Full procedure, timings and rollback: [`deploy/gcp/README.md`](../../deploy/gcp/README.md),
"Network policy enforcement".

### 9.5 kubeconfig

up.sh does not use the GKE auth plugin. Every phase calls `kubeconfig`,
which writes `deploy/gcp/.state/kubeconfig` (mode 600) with the cluster's
endpoint, CA and a `gcloud auth print-access-token` bearer token. Tokens
last about an hour, so re-run a phase (or `status`) to refresh it; long
waits (`np_wait_nodes`) rewrite it each round. For your own terminal,
`gcloud container clusters get-credentials workbench-dev --zone us-central1-a --project gen-lang-client-0163423705`
works too if you have `gke-gcloud-auth-plugin` installed.

### 9.6 Namespaces that matter for Google Cloud access

| Namespace | What runs there | Google identity |
| --- | --- | --- |
| `kagent` | Workbench server (kagent's controller), web app with waker, ingest receivers, bundled PostgreSQL | `workbench-server`; `workbench-web` and `workbench-ingest` principals |
| `workbench-system` | Model gateway (LiteLLM) and its PostgreSQL | `model-gateway` principal |
| `workbench-tools` | Tool servers | see section 4.3 |
| `ate-system` | Substrate (atelet, credential provider) | `atelet` principal |
| `crew-<slug>` | A crew's bots | `crew-<slug>` GSA |
| `workbench-connector-drafts` | Connector test copies (when connector repositories are set) | none |
| `workbench-setup` | Guided setup browsers (when `SETUP_BROWSER=on`) | none |

## 10. Networking and edge

`expose` (`phase_expose`) makes Workbench public. It needs
`WORKBENCH_ADMINS` and `WORKBENCH_ALLOWED_RANGES`, and writes the exposure
settings to state file `expose.env`; `unexpose` moves it to `expose.env.off`
(and deletes the bucket copy) and returns to port-forward access. The
static IP, policies and keys stay after `unexpose`.

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| Global static IP `workbench-web` | The load balancer's address | `expose` | `gcloud compute addresses describe workbench-web --global --project $P` |
| Hostname `<ip-with-dashes>.sslip.io` | sslip.io resolves the name to the IP, so Google can issue a certificate with no DNS setup ([ADR 0005](../adr/0005-public-exposure.md)) | `expose` (from the IP) | `grep EXPOSE_HOST deploy/gcp/.state/secrets/expose.env` |
| Preview host `preview.<host>` | The preview proxy's own origin, same load balancer, no extra DNS (sslip.io answers any prefix) | `workbench` (`preview_host`), when `expose` and `platform` have both run | `kubectl -n kagent get ingress workbench-web -o yaml` |
| Ingress `kagent/workbench-web`, class `gce` (external Application Load Balancer), annotations `kubernetes.io/ingress.global-static-ip-name: workbench-web`, `networking.gke.io/managed-certificates`, `kubernetes.io/ingress.allow-http: "false"` | HTTPS only. Routes: preview host to `workbench-web`; `/hooks/ingest/` to `workbench-ingest` (when ingest is on); everything else to `workbench-web` (nginx: the app, `/api/`, `/mcp`, `/__/`, `/bot/teams/messages`) | Workbench chart ([`web.yaml`](../../deploy/helm/workbench/templates/web.yaml)), values from `web_values` | `kubectl -n kagent describe ingress workbench-web` |
| Load balancer pieces (forwarding rule, target proxy, URL map, backend services, NEGs, health checks, firewall rules) | Created and owned by GKE's Ingress controller, not by up.sh | GKE | `gcloud compute backend-services list --global --project $P --format='table(name,securityPolicy.basename())'` |
| ManagedCertificate `workbench-web` (the host) and `workbench-preview` (the preview host, separate so adding it does not replace the first) | Google-managed TLS; 15 to 60 minutes to become Active | Workbench chart | `kubectl -n kagent get managedcertificate`; `gcloud compute ssl-certificates list --project $P` |
| BackendConfig `workbench-web`: `timeoutSec` 3600, health check HTTP `/healthz` on 8080, `securityPolicy: workbench-allowlist` | Long streaming chat turns; Cloud Armor | Workbench chart; policy name from `web_values` | `kubectl -n kagent get backendconfig workbench-web -o yaml` |
| BackendConfig `workbench-ingest`: `securityPolicy: workbench-ingest` | Separate policy for webhooks | Workbench chart; set by `chart_platform_values` when exposed and `platform` has run | `kubectl -n kagent get backendconfig workbench-ingest -o yaml` |
| Cloud Armor policy `workbench-allowlist` | Rule `2147483647` (default): `deny-403`. Rule `1000`: allow `--src-ip-ranges $WORKBENCH_ALLOWED_RANGES`. Rule `900` (only with Teams on): allow `request.path == '/bot/teams/messages' && request.method == 'POST'` from anywhere; deleted when Teams is off | `expose` | `gcloud compute security-policies describe workbench-allowlist --project $P` (prints the ranges) |
| Cloud Armor policy `workbench-ingest` | With `WORKBENCH_INGEST_RANGES`: default rule `deny-403` and rule `1000` allows those ranges. Without it: default rule `allow` (each delivery is still authenticated by its secret) | `expose`, when `platform` has run | `gcloud compute security-policies describe workbench-ingest --project $P` |
| Firewall rules, VPC, subnets | The `default` network; no VPC, subnet or firewall rule is created by up.sh (GKE adds its own) | GCP default (check live) | `gcloud compute firewall-rules list --project $P` |

Two things to know about the Cloud Armor rules. A change to
`WORKBENCH_ALLOWED_RANGES` or `WORKBENCH_INGEST_RANGES` takes effect only on
the next `expose` run. And if `WORKBENCH_INGEST_RANGES` was set once and
later removed, `expose` sets the default rule of `workbench-ingest` back to
`allow` but leaves rule `1000` in place, so the policy then allows every
address.

## 11. IAP, OAuth clients and Identity Platform

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| OAuth consent screen (External; Testing or published) | While in Testing, only listed test users can sign in to Workbench or open test versions | By hand ([`docs/access.md`](../access.md); `expose` prints the steps) | Console: APIs & Services > OAuth consent screen (Google Auth Platform > Audience) |
| Web OAuth client, ID in `WORKBENCH_GOOGLE_CLIENT_ID` (GitHub variable or secret), its secret in `IAP_OAUTH_CLIENT_SECRET` | "Sign in with Google" in the web app (server trusts `https://accounts.google.com` with this audience); Identity Platform's Google provider; IAP's OAuth client for personal accounts. Redirect URIs: `https://<host>/__/auth/handler`, `https://PROJECT_ID.firebaseapp.com/__/auth/handler`, and IAP's `.../clientIds/<id>:handleRedirect` ([ADR 0005](../adr/0005-public-exposure.md)) | By hand (console: Credentials > Create OAuth client ID > Web application) | Console: APIs & Services > Credentials |
| CLI OAuth client "TVs and Limited Input devices", `WORKBENCH_CLI_CLIENT_ID` (variable) and `WORKBENCH_CLI_CLIENT_SECRET` (secret; Google documents it as not confidential) | `wb login` device flow ([ADR 0014](../adr/0014-cli.md)); added to the Google issuer's audiences and published in the web app's `/config.json` (`runtimeConfig.cli`) | By hand; then `expose` | `curl -s https://<host>/config.json` shows `cli.clientId` |
| Identity Platform: `initializeAuth` | Turns Identity Platform on for the project | `expose` (`idp POST .../identityPlatform:initializeAuth`) | `curl -s -H "Authorization: Bearer $(gcloud auth print-access-token)" -H "X-Goog-User-Project: $P" https://identitytoolkit.googleapis.com/admin/v2/projects/$P/config` |
| Identity Platform authorized domains: the host, `PROJECT_ID.firebaseapp.com`, `localhost` | The sign-in handler may run there | `expose` (`PATCH ...config?updateMask=authorizedDomains`) | same command (`authorizedDomains`) |
| Identity Platform Google provider | The Identity Platform sign-in path (kept; the default path is Google Identity Services) | By hand (Identity Platform > Providers > Google, with the web client's ID and secret). `expose` reads whether it is on and prints the steps if not | `.../admin/v2/projects/$P/defaultSupportedIdpConfigs/google.com` with the same headers |
| nginx `/__/` proxy to `https://PROJECT_ID.firebaseapp.com` | Serves the Identity Platform handler on Workbench's own host | Chart value `web.authHandlerUpstream` from `web_values` | `deploy/gcp/up.sh web-check` (read-only) |
| IAP service agent `service-N@gcp-sa-iap.iam.gserviceaccount.com` | IAP calls Cloud Run as it (`roles/run.invoker`) | `tools` (REST `services/iap.googleapis.com:generateServiceIdentity`) | `gcloud projects get-iam-policy $P --flatten='bindings[].members' --filter='bindings.members:gcp-sa-iap'` |
| IAP settings, resource type `iap_web`: `access_settings.oauth_settings.client_id` and `client_secret` (the web client) | Personal Google accounts can sign in to IAP without a Workspace organization | `tools`, only when both `IAP_OAUTH_CLIENT_SECRET` and `WORKBENCH_GOOGLE_CLIENT_ID` are set (written to a temp file, mode 600) | `gcloud iap settings get --resource-type=iap_web --project $P` (do not paste the output) |
| IAP on each Cloud Run test version, per-service `roles/iap.httpsResourceAccessor` | See sections 4.2 and 12 | cloudrun-mcp at run time; `workbench` for the server; `access` for the lists | `gcloud iap web get-iam-policy --resource-type=cloud-run --service=wb-preview-<app> --region=$REGION --project $P` |
| GitLab OAuth application for the Connect button (`integrations.gitlabConnect`) | Not Google Cloud. Registered at GitLab by a person, redirect `<publicUrl>/integrations/setup/gitlab/callback`, scope `api` ([ADR 0022](../adr/0022-integration-setup-agent.md)) | By hand; up.sh does not write `integrations.gitlabConnect` (not confirmed in up.sh) | - |

## 12. Cloud Run

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| Services `wb-preview-<app>` in `REGION` | Test versions of apps. Body set by cloudrun-mcp: label `wb-managed=true` and `wb-requester`, `ingress: INGRESS_TRAFFIC_ALL`, `iapEnabled: true`, runtime account `workbench-preview`, min 0 and max 2 instances, no public invoker (`CLOUDRUN_ALLOW_PUBLIC_INVOKER=false`) | cloudrun-mcp at run time ([`tools/internal/cloudrun/tools.go`](../../tools/internal/cloudrun/tools.go) `serviceBody`; env in [`tools.yaml.tmpl`](../../deploy/tools/tools.yaml.tmpl)) | `gcloud run services list --region $REGION --project $P --filter='metadata.name ~ ^wb-preview-'`; `deploy/gcp/up.sh tools-check` |
| Images may come only from `REGION-docker.pkg.dev/PROJECT_ID/builds/` | `CLOUDRUN_IMAGE_PREFIX` | `tools` | `kubectl -n workbench-tools get deploy cloudrun-mcp -o yaml` |
| Production deploys (`production.deployer: cloudrun`) | Not configured: `workbench` writes `deployer: log`, so promotions are recorded and nothing is deployed | `workbench` | `kubectl -n kagent get configmap workbench-config -o yaml` |
| Tool services | Tool servers run in GKE, not Cloud Run | - | - |

No up.sh phase deletes old `wb-preview-*` services; cloudrun-mcp's
`cloudrun_delete_preview_service` does, behind an approval.

## 13. Pub/Sub

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| Topic `workbench-work-items` | Work items from webhooks, the Jira poll and Teams mentions (ADR 0009) | `platform` | `gcloud pubsub topics describe workbench-work-items --project $P` |
| Subscription `workbench-work-items-consumer`: ack deadline 60 s, retention 7 days, never expires, retry 10 s to 600 s, dead-letter topic `workbench-work-items-dead` after 20 deliveries | The server's consumer | `platform` (created, or updated to these settings) | `gcloud pubsub subscriptions describe workbench-work-items-consumer --project $P` |
| Topic `workbench-work-items-dead` | Dead letters | `platform` | `gcloud pubsub topics describe workbench-work-items-dead --project $P` |
| Subscription `workbench-work-items-dead-hold`: retention 31 days, never expires | Keeps dead letters for a person to read and replay | `platform` | `gcloud pubsub subscriptions describe workbench-work-items-dead-hold --project $P` |
| IAM | Server publishes and consumes; `workbench-ingest` publishes; the Pub/Sub service agent moves dead letters (section 4.2) | `platform` | `gcloud pubsub topics get-iam-policy workbench-work-items --project $P` |

## 14. Firestore

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| Database `(default)`, Native mode, location `REGION` | Shared by test versions that keep data; each app's collections are prefixed with its name | `tools` (created if missing) | `gcloud firestore databases describe --database='(default)' --project $P` |
| `workbench-preview` holds `roles/datastore.user` on the project | Test versions read and write it, and nothing else in the project | `tools` | section 4.2 |

## 15. BigQuery

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| Dataset `workbench_audit` (`AUDIT_DATASET`), location `REGION`, description "Workbench audit trail" | The audit trail's copy outside the database ([ADR 0013](../adr/0013-audit-hash-chain.md)) | `platform` | `bq show --format=prettyjson $P:workbench_audit` |
| Table `events` (`AUDIT_TABLE`), day-partitioned on `time`, schema [`deploy/gcp/audit-schema.json`](../../deploy/gcp/audit-schema.json) | One row per audit event with `prev_hash` and `hash`. On an existing table, `platform` adds missing NULLABLE columns in place and refuses to add a REQUIRED one | `platform` | `bq show --schema --format=prettyjson $P:workbench_audit.events` |
| Dataset access: `WRITER` for `workbench-server` | The exporter streams rows with `tabledata.insertAll` every 30 s (`audit.bigQuery.interval`) | `platform` | dataset `access` in the `bq show` output |
| Analyst datasets (`ANALYST_DATASETS`, in `PROJECT_ID`) | `READER` for `wb-analyst`; queries run in `ANALYST_BQ_LOCATION` (default `US`), capped at `ANALYST_MAX_BYTES_BILLED` (default 1 GiB) | `builder` (`apply_analyst`). Not passed by the workflow, so the live Analyst reads public datasets only | `kubectl -n workbench-tools get deploy bigquery-mcp -o yaml` |

## 16. Cloud Storage

All buckets are created in `REGION` with uniform bucket-level access and
public access prevention.

| Bucket | What it's for | Versioning, lifecycle | IAM set by the repo | Set by | How to check |
| --- | --- | --- | --- | --- | --- |
| `PROJECT_ID-workbench-state` | Deploy state: everything under `deploy/gcp/.state/secrets`, restored before and saved after every run (`gcloud storage rsync -r`, which never deletes in the bucket) | Versioning on (the workflow turns it on if off); no lifecycle | None (project-level storage access applies) | `deploy` workflow, step "Restore deploy state" (`STATE_BUCKET`) | `gcloud storage buckets describe gs://$P-workbench-state --format='yaml(versioning_enabled,uniform_bucket_level_access,public_access_prevention)'` |
| `PROJECT_ID-workbench-backups` | `postgres/kagent-postgresql-<UTC time>.sql.gz`, a `pg_dumpall` of kagent's bundled PostgreSQL, read back and checked | Versioning on; no lifecycle | None | `backup` (`phase_backup`) | `gcloud storage ls -l gs://$P-workbench-backups/postgres/` |
| `PROJECT_ID-workbench-build-sources` | Staged sources for build-mcp's builds | Delete objects older than 7 days | `workbench-builds` objectViewer; build-mcp principal objectCreator | `tools` | `gcloud storage buckets describe gs://$P-workbench-build-sources --format='yaml(lifecycle_config)'` |
| `PROJECT_ID-workbench-evidence` | The Verifier's screenshots, `screenshots/<sha256>.png`, create only | Delete objects older than 90 days | `wb-verifier` objectCreator; `workbench-server` objectViewer | `builder` (`apply_verifier`) | `gcloud storage buckets get-iam-policy gs://$P-workbench-evidence` |
| Cloud Build's default source bucket | Uploaded sources for `gcloud builds submit` | GCP default | GCP default | gcloud, first submit (not in the repo) | `gcloud storage ls --project $P` |

The state bucket holds every generated secret in plain files. Anyone who can
read objects in the project can read them; see
[access-and-security.md](access-and-security.md#secrets-where-each-one-lives).

## 17. API keys

| Display name | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| `workbench-web-browser` | The web app's Identity Platform key, public by design: API targets `identitytoolkit.googleapis.com` and `securetoken.googleapis.com` only, allowed referrers `https://<host>/*` and `https://PROJECT_ID.firebaseapp.com/*`. Key string kept in state file `browser-api-key` and served in the web app's config | `expose`: created once (after revoking any key with the same name) and its referrers updated on every run | `gcloud services api-keys list --project $P --format='table(name,displayName,restrictions)'` |
| `workbench-vertex-key` (legacy) | The agents' old direct Vertex AI key; unused since the gateway | An earlier up.sh; revoked only by `model` with `REVOKE_DIRECT_KEYS=1` (`revoke_keys`, with a forced delete if Google reports recent use) | same command |
| `workbench-gemini` (legacy) | An older Gemini API key; unused | Same as above | same command |

`REVOKE_DIRECT_KEYS` is not passed by the workflow, so revoking the legacy
keys needs a local run of `up.sh model`, or adding the variable to
[`deploy.yaml`](../../.github/workflows/deploy.yaml). up.sh never prints key
strings: create and delete errors are filtered for `keyString`.

## 18. Vertex AI and Model Garden

Only the model gateway calls Vertex AI. It is LiteLLM in `workbench-system`
([`deploy/gateway/kustomization.yaml`](../../deploy/gateway/kustomization.yaml),
[`agents/model-gateway/litellm-config.yaml`](../../agents/model-gateway/litellm-config.yaml)),
reaching Vertex AI with its KSA principal's `roles/aiplatform.user` and no
key. Agents and bots call the gateway with gateway keys (ADR 0019 phase 0).

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| `roles/aiplatform.user` for `workbench-system/model-gateway` | The gateway's only Google permission | `gateway` | section 4.2 |
| Gateway env `VERTEX_PROJECT=PROJECT_ID`, `VERTEX_REGION=REGION`, `VERTEX_LOCATION=global` (from the base) | Most chat models use the `global` endpoint; embedding and some regional models use `REGION` | `gateway` (kustomize patch) | `kubectl -n workbench-system get deploy model-gateway -o yaml` |
| Models the gateway serves | Aliases in `litellm-config.yaml`; the organisation's list in [`deploy/model/models.yaml`](../../deploy/model/models.yaml) (`gemini-3.8-flash`, `gemini-3.5-flash-lite`, `gemini-4-neon`, `gpt-oss-120b`); lessons use `text-embedding-005` and `gemini-3.5-flash-lite`; the Designer's image model `gemini-nano-banana-3` sits behind the `image-spend` team's monthly cap (`IMAGE_SPEND_USD`, default 20) | `gateway`, `model`, `image-spend` | `deploy/gcp/up.sh vertex-models` (one capped call per model; enables nothing, accepts no terms) |
| Claude models on Vertex AI (`claude-opus-5-5`, and `claude-sonnet-5-5`, `claude-haiku-5-5` waiting) | Need Vertex AI quota, which is zero in this project: `claude-opus-5-5` answers 429 until granted, so `BOT_HIDDEN_MODELS` hides it | By hand: request quota (set by hand; check live) | `vertex-models` |
| Partner and open models needing Model Garden terms (for example `kimi-k2-thinking-maas`) | Must be enabled and their terms accepted in Model Garden before they answer | By hand in the console (set by hand; check live) | `vertex-models` |
| `gemini-2.5-flash` | Listed in the gateway config but answers 404 in this project; hidden from the bot form | - | `deploy/gcp/up.sh gateway-models` |
| Budgets | Per-key monthly budgets at the gateway (`AGENTS_BUDGET_USD` 100, `CREW_DEFAULT_BUDGET_USD` 20, `LESSONS_BUDGET_USD` none); not a Google Cloud setting | `gateway`, `model`, `builder`; the server for crews | `deploy/gcp/up.sh features-check` |

Cloud Billing is the only Google-side spend control. No billing budget or
alert is created by the repo (recommendation: add a Cloud Billing budget
with alerts on the project).

## 19. Logging and monitoring

| Item | What it's for | Set by | How to check |
| --- | --- | --- | --- |
| Cloud Logging for GKE containers, Cloud Build, Cloud Run | All logs; no sinks, exclusions or exports are created | GCP defaults; `logging.googleapis.com` enabled by `infra` | `gcloud logging logs list --project $P --limit 20` |
| Log readers and writers | `workbench-builds` logWriter; `build-mcp` and `cloudrun-mcp` logViewer (section 4.2) | `tools` | section 4.2 |
| Cloud Monitoring webhook notification channel to `https://<host>/hooks/ingest/cloudmonitoring?auth_token=<cloudmonitoring-token>` (token auth) | Turns alert incidents into work items | By hand ([`docs/setup-checklist.md`](../setup-checklist.md) section 5); the token is generated by `workbench` (state file `ingest/cloudmonitoring-token`) | Console: Monitoring > Alerting > Edit notification channels |
| Alert policies | None are created by the repo. Attach the channel to the policies whose incidents should become work | By hand | `gcloud alpha monitoring policies list --project $P` (alpha command) |
| Grafana contact point | Same, for Grafana (not Google Cloud) | By hand | - |

Recommendation (not built): alert on the things that have bitten this
deployment: the workload pool stuck draining, the managed certificate not
Active, the model gateway not Ready, and Pub/Sub messages in
`workbench-work-items-dead-hold`.

## 20. Set by hand, not by the scripts

Everything the repo says a person does, in the order you meet it.

| Step | Where | Source in the repo |
| --- | --- | --- |
| Create the project and link billing | Console | `phase_check` (checks billing only) |
| Turn on the Service Usage API if it is off | Console, API library | `phase_check` error text |
| Create the deploy service account, give it Owner (or the roles in section 3), make a key, store it as `GCP_SA_KEY_B64` | Console and GitHub | [`deploy.yaml`](../../.github/workflows/deploy.yaml); [`deploy/gcp/README.md`](../../deploy/gcp/README.md) "Needs" |
| Set the GitHub `deploy` environment's secrets and variables (list in [access-and-security.md](access-and-security.md#github-deploy-environment)) | GitHub | [`deploy.yaml`](../../.github/workflows/deploy.yaml); [`docs/setup-checklist.md`](../setup-checklist.md) |
| Set up the OAuth consent screen (External), and publish it or add test users | Console | `phase_expose` message; [`docs/access.md`](../access.md) |
| Create the web OAuth client with its redirect URIs; set `WORKBENCH_GOOGLE_CLIENT_ID` and `IAP_OAUTH_CLIENT_SECRET` | Console and GitHub | `phase_expose` message; [ADR 0005](../adr/0005-public-exposure.md) |
| Add the Google provider in Identity Platform with that client | Console | `phase_expose` message; ADR 0005 "Manual steps" |
| Create the CLI OAuth client ("TVs and Limited Input"); set `WORKBENCH_CLI_CLIENT_ID` and `WORKBENCH_CLI_CLIENT_SECRET`; run `expose` | Console and GitHub | [ADR 0014](../adr/0014-cli.md); setup-checklist section 10 |
| Narrow `WORKBENCH_ALLOWED_RANGES`; run `expose` | GitHub | setup-checklist section 1 |
| Optionally set `WORKBENCH_INGEST_RANGES` from the sources' published ranges, and keep it current | GitHub | setup-checklist section 6 |
| Point webhook sources at `/hooks/ingest/<source>` with the generated secrets: GitLab group webhook (with Comments), Jira webhook, Cloud Monitoring channel, Grafana contact point; or connect them from the app (ADR 0017) | GitLab, Jira, Cloud Monitoring, Grafana | [`deploy/gcp/README.md`](../../deploy/gcp/README.md) "By hand"; setup-checklist sections 2 to 5; `platform_notes` |
| Attach the Cloud Monitoring channel to alert policies | Console | setup-checklist section 5; ADR 0017 |
| Jira account and API token for `jira-mcp` and the poll (variables and `JIRA_TOKEN`) | Atlassian and GitHub | setup-checklist section 4 |
| Register the Azure Bot, set the Teams variables and secret, package and upload the Teams app | Azure, Teams admin centre, GitHub | setup-checklist section 8; `deploy/teams/README.md` |
| Install a GitOps agent (Config Sync, Flux or Argo CD) that syncs `crews-gitops`, with a read-only GitLab deploy token | Cluster and GitLab | setup-checklist section 7 |
| Pin `LITELLM_IMAGE` by digest | GitHub variable | README "By hand"; setup-checklist section 10 |
| Request Vertex AI quota for Claude models; enable Model Garden models and accept their terms | Console | [`deploy/model/models.yaml`](../../deploy/model/models.yaml) comment; `BOT_HIDDEN_MODELS` comment in up.sh |
| Run `image-spend` (then `image-spend-check`, `image-spend-proof`, `workbench`) once the image cap is confirmed | Workflow | up.sh comment above `IMAGE_SPEND_TEAM` |
| Grant `wb-verifier` IAP access on test versions deployed before cloudrun-mcp did it | gcloud | [`deploy/gcp/README.md`](../../deploy/gcp/README.md) "Letting the Verifier through IAP" |
| Run `network-policy` in a quiet window after `backup`; with a maintenance window, upgrade each pool to its own version | Workflow, gcloud | README "Network policy enforcement"; setup-checklist section 9 |
| Turn on `SETUP_BROWSER` (and `SETUP_BROWSER_SIGN_IN_HOSTS`) only after Calico is on every node | GitHub variable | setup-checklist section 11 |
| Register Workbench's GitLab OAuth application for the Connect button | GitLab | [ADR 0022](../adr/0022-integration-setup-agent.md) |
| Run `connector-ci` with a GitLab token holding Owner or Maintainer on the apps group (or set GitLab's Google Cloud IAM integration by hand), then `gitlab-republish` | Workflow, GitLab | setup-checklist section 9; [`connector_ci.py`](../../deploy/gitlab/connector_ci.py) |
| Revoke the legacy direct Vertex keys (`REVOKE_DIRECT_KEYS=1 up.sh model`) once the gateway has run for a while; delete the `workbench-vertex` service account | Local run, console | up.sh `phase_model`; [`docs/architecture.md`](../architecture.md) section 4.2 |
| For private (port-forward) sign-in, set `OIDC_CLIENT_ID` (and `OIDC_ISSUER`) before `workbench` (not passed by the workflow) | Local run | README "Afterwards" |

## 21. Order of operations for a new project

Each line names what must exist first. All phases are safe to re-run.
`up.sh all` runs only `check`, `infra`, `images`, `kagent`, `workbench` and
`smoke` (the header comment's "every phase in order" overstates it).

| # | Phase | Needs first | Makes in Google Cloud |
| --- | --- | --- | --- |
| 0 | By hand | - | Project, billing, deploy service account and key, GitHub secrets |
| 1 | `check` | gcloud signed in | Enables Service Usage, Resource Manager, Billing APIs. The workflow also creates the state bucket on any phase but `check` |
| 2 | `infra` | billing | APIs, repository `workbench`, cluster |
| 3 | `images` | `infra` | 15 images and the skills image |
| 4 | `kagent` | `images` (postgres image), cluster | atelet's reader binding on `workbench` |
| 5 | `workbench` | `kagent`, images for `TAG` | Generated secrets; connector repositories if configured |
| 6 | `smoke` | `workbench`, not exposed | none |
| 7 | `gitlab-setup` (optional `gitlab-sample`) | `GITLAB_TOKEN` | none (GitLab only) |
| 8 | `tools` | `gitlab-setup`; for IAP's OAuth settings, the web OAuth client and its secret | `builds`, build-sources bucket, `workbench-builds`, `workbench-preview`, `wb-verifier`, Firestore, IAP, grants |
| 9 | `platform` | cluster | `workbench-server`, Pub/Sub, BigQuery, `workbench-library`, Service Account Admin on `CREW_PROJECT` |
| 10 | `gateway` | `workbench` (usage secret) | Vertex AI API and the gateway's role |
| 11 | `workbench` | `platform`, `gateway` | Configures what they made |
| 12 | `model` | `gateway` | none (gateway keys and ModelConfigs) |
| 13 | `builder` | `model`, `tools`, `workbench` (atelet sign-in) | `wb-analyst`, evidence bucket |
| 14 | `expose` | `workbench`, `WORKBENCH_ADMINS`, `WORKBENCH_ALLOWED_RANGES`; then the console steps it prints | Static IP, Cloud Armor, Identity Platform, browser key, app access |
| 15 | `access` | `expose`, `tools` (IAP) | Project IAP binding for the lists |
| 16 | `resize` | cluster | Spot pools, custom role and binding; then `workbench` or `expose` |
| 17 | `image-spend`, `image-spend-check`, `image-spend-proof`, `workbench` | `gateway` | none (gateway team and key) |
| 18 | `connector-ci`, then `gitlab-republish` | `workbench` with connector repositories, `gitlab-setup` | Pool `gitlab-connectors`, provider, repository grants |
| 19 | `backup` | cluster | Backups bucket |
| 20 | `network-policy-check`, `backup`, `network-policy`, `smoke`, `features-check` | quiet window | Calico on every node |
| 21 | `SETUP_BROWSER=on`, `workbench` | `network-policy` complete | none |

## 22. Verify everything

Read-only. Paste into a terminal signed in to an account that can read the
project. Some commands print allowlist ranges or account emails: keep the
output to yourself.

```sh
export P=gen-lang-client-0163423705 REGION=us-central1 ZONE=us-central1-a CLUSTER=workbench-dev
export CREW_PROJECT=${CREW_PROJECT:-$P}
export N=$(gcloud projects describe "$P" --format='value(projectNumber)')

# Project, billing, APIs
gcloud billing projects describe "$P" --format='value(billingEnabled)'
gcloud services list --enabled --project "$P" --format='value(config.name)' | sort

# Service accounts and their own IAM policies
gcloud iam service-accounts list --project "$P" --format='table(email,disabled)'
for sa in workbench-server wb-verifier wb-analyst workbench-builds workbench-preview; do
  echo "== $sa"; gcloud iam service-accounts get-iam-policy "$sa@$P.iam.gserviceaccount.com" --format=json
done

# Project-level roles, one line per role and member
gcloud projects get-iam-policy "$P" --flatten='bindings[].members' \
  --format='table(bindings.role,bindings.members)' | grep -E 'workbench|wb-|svc.id.goog|gcp-sa-(iap|pubsub)|workloadIdentityPools'
gcloud projects get-iam-policy "$CREW_PROJECT" --flatten='bindings[].members' \
  --filter='bindings.members:workbench-server@' --format='value(bindings.role)'

# Custom role and the GitLab CI pool
gcloud iam roles describe workbenchNodePoolResizer --project "$P"
gcloud iam workload-identity-pools providers describe gitlab --location global \
  --workload-identity-pool gitlab-connectors --project "$P"

# Artifact Registry
gcloud artifacts repositories list --location "$REGION" --project "$P"
for r in workbench builds workbench-library connectors connectors-mr; do
  echo "== $r"; gcloud artifacts repositories get-iam-policy "$r" --location "$REGION" --project "$P" --format=json
done
gcloud artifacts repositories describe connectors-mr --location "$REGION" --project "$P" --format='yaml(cleanupPolicies)'

# Cloud Build
gcloud builds list --region "$REGION" --project "$P" --limit 5 --format='table(id,status,createTime,serviceAccount)'

# GKE
gcloud container clusters describe "$CLUSTER" --zone "$ZONE" --project "$P" \
  --format='yaml(currentMasterVersion,releaseChannel,workloadIdentityConfig,addonsConfig.networkPolicyConfig,networkPolicy,networkConfig.datapathProvider,privateClusterConfig,maintenancePolicy)'
gcloud container node-pools list --cluster "$CLUSTER" --zone "$ZONE" --project "$P" \
  --format='table(name,config.machineType,config.spot,config.serviceAccount,config.workloadMetadataConfig.mode)'

# Edge
gcloud compute addresses describe workbench-web --global --project "$P" --format='value(address,status)'
gcloud compute backend-services list --global --project "$P" --format='table(name,securityPolicy.basename())'
gcloud compute ssl-certificates list --project "$P" --format='table(name,managed.status)'
gcloud compute security-policies list --project "$P" --format='table(name)'
gcloud compute security-policies rules describe 2147483647 --security-policy workbench-allowlist --project "$P" --format='value(action)'
gcloud compute security-policies rules describe 2147483647 --security-policy workbench-ingest --project "$P" --format='value(action)'

# IAP and Cloud Run
gcloud projects get-iam-policy "$P" --flatten='bindings[].members' \
  --filter='bindings.role=roles/iap.httpsResourceAccessor' --format='value(bindings.members)' | wc -l
gcloud run services list --region "$REGION" --project "$P" --filter='metadata.name ~ ^wb-preview-' \
  --format='table(metadata.name,metadata.annotations["run.googleapis.com/iap-enabled"])'

# Pub/Sub, Firestore, BigQuery
gcloud pubsub topics list --project "$P" --format='value(name)'
gcloud pubsub subscriptions describe workbench-work-items-consumer --project "$P" \
  --format='yaml(ackDeadlineSeconds,messageRetentionDuration,deadLetterPolicy,retryPolicy,expirationPolicy)'
gcloud firestore databases describe --database='(default)' --project "$P" --format='yaml(type,locationId)'
bq show --format=prettyjson "$P:workbench_audit" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d["location"], [a.get("role") for a in d["access"]])'
bq show --schema --format=prettyjson "$P:workbench_audit.events" | grep -c '"name"'

# Cloud Storage
for b in workbench-state workbench-backups workbench-build-sources workbench-evidence; do
  echo "== $b"; gcloud storage buckets describe "gs://$P-$b" \
    --format='yaml(location,versioning_enabled,uniform_bucket_level_access,public_access_prevention,lifecycle_config)'
done

# API keys (names and restrictions only; no key strings)
gcloud services api-keys list --project "$P" --format='table(displayName,restrictions.apiTargets[].service.list())'

# Inside the cluster (needs a kubeconfig: any up.sh phase writes deploy/gcp/.state/kubeconfig)
kubectl api-resources --api-group certificates.k8s.io -o name
kubectl get nodes -L cloud.google.com/gke-nodepool,projectcalico.org/ds-ready
kubectl -n kagent get ingress,managedcertificate,backendconfig
kubectl get sa -A -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name,GSA:.metadata.annotations.iam\\.gke\\.io/gcp-service-account | grep -v '<none>'
```

The deploy workflow's read-only phases do much of this from inside the
cluster: `status`, `features-check`, `network-policy-check`, `tools-check`,
`web-check`, `gateway-check`, `controller-check`, `db-check`.
