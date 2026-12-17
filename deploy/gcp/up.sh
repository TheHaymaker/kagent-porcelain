#!/usr/bin/env bash
# Deploy Workbench to a GKE test cluster and verify it, in phases:
#
#   up.sh check      tools, credentials and project
#   up.sh infra      APIs, Artifact Registry, GKE cluster (with the
#                    certificate APIs Substrate needs)
#   up.sh images     build every image with Cloud Build
#   up.sh kagent     stock kagent + Substrate via `kagent install` (PRD phase 1)
#   up.sh workbench  secrets, configuration, database grants, then kagent's
#                    chart again with the Workbench overlay
#   up.sh smoke      the end-to-end smoke test (server/cmd/workbench-smoke)
#   up.sh model      Gemini on Vertex AI through the model gateway as the
#                    agents' metered model, and a real-model check (needs gateway)
#   up.sh expose     public HTTPS address behind Google sign-in and a Cloud
#                    Armor allowlist (ADR 0005); needs WORKBENCH_ADMINS and
#                    WORKBENCH_ALLOWED_RANGES; with WORKBENCH_GOOGLE_CLIENT_ID
#                    the web app signs in with Google's own button; with
#                    WORKBENCH_CLI_CLIENT_ID (a "TVs and Limited Input"
#                    OAuth client) `wb login` works too (ADR 0014)
#                    With TEAMS_BOT_APP_ID, TEAMS_TENANT_ID and TEAMS_APP_PASSWORD
#                    (workbench or expose) the Teams bot is on (ADR 0015);
#                    WORKBENCH_INGEST_RANGES narrows who may post webhooks;
#                    WORKBENCH_USERS lists more people who may sign in and
#                    open deployed apps (docs/access.md)
#   up.sh access     apply WORKBENCH_ADMINS and WORKBENCH_USERS: Workbench
#                    roles and browser access to every deployed app
#   up.sh unexpose   back to private (port-forward) with the smoke test's issuer
#   up.sh gitlab-find  list GitLab connections Google Cloud holds (read-only)
#   up.sh gitlab-check what GITLAB_TOKEN acts as and can reach (read-only)
#   up.sh integration-access  each GitLab integration's stored token: scopes and
#                    project role (read-only; INTEGRATION_ID for one)
#   up.sh vertex-models  what Vertex AI models this project can call, with
#                    prices (one capped call each; enables nothing)
#   up.sh gitlab-setup GitLab group, apps/templates subgroups, scaffolds
#   up.sh gitlab-republish  the same, replacing the template projects' files with scaffolds/
#   up.sh gitlab-sample  a sample app project in the apps group (the
#                    python-fastapi-cloudrun scaffold) with a backlog of
#                    about twenty issues, for trying GitLab integration and
#                    ingestion; GITLAB_SAMPLE_NAME=workbench-sample (needs gitlab-setup)
#   up.sh connector-ci  connector projects' CI pushes: Workload Identity pool for
#                    <GITLAB_GROUP>/apps, build accounts and buckets, the GitLab
#                    Google Cloud IAM integration and CONNECTOR_* variables
#                    (needs workbench and gitlab-setup; then gitlab-republish)
#   up.sh tools      builds repo, buckets, service accounts and the builder's
#                    tool servers, browser-mcp for the Verifier, and jira-mcp
#                    with JIRA_BASE_URL/JIRA_USER/JIRA_TOKEN/JIRA_ALLOWED_PROJECTS
#                    (needs gitlab-setup)
#   up.sh platform   Google Cloud resources for crews, work ingestion, the
#                    audit export, the Library and lessons: the server's own
#                    service account, Pub/Sub, BigQuery (and its schema
#                    migration), Artifact Registry (ADRs 0007-0013); run
#                    workbench afterwards
#   up.sh gateway    the model gateway (LiteLLM) for crews' keys and lessons'
#                    embeddings; run workbench afterwards
#   up.sh gateway-check  why the model gateway is not Ready (read-only)
#   up.sh image-spend  the image-spend team (IMAGE_SPEND_USD=20 a month) and the
#                    Designer's image key under it (plan P0.14; after gateway)
#   up.sh image-spend-check  the team's cap, and a key outside it refused (no images)
#   up.sh image-spend-proof  two paid images ($0.068) proving the cap; then workbench
#   up.sh db-check   kagent's bundled PostgreSQL: pods, events, logs (read-only)
#   up.sh db-rollback  the bundled PostgreSQL back on kagent's own image
#   up.sh controller-check  kagent's controller (the Workbench server): pods, events, logs (read-only)
#   up.sh features-check  schema version, pgvector, tables, server errors, gateway, ingest (read-only)
#   up.sh approval-check  decided approvals matching APPROVAL_MATCH: delivered or not,
#                    their delivery entries in Activity, and the server's delivery log lines (read-only)
#   up.sh connector-check  every connector's crew, name and status, and crews' copies (read-only)
#   up.sh drafts-check  connector test copies: pods, events, logs and policies (read-only)
#   up.sh setup-check   the setup browser: namespace, egress proxy, policies, server config (read-only)
#   up.sh builder    the Gemini builder agent and its planner, tester and reviewer helpers,
#                    the Verifier, the Concierge, the Designer, and the Analyst with
#                    read-only bigquery-mcp (ANALYST_DATASETS: the datasets it may read)
#                    (then the bot pack, as bots does)
#   up.sh bots       the crew bot pack (agents/bots) in every active crew's
#                    namespace, crews without its prerequisites skipped;
#                    BOT_CREWS=<slugs> limits it to some crews. The server
#                    copies the prerequisites into crews (P1.18; workbench
#                    phase, BOT_WORKER_REPLICAS=<n> worker pods per crew)
#   up.sh web-check  diagnose web sign-in: the /__/ handler proxy (read-only)
#   up.sh tools-check  tool servers' recent failed calls, preview services (read-only)
#   up.sh resize     move to Spot node pools: a small always-on "system" pool
#                    (web app, waker, GKE's own pods) and a "workload" pool
#                    the waker pauses after an idle hour (then run workbench
#                    or expose, so the web app gets the waker)
#   up.sh network-policy-check  whether the cluster enforces NetworkPolicy, its
#                    nodes' Calico and spare room, and every policy that would
#                    apply (read-only)
#   up.sh network-policy  turn on NetworkPolicy enforcement (Calico) only if
#                    the cluster lacks it; GKE recreates every node, so run it
#                    in a quiet window after backup. Never part of all
#                    (NETWORK_POLICY_WAIT=75 minutes for the nodes)
#   up.sh network-policy-off  turn enforcement off again (recreates the nodes)
#   up.sh pause | resume   scale the workload pool to 0 / back by hand
#                    (phases that use the cluster hold off the waker's pauses
#                    while they run and wait for the workload pool first:
#                    DEPLOY_HOLD_TTL=90m, DEPLOY_HOLD_WAIT=20 minutes)
#   up.sh all        every phase in order
#   up.sh status     what is running
#   up.sh backup     pg_dumpall of kagent's bundled PostgreSQL, gzipped, to
#                    gs://<project>-workbench-backups (private, versioned),
#                    then read back and checked; run before workbench
#   up.sh down       delete the cluster (the registry and images stay)
#
# Every phase is safe to re-run. Settings come from the environment:
#   PROJECT_ID (required)   REGION=us-central1   CLUSTER=workbench-dev
#   NAMESPACE=kagent        TAG=<git short sha>
#   MODEL_PROVIDER / its API key, for kagent's default model (optional; the
#   smoke test brings its own scripted model)
#   GEMINI_MODEL=<first of GEMINI_CANDIDATES that answers through the gateway>
#   MODEL_LIST=<the names in deploy/model/models.yaml>, the models bots are offered
#   CREW_PROJECT=<PROJECT_ID>, where crews' service accounts live
#   BUNDLED_POSTGRES_IMAGE (pgvector; default: workbench-postgres, built by images),
#   LITELLM_IMAGE (pin by digest)
#   CONNECTOR_MR_REPOSITORY and CONNECTOR_REPOSITORY: the Artifact Registry
#   repositories (in PROJECT_ID and REGION) connector projects' CI pushes
#   merge requests' and reviewed builds to (their AR_MR_REPOSITORY and
#   AR_REPOSITORY). With both set, the workbench phase turns on connector
#   test copies (P4.5) in their own namespace, workbench-connector-drafts.
#   The workbench phase creates both repositories if missing (the merge
#   requests' one deletes images after CONNECTOR_MR_KEEP_DAYS=7) and lets
#   the node pools' service accounts pull from them.
#   Model gateway budgets (US dollars a calendar month, or "none"; ADR 0019
#   phase 0): AGENTS_BUDGET_USD=100 for the platform agents' key (builder,
#   helpers, check agent), CREW_DEFAULT_BUDGET_USD=20 for a crew with no
#   budget of its own, LESSONS_BUDGET_USD=none for Workbench's lessons key.
#   ROTATE_GATEWAY_KEYS=1 issues new platform keys (model, builder, gateway).
#   REVOKE_DIRECT_KEYS=1 makes the model phase revoke the agents' old direct
#   Vertex AI key and delete its Secrets (kept by default for a rollback).
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
STATE="$ROOT/deploy/gcp/.state"
# kagent release v1.0.1, which server/go.mod pins. Its charts are published
# as 1.0.1 (kagent's release workflow strips the v) and pairs with Substrate 1.0.0.
KAGENT_COMMIT=558e3d761d8ed2b0d23bfef1867a9d1915210121
KAGENT_CHART_VERSION=1.0.1
SUBSTRATE_CHART_VERSION=1.0.0
# kagent's own bundled image, which db-rollback returns the database to.
KAGENT_POSTGRES_IMAGE=${KAGENT_POSTGRES_IMAGE:-postgres:18-alpine@sha256:9a8afca54e7861fd90fab5fdf4c42477a6b1cb7d293595148e674e0a3181de15}

: "${PROJECT_ID:?set PROJECT_ID to the GCP test project}"
REGION=${REGION:-us-central1}
ZONE=${ZONE:-${REGION}-a}
CLUSTER=${CLUSTER:-workbench-dev}
NAMESPACE=${NAMESPACE:-kagent}
TAG=${TAG:-$(git -C "$ROOT" rev-parse --short HEAD)}
REGISTRY="${REGION}-docker.pkg.dev/${PROJECT_ID}/workbench"
# kagent's bundled PostgreSQL with pgvector: deploy/database/Dockerfile, built
# by the images phase FROM kagent's own image (KAGENT_POSTGRES_IMAGE), so an
# existing database keeps its user (uid 70) and collation. Never a
# Debian-based pgvector image on a database kagent's alpine image created.
BUNDLED_POSTGRES_IMAGE=${BUNDLED_POSTGRES_IMAGE:-$REGISTRY/workbench-postgres:$TAG}
PUSH_ISSUER="https://workbench-dev.${PROJECT_ID}.invalid"
SMOKE_ISSUER="https://smoke.workbench.test"
export GOTOOLCHAIN=auto

say() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
die() { printf '\033[31merror:\033[0m %s\n' "$*" >&2; exit 1; }
# retry runs a command up to eight times with growing pauses: new service
# accounts and roles take a little while to be visible to IAM policy.
retry() {
  local try
  mkdir -p "$STATE"
  for try in 1 2 3 4 5 6 7 8; do
    "$@" >/dev/null 2>"$STATE/iam.err" && { rm -f "$STATE/iam.err"; return 0; }
    sleep $((try * 5))
  done
  cat "$STATE/iam.err" >&2
  die "failed after retries: $*"
}
need() { command -v "$1" >/dev/null || die "$1 is not installed${2:+ ($2)}"; }

# secret_missing FILE NAMESPACE SECRET KEY succeeds when up.sh should make
# the generated secret FILE: it is not in the state directory and the
# cluster's Secret NAMESPACE/SECRET does not hold KEY yet. A missing FILE
# whose KEY is already live means the state was lost (a failed state
# download): a new value would replace the running one and break what
# depends on it, so stop. WORKBENCH_NEW_SECRETS=1 makes a new one on
# purpose. (Marker lines for deploy/gcp/test_secret_missing.sh.)
# BEGIN secret_missing
secret_missing() {
  local file=$1 ns=$2 name=$3 key=$4 live
  [[ -s $file ]] && return 1
  live=$(kubectl -n "$ns" get secret "$name" --ignore-not-found \
    -o go-template="{{with .data}}{{if index . \"$key\"}}live{{end}}{{end}}") ||
    die "cannot tell whether $ns/$name already holds $key, so not making a new $file"
  [[ -z $live || ${WORKBENCH_NEW_SECRETS:-} == 1 ]] && return 0
  die "$file is missing from the deploy state, but $ns/$name already holds $key. Restore deploy/gcp/.state/secrets (the state bucket keeps earlier versions) instead of replacing a live secret, or set WORKBENCH_NEW_SECRETS=1 to make a new one on purpose"
}
# END secret_missing

gc() { gcloud --project "$PROJECT_ID" --quiet "$@"; }

phase_check() {
  say "Checking tools and credentials"
  need gcloud; need kubectl; need helm; need go; need openssl; need python3
  [[ -n $(gcloud auth list --filter=status:ACTIVE --format='value(account)') ]] || die "gcloud has no active account"
  # Projects created by some Google tools start with even these APIs off.
  # Turning them on changes nothing else, and needs serviceusage permission.
  gc services enable serviceusage.googleapis.com cloudresourcemanager.googleapis.com cloudbilling.googleapis.com ||
    die "cannot enable APIs in $PROJECT_ID. Either the Service Usage API is off (turn it on once in the console:
  https://console.cloud.google.com/apis/library/serviceusage.googleapis.com?project=$PROJECT_ID), or the
  service account lacks Owner or Service Usage Admin on the project. The gcloud error above says which."
  gc projects describe "$PROJECT_ID" --format='value(projectId)' >/dev/null || die "cannot read project $PROJECT_ID"
  local billing account
  billing=$(gcloud billing projects describe "$PROJECT_ID" --format='value(billingEnabled)' 2>/dev/null || echo unknown)
  case $billing in
    True) echo "billing: enabled" ;;
    False) die "billing is not enabled on $PROJECT_ID; GKE, Cloud Build and Artifact Registry need it" ;;
    *) echo "billing: could not check (the account may lack billing viewer); infra will fail if it is off" ;;
  esac
  account=$(gcloud auth list --filter=status:ACTIVE --format='value(account)')
  echo "roles held by $account on $PROJECT_ID:"
  gc projects get-iam-policy "$PROJECT_ID" --flatten='bindings[].members' \
    --filter="bindings.members:serviceAccount:$account" --format='value(bindings.role)' 2>/dev/null | sed 's/^/  /' ||
    echo "  (cannot read the project's IAM policy)"
  echo "project $PROJECT_ID, region $REGION, cluster $CLUSTER, namespace $NAMESPACE, tag $TAG"
  mkdir -p "$STATE"
}

phase_infra() {
  say "Enabling APIs"
  gc services enable container.googleapis.com artifactregistry.googleapis.com cloudbuild.googleapis.com \
    iam.googleapis.com run.googleapis.com bigquery.googleapis.com logging.googleapis.com

  say "Artifact Registry repository"
  gc artifacts repositories describe workbench --location "$REGION" >/dev/null 2>&1 ||
    gc artifacts repositories create workbench --location "$REGION" --repository-format docker \
      --description "Workbench images"

  say "GKE cluster $CLUSTER"
  if ! gc container clusters describe "$CLUSTER" --zone "$ZONE" >/dev/null 2>&1; then
    # Standard, not Autopilot: Substrate's node agent needs privileged pods.
    # Substrate projects pod identities with ClusterTrustBundle and
    # PodCertificateRequest, beta APIs GKE serves only when asked at creation.
    gc container clusters create "$CLUSTER" --zone "$ZONE" --release-channel rapid \
      --machine-type e2-standard-8 --num-nodes 3 --workload-pool "${PROJECT_ID}.svc.id.goog" \
      --enable-kubernetes-unstable-apis "certificates.k8s.io/v1beta1/clustertrustbundles,certificates.k8s.io/v1beta1/podcertificaterequests"
  fi
  kubeconfig
  say "Checking the certificate APIs Substrate needs"
  # Capture first: grep -q exits at its first match, and with pipefail the
  # SIGPIPE that kills kubectl would read as the resource being missing.
  local served
  served=$(kubectl api-resources --api-group certificates.k8s.io -o name) ||
    die "cannot list the cluster's certificates.k8s.io resources"
  for r in clustertrustbundles podcertificaterequests; do
    grep -q "^$r\." <<<"$served" ||
      die "the cluster does not serve $r.certificates.k8s.io; Substrate cannot run here (see deploy/gcp/README.md)"
  done
  echo "ok: $(tr '\n' ' ' <<<"$served")"
}

# kubeconfig writes a kubeconfig from a short-lived gcloud access token, so the
# GKE auth plugin is not needed. Re-run each phase; tokens last an hour.
kubeconfig() {
  local endpoint ca
  endpoint=$(gc container clusters describe "$CLUSTER" --zone "$ZONE" --format='value(endpoint)')
  ca=$(gc container clusters describe "$CLUSTER" --zone "$ZONE" --format='value(masterAuth.clusterCaCertificate)')
  mkdir -p "$STATE"
  export KUBECONFIG="$STATE/kubeconfig"
  cat > "$KUBECONFIG" <<KC
apiVersion: v1
kind: Config
clusters: [{name: $CLUSTER, cluster: {server: "https://$endpoint", certificate-authority-data: "$ca"}}]
users: [{name: gcloud, user: {token: "$(gcloud auth print-access-token)"}}]
contexts: [{name: $CLUSTER, context: {cluster: $CLUSTER, user: gcloud, namespace: $NAMESPACE}}]
current-context: $CLUSTER
KC
  chmod 600 "$KUBECONFIG"
}

phase_images() {
  say "Building images with Cloud Build ($REGISTRY, tag $TAG)"
  # Streaming build logs needs Viewer on Google's default logs bucket, which
  # an Editor account lacks; wait for the result instead and link the logs.
  local id
  id=$(gc builds submit "$ROOT" --region "$REGION" --config "$ROOT/deploy/gcp/cloudbuild.yaml" \
    --substitutions "_REGISTRY=$REGISTRY,_TAG=$TAG" --async --format='value(id)')
  build_wait "$id"
  # The platform agents' skills image, once per skills commit (skills_image).
  skills_image
}

# build_wait ID waits for Cloud Build build ID and stops the run if it fails.
build_wait() {
  local id=$1 status
  echo "build $id: https://console.cloud.google.com/cloud-build/builds;region=$REGION/$id?project=$PROJECT_ID"
  while :; do
    status=$(gc builds describe "$id" --region "$REGION" --format='value(status)')
    case $status in
      SUCCESS) echo "build succeeded"; break ;;
      QUEUED|PENDING|WORKING) sleep 15 ;;
      *) gc builds describe "$id" --region "$REGION" --format='yaml(status,statusDetail,failureInfo,steps[].id,steps[].status)'
         die "image build $id ended as $status" ;;
    esac
  done
}

# kagent_cli builds the kagent CLI at the commit Workbench is built against
# and prints its path; everything else it says goes to stderr, because the
# caller captures stdout.
kagent_cli() {
  local bin="$STATE/kagent"
  if [[ ! -x $bin ]]; then
    say "Building the kagent CLI at ${KAGENT_COMMIT:0:7}" >&2
    local src="$STATE/kagent-src"
    [[ -d $src ]] || git clone -q https://github.com/kagent-dev/kagent.git "$src"
    git -C "$src" fetch -q --depth 1 origin "$KAGENT_COMMIT" && git -C "$src" checkout -q "$KAGENT_COMMIT"
    # Stamp the release the way kagent's own release build does; the
    # installer refuses to run from a CLI that reports no release.
    local v=github.com/kagent-dev/kagent/go/core/internal/version
    (cd "$src/go" && go build -o "$bin" -ldflags "-X $v.Version=$KAGENT_CHART_VERSION \
      -X $v.GitCommit=${KAGENT_COMMIT:0:7} -X $v.SubstrateVersion=$SUBSTRATE_CHART_VERSION" ./core/cli/cmd/kagent) >&2
  fi
  echo "$bin"
}

# Substrate's node agent (atelet) pulls the images an agent's golden build
# mounts, such as the skills image, itself rather than through the kubelet.
# deploy/gcp/atelet-values.yaml points it at GKE's own registry sign-in
# helper. Node pools use Workload Identity, so that helper signs in as
# atelet's Kubernetes service account, which this lets read the workbench
# repository and nothing else. Without both, the golden build fails with
# "could not pull image" (16 Dec 2026). Roll back: revert this change and
# re-run the workbench phase (atelet restarts without the helper), then
# remove the binding with `gcloud artifacts repositories
# remove-iam-policy-binding workbench` and the same member and role.
ATELET_NAMESPACE=ate-system
ATELET_KSA=atelet
atelet_registry_access() {
  say "Substrate's node agent may pull from the workbench repository"
  retry gc artifacts repositories add-iam-policy-binding workbench --location "$REGION" \
    --member "$(wi_principal "$ATELET_NAMESPACE" "$ATELET_KSA")" --role roles/artifactregistry.reader --format none >/dev/null
  echo "  $ATELET_NAMESPACE/$ATELET_KSA may read $REGISTRY"
}

# atelet_registry_check stops a run that would mount a private image before
# atelet can sign in to the registry: the workbench phase applies the
# setting, so a builder run before it fails the same way as on 16 Dec 2026.
atelet_registry_check() {
  local sa args
  sa=$(kubectl -n "$ATELET_NAMESPACE" get daemonset atelet -o jsonpath='{.spec.template.spec.serviceAccountName}' 2>/dev/null) ||
    die "no atelet DaemonSet in $ATELET_NAMESPACE: run up.sh workbench first"
  [[ $sa == "$ATELET_KSA" ]] || die "atelet runs as $ATELET_NAMESPACE/$sa, but read access was granted to $ATELET_KSA; update ATELET_KSA in up.sh"
  args=$(kubectl -n "$ATELET_NAMESPACE" get daemonset atelet -o jsonpath='{.spec.template.spec.containers[*].args}')
  [[ $args == *--image-credential-provider-config=* ]] ||
    die "atelet cannot sign in to $REGISTRY yet, so the skills image would not pull: run up.sh workbench first"
  kubectl -n "$ATELET_NAMESPACE" rollout status daemonset/atelet --timeout 10m >/dev/null
}

kagent_install() {
  local cli; cli=$(kagent_cli)
  local provider=${MODEL_PROVIDER:-Ollama}
  # kagent install insists on a key for every provider. With no real model
  # configured, the default is an Ollama ModelConfig nobody calls (the smoke
  # test brings its own scripted model), and Ollama does not check keys.
  if [[ $provider == Ollama && -z ${OLLAMA_API_KEY:-} ]]; then
    export OLLAMA_API_KEY=placeholder-no-model-configured
  fi
  atelet_registry_access
  # The CLI config lists values files in order; later files win.
  # A CLI built from source has no release version, so the chart versions
  # are explicit. Atelet takes Substrate's version and adds its own values.
  cat > "$STATE/kagent-cli.yaml" <<CFG
connection:
  namespace: $NAMESPACE
install:
  defaultModelProvider: $provider
  # kagent's default (postgres:18-alpine) has no pgvector, which lessons
  # need (ADR 0011). Same major version, so an existing data directory
  # carries over.
  bundledPostgresImage: $BUNDLED_POSTGRES_IMAGE
  kagent:
    version: $KAGENT_CHART_VERSION
    valuesFiles: [$1]
  substrate:
    version: $SUBSTRATE_CHART_VERSION
  atelet:
    valuesFiles: [$ROOT/deploy/gcp/atelet-values.yaml]
CFG
  if ! "$cli" --config "$STATE/kagent-cli.yaml" install; then
    # kagent install hides helm's output in case it holds credentials. Our
    # values files hold none, so render the chart directly to see why.
    say "kagent install failed; rendering kagent's chart directly to show helm's error" >&2
    local args=() f
    IFS=, read -ra files <<<"$1"
    for f in "${files[@]}"; do args+=(-f "$f"); done
    helm template kagent oci://ghcr.io/kagent-dev/kagent/helm/kagent --version "$KAGENT_CHART_VERSION" \
      -n "$NAMESPACE" "${args[@]}" \
      --set database.postgres.readWriteConnectionStringSecretRef.name=diagnostic \
      --set database.postgres.ownerConnectionStringSecretRef.name=diagnostic >/dev/null || true
    # A chart that renders but never becomes ready means a pod is failing;
    # show what the cluster says about it.
    if kubectl -n "$NAMESPACE" get deploy kagent-controller >/dev/null 2>&1; then
      say "Pods in $NAMESPACE" >&2
      kubectl -n "$NAMESPACE" get pods -o wide >&2 || true
      say "Controller pod events and status" >&2
      kubectl -n "$NAMESPACE" describe pod -l app.kubernetes.io/component=controller >&2 | tail -60 || true
      say "Controller logs (current, then previous crash)" >&2
      kubectl -n "$NAMESPACE" logs deploy/kagent-controller --all-containers --tail=120 >&2 || true
      kubectl -n "$NAMESPACE" logs deploy/kagent-controller --all-containers --previous --tail=120 >&2 || true
    fi
    die "kagent install failed"
  fi
  # kagent's chart installs kagent-api, its own tool server, which takes the
  # caller's token. The controller lists tools with no caller, gets
  # Unauthorized and logs a reconciler error every few minutes. kagent's
  # documented opt-out is this label; agents still list the tools at run
  # time. No Workbench agent uses kagent-api.
  if kubectl -n "$NAMESPACE" get remotemcpserver kagent-api >/dev/null 2>&1; then
    kubectl -n "$NAMESPACE" label remotemcpserver kagent-api kagent.dev/discovery=disabled --overwrite
  fi
}

# bash_off_check stops a deploy whose kagent controller would give agents
# kagent's built-in bash. bash runs with no approval, and from it an agent
# could call the model gateway or an MCP server it is bound to directly, with
# Substrate adding the credentials, stepping around its tool list. Code a
# skill needs to run is an MCP tool bound with requireApproval instead
# (agents/README.md, Skills). It reads the configuration kagent's chart
# rendered, so an override that turns bash back on fails here too.
bash_off_check() {
  local cfg
  cfg=$(kubectl -n "$NAMESPACE" get configmap kagent-controller -o jsonpath='{.data.controller\.yaml}') \
    || die "cannot read kagent's controller configuration (ConfigMap kagent-controller)"
  # The chart writes the file with toYaml: runtimeDefaults at the top level,
  # builtinTools two spaces in, disableBash four.
  if ! awk '
    /^[^ #]/ { rd = ($0 ~ /^runtimeDefaults:/); bt = 0; next }
    rd && /^  [^ #]/ { bt = ($0 ~ /^  builtinTools:/); next }
    rd && bt && /^    disableBash:[ ]*true[ ]*$/ { found = 1 }
    END { exit !found }' <<<"$cfg"; then
    die "kagent's controller configuration does not turn off agents' built-in bash (runtimeDefaults.builtinTools.disableBash must be true; see deploy/helm/values-workbench.yaml)"
  fi
  echo "  Agents' built-in bash is off"
}

phase_kagent() {
  kubeconfig
  deploy_hold
  say "Installing stock kagent and Substrate (PRD phase 1)"
  cat > "$STATE/kagent-stock.yaml" <<V
config:
  push:
    issuer: $PUSH_ISSUER
V
  kagent_install "$STATE/kagent-stock.yaml"
  kubectl -n "$NAMESPACE" rollout status deploy -l app.kubernetes.io/component=controller --timeout 10m
  echo "Stock kagent is running. Its own UI: kubectl -n $NAMESPACE port-forward svc/kagent-ui 8080:8080"
}


# require_images stops before anything changes when an image this run
# deploys was not built for TAG. Without it, a workbench run on a commit
# with no images (the branch moved on after images ran) recreated the
# database onto a tag that did not exist and left it in ImagePullBackOff.
require_images() {
  local img missing=()
  for img in "$@"; do
    # Only images this project builds; others (an upstream image set by hand
    # in BUNDLED_POSTGRES_IMAGE) are the caller's to check.
    [[ $img == "$REGISTRY"/* ]] || continue
    gc artifacts docker images describe "$img" >/dev/null 2>&1 || missing+=("$img")
  done
  ((${#missing[@]} == 0)) && return 0
  printf '  missing: %s\n' "${missing[@]}" >&2
  die "no images for tag $TAG; run up.sh images on this commit first, or pass the tag of an earlier images run (TAG=..., the workflow's tag input)"
}

phase_workbench() {
  kubeconfig
  require_images "$REGISTRY/workbench-server:$TAG" "$REGISTRY/workbench-web:$TAG" \
    "$REGISTRY/workbench-mockllm:$TAG" "$BUNDLED_POSTGRES_IMAGE"
  deploy_hold
  local secrets="$STATE/secrets"; mkdir -p "$secrets"; chmod 700 "$secrets"
  say "Generating secrets (kept in $secrets, never committed)"
  if secret_missing "$secrets/internal-key" "$NAMESPACE" workbench-secrets internal-key; then
    openssl rand -base64 48 > "$secrets/internal-key"
  fi
  if secret_missing "$secrets/usage-secret" "$NAMESPACE" workbench-secrets usage-secret; then
    openssl rand -hex 32 > "$secrets/usage-secret"
  fi
  # Encrypts the credentials people give integrations (ADR 0017); only the
  # server reads it. Replacing it makes every stored credential unreadable.
  if secret_missing "$secrets/integration-credential-key" "$NAMESPACE" workbench-secrets integration-credential-key; then
    (umask 077; openssl rand -base64 32 > "$secrets/integration-credential-key")
  fi
  if secret_missing "$secrets/push-private-key.pem" "$NAMESPACE" workbench-push-signing private-key.pem; then
    openssl genpkey -algorithm ED25519 -out "$secrets/push-private-key.pem"
  fi
  if secret_missing "$secrets/smoke/jwks.json" "$NAMESPACE" workbench-secrets smoke-jwks.json; then
    mkdir -p "$secrets/smoke"
    (cd "$ROOT/server" && go run ./cmd/workbench-smoke keys -dir "$secrets/smoke")
  fi
  load_platform
  load_teams
  # Credentials up.sh does not keep in its state directory (they come from
  # the deploy environment) pass through a temporary directory.
  CARRY=$(mktemp -d "$STATE/carry.XXXXXX"); chmod 700 "$CARRY"
  trap 'rm -rf "$CARRY"' RETURN
  platform_secrets
  kubectl -n "$NAMESPACE" create secret generic workbench-secrets --dry-run=client -o yaml \
    --from-file=internal-key="$secrets/internal-key" --from-file=usage-secret="$secrets/usage-secret" \
    --from-file=integration-credential-key="$secrets/integration-credential-key" \
    --from-file=smoke-jwks.json="$secrets/smoke/jwks.json" ${SECRET_ARGS[@]+"${SECRET_ARGS[@]}"} | kubectl apply -f -
  kubectl -n "$NAMESPACE" create secret generic workbench-push-signing --dry-run=client -o yaml \
    --from-file=private-key.pem="$secrets/push-private-key.pem" | kubectl apply -f -

  say "Workbench configuration"
  load_exposure
  if [[ -n $(preview_host) ]]; then
    # The preview proxy fetches test versions as the server's own Google
    # identity, so that identity must pass IAP in front of them, and of
    # nothing else: it gets no project-wide role. cloudrun-mcp lets it into
    # each test version it deploys (CLOUDRUN_PREVIEW_PROXY_SERVICE_ACCOUNT,
    # set by the tools phase); this covers the ones deployed before that.
    local psvc pcount=0
    for psvc in $(gc run services list --region "$REGION" --format 'value(metadata.name)' 2>/dev/null | grep '^wb-preview-' || true); do
      if gc iap web add-iam-policy-binding --resource-type=cloud-run --service="$psvc" --region="$REGION" \
        --member "serviceAccount:$SERVER_GSA" --role roles/iap.httpsResourceAccessor --format none >/dev/null 2>&1; then
        pcount=$((pcount + 1))
      else
        echo "  warning: could not let the preview into $psvc (is IAP on for it?); it opens in a new tab only" >&2
      fi
    done
    echo "  live preview: https://$(preview_host) ($SERVER_GSA is let into $pcount existing test versions; run tools so new ones are too)"
    # What passes IAP on a Cloud Run service is a JWT signed as that identity
    # for the one service (IAP refuses an ID token for the service's own
    # address). Signing as itself needs this one grant, on the account
    # itself, not on the project.
    gc services enable iamcredentials.googleapis.com >/dev/null 2>&1 || true
    gc iam service-accounts add-iam-policy-binding "$SERVER_GSA" --member "serviceAccount:$SERVER_GSA" \
      --role roles/iam.serviceAccountTokenCreator --format none >/dev/null 2>&1 ||
      echo "  warning: could not let $SERVER_GSA sign as itself (roles/iam.serviceAccountTokenCreator on the account); the preview pane will be refused" >&2
  else
    echo "  live preview: off (it needs expose and platform); test versions open in a new tab"
  fi
  connector_registry
  # Check the access lists here: a bad entry inside the generated values
  # below would otherwise only be reported, not stop the run.
  access_list "${WORKBENCH_ADMINS:-}" >/dev/null
  access_list "${WORKBENCH_USERS:-}" >/dev/null
  setup_browser_sign_in_hosts >/dev/null
  # The setup browser's only fence from the cluster is NetworkPolicy: the
  # cluster must enforce it, on every node, before the browser is on.
  SETUP_BROWSER_IMAGE= SETUP_EGRESS_IMAGE= SETUP_BROWSER_RANGES=
  if setup_browser_on; then
    local np npjson nodes calico
    npjson=$(np_cluster_json)
    np=$(np_state <<<"$npjson")
    case $np in
      autopilot|dataplane-v2) ;;
      enforced)
        nodes=$(kubectl get nodes -o name | wc -l | tr -d ' ')
        calico=$(kubectl get nodes -l "$CALICO_READY_LABEL" -o name | wc -l | tr -d ' ')
        np_nodes_done yes "$nodes" "$calico" ||
          die "SETUP_BROWSER is on, but only $calico of $nodes nodes run Calico yet: run the network-policy phase (it waits for every node) first" ;;
      *) die "SETUP_BROWSER is on, but the cluster does not enforce NetworkPolicy ($np): run the network-policy phase first" ;;
    esac
    SETUP_BROWSER_IMAGE=$(setup_browser_image setup-browser) || exit 1
    SETUP_EGRESS_IMAGE=$(setup_browser_image setup-egress) || exit 1
    SETUP_BROWSER_RANGES=$(setup_browser_cluster_ranges <<<"$npjson") || exit 1
    echo "  setup browser: ${SETUP_BROWSER_IMAGE##*@}; egress ${SETUP_EGRESS_IMAGE##*@}; cluster ranges blocked: $SETUP_BROWSER_RANGES"
  fi
  WAKER_ON=
  has_pool "$SYSTEM_POOL" && has_pool "$WORKLOAD_POOL" && WAKER_ON=1
  cat > "$STATE/workbench-values.yaml" <<V
kagent: {release: kagent, fullname: kagent}
web:
  image: $REGISTRY/workbench-web:$TAG
$(web_values)
$(waker_values)
$(chart_platform_values)
$(setup_browser_values)
config:
$(identity_values)
$(teams_issuer)
    internalKeyFile: /var/run/secrets/workbench/internal-key
  authorization:
    platformGroups: [workbench-platform]
    requesterGroups: [workbench-requesters]
    auditorGroups: [workbench-audit]
    agentNamespaces: [$NAMESPACE, workbench-builders]
  defaultApproverGroup: workbench-approvers
  hooks:
    bindAddress: ":8090"
    callbackUrl: http://workbench-hooks.$NAMESPACE.svc.cluster.local:8090/hooks/a2a
    pushIssuer: $PUSH_ISSUER
    usageSecretFile: /var/run/secrets/workbench/usage-secret
  production:
    # Promotions are recorded but nothing is deployed until a production
    # project is configured.
    deployer: log
$(platform_config)
V
  helm upgrade --install workbench "$ROOT/deploy/helm/workbench" -n "$NAMESPACE" -f "$STATE/workbench-values.yaml" \
    --set-file routingRules="$ROOT/deploy/routing/rules.yaml"

  say "pgvector in kagent's bundled PostgreSQL (lessons, ADR 0011)"
  # A cluster installed before the pgvector image: move the database to it
  # now (the same PostgreSQL major version, so the data directory carries
  # over), before the grants install the extension. kagent install sets the
  # same image from now on.
  local dbimage
  dbimage=$(kubectl -n "$NAMESPACE" get deploy kagent-postgresql -o jsonpath='{.spec.template.spec.containers[?(@.name=="postgresql")].image}' 2>/dev/null || true)
  if [[ -n $dbimage && $dbimage != "$BUNDLED_POSTGRES_IMAGE" ]]; then
    echo "  $dbimage -> $BUNDLED_POSTGRES_IMAGE"
    db_recreate
    kubectl -n "$NAMESPACE" set image deploy/kagent-postgresql "*=$BUNDLED_POSTGRES_IMAGE" >/dev/null
    kubectl -n "$NAMESPACE" rollout status deploy/kagent-postgresql --timeout 10m
  else
    echo "  ${dbimage:-no bundled database found}"
  fi

  say "Database grants for Workbench's schema"
  local pg; pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database --field-selector=status.phase=Running -o name 2>/dev/null | head -1)
  [[ -n $pg ]] || pg=$(kubectl -n "$NAMESPACE" get pod --field-selector=status.phase=Running -o name | grep postgresql | head -1)
  [[ -n $pg ]] || die "cannot find kagent's bundled PostgreSQL pod"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
    < "$ROOT/deploy/database/grants.sql"

  say "kagent's chart with the Workbench overlay"
  cat > "$STATE/kagent-workbench.yaml" <<V
controller:
  image: {registry: "${REGION}-docker.pkg.dev", repository: "${PROJECT_ID}/workbench/workbench-server", tag: "$TAG"}
  serviceAccount: {annotations: {$( [[ -n $PLATFORM ]] && printf 'iam.gke.io/gcp-service-account: %s' "$SERVER_GSA" )}}
config:
  push: {issuer: $PUSH_ISSUER, allowHttp: true, allowPrivateNetworks: true}
ui: {externalUrl: ""}
V
  kagent_install "$ROOT/deploy/helm/values-workbench.yaml,$STATE/kagent-workbench.yaml"
  bash_off_check
  # kagent install puts Substrate's credential policy back to kagent alone;
  # crews' bots need theirs to call the model gateway.
  say "Crews' credential access (Substrate's credential provider)"
  crew_credential_policy
  # The server reads its configuration at start, and kagent's chart does not
  # restart it when Workbench's ConfigMap changes. Record the configuration's
  # hash on the pod template: a changed hash rolls the pods, and the cluster,
  # not a runner's state, remembers what the running pods were started with.
  local sum cur
  sum=$(kubectl -n "$NAMESPACE" get configmap workbench-config -o jsonpath='{.data}' | openssl dgst -sha256 | awk '{print $NF}')
  cur=$(kubectl -n "$NAMESPACE" get deploy kagent-controller -o jsonpath='{.spec.template.metadata.annotations.workbench\.dev/config-sha256}')
  if [[ $cur != "$sum" ]]; then
    echo "  Workbench's configuration changed; restarting the server"
    kubectl -n "$NAMESPACE" patch deploy kagent-controller --type merge \
      -p "{\"spec\":{\"template\":{\"metadata\":{\"annotations\":{\"workbench.dev/config-sha256\":\"$sum\"}}}}}" >/dev/null
  fi
  kubectl -n "$NAMESPACE" rollout status deploy -l app.kubernetes.io/component=controller --timeout 10m
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "REVOKE UPDATE, DELETE, TRUNCATE ON workbench.audit_event FROM kagent_readwrite"' || true
  [[ -z $PLATFORM ]] || kubectl -n "$NAMESPACE" rollout status deploy/workbench-ingest --timeout 5m
  echo "Workbench is running in place of kagent's controller."
  [[ -z $PLATFORM ]] || platform_notes
}

phase_smoke() {
  kubeconfig
  deploy_hold
  load_exposure
  [[ -z $EXPOSED ]] || die "the cluster is public, so the smoke test's issuer is off (ADR 0005); run up.sh unexpose first"
  say "Smoke test agent"
  local cp
  cp=$(kubectl -n "$NAMESPACE" get configmap kagent-controller -o jsonpath='{.data.controller\.yaml}' |
    python3 -c 'import sys,yaml; print(yaml.safe_load(sys.stdin)["runtimeDefaults"]["controlPlaneUrl"].rstrip("/"))')
  NAMESPACE=$NAMESPACE MOCKLLM_IMAGE="$REGISTRY/workbench-mockllm:$TAG" CONTROL_PLANE_URL=$cp \
    python3 -c 'import os,string,sys; print(string.Template(sys.stdin.read()).substitute(os.environ))' \
    < "$ROOT/deploy/smoke/smoke.yaml.tmpl" | kubectl apply -f -
  kubectl -n "$NAMESPACE" rollout status deploy/workbench-mockllm --timeout 5m
  kubectl -n "$NAMESPACE" wait agent/workbench-smoke --for=condition=Ready --timeout 5m

  say "Running the smoke test through a port-forward"
  kubectl -n "$NAMESPACE" port-forward svc/kagent-controller 18083:8083 >/dev/null 2>&1 &
  local pf=$!; trap 'kill $pf 2>/dev/null' RETURN
  sleep 3
  if ! (cd "$ROOT/server" && go run ./cmd/workbench-smoke run -api http://localhost:18083 \
    -agent "$NAMESPACE/workbench-smoke" -key "$STATE/secrets/smoke/signing-key.json" -issuer "$SMOKE_ISSUER"); then
    say "Smoke test failed; recent controller warnings and errors"
    kubectl -n "$NAMESPACE" logs deploy/kagent-controller --all-containers --since=15m 2>&1 |
      grep -iE 'level=(warn|error)|"level":"(warn|error)"|panic' | tail -60 >&2 || true
    kubectl -n "$NAMESPACE" logs deploy/workbench-mockllm --tail=40 >&2 || true
    return 1
  fi
}

# smoke_api runs workbench-smoke against the controller through a
# port-forward. The first argument is the subcommand.
smoke_api() {
  kubectl -n "$NAMESPACE" port-forward svc/kagent-controller 18083:8083 >/dev/null 2>&1 &
  local pf=$! rc=0
  sleep 3
  (cd "$ROOT/server" && go run ./cmd/workbench-smoke "$@" -api http://localhost:18083 \
    -key "$STATE/secrets/smoke/signing-key.json" -issuer "$SMOKE_ISSUER") || rc=$?
  kill $pf 2>/dev/null || true
  return $rc
}

# The platform agents' and crews' default model: the first of these that
# answers through the gateway. gemini-3.8-flash is the model list's default
# (plan P0.10); the preview the agents ran on before stays last, so a
# project where the newer ones do not answer keeps working.
GEMINI_CANDIDATES=${GEMINI_CANDIDATES:-"gemini-3.8-flash gemini-3.5-flash-lite gemini-3-flash-preview"}
# The organisation's model list (ADR 0019 decision 2; plan P0.10): the
# gateway aliases deploy/model/models.yaml names, or MODEL_LIST for one
# deploy. The model phase writes a ModelConfig workbench-model-<alias> in
# kagent's namespace for each that answers through the gateway; the
# workbench phase gives those to the server (crews.liteLLM.models), which
# writes one in every crew's namespace and offers them on the bot form.
MODEL_LIST=${MODEL_LIST:-$(sed -n 's/^  - name: *//p' "$ROOT/deploy/model/models.yaml" | paste -sd' ')}
MODEL_LIST_LABEL=workbench.dev/model-list
# The direct Vertex AI API key agents used before phase 0 (ADR 0019). The
# model phase revokes it: provider credentials live only in the gateway.
VERTEX_KEY_NAME=workbench-vertex-key

# revoke_keys deletes every API key with the given display name. Key
# operations never print their result: gcloud's includes the key string.
api_key_force_delete() {
  local code
  code=$(curl -s -o "$STATE/apikey-delete.json" -w '%{http_code}' -X DELETE \
    -H "Authorization: Bearer $(gcloud auth print-access-token)" \
    "https://apikeys.googleapis.com/v2/$1?checkExistingUsage=SKIP")
  if [[ $code != 200 ]]; then
    echo "  force delete: HTTP $code $(grep -vi keystring "$STATE/apikey-delete.json" | head -c 400 | tr '\n' ' ')" >&2
    rm -f "$STATE/apikey-delete.json"
    return 1
  fi
  rm -f "$STATE/apikey-delete.json"
}

revoke_keys() {
  local name names
  names=$(gc services api-keys list --filter "displayName=$1" --format 'value(name)' 2>"$STATE/apikey.err") || {
    grep -vi keystring "$STATE/apikey.err" >&2; die "cannot list API keys named $1"
  }
  for name in $names; do
    if gc services api-keys delete "$name" --format none 2>"$STATE/apikey.err"; then
      echo "  revoked API key $name ($1)"
    elif grep -q APIKEYS_DELETE_INCOMPATIBLE_WITH_USAGE "$STATE/apikey.err" && api_key_force_delete "$name"; then
      # Google refuses to delete a key used in the last week unless told to
      # skip that check; a key being revoked is exactly that case.
      echo "  revoked API key $name ($1), overriding the recent-usage check"
    else
      grep -vi keystring "$STATE/apikey.err" >&2
      die "cannot revoke API key $name ($1)"
    fi
  done
  rm -f "$STATE/apikey.err"
}

phase_model() {
  kubeconfig
  deploy_hold
  mkdir -p "$STATE/secrets"
  gateway_running || die "the model gateway is not running. Agents' model calls go through it (ADR 0019,
  phase 0): run up.sh gateway (after workbench), then model again."

  say "The platform agents' model gateway key ($AGENTS_KEY_ALIAS, attributed to Workbench)"
  agents_gateway_key

  if [[ -z ${GEMINI_MODEL:-} ]]; then
    local m try
    for try in 1 2 3; do
      for m in $GEMINI_CANDIDATES; do
        if gateway_answers "$m"; then GEMINI_MODEL=$m; break 2; fi
      done
      sleep 20
    done
    [[ -n ${GEMINI_MODEL:-} ]] || die "none of [$GEMINI_CANDIDATES] answered through the model gateway (errors above);
  set GEMINI_MODEL to an alias in agents/model-gateway/litellm-config.yaml"
  else
    gateway_answers "$GEMINI_MODEL" || die "$GEMINI_MODEL did not answer through the model gateway (error above)"
  fi
  echo "  using $GEMINI_MODEL"

  say "Model and check agent"
  render_agents_model
  render_model_list
  if ! kubectl -n "$NAMESPACE" wait agent/workbench-gemini-check --for=condition=Ready --timeout 5m; then
    say "The check agent is not Ready; its status"
    local kind
    for kind in modelconfig/workbench-gemini agenttemplate/workbench-gemini-check agent/workbench-gemini-check; do
      echo "--- $kind" >&2
      kubectl -n "$NAMESPACE" get "$kind" -o jsonpath='{.status}' >&2 || true; echo >&2
    done
    return 1
  fi

  # An earlier version created a Gemini API key, whose gcloud output put the
  # key in a job log; a later one bound a Vertex AI API key to the
  # workbench-vertex service account for the agents. Neither is used now.
  # They are kept until REVOKE_DIRECT_KEYS=1, so a rollback to the direct
  # ModelConfig still works; revoke them once the gateway has run for a while.
  if [[ ${REVOKE_DIRECT_KEYS:-} == 1 ]]; then
    say "The direct Vertex AI keys agents used before (revoked: provider keys stay in the gateway)"
    gc services enable apikeys.googleapis.com >/dev/null
    revoke_keys workbench-gemini
    revoke_keys "$VERTEX_KEY_NAME"
    rm -f "$STATE/secrets/gemini-api-key" "$STATE/secrets/vertex-api-key"
    kubectl -n "$NAMESPACE" delete secret workbench-gemini workbench-vertex --ignore-not-found >/dev/null
  else
    say "The direct Vertex AI keys agents used before"
    echo "  kept for a rollback; nothing uses them now. Run the model phase with REVOKE_DIRECT_KEYS=1 to revoke them."
  fi

  load_exposure
  if [[ -n $EXPOSED ]]; then
    echo "The cluster is public, so the test issuer is off; try the model at https://$EXPOSE_HOST instead."
    return 0
  fi
  say "Real-model check"
  if ! smoke_api chat -agent "$NAMESPACE/workbench-gemini-check"; then
    say "Real-model check failed; recent controller and gateway warnings and errors"
    kubectl -n "$NAMESPACE" logs deploy/kagent-controller --all-containers --since=15m 2>&1 |
      grep -iE 'level=(warn|error)|"level":"(warn|error)"|panic|gemini|credential' | grep -v remotemcpserver | tail -60 >&2 || true
    kubectl -n workbench-system logs deploy/model-gateway -c litellm --since=15m 2>&1 |
      grep -iE 'error|exceeded|denied' | cut -c1-300 | tail -20 >&2 || true
    return 1
  fi
}

# --- Crews, ingestion, audit export, Library, lessons, Teams (ADRs 0007-0016)
# up.sh platform makes the Google Cloud resources the server's newer parts
# use, and up.sh gateway runs the model gateway. Each records what it made
# in the private state directory; up.sh workbench then configures exactly
# what exists, so a cluster without them keeps working as before.
SERVER_GSA="workbench-server@${PROJECT_ID}.iam.gserviceaccount.com"
VERIFIER_GSA="wb-verifier@${PROJECT_ID}.iam.gserviceaccount.com"
WORK_TOPIC=workbench-work-items
WORK_SUBSCRIPTION=workbench-work-items-consumer
WORK_DEAD_LETTER=workbench-work-items-dead
AUDIT_DATASET=${AUDIT_DATASET:-workbench_audit}
AUDIT_TABLE=${AUDIT_TABLE:-events}
LIBRARY_REPOSITORY=workbench-library
PLATFORM_ENV="$STATE/secrets/platform.env"
TEAMS_ENV="$STATE/secrets/teams.env"
GATEWAY_URL="http://model-gateway.workbench-system.svc.cluster.local:4000"
# LiteLLM's image that runs as a non-root user. Pin a tested digest with
# LITELLM_IMAGE=ghcr.io/berriai/litellm-non_root@sha256:...
LITELLM_IMAGE=${LITELLM_IMAGE:-ghcr.io/berriai/litellm-non_root:main-stable}
LESSONS_EMBEDDING_MODEL=text-embedding-005
# gemini-2.5-flash is not served in this project (gateway-models: 404).
LESSONS_CHAT_MODEL=gemini-3.5-flash-lite
# BOT_HIDDEN_MODELS are gateway aliases the bot form's model list leaves
# out: the gateway lists them, but Vertex refuses them here (gateway-models
# shows 404 for gemini-2.5-flash in this project, and 429 for
# claude-opus-5-5 until Claude quota is granted). Drop an alias from the
# list to offer it again; set it empty to hide none. With a model list
# (MODEL_LIST) the form offers only the list and the default anyway.
BOT_HIDDEN_MODELS=${BOT_HIDDEN_MODELS-claude-opus-5-5, gemini-2.5-flash}
# Phase 0 of ADR 0019: every agent's ModelConfig calls the gateway's
# OpenAI-compatible API with a key Workbench can attribute. Workbench's own
# keys name Workbench as the person (identity.SystemPrincipal), so their
# calls are metered; crews' keys are the server's (crews.liteLLM).
GATEWAY_AGENT_URL="$GATEWAY_URL/v1"
WORKBENCH_PRINCIPAL=workbench-system
AGENTS_KEY_ALIAS=workbench-agents
AGENTS_KEY_SECRET=workbench-gateway-key
LESSONS_KEY_ALIAS=workbench:lessons
AGENTS_BUDGET_USD=${AGENTS_BUDGET_USD:-100}
CREW_DEFAULT_BUDGET_USD=${CREW_DEFAULT_BUDGET_USD:-20}
LESSONS_BUDGET_USD=${LESSONS_BUDGET_USD:-none}
ROTATE_GATEWAY_KEYS=${ROTATE_GATEWAY_KEYS:-}
# integration-key derives each integration's webhook secret (ADR 0017);
# the receivers and the server both read it.
INGEST_SECRETS=(gitlab-token jira-secret cloudmonitoring-token grafana-secret integration-key)
PLATFORM=
TEAMS=

# --- Model gateway keys (ADR 0019, phase 0) ---------------------------------
# gateway_running reports whether the model gateway has a Ready pod.
gateway_running() {
  local ready
  ready=$(kubectl -n workbench-system get deploy model-gateway -o jsonpath='{.status.readyReplicas}' 2>/dev/null || true)
  [[ ${ready:-0} -ge 1 ]]
}

# usd_budget checks a budget setting: US dollars, or "none".
usd_budget() {
  [[ $2 == none || $2 =~ ^[0-9]+(\.[0-9]{1,2})?$ ]] || die "$1 must be US dollars (such as 100 or 12.50) or none, not '$2'"
}

usd_budget AGENTS_BUDGET_USD "$AGENTS_BUDGET_USD"
usd_budget CREW_DEFAULT_BUDGET_USD "$CREW_DEFAULT_BUDGET_USD"
usd_budget LESSONS_BUDGET_USD "$LESSONS_BUDGET_USD"

# usd_cents prints a dollar amount in cents.
usd_cents() { python3 -c 'import sys; print(round(float(sys.argv[1]) * 100))' "$1"; }

# mask hides a value in GitHub Actions logs.
mask() { [[ -z ${GITHUB_ACTIONS:-} || -z $1 ]] || echo "::add-mask::$1"; }

# The gateway's key API, run inside its pod with its master key, so neither
# the master key nor a virtual key is ever on a command line or in a log.
# It reads a request on stdin and keeps the key it names (setting its
# metadata, models and monthly budget), or issues a new one under the alias,
# revoking any earlier key with it, when there is none, the gateway does not
# know it, or rotation is asked. It prints "kept", or "new" and the key.
GATEWAY_KEY_PY='
import json, os, sys, urllib.error, urllib.request
req = json.load(sys.stdin)
def call(path, body):
    r = urllib.request.Request("http://127.0.0.1:4000" + path, json.dumps(body).encode(), method="POST",
        headers={"Authorization": "Bearer " + os.environ["LITELLM_MASTER_KEY"], "Content-Type": "application/json"})
    with urllib.request.urlopen(r, timeout=30) as resp:
        return json.load(resp)
fields = {"metadata": req["metadata"], "max_budget": req["budget"], "budget_duration": "1mo"}
if req["models"]:
    fields["models"] = req["models"]
if req["key"] and not req["rotate"]:
    try:
        call("/key/update", dict(fields, key=req["key"]))
        print("kept")
        sys.exit(0)
    except urllib.error.HTTPError as e:
        if e.code != 404:
            sys.exit("cannot update gateway key %s: HTTP %d" % (req["alias"], e.code))
try:
    call("/key/delete", {"key_aliases": [req["alias"]]})
except urllib.error.HTTPError:
    pass
try:
    out = call("/key/generate", dict(fields, key_alias=req["alias"]))
except urllib.error.HTTPError as e:
    sys.exit("cannot issue gateway key %s: HTTP %d" % (req["alias"], e.code))
print("new")
print(out["key"])
'

# gateway_key ALIAS BUDGET_USD METADATA_JSON MODELS KEYFILE keeps the key in
# KEYFILE (empty or missing: none yet) in line, or writes a new one there.
# MODELS is a space- or comma-separated list of gateway aliases the key may
# call (empty: any). Sets GATEWAY_KEY_STATE to kept or new.
# gateway_ready waits for the model gateway's pod to be running before a
# kubectl exec into it: after deploy_hold wakes a paused cluster the nodes are
# Ready a little before the gateway's container has started ("container not
# found"). Returns at once when it is already up.
gateway_ready() {
  kubectl -n workbench-system rollout status deploy/model-gateway --timeout 10m >/dev/null ||
    die "the model gateway is not running (up.sh gateway-check shows why)"
}

gateway_key() {
  local alias=$1 budget=$2 meta=$3 models=$4 keyfile=$5 req out shown
  usd_budget "the budget for $alias" "$budget"
  models=$(tr ', ' '\n\n' <<<"$models" | grep -v '^$' | sort -u | paste -sd' ' || true)
  shown="no budget"
  [[ $budget == none ]] || shown="a budget of \$$budget a month"
  [[ -s $keyfile ]] && mask "$(<"$keyfile")"
  req=$(mktemp "$STATE/carry.XXXXXX"); out=$(mktemp "$STATE/carry.XXXXXX")
  chmod 600 "$req" "$out"
  python3 -c '
import json, re, sys
alias, budget, meta, models, rotate, keyfile = sys.argv[1:]
try:
    key = open(keyfile).read().strip()
except OSError:
    key = ""
json.dump({"alias": alias, "key": key, "rotate": bool(rotate), "metadata": json.loads(meta),
           "budget": None if budget == "none" else float(budget),
           "models": sorted({m for m in re.split(r"[\s,]+", models) if m})}, sys.stdout)' \
    "$alias" "$budget" "$meta" "$models" "$ROTATE_GATEWAY_KEYS" "$keyfile" > "$req"
  gateway_ready
  if ! kubectl -n workbench-system exec -i deploy/model-gateway -c litellm -- python3 -c "$GATEWAY_KEY_PY" < "$req" > "$out"; then
    rm -f "$req" "$out"
    die "the model gateway did not keep or issue key $alias (error above)"
  fi
  rm -f "$req"
  GATEWAY_KEY_STATE=$(head -1 "$out")
  case $GATEWAY_KEY_STATE in
    kept) echo "  $alias: kept, with $shown; models: ${models:-any}" ;;
    new)
      (umask 077; sed -n 2p "$out" | tr -d '\n' > "$keyfile")
      mask "$(<"$keyfile")"
      echo "  $alias: issued a new key, with $shown; models: ${models:-any}" ;;
    *) rm -f "$out"; die "unexpected answer from the gateway for key $alias" ;;
  esac
  rm -f "$out"
}

# read_key_secret NAMESPACE SECRET FIELD FILE writes a key Secret's value
# to FILE (empty when there is none) without printing it.
read_key_secret() {
  (umask 077; kubectl -n "$1" get secret "$2" -o go-template="{{index .data \"$3\" | base64decode}}" > "$4" 2>/dev/null) || : > "$4"
  [[ $(<"$4") != "<no value>" ]] || : > "$4"
  [[ -s $4 ]] && mask "$(<"$4")"
  return 0
}

# agents_gateway_key keeps the platform agents' key (the builder, its
# helpers and the check agent, through ModelConfig workbench-gemini) in the
# Secret AGENTS_KEY_SECRET in line: Workbench pays, AGENTS_BUDGET_USD a month.
agents_gateway_key() {
  local f current
  f=$(mktemp "$STATE/carry.XXXXXX"); chmod 600 "$f"
  read_key_secret "$NAMESPACE" "$AGENTS_KEY_SECRET" api-key "$f"
  current=$(agents_model)
  gateway_key "$AGENTS_KEY_ALIAS" "$AGENTS_BUDGET_USD" \
    "{\"person_id\": \"$WORKBENCH_PRINCIPAL\", \"workbench\": \"agents\"}" \
    "$GEMINI_CANDIDATES $MODEL_LIST ${GEMINI_MODEL:-} $current" "$f"
  if [[ $GATEWAY_KEY_STATE == new ]]; then
    kubectl -n "$NAMESPACE" create secret generic "$AGENTS_KEY_SECRET" --from-file=api-key="$f" \
      --dry-run=client -o yaml | kubectl apply -f - >/dev/null
    echo "  wrote it to $NAMESPACE/$AGENTS_KEY_SECRET"
  fi
  rm -f "$f"
}

# gateway_answers MODEL asks MODEL for one word through the gateway with the
# platform agents' key, which proves the key, the alias and Vertex AI.
gateway_answers() {
  local f rc=0
  f=$(mktemp "$STATE/carry.XXXXXX"); chmod 600 "$f"
  read_key_secret "$NAMESPACE" "$AGENTS_KEY_SECRET" api-key "$f"
  gateway_ready
  kubectl -n workbench-system exec -i deploy/model-gateway -c litellm -- python3 -c '
import json, sys, urllib.error, urllib.request
key = sys.stdin.read().strip()
req = urllib.request.Request("http://127.0.0.1:4000/v1/chat/completions", json.dumps({"model": sys.argv[1],
    "messages": [{"role": "user", "content": "Reply with OK."}]}).encode(), method="POST",
    headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"})
try:
    with urllib.request.urlopen(req, timeout=120) as r:
        json.load(r)
    print("  %s answers through the gateway" % sys.argv[1])
except urllib.error.HTTPError as e:
    body = e.read()[:300].decode("utf-8", "replace").replace("\n", " ")
    sys.exit("  %s: HTTP %d %s" % (sys.argv[1], e.code, body))' "$1" < "$f" || rc=$?
  rm -f "$f"
  return $rc
}

# render_agents_model applies ModelConfig workbench-gemini (through the
# gateway) and the check agent.
render_agents_model() {
  NAMESPACE=$NAMESPACE GEMINI_MODEL=$GEMINI_MODEL GATEWAY_AGENT_URL=$GATEWAY_AGENT_URL AGENTS_KEY_SECRET=$AGENTS_KEY_SECRET \
    python3 -c 'import os,string,sys; print(string.Template(sys.stdin.read()).substitute(os.environ))' \
    < "$ROOT/deploy/model/gemini.yaml.tmpl" | kubectl apply -f -
}

# model_config_name is the ModelConfig that calls a gateway alias, named as
# the server names a crew's (crew.ModelConfigName): workbench-model-<alias>,
# lowercased, anything but letters, digits, dots and dashes made a dash.
model_config_name() {
  local n; n=$(tr '[:upper:]' '[:lower:]' <<<"$1" | sed -E 's/[^a-z0-9.-]/-/g; s/^[-.]+//; s/[-.]+$//')
  echo "workbench-model-$n"
}

# render_model_list writes a ModelConfig in kagent's namespace for each
# model on the organisation's list that answers through the gateway, with
# the platform agents' key, and removes the ones for aliases no longer on
# the list unless an AgentTemplate there still names one. An alias that
# does not answer gets no ModelConfig and is not offered: it joins once
# Vertex AI serves it to this project (up.sh vertex-models).
render_model_list() {
  local m name served= have
  say "The model list ($MODEL_LIST)"
  for m in $MODEL_LIST; do
    if ! gateway_answers "$m"; then
      echo "  $m is left off: it did not answer (error above)"
      continue
    fi
    name=$(model_config_name "$m")
    served+=" $name"
    kubectl apply -f - >/dev/null <<MODELCONFIG
apiVersion: api.kagent.dev/v1alpha3
kind: ModelConfig
metadata:
  name: $name
  namespace: $NAMESPACE
  labels:
    app.kubernetes.io/part-of: workbench
    workbench.dev/metering: gateway
    $MODEL_LIST_LABEL: "true"
spec:
  provider: OpenAI
  model: $m
  apiKeySecret: $AGENTS_KEY_SECRET
  apiKeySecretKey: api-key
  openAI:
    baseUrl: $GATEWAY_AGENT_URL
MODELCONFIG
    echo "  modelconfig $NAMESPACE/$name calls $m"
  done
  [[ -n $served ]] || die "no model on the list answered through the model gateway (errors above)"
  for have in $(kubectl -n "$NAMESPACE" get modelconfig -l "$MODEL_LIST_LABEL=true" -o jsonpath='{.items[*].metadata.name}'); do
    [[ " $served " == *" $have "* ]] && continue
    if kubectl -n "$NAMESPACE" get agenttemplates -o jsonpath='{.items[*].spec.modelConfig.name}' | tr ' ' '\n' | grep -qx "$have"; then
      echo "  modelconfig $NAMESPACE/$have is off the list but an AgentTemplate names it: kept"
    else
      kubectl -n "$NAMESPACE" delete modelconfig "$have" >/dev/null
      echo "  modelconfig $NAMESPACE/$have removed: off the list, or it no longer answers"
    fi
  done
}

# model_list is the organisation's model list as deployed: the aliases of
# the ModelConfigs render_model_list wrote, comma-separated.
model_list() {
  kubectl -n "$NAMESPACE" get modelconfig -l "$MODEL_LIST_LABEL=true" \
    -o jsonpath='{range .items[*]}{.spec.model}{"\n"}{end}' 2>/dev/null | sort -u | paste -sd, | sed 's/,/, /g' || true
}

# agents_model is the gateway alias ModelConfig workbench-gemini calls, or
# nothing when it does not go through the gateway (or does not exist).
agents_model() {
  kubectl -n "$NAMESPACE" get modelconfig -l workbench.dev/metering=gateway \
    -o jsonpath='{range .items[?(@.metadata.name=="workbench-gemini")]}{.spec.model}{end}' 2>/dev/null || true
}

# crew_agent_model is the gateway alias crews' ModelConfigs use: the
# platform agents' model, else the lessons' chat model, which the gateway
# always serves.
crew_agent_model() {
  local m; m=$(agents_model)
  echo "${CREW_AGENT_MODEL:-${m:-$LESSONS_CHAT_MODEL}}"
}


# wi_principal names a Kubernetes service account's own Workload Identity
# principal, for granting Google roles to it directly.
wi_principal() {
  local number
  number=$(gc projects describe "$PROJECT_ID" --format 'value(projectNumber)')
  echo "principal://iam.googleapis.com/projects/$number/locations/global/workloadIdentityPools/$PROJECT_ID.svc.id.goog/subject/ns/$1/sa/$2"
}

# controller_ksa is the Kubernetes service account kagent's controller, and
# so the Workbench server, runs as.
controller_ksa() {
  local sa
  sa=$(kubectl -n "$NAMESPACE" get deploy kagent-controller -o jsonpath='{.spec.template.spec.serviceAccountName}' 2>/dev/null || true)
  echo "${sa:-kagent-controller}"
}

load_platform() {
  PLATFORM=
  local given=${CREW_PROJECT:-}
  if [[ -s $PLATFORM_ENV ]]; then
    # shellcheck disable=SC1090
    source "$PLATFORM_ENV"
    PLATFORM=1
  fi
  # A project given now wins over the one recorded by an earlier run.
  CREW_PROJECT=${given:-${CREW_PROJECT:-$PROJECT_ID}}
  if [[ -s $STATE/secrets/gitlab.env ]]; then
    # shellcheck disable=SC1091
    source "$STATE/secrets/gitlab.env"
  fi
}

# load_teams keeps the Teams bot's IDs (not secret) given once, as
# TEAMS_BOT_APP_ID and TEAMS_TENANT_ID; its password comes from the deploy
# environment (TEAMS_APP_PASSWORD) or stays in the cluster.
load_teams() {
  TEAMS=
  if [[ -n ${TEAMS_BOT_APP_ID:-} && -n ${TEAMS_TENANT_ID:-} ]]; then
    mkdir -p "$STATE/secrets"
    (umask 077; printf 'TEAMS_BOT_APP_ID=%q\nTEAMS_TENANT_ID=%q\n' "$TEAMS_BOT_APP_ID" "$TEAMS_TENANT_ID" > "$TEAMS_ENV")
  fi
  if [[ -s $TEAMS_ENV ]]; then
    # shellcheck disable=SC1090
    source "$TEAMS_ENV"
    TEAMS=1
  fi
}

# carry_secret writes a credential up.sh does not keep to $CARRY/$1: from
# the environment variable named $2 if it is set, otherwise from the same
# key of the cluster's workbench-secrets. It fails when neither has it.
carry_secret() {
  local key=$1 var=$2 out="$CARRY/$1"
  if [[ -n ${!var:-} ]]; then
    [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::${!var}"
    (umask 077; printf '%s' "${!var}" > "$out")
  else
    (umask 077; kubectl -n "$NAMESPACE" get secret workbench-secrets -o go-template="{{index .data \"$key\" | base64decode}}" \
      > "$out" 2>/dev/null) || true
    [[ $(<"$out") != "<no value>" ]] || : > "$out"
  fi
  [[ -s $out ]]
}

# platform_secrets adds the newer parts' credentials to SECRET_ARGS (for
# workbench-secrets) and writes the ingest receivers' own Secret.
platform_secrets() {
  local secrets="$STATE/secrets"
  SECRET_ARGS=()
  HAVE_GATEWAY='' HAVE_LESSONS_KEY='' HAVE_IMAGE_KEY='' HAVE_GITOPS='' HAVE_TEAMS_PASSWORD='' HAVE_JIRA_POLL=''
  if [[ -s $secrets/litellm-master-key ]]; then
    SECRET_ARGS+=(--from-file=litellm-master-key="$secrets/litellm-master-key"); HAVE_GATEWAY=1
  fi
  if [[ -s $secrets/gateway-key ]]; then
    SECRET_ARGS+=(--from-file=gateway-key="$secrets/gateway-key"); HAVE_LESSONS_KEY=1
  fi
  # The Designer's image key (plan P0.14), under the gateway's image-spend
  # team; written by up.sh image-spend, so images stay off until it runs.
  if [[ -s $secrets/image-key ]]; then
    SECRET_ARGS+=(--from-file=image-key="$secrets/image-key"); HAVE_IMAGE_KEY=1
  fi
  if [[ -n $PLATFORM && -n ${GITLAB_GITOPS_PROJECT:-} ]] && carry_secret gitops-token GITLAB_TOKEN; then
    SECRET_ARGS+=(--from-file=gitops-token="$CARRY/gitops-token"); HAVE_GITOPS=1
  fi
  if [[ -n $TEAMS ]] && carry_secret teams-app-password TEAMS_APP_PASSWORD; then
    SECRET_ARGS+=(--from-file=teams-app-password="$CARRY/teams-app-password"); HAVE_TEAMS_PASSWORD=1
  fi
  [[ -z $TEAMS || -n $HAVE_TEAMS_PASSWORD ]] || die "the Teams bot needs TEAMS_APP_PASSWORD (its client secret) once"
  if [[ -n $PLATFORM && -n ${JIRA_BASE_URL:-} && -n ${JIRA_USER:-} && -n ${JIRA_POLL_JQL:-} ]] &&
    carry_secret ingest-jira-token JIRA_TOKEN; then
    SECRET_ARGS+=(--from-file=ingest-jira-token="$CARRY/ingest-jira-token"); HAVE_JIRA_POLL=1
  fi
  [[ -n $PLATFORM ]] || return 0
  # Each source's webhook secret, generated once; configure them at the
  # sources (up.sh prints where).
  local name args=()
  mkdir -p "$secrets/ingest"; chmod 700 "$secrets/ingest"
  for name in "${INGEST_SECRETS[@]}"; do
    if secret_missing "$secrets/ingest/$name" "$NAMESPACE" workbench-ingest "$name"; then
      (umask 077; printf '%s' "$(openssl rand -hex 32)" > "$secrets/ingest/$name")
    fi
    args+=(--from-file="$name=$secrets/ingest/$name")
  done
  kubectl -n "$NAMESPACE" create secret generic workbench-ingest --dry-run=client -o yaml "${args[@]}" | kubectl apply -f -
}

# preview_host is the preview proxy's own host (requirement 32), or nothing
# when it is off. It needs the public host (expose) and the server's Google
# identity (platform), which passes IAP in front of the test versions.
# sslip.io answers for any name ending in the address, so "preview." in
# front of Workbench's host reaches the same load balancer and needs no DNS
# of its own; it is still a different origin, which is what framing needs.
# A Google-managed certificate cannot be a wildcard, so every app shares
# this one host (a browser shows one app's preview at a time); a host per
# app needs a domain with wildcard DNS and a wildcard certificate.
preview_host() {
  [[ -n ${EXPOSED:-} && -n ${PLATFORM:-} && -n ${EXPOSE_HOST:-} ]] || return 0
  printf 'preview.%s' "$EXPOSE_HOST"
}

# chart_platform_values are the Workbench chart's values for the newer parts.
chart_platform_values() {
  [[ -z $(preview_host) ]] || printf 'preview: {enabled: true, host: %s}\n' "$(preview_host)"
  if [[ -n $PLATFORM ]]; then
    cat <<W
ingest:
  enabled: true
  image: $REGISTRY/workbench-ingest:$TAG
$( [[ -n $EXPOSED ]] && printf '  gke: {securityPolicy: workbench-ingest}\n' )
crews: {rbac: true}
W
  fi
  [[ -z $TEAMS ]] || printf 'messaging: {enabled: true}\n'
  [[ -z $(connector_repos) ]] || printf 'connectors: {drafts: {enabled: true}}\n'
}

# setup_browser_on is true when the guided setup browser (ADR 0022, phase 2)
# is on: SETUP_BROWSER=on, with crews on. Set it only once the cluster
# enforces NetworkPolicy (Calico): the chart's setup-browser rules render
# with it, and are all that keeps a browser off the cluster's network.
setup_browser_on() {
  [[ -n $PLATFORM && ${SETUP_BROWSER:-} == on ]]
}

# setup_browser_image NAME is the image NAME this deploy built, pinned by
# digest, so a later push of the tag cannot change what the setup browser
# or its egress proxy run.
setup_browser_image() {
  local digest
  digest=$(gc artifacts docker images describe "$REGISTRY/$1:$TAG" --format 'value(image_summary.digest)' 2>/dev/null || true)
  [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || die "no digest for $REGISTRY/$1:$TAG: build the images first"
  printf '%s@%s' "$REGISTRY/$1" "$digest"
}

# setup_browser_cluster_ranges reads `gcloud container clusters describe
# --format json` on stdin and prints, comma separated and quoted for a YAML
# list, the cluster's own ranges the egress proxy must never open: its API
# server's addresses (public ones too) and its pod and service ranges
# (GKE's default service range, 34.118.224.0/20, is public address space).
# (Marker lines for deploy/gcp/test_network_policy.sh.)
# BEGIN setup_browser_cluster_ranges
setup_browser_cluster_ranges() {
  python3 -c '
import ipaddress, json, sys
c = json.load(sys.stdin)
pcc = c.get("privateClusterConfig") or {}
ipe = ((c.get("controlPlaneEndpointsConfig") or {}).get("ipEndpointsConfig") or {})
iap = c.get("ipAllocationPolicy") or {}
seen, out = set(), []
def add(v):
    if not v:
        return
    try:
        n = ipaddress.ip_network(v, strict=False)
    except ValueError:
        return
    if n.version == 4 and str(n) not in seen:
        seen.add(str(n)); out.append(str(n))
endpoints = [c.get("endpoint"), pcc.get("privateEndpoint"), pcc.get("publicEndpoint"),
             ipe.get("privateEndpoint"), ipe.get("publicEndpoint")]
for e in endpoints:
    add(e)
if not out:
    sys.exit("the cluster has no API server address to block")
for r in (c.get("clusterIpv4Cidr"), c.get("servicesIpv4Cidr"), iap.get("clusterIpv4CidrBlock"),
          iap.get("servicesIpv4CidrBlock"), pcc.get("masterIpv4CidrBlock")):
    add(r)
print(",".join(json.dumps(r) for r in out))
'
}
# END setup_browser_cluster_ranges

# setup_browser_values are the chart's setupBrowser values: the egress
# proxy's image and the cluster's own ranges (empty while it is off).
setup_browser_values() {
  [[ -n ${SETUP_EGRESS_IMAGE:-} ]] || return 0
  printf 'setupBrowser:\n  egress: {image: %s}\n  extraBlockedRanges: [%s]\n' "$SETUP_EGRESS_IMAGE" "$SETUP_BROWSER_RANGES"
}

# setup_browser_sign_in_hosts is SETUP_BROWSER_SIGN_IN_HOSTS (comma
# separated: your company's sign-in hosts, exactly, such as sso.acme.example
# or acme.okta.com; a wildcard such as *.okta.com would let the browser reach
# every company's sign-in page) as a YAML list's items. The server checks
# each one.
setup_browser_sign_in_hosts() {
  local h out=() hosts
  IFS=, read -ra hosts <<<"${SETUP_BROWSER_SIGN_IN_HOSTS:-}"
  for h in "${hosts[@]}"; do
    h=${h// /}
    [[ -n $h ]] || continue
    [[ $h =~ ^(\*\.)?[A-Za-z0-9.-]+$ ]] || die "SETUP_BROWSER_SIGN_IN_HOSTS: $h is not a host name"
    out+=("\"$h\"")
  done
  local IFS=,
  printf '%s' "${out[*]}"
}

# connector_repos is set when connector test copies are on: both
# repositories named and crews on.
connector_repos() {
  [[ -n $PLATFORM && -n ${CONNECTOR_MR_REPOSITORY:-} && -n ${CONNECTOR_REPOSITORY:-} ]] && echo on
  return 0
}

# connector_registry makes the two connector repositories test copies and
# deploys run from, when connector test copies are on: CONNECTOR_REPOSITORY
# for default-branch builds, CONNECTOR_MR_REPOSITORY for merge requests'
# unreviewed builds, which are deleted after CONNECTOR_MR_KEEP_DAYS (7).
# The cluster's nodes pull the images, so each node pool's service account
# gets read access to both repositories and nothing else. Who may push is
# not set here: that is the connector projects' CI (scaffolds' IAM.md).
CONNECTOR_MR_KEEP_DAYS=${CONNECTOR_MR_KEEP_DAYS:-7}
connector_registry() {
  [[ -n $(connector_repos) ]] || return 0
  [[ $CONNECTOR_MR_REPOSITORY != "$CONNECTOR_REPOSITORY" ]] ||
    die "CONNECTOR_MR_REPOSITORY and CONNECTOR_REPOSITORY must differ: unreviewed builds go only to the first"
  [[ $CONNECTOR_MR_KEEP_DAYS =~ ^[1-9][0-9]*$ ]] || die "CONNECTOR_MR_KEEP_DAYS must be a whole number of days"
  say "Connector image repositories ($CONNECTOR_REPOSITORY, $CONNECTOR_MR_REPOSITORY)"
  gc services enable artifactregistry.googleapis.com >/dev/null
  local repo
  for repo in "$CONNECTOR_REPOSITORY:Connector images from reviewed default-branch builds" \
    "$CONNECTOR_MR_REPOSITORY:Connector images from unreviewed merge-request builds (kept $CONNECTOR_MR_KEEP_DAYS days)"; do
    gc artifacts repositories describe "${repo%%:*}" --location "$REGION" >/dev/null 2>&1 ||
      gc artifacts repositories create "${repo%%:*}" --location "$REGION" --repository-format docker \
        --description "${repo#*:}" >/dev/null
  done
  printf '[{"name":"delete-unreviewed","action":{"type":"Delete"},"condition":{"tagState":"any","olderThan":"%sd"}}]\n' \
    "$CONNECTOR_MR_KEEP_DAYS" > "$STATE/connector-mr-cleanup.json"
  gc artifacts repositories set-cleanup-policies "$CONNECTOR_MR_REPOSITORY" --location "$REGION" \
    --policy "$STATE/connector-mr-cleanup.json" --no-dry-run >/dev/null
  rm -f "$STATE/connector-mr-cleanup.json"
  local number sa sas=()
  number=$(gc projects describe "$PROJECT_ID" --format 'value(projectNumber)')
  while IFS= read -r sa; do
    [[ -z $sa || $sa == default ]] && sa="$number-compute@developer.gserviceaccount.com"
    [[ " ${sas[*]-} " == *" $sa "* ]] || sas+=("$sa")
  done < <(gc container node-pools list --cluster "$CLUSTER" --zone "$ZONE" --format 'value(config.serviceAccount)')
  [[ ${#sas[@]} -gt 0 ]] || die "no node pools found in $CLUSTER to let pull connector images"
  for sa in "${sas[@]}"; do
    for repo in "$CONNECTOR_REPOSITORY" "$CONNECTOR_MR_REPOSITORY"; do
      retry gc artifacts repositories add-iam-policy-binding "$repo" --location "$REGION" \
        --member "serviceAccount:$sa" --role roles/artifactregistry.reader --format none >/dev/null
    done
  done
  echo "  both repositories ready; unreviewed images deleted after $CONNECTOR_MR_KEEP_DAYS days; nodes may pull: ${sas[*]}"
}

# teams_issuer adds the linked Microsoft issuer Teams users present
# (deploy/teams/README.md), under config.identity.issuers.
teams_issuer() {
  [[ -n $TEAMS ]] || return 0
  cat <<W
      - kind: linked
        url: https://login.microsoftonline.com/$TEAMS_TENANT_ID/v2.0
        audiences: ["${TEAMS_LINK_AUDIENCE:-$TEAMS_BOT_APP_ID}"]
        subjectClaim: oid
        surface: teams
W
}

# platform_config is the Workbench configuration for what platform and
# gateway made, under config.
platform_config() {
  if [[ -n $(preview_host) ]]; then
    cat <<W
  # The preview proxy (requirement 32): test versions framed in the app,
  # from an origin and a listener of their own. Workbench (publicUrl) is
  # the only site that may frame them.
  preview:
    bindAddress: ":8092"
    origin: https://$(preview_host)
W
  fi
  if [[ -n $PLATFORM ]]; then
    cat <<W
  # Crews (ADR 0007): crew-<slug> namespaces, service accounts, keys.
  crews:
    kubernetes: true
    gcpProject: $CREW_PROJECT
$( [[ -n $HAVE_GATEWAY ]] && printf '    liteLLM:\n      url: %s\n      masterKeyFile: /var/run/secrets/workbench/litellm-master-key\n      agentModel: %s\n' "$GATEWAY_URL" "$(crew_agent_model)" )
$( [[ -n $HAVE_GATEWAY && -n $BOT_HIDDEN_MODELS ]] && printf '      hiddenModels: [%s]\n' "$BOT_HIDDEN_MODELS" )
$( [[ -n $HAVE_GATEWAY && -n $(agents_model) && -n $(model_list) ]] && printf '      models: [%s]\n' "$(model_list)" )
$( [[ -n $HAVE_GATEWAY && $CREW_DEFAULT_BUDGET_USD != none ]] && printf '    defaultMonthlyBudgetCents: %s\n' "$(usd_cents "$CREW_DEFAULT_BUDGET_USD")" )
    # The bot pack's prerequisites, copied from kagent's namespace into
    # every crew's (P1.18): Harness kagent-default and its WorkerPool, and
    # RemoteMCPServers workbench-api, gitlab-mcp, build-mcp and, where they
    # exist here, cloudrun-mcp and jira-mcp. BOT_WORKER_REPLICAS sets each
    # crew's worker pods (default: as many as kagent's pool).
    botPrerequisites:
      from: $NAMESPACE
$( [[ -n ${BOT_WORKER_REPLICAS:-} ]] && printf '      workerPoolReplicas: %s\n' "$BOT_WORKER_REPLICAS" )
  # Work ingestion (ADR 0009). The receivers also run on their own on the
  # always-on pool (workbench-ingest); public webhooks reach only those.
  ingest:
    routingRulesFile: /etc/workbench/routing-rules.yaml
    queue: pubsub
    pubsub:
      project: $PROJECT_ID
      topic: $WORK_TOPIC
      subscription: $WORK_SUBSCRIPTION
$( [[ -n $WAKER_ON ]] && printf '    wakerUrl: http://workbench-waker.%s.svc.cluster.local:8081/activity\n' "$NAMESPACE" )
    integrationKeyFile: /var/run/secrets/workbench-ingest/integration-key
    gitlab: {tokenFile: /var/run/secrets/workbench-ingest/gitlab-token}
    jira:
      secretFile: /var/run/secrets/workbench-ingest/jira-secret
$( [[ -n $HAVE_JIRA_POLL ]] && printf '      pollJql: %s\n      pollInterval: 5m\n      baseUrl: %s\n      email: %s\n      tokenFile: /var/run/secrets/workbench/ingest-jira-token\n' \
  "$(printf '%s' "$JIRA_POLL_JQL" | python3 -c 'import json,sys; print(json.dumps(sys.stdin.read()))')" "$JIRA_BASE_URL" "$JIRA_USER" )
    cloudMonitoring: {tokenFile: /var/run/secrets/workbench-ingest/cloudmonitoring-token}
    grafana: {secretFile: /var/run/secrets/workbench-ingest/grafana-secret}
  # Integrations (ADR 0017): Jira, GitLab and alert sources connected from
  # the app. Sources post to the exposed host's /hooks/ingest.
  integrations:
$( [[ -n $EXPOSED ]] && printf '    publicUrl: https://%s\n' "$EXPOSE_HOST" )
    credentialKeyFile: /var/run/secrets/workbench/integration-credential-key
$( [[ -n ${SETUP_BROWSER_IMAGE:-} ]] && printf '    setupBrowser:\n      namespace: workbench-setup\n      image: %s\n      signInHosts: [%s]\n' "$SETUP_BROWSER_IMAGE" "$(setup_browser_sign_in_hosts)" )
  # Every audit event, with its hash-chain link, copied to BigQuery (ADR 0013).
  audit:
    bigQuery:
      project: $PROJECT_ID
      dataset: $AUDIT_DATASET
      table: $AUDIT_TABLE
      interval: 30s
  # Bots (ADR 0010): active bots start sessions for routed work, and their
  # schedules and heartbeats run. Without this, routed work only logs
  # "no bot starter is configured" and waits. Heartbeat watchers get no
  # GitLab or Jira credentials yet, so a watcher-based heartbeat reports an
  # error instead of reading.
  bots:
    run: true
    heartbeatTick: 30s
    trackInterval: 1m
  # Verifier evidence (P2.9): the bucket browser-mcp keeps checks'
  # screenshots in, which up.sh builder (apply_verifier) creates. Until it
  # exists, GetEvidence answers that the screenshot was not stored.
  work:
    evidenceBucket: ${PROJECT_ID}-workbench-evidence
W
    if [[ -n $HAVE_GITOPS ]]; then
      cat <<W
  # The Library (ADR 0012): organisation entries reviewed by the platform group.
  library:
    repository: ${REGION}-docker.pkg.dev/$PROJECT_ID/$LIBRARY_REPOSITORY
    reviewerGroups: [workbench-platform]
    gitops:
      gitlab:
        baseUrl: $GITLAB_BASE_URL
        project: $GITLAB_GITOPS_PROJECT
        targetBranch: main
        tokenFile: /var/run/secrets/workbench/gitops-token
      pathTemplate: "crews/{crew}"
    reconcileInterval: 30s
W
    fi
  fi
  if [[ -n $HAVE_LESSONS_KEY ]]; then
    cat <<W
  # Lessons (ADR 0011): embeddings and merges through the model gateway.
  lessons:
    gateway:
      url: $GATEWAY_URL/v1
      apiKeyFile: /var/run/secrets/workbench/gateway-key
      embeddingModel: $LESSONS_EMBEDDING_MODEL
      chatModel: $LESSONS_CHAT_MODEL
W
  fi
  if [[ -n $HAVE_IMAGE_KEY ]]; then
    cat <<W
  # Designer images (plan P0.14): the key is under the gateway's
  # image-spend team, whose monthly budget is the cap.
  images:
    gateway: $GATEWAY_URL/v1
    apiKeyFile: /var/run/secrets/workbench/image-key
    model: gemini-nano-banana-3
    priceUsd: 0.034
    agents: ["$NAMESPACE/workbench-designer", "$NAMESPACE/workbench-concierge"]
W
  fi
  if [[ -n $(connector_repos) ]]; then
    cat <<W
  # Connector test copies (P4.5): run apart from crews' real tools, from
  # the connector projects' own CI builds only, called only by the server.
  connectors:
    draftNamespace: workbench-connector-drafts
    testImagePrefixes:
      - $REGION-docker.pkg.dev/$PROJECT_ID/$CONNECTOR_MR_REPOSITORY/
      - $REGION-docker.pkg.dev/$PROJECT_ID/$CONNECTOR_REPOSITORY/
    deployImagePrefixes:
      - $REGION-docker.pkg.dev/$PROJECT_ID/$CONNECTOR_REPOSITORY/
    callerNamespace: $NAMESPACE
    callerPodLabels:
      app.kubernetes.io/name: kagent
      app.kubernetes.io/component: controller
W
  fi
  if [[ -n $TEAMS ]]; then
    cat <<W
  # Full chat in Teams (ADR 0015), at /bot/teams/messages on the public host.
  messaging:
    bindAddress: ":8091"
    defaultAgent: $NAMESPACE/workbench-concierge
    streamInterval: 3s
    teams:
      appId: $TEAMS_BOT_APP_ID
      appPasswordFile: /var/run/secrets/workbench/teams-app-password
      appTenant: $TEAMS_TENANT_ID
      tenants: ["$TEAMS_TENANT_ID"]
W
  fi
}

# platform_notes says what is left for a person: pointing the sources at
# the receivers, with the secrets up.sh generated.
platform_notes() {
  load_exposure
  local base="https://${EXPOSE_HOST:-<public host after up.sh expose>}"
  local s="$STATE/secrets/ingest"
  cat <<M

Work ingestion receivers (ADR 0009) are up. Point the sources at them; the
secrets are in $s:
  GitLab group webhook   $base/hooks/ingest/gitlab
                         secret token: $s/gitlab-token (pipeline, merge request, issue and comment events)
  Jira webhook           $base/hooks/ingest/jira
                         secret: $s/jira-secret
  Cloud Monitoring       webhook (token auth) channel:
                         $base/hooks/ingest/cloudmonitoring?auth_token=<$s/cloudmonitoring-token>
  Grafana contact point  $base/hooks/ingest/grafana, HMAC secret $s/grafana-secret
Or connect a source from the app: Integrations (ADR 0017) gives each one its
own address and secret ($s/integration-key derives them; keep it secret).
$( [[ -z $HAVE_GITOPS ]] && printf '\nThe Library is off until gitlab-setup has made the crews-gitops project and\nGITLAB_TOKEN is set for one workbench run.\n' )
$( [[ -z $HAVE_LESSONS_KEY ]] && printf '\nLessons recall by text search until up.sh gateway has run (then workbench again).\n' )
M
}

phase_platform() {
  kubeconfig
  deploy_hold
  need bq "it comes with the Google Cloud SDK"
  mkdir -p "$STATE/secrets"
  load_platform
  local number ksa server ingest
  number=$(gc projects describe "$PROJECT_ID" --format 'value(projectNumber)')
  gc services enable pubsub.googleapis.com bigquery.googleapis.com iam.googleapis.com artifactregistry.googleapis.com >/dev/null

  say "The server's Google service account (Workload Identity for kagent's controller)"
  gc iam service-accounts describe "$SERVER_GSA" >/dev/null 2>&1 ||
    gc iam service-accounts create workbench-server --display-name "Workbench server" >/dev/null
  ksa=$(controller_ksa)
  retry gc iam service-accounts add-iam-policy-binding "$SERVER_GSA" --role roles/iam.workloadIdentityUser \
    --member "serviceAccount:$PROJECT_ID.svc.id.goog[$NAMESPACE/$ksa]"
  server="serviceAccount:$SERVER_GSA"
  ingest=$(wi_principal "$NAMESPACE" workbench-ingest)
  echo "  $SERVER_GSA acts for $NAMESPACE/$ksa"

  say "Pub/Sub for work ingestion (ADR 0009)"
  local t
  for t in "$WORK_TOPIC" "$WORK_DEAD_LETTER"; do
    gc pubsub topics describe "$t" >/dev/null 2>&1 || gc pubsub topics create "$t" >/dev/null
  done
  # Redelivery outlasts a paused pool's start (3 to 5 minutes) many times
  # over. The consumer marks an item failed after its own attempts (10), so
  # the dead-letter topic is the second stop. Never expire for idleness: a
  # paused cluster is idle by design.
  local subargs=(--ack-deadline 60 --message-retention-duration 7d --expiration-period never
    --min-retry-delay 10s --max-retry-delay 600s
    --dead-letter-topic "projects/$PROJECT_ID/topics/$WORK_DEAD_LETTER" --max-delivery-attempts 20)
  if gc pubsub subscriptions describe "$WORK_SUBSCRIPTION" >/dev/null 2>&1; then
    gc pubsub subscriptions update "$WORK_SUBSCRIPTION" "${subargs[@]}" >/dev/null
  else
    gc pubsub subscriptions create "$WORK_SUBSCRIPTION" --topic "$WORK_TOPIC" "${subargs[@]}" >/dev/null
  fi
  # A topic with no subscription drops what it gets; this one keeps dead
  # letters for a person to read and replay.
  gc pubsub subscriptions describe "$WORK_DEAD_LETTER-hold" >/dev/null 2>&1 ||
    gc pubsub subscriptions create "$WORK_DEAD_LETTER-hold" --topic "$WORK_DEAD_LETTER" \
      --message-retention-duration 31d --expiration-period never >/dev/null
  # Pub/Sub moves dead letters as its own service agent.
  local agent="serviceAccount:service-$number@gcp-sa-pubsub.iam.gserviceaccount.com"
  retry gc pubsub topics add-iam-policy-binding "$WORK_DEAD_LETTER" --member "$agent" --role roles/pubsub.publisher
  retry gc pubsub subscriptions add-iam-policy-binding "$WORK_SUBSCRIPTION" --member "$agent" --role roles/pubsub.subscriber
  # The server consumes, and publishes what its Jira poll and Teams mentions
  # find; the receivers only publish.
  retry gc pubsub topics add-iam-policy-binding "$WORK_TOPIC" --member "$server" --role roles/pubsub.publisher
  retry gc pubsub subscriptions add-iam-policy-binding "$WORK_SUBSCRIPTION" --member "$server" --role roles/pubsub.subscriber
  retry gc pubsub topics add-iam-policy-binding "$WORK_TOPIC" --member "$ingest" --role roles/pubsub.publisher
  echo "  topic $WORK_TOPIC, subscription $WORK_SUBSCRIPTION, dead letters $WORK_DEAD_LETTER (kept in $WORK_DEAD_LETTER-hold)"

  say "BigQuery audit export (ADR 0013)"
  local schema="$ROOT/deploy/gcp/audit-schema.json" table="$PROJECT_ID:$AUDIT_DATASET.$AUDIT_TABLE" rc
  bq --project_id "$PROJECT_ID" show --dataset "$PROJECT_ID:$AUDIT_DATASET" >/dev/null 2>&1 ||
    bq --project_id "$PROJECT_ID" --location "$REGION" mk --dataset --description "Workbench audit trail" \
      "$PROJECT_ID:$AUDIT_DATASET" >/dev/null
  if ! bq --project_id "$PROJECT_ID" show "$table" >/dev/null 2>&1; then
    bq --project_id "$PROJECT_ID" mk --table --time_partitioning_field time --time_partitioning_type DAY \
      --description "Workbench audit events (server/internal/audit)" "$table" "$schema" >/dev/null
    echo "  created $table"
  else
    # Migration: add the columns a newer server writes, such as prev_hash
    # and hash for the hash chain. BigQuery adds NULLABLE columns in place.
    bq --project_id "$PROJECT_ID" show --schema --format=json "$table" > "$STATE/audit-schema-current.json"
    rc=0
    python3 - "$STATE/audit-schema-current.json" "$schema" "$STATE/audit-schema-merged.json" <<'PY' || rc=$?
import json, sys
cur = json.load(open(sys.argv[1]))
want = json.load(open(sys.argv[2]))
have = {f["name"] for f in cur}
add = [f for f in want if f["name"] not in have]
for f in add:
    if f.get("mode", "NULLABLE") != "NULLABLE":
        sys.exit("cannot add REQUIRED column %s to an existing table" % f["name"])
if not add:
    print("  schema is current")
    sys.exit(3)
json.dump(cur + add, open(sys.argv[3], "w"))
print("  adding columns: " + ", ".join(f["name"] for f in add))
PY
    case $rc in
      0) bq --project_id "$PROJECT_ID" update "$table" "$STATE/audit-schema-merged.json" >/dev/null ;;
      3) ;;
      *) die "cannot migrate $table's schema" ;;
    esac
    rm -f "$STATE/audit-schema-current.json" "$STATE/audit-schema-merged.json"
  fi
  # Dataset access is BigQuery's own list; WRITER is BigQuery Data Editor.
  bq --project_id "$PROJECT_ID" show --format=prettyjson "$PROJECT_ID:$AUDIT_DATASET" > "$STATE/audit-dataset.json"
  rc=0
  python3 - "$STATE/audit-dataset.json" "$SERVER_GSA" <<'PY' || rc=$?
import json, sys
path, email = sys.argv[1], sys.argv[2]
d = json.load(open(path))
acc = d.setdefault("access", [])
if any(a.get("userByEmail") == email and a.get("role") in ("WRITER", "OWNER") for a in acc):
    sys.exit(3)
acc.append({"role": "WRITER", "userByEmail": email})
json.dump(d, open(path, "w"))
PY
  case $rc in
    0) retry bq --project_id "$PROJECT_ID" update --source "$STATE/audit-dataset.json" "$PROJECT_ID:$AUDIT_DATASET" ;;
    3) ;;
    *) die "cannot read $AUDIT_DATASET's access list" ;;
  esac
  rm -f "$STATE/audit-dataset.json"
  echo "  $table, written by $SERVER_GSA"

  say "Artifact Registry for the Library (ADR 0012)"
  gc artifacts repositories describe "$LIBRARY_REPOSITORY" --location "$REGION" >/dev/null 2>&1 ||
    gc artifacts repositories create "$LIBRARY_REPOSITORY" --location "$REGION" --repository-format docker \
      --description "Workbench Library: digest-pinned agents, skills, MCP servers, workflows and app views" >/dev/null
  retry gc artifacts repositories add-iam-policy-binding "$LIBRARY_REPOSITORY" --location "$REGION" \
    --member "$server" --role roles/artifactregistry.writer
  echo "  ${REGION}-docker.pkg.dev/$PROJECT_ID/$LIBRARY_REPOSITORY"

  say "Crew identities (ADR 0007) in $CREW_PROJECT"
  # Each crew gets a service account its Kubernetes service account acts as:
  # the server creates service accounts and sets their IAM policy. That is
  # Service Account Admin on the whole project, so keep crews in a project of
  # their own (CREW_PROJECT) when the platform's own accounts matter.
  retry gc projects add-iam-policy-binding "$CREW_PROJECT" --condition None \
    --member "$server" --role roles/iam.serviceAccountAdmin
  [[ $CREW_PROJECT == "$PROJECT_ID" ]] &&
    echo "  note: crews share $PROJECT_ID with the platform; set CREW_PROJECT to a separate project to contain them"

  (umask 077; printf 'CREW_PROJECT=%q\n' "$CREW_PROJECT" > "$PLATFORM_ENV")
  echo
  echo "Next: up.sh gateway (the model gateway, for crews' keys and lessons), then up.sh workbench."
}

# db_recreate makes the bundled PostgreSQL's deployment replace its pod rather
# than roll: its volume attaches to one node at a time, so a rolling update
# whose new pod lands on another node waits forever for the old one.
db_recreate() {
  kubectl -n "$NAMESPACE" patch deploy kagent-postgresql --type merge \
    -p '{"spec":{"strategy":{"type":"Recreate","rollingUpdate":null}}}' >/dev/null
}

# describe_pods prints, for each pod matching a label selector, its state,
# events and every container's last logs (current and previous). Read-only.
describe_pods() {
  local ns=$1 selector=$2 pod c
  kubectl -n "$ns" get pods -l "$selector" -o wide || true
  for pod in $(kubectl -n "$ns" get pods -l "$selector" -o name); do
    say "$pod"
    kubectl -n "$ns" describe "$pod" | sed -n '/^Init Containers:\|^Containers:/,$p' \
      | grep -vE '^\s+(/|Type:|Name:|Optional:|ConfigMap|Token|DownwardAPI|SecretName:|Container ID:|Image ID:)' || true
    for c in $(kubectl -n "$ns" get "$pod" -o jsonpath='{.spec.initContainers[*].name} {.spec.containers[*].name}'); do
      echo "--- logs: $c"
      kubectl -n "$ns" logs "$pod" -c "$c" --tail=40 2>&1 | cut -c1-400 || true
      echo "--- previous logs: $c"
      kubectl -n "$ns" logs "$pod" -c "$c" --previous --tail=40 2>&1 | cut -c1-400 || true
    done
  done
}

# phase_controller_check: kagent's controller (the Workbench server). Read-only.
phase_controller_check() {
  kubeconfig
  deploy_hold
  say "kagent namespace"
  kubectl -n "$NAMESPACE" get deploy,rs -o wide | cut -c1-220 || true
  describe_pods "$NAMESPACE" app.kubernetes.io/component=controller
  say "Recent events in $NAMESPACE"
  kubectl -n "$NAMESPACE" get events --sort-by=.lastTimestamp | tail -40 | cut -c1-300 || true
}

# phase_features_check shows that the addendum's features are deployed:
# Workbench's schema version and tables, pgvector, the server's recent
# errors, the model gateway and the ingest receivers. Read-only.
phase_features_check() {
  kubeconfig
  deploy_hold
  local pg; pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database --field-selector=status.phase=Running -o name | head -1)
  [[ -n $pg ]] || die "cannot find kagent's bundled PostgreSQL pod"
  local q='psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -v ON_ERROR_STOP=1'
  say "Database image"
  kubectl -n "$NAMESPACE" get deploy kagent-postgresql -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}'
  say "Workbench migrations"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c "$q" <<'SQL'
select 'tracking table: ' || coalesce(to_regclass('workbench.workbench_migrations')::text, to_regclass('public.workbench_migrations')::text, 'not found');
SQL
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c "$q" <<'SQL' || true
select 'applied: ' || string_agg(version_id::text, ',' order by version_id) from workbench.workbench_migrations where is_applied and version_id > 0;
SQL
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c "$q" <<'SQL' || true
select 'applied: ' || string_agg(version_id::text, ',' order by version_id) from public.workbench_migrations where is_applied and version_id > 0;
SQL
  say "Extensions"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c "$q" <<'SQL'
select extname || ' ' || extversion || ' in ' || extnamespace::regnamespace from pg_extension order by 1;
SQL
  say "Workbench tables"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c "$q" <<'SQL'
select string_agg(tablename, ' ' order by tablename) from pg_tables where schemaname = 'workbench';
SQL
  say "Server: image, restarts, errors in the last 30 minutes"
  kubectl -n "$NAMESPACE" get pods -l app.kubernetes.io/component=controller \
    -o jsonpath='{range .items[*]}{.metadata.name} {.spec.containers[0].image} restarts={.status.containerStatuses[0].restartCount} ready={.status.containerStatuses[0].ready}{"\n"}{end}'
  kubectl -n "$NAMESPACE" logs deploy/kagent-controller --since=30m 2>&1 \
    | grep -iE '"level":"(error|warn)"|level=(error|warn)|panic' | cut -c1-400 | sort | uniq -c | sort -rn | head -20 || true
  say "MCP servers (how agents reach Workbench's and kagent's tools)"
  kubectl -n "$NAMESPACE" get remotemcpservers -o json | python3 -c '
import json, sys
for r in json.load(sys.stdin)["items"]:
    st = r.get("status") or {}
    tools = st.get("discoveredTools") or []
    print("  %s: %d tools" % (r["metadata"]["name"], len(tools)))
    for c in st.get("conditions") or []:
        print("    %s=%s %s: %s" % (c["type"], c["status"], c.get("reason", ""), (c.get("message") or "")[:300]))
' || true
  kubectl -n "$NAMESPACE" logs deploy/kagent-controller --since=30m 2>&1 | grep '"Reconciler error"' \
    | grep -o '"err":"[^"]*' | sort | uniq -c | cut -c1-600 || true
  say "Model gateway"
  kubectl -n workbench-system get pods -o wide || true
  say "Usage metering (the Usage page)"
  # Spend is recorded only for model calls through the gateway, reported by
  # its usage callback with a key that names a person or a crew (or a
  # watched conversation). Since phase 0 of ADR 0019 every agent's
  # ModelConfig that up.sh or Workbench writes calls the gateway with such a
  # key: the platform agents' (workbench-agents) and Workbench's lessons key
  # name Workbench itself, a crew's key names the crew.
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c "$q" <<'SQL' || true
select 'records this month: ' || count(*) || ' (people ' || count(*) filter (where person_id <> '') ||
  ', crews ' || count(*) filter (where crew_id <> '') || '), $' || round(coalesce(sum(cost_micros), 0) / 1e6, 2)
  from workbench.usage_record where time >= date_trunc('month', now() at time zone 'utc') at time zone 'utc';
select '  ' || payer || ': ' || calls || ' calls, $' || round(micros / 1e6, 2) from (
  select case when crew_id <> '' then 'crew ' || crew_id when person_id = 'workbench-system' then 'Workbench (platform agents, lessons)'
    else 'people' end as payer, count(*) as calls, sum(cost_micros) as micros
  from workbench.usage_record where time >= date_trunc('month', now() at time zone 'utc') at time zone 'utc'
  group by 1) t order by micros desc limit 10;
select '  warning: ' || count(*) || ' calls to ' || model || ' used tokens but cost $0: the gateway has no price for it, so no budget stops it'
  from workbench.usage_record where time >= date_trunc('month', now() at time zone 'utc') at time zone 'utc'
  and cost_micros = 0 and input_tokens + output_tokens > 0 group by model;
select 'spend limits: ' || count(*) || case when count(*) = 0 then ' (none set: the Usage page says so)' else '' end from workbench.spend_limit;
SQL
  # Which ModelConfigs are metered, in every namespace, and which agents use
  # the ones that are not. One in use that calls a provider directly spends
  # outside every budget, so features-check fails (P0.8), after the rest of
  # its report.
  local mcs tpls unmetered=
  mcs=$(mktemp); tpls=$(mktemp)
  kubectl get modelconfigs -A -o json > "$mcs" 2>/dev/null || echo '{"items": []}' > "$mcs"
  kubectl get agenttemplates -A -o json > "$tpls" 2>/dev/null || echo '{"items": []}' > "$tpls"
  GATEWAY_URL=$GATEWAY_URL NAMESPACE=$NAMESPACE python3 - "$mcs" "$tpls" <<'PY' || unmetered=1
import collections, json, os, sys
gw = os.environ["GATEWAY_URL"].split("//", 1)[-1].split(":", 1)[0]
users = collections.Counter()
for t in json.load(open(sys.argv[2]))["items"]:
    ref = ((t.get("spec") or {}).get("modelConfig") or {}).get("name") or "default-model-config"
    users[(t["metadata"]["namespace"], ref)] += 1
direct = []
for m in json.load(open(sys.argv[1]))["items"]:
    meta, spec = m["metadata"], m.get("spec") or {}
    ns, name = meta["namespace"], meta["name"]
    urls = [v.get("baseUrl") or v.get("baseURL") or "" for v in spec.values() if isinstance(v, dict)]
    n = users[(ns, name)]
    used = "used by %d agent template%s" % (n, "" if n == 1 else "s")
    if any(gw in u for u in urls):
        how = "through the gateway with key Secret %s, metered (%s)" % (spec.get("apiKeySecret", "?"), used)
    elif (meta.get("labels") or {}).get("workbench.dev/metering") == "scripted" or any(
            u.split("//", 1)[-1].startswith("workbench-mockllm.") for u in urls):
        # deploy/smoke's scripted model, by its label or, applied before the
        # label existed, by its in-cluster address.
        how = "scripted test model in the cluster, no provider: nothing to meter"
    elif n == 0:
        how = "calls the provider directly, not metered, but no agent template uses it"
        if name == "default-model-config":
            how += " (kagent's install default)"
    else:
        direct.append("%s/%s" % (ns, name))
        how = "calls the provider directly, NOT metered (%s)" % used
    print("  modelconfig %s/%s (%s %s): %s" % (ns, name, spec.get("provider", "?"), spec.get("model", "?"), how))
if direct:
    print("  NOT METERED: %d ModelConfig(s) in use call a provider directly, so no budget sees or stops their spend: %s"
          % (len(direct), ", ".join(direct)))
    print("  Fix: run up.sh model for the platform agents (workbench namespace); for a crew's, let the server's"
          " reconciler point it at the gateway (crews.liteLLM.agentModel set, then up.sh workbench)")
    sys.exit(1)
print("  every ModelConfig in use is metered")
PY
  rm -f "$mcs" "$tpls"
  say "Model gateway keys (spend this period and budget, as the gateway enforces them)"
  gateway_ready
  kubectl -n workbench-system exec -i deploy/model-gateway -c litellm -- python3 -c '
import json, os, urllib.request
req = urllib.request.Request("http://127.0.0.1:4000/key/list?return_full_object=true&size=100",
    headers={"Authorization": "Bearer " + os.environ["LITELLM_MASTER_KEY"]})
with urllib.request.urlopen(req, timeout=30) as r:
    keys = json.load(r).get("keys") or []
for k in keys:
    if not isinstance(k, dict):
        continue
    meta = k.get("metadata") or {}
    who = meta.get("crew_id") and "crew " + meta["crew_id"] or meta.get("person_id") or meta.get("bot_id") or "NO ONE (refused by Workbench)"
    cap = "no budget" if k.get("max_budget") is None else "budget $%.2f" % k["max_budget"]
    print("  %-28s $%.2f, %s, resets %s, pays: %s%s" % (k.get("key_alias") or "(no alias)", k.get("spend") or 0, cap,
          (k.get("budget_reset_at") or "never")[:10], who, ", BLOCKED" if k.get("blocked") else ""))
' 2>&1 | cut -c1-200 || true
  kubectl -n workbench-system logs deploy/model-gateway -c litellm --since=24h 2>/dev/null \
    | grep -oE 'workbench usage[^"]*' | cut -c1-200 | sort | uniq -c | sort -rn | head -5 || true
  kubectl -n "$NAMESPACE" logs deploy/kagent-controller --since=24h 2>&1 | grep -oE 'usage report (skipped|refused)|record usage' \
    | sort | uniq -c || true
  say "Image spend (plan P0.14: $IMAGE_MODEL, team $IMAGE_SPEND_TEAM)"
  if image_gateway_served; then
    echo "  the gateway serves $IMAGE_MODEL at \$$IMAGE_PRICE_USD an image, behind the image guard"
    kubectl -n workbench-system exec -i deploy/model-gateway -c litellm -- python3 -c '
import json, os, sys, urllib.error, urllib.parse, urllib.request
req = urllib.request.Request("http://127.0.0.1:4000/team/info?" + urllib.parse.urlencode({"team_id": sys.argv[1]}),
    headers={"Authorization": "Bearer " + os.environ["LITELLM_MASTER_KEY"]})
try:
    with urllib.request.urlopen(req, timeout=30) as r:
        out = json.load(r)
except urllib.error.HTTPError:
    print("  no team %s yet, so no key may make an image (up.sh image-spend makes it)" % sys.argv[1])
    sys.exit(0)
t = out.get("team_info") or out
print("  team %s: $%.3f spent of $%s (%s), resets %s, models %s" % (sys.argv[1], t.get("spend") or 0,
      t.get("max_budget"), t.get("budget_duration"), (t.get("budget_reset_at") or "never")[:10],
      ",".join(t.get("models") or [])))
' "$IMAGE_SPEND_TEAM" 2>&1 | cut -c1-200 || true
  else
    echo "  the gateway does not serve $IMAGE_MODEL (no image calls possible)"
  fi
  say "Bot pack (agents/bots) in crew namespaces"
  local expected bns bname bpack
  bpack=$(mktemp)
  expected=$(kubectl kustomize "$BOT_PACK" > "$bpack" 2>/dev/null && bot_pack_py names "$bpack") || expected=
  rm -f "$bpack"
  while IFS=$'\t' read -r bns bname; do
    [[ -n $bns ]] || continue
    echo "  crew $bname ($bns)"
    echo "    copied from $NAMESPACE by the server: $(kubectl -n "$bns" get harnesses,workerpools,remotemcpservers \
      -l workbench.dev/copied-from -o jsonpath='{range .items[*]}{.kind} {.metadata.name}, {end}' 2>/dev/null | sed 's/, $//')"
    bot_pack_status "$bns" "$expected"
    crew_runtime_status "$bns" "$pg"
  done < <(kubectl get ns -l workbench.dev/crew \
    -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.metadata.labels.workbench\.dev/crew}{"\n"}{end}' 2>/dev/null || true)
  [[ -n $(kubectl get ns -l workbench.dev/crew -o name 2>/dev/null) ]] || echo "  no crew namespaces (label workbench.dev/crew)"
  say "Ingest receivers"
  kubectl -n "$NAMESPACE" get pods -l app.kubernetes.io/name=workbench-ingest -o wide || true
  load_exposure
  if [[ -n $EXPOSED ]]; then
    say "Public address"
    echo "  https://$EXPOSE_HOST"
    gc compute ssl-certificates list --format 'table(name,managed.status,managed.domainStatus)' 2>/dev/null || true
    gc compute backend-services list --global --format 'table(name,securityPolicy.basename())' 2>/dev/null || true
    gc compute security-policies rules describe 1000 --security-policy workbench-allowlist \
      --format 'value(match.config.srcIpRanges.len())' 2>/dev/null | sed 's/^/  allowlist ranges: /' || true
    gc compute security-policies rules describe 1000 --security-policy workbench-allowlist \
      --format 'value(match.config.srcIpRanges)' 2>/dev/null | tr ';,' '\n\n' | grep -cE '^0\.0\.0\.0/0$|^::/0$' \
      | sed 's/^/  ranges open to everyone: /' || true
    curl -sS -m 20 -o /dev/null -w '  /hooks/ingest/gitlab unsigned POST -> HTTP %{http_code} (expect 401/403)\n' -X POST "https://$EXPOSE_HOST/hooks/ingest/gitlab" 2>&1 || true
    curl -sS -m 20 -o /dev/null -w '  / from this runner -> HTTP %{http_code} (403 if the runner is outside the allowlist)\n' "https://$EXPOSE_HOST/" 2>&1 || true
  fi
  say "Platform agents' skills (from Git, P2.26)"
  local t
  for t in workbench-analyst workbench-designer workbench-concierge workbench-connector-builder; do
    kubectl -n "$NAMESPACE" get agenttemplate "$t" \
      -o jsonpath='{.metadata.name}: {range .spec.skills[*]}{.name}@{.source.git.commit} {end}{"\n"}' 2>/dev/null ||
      echo "  $t: not found"
  done
  [[ -z $unmetered ]] || die "features-check: a ModelConfig in use calls a provider directly and is not metered (see \"Usage metering\" above)"
}

# phase_db_rollback puts kagent's bundled PostgreSQL back on kagent's own
# image (every container, as the pgvector switch changed every container),
# waits for it, then for kagent's controller to answer again.
# phase_approval_check shows whether decided approvals reached their paused
# task: approvals decided in the last APPROVAL_DAYS days (default 3) whose
# agent, hint or tool calls mention APPROVAL_MATCH (default
# office-locations-hours), their delivery entries in Activity, the count of
# all decided approvals still undelivered, and the server's log lines about
# delivery from the last hour. Read-only: every query runs in a read-only
# transaction. It prints no reasons, decisions or tool arguments, since the
# deploy logs are public.
phase_approval_check() {
  kubeconfig
  deploy_hold
  local match=${APPROVAL_MATCH:-office-locations-hours} days=${APPROVAL_DAYS:-3}
  [[ $match =~ ^[A-Za-z0-9._-]+$ ]] || die "APPROVAL_MATCH may hold only letters, digits, dots, dashes and underscores"
  [[ $days =~ ^[0-9]{1,2}$ ]] || die "APPROVAL_DAYS must be a whole number of days, up to 99"
  local pg; pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database --field-selector=status.phase=Running -o name | head -1)
  [[ -n $pg ]] || die "cannot find kagent's bundled PostgreSQL pod"
  local q='PGOPTIONS="-c default_transaction_read_only=on" psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -A -F " | " -v ON_ERROR_STOP=1'
  say "Decided approvals in the last $days days matching $match"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c "$q" <<SQL
select id, state, delivered, decided_at, agent, kind, left(hint, 80) as hint
  from workbench.approval
 where state in ('approved', 'rejected') and decided_at > now() - interval '$days days'
   and (agent ilike '%$match%' or hint ilike '%$match%' or calls::text ilike '%$match%')
 order by decided_at desc limit 20;
SQL
  say "Their delivery entries in Activity"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c "$q" <<SQL
select e.time, e.approval_id, e.type, left(e.summary, 120) as summary, left(coalesce(e.detail->>'error', e.detail->>'state', ''), 200) as detail
  from workbench.audit_event e
  join workbench.approval a on a.id = e.approval_id
 where a.state in ('approved', 'rejected') and a.decided_at > now() - interval '$days days'
   and (a.agent ilike '%$match%' or a.hint ilike '%$match%' or a.calls::text ilike '%$match%')
   and e.type like 'approval.%'
 order by e.seq desc limit 40;
SQL
  say "All decided approvals not yet delivered"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c "$q" <<'SQL'
select count(*) as undelivered, min(decided_at) as oldest, max(decided_at) as newest
  from workbench.approval where state in ('approved', 'rejected') and not delivered;
SQL
  say "Server log lines about delivery, last hour"
  local logs; logs=$(kubectl -n "$NAMESPACE" logs deploy/kagent-controller --since=60m 2>&1 || true)
  local pat
  for pat in 'decision not yet delivered' 'list undelivered decisions' 'AUDIT WRITE FAILED' 'mark undeliverable decision'; do
    echo "  \"$pat\": $(grep -c -- "$pat" <<<"$logs" || true)"
  done
  grep -E 'decision not yet delivered|list undelivered decisions|AUDIT WRITE FAILED|mark undeliverable decision' <<<"$logs" | tail -10 | cut -c1-400 || true
}

# phase_connector_check lists every connector: its crew, name, status and
# whether it has an approval and a merge request, plus each crew's copy once
# connectors can be added to several crews (migration 000040). Read-only:
# every query runs in a read-only transaction. It prints no specs, notes,
# credentials or merge request links, since the deploy logs are public.
phase_connector_check() {
  kubeconfig
  deploy_hold
  local pg; pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database --field-selector=status.phase=Running -o name | head -1)
  [[ -n $pg ]] || die "cannot find kagent's bundled PostgreSQL pod"
  local q='PGOPTIONS="-c default_transaction_read_only=on" psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -A -F " | " -v ON_ERROR_STOP=1'
  say "Connectors"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c "$q" <<'SQL'
select c.id, coalesce(cr.slug, '') as crew, c.name, c.status, c.approval_id <> '' as has_approval,
       c.merge_request_url <> '' as has_merge_request, c.updated_at
  from workbench.connector c left join workbench.crew cr on cr.id = c.crew_id
 order by c.updated_at desc limit 100;
SQL
  say "Crews' copies (after migration 000040)"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c "$q" <<'SQL'
select case when to_regclass('workbench.connector_deploy') is null then 'no connector_deploy table yet' end as note;
SQL
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c "$q" <<'SQL' 2>/dev/null || true
select d.id, d.connector_id, coalesce(cr.slug, '') as crew, d.name, d.status, d.approval_id <> '' as has_approval,
       d.merge_request_url <> '' as has_merge_request, d.created_at
  from workbench.connector_deploy d left join workbench.crew cr on cr.id = d.crew_id
 order by d.created_at desc limit 100;
SQL
}

# phase_drafts_check shows why connector test copies in DRAFT_NAMESPACE are
# or are not ready: deployments, pods (node, start, restarts), each pod's
# state and probe, events, the last log lines and the namespace's
# NetworkPolicies. Read-only. It prints no environment values or secrets,
# since the deploy logs are public.
phase_drafts_check() {
  kubeconfig
  deploy_hold
  local ns=workbench-connector-drafts p
  say "Deployments and pods in $ns"
  kubectl -n "$ns" get deploy -o wide || true
  kubectl -n "$ns" get pods -o wide || true
  say "Pods: start, restarts, state, probe"
  kubectl -n "$ns" get pods -o json | python3 -c '
import json, sys
for p in json.load(sys.stdin)["items"]:
    st = p.get("status", {})
    print("%s node=%s started=%s phase=%s" % (p["metadata"]["name"], p["spec"].get("nodeName"), st.get("startTime"), st.get("phase")))
    for c in p["spec"]["containers"]:
        rp = c.get("readinessProbe") or {}
        print("  container %s image=%s readiness=%s" % (c["name"], c.get("image"), json.dumps({k: rp[k] for k in ("httpGet", "tcpSocket", "exec") if k in rp})))
        print("    env names: %s" % ",".join(e["name"] for e in c.get("env", [])))
    for cs in st.get("containerStatuses", []) + st.get("initContainerStatuses", []):
        print("  status %s ready=%s restarts=%s state=%s last=%s" % (cs["name"], cs.get("ready"), cs.get("restartCount"), json.dumps(cs.get("state")), json.dumps(cs.get("lastState"))[:400]))
    for cd in st.get("conditions", []):
        print("  condition %s=%s %s %s" % (cd["type"], cd["status"], cd.get("lastTransitionTime"), cd.get("message", "")[:200]))
'
  say "Events in $ns"
  kubectl -n "$ns" get events --sort-by=.lastTimestamp 2>/dev/null | tail -40 | cut -c1-300 || true
  for p in $(kubectl -n "$ns" get pods -o name); do
    say "$p: last log lines"
    kubectl -n "$ns" logs "$p" --all-containers --tail=30 2>&1 | cut -c1-300 || true
    echo "--- previous"
    kubectl -n "$ns" logs "$p" --all-containers --previous --tail=15 2>&1 | cut -c1-300 || true
  done
  say "NetworkPolicies in $ns"
  kubectl -n "$ns" get networkpolicy -o json | python3 -c '
import json, sys
for p in json.load(sys.stdin)["items"]:
    print(p["metadata"]["name"], json.dumps(p["spec"]))
'
}

phase_setup_check() {
  kubeconfig
  deploy_hold
  local ns=workbench-setup
  say "Namespace $ns"
  kubectl get namespace "$ns" --show-labels || true
  say "setup-egress Deployment, pods and Service"
  kubectl -n "$ns" get deploy,pods,svc -o wide || true
  kubectl -n "$ns" get deploy setup-egress -o jsonpath='{"image: "}{.spec.template.spec.containers[0].image}{"\nready: "}{.status.readyReplicas}{"/"}{.spec.replicas}{"\n"}' || true
  say "NetworkPolicies, Role, RoleBinding, LimitRange, ResourceQuota in $ns"
  kubectl -n "$ns" get networkpolicy,role,rolebinding,limitrange,resourcequota || true
  say "setup-egress-out rules"
  kubectl -n "$ns" get networkpolicy setup-egress-out -o jsonpath='{.spec.egress}' || true; echo
  say "Events in $ns"
  kubectl -n "$ns" get events --sort-by=.lastTimestamp 2>/dev/null | tail -20 | cut -c1-300 || true
  say "setup-egress log lines"
  kubectl -n "$ns" logs deploy/setup-egress --tail=20 2>&1 | cut -c1-300 || true
  say "integrations.setupBrowser in the server config"
  kubectl -n "$NAMESPACE" get configmap workbench-config -o json | python3 -c '
import json, sys
d = json.load(sys.stdin).get("data", {})
found = False
for k, v in d.items():
    lines = v.splitlines()
    for i, l in enumerate(lines):
        if l.strip().startswith("setupBrowser:"):
            ind = len(l) - len(l.lstrip())
            out = [l]
            for m in lines[i+1:]:
                if m.strip() and len(m) - len(m.lstrip()) <= ind:
                    break
                out.append(m)
            print("%s:" % k); print("\n".join(out)); found = True
if not found:
    print("no setupBrowser in workbench-config")
'
  say "Server log: setup browser"
  kubectl -n "$NAMESPACE" logs deploy/kagent-controller --tail=2000 2>/dev/null | grep -i "setup browser\|guided browser\|setupbrowser" | tail -10 | cut -c1-300 || true
  say "Pods in $ns, with how each container ended"
  kubectl -n "$ns" get pods -o json | python3 -c '
import json, sys
for p in json.load(sys.stdin)["items"]:
    st = p.get("status", {})
    print("%s phase=%s reason=%s started=%s" % (p["metadata"]["name"], st.get("phase"), st.get("reason"), st.get("startTime")))
    for cs in st.get("containerStatuses", []) + st.get("initContainerStatuses", []):
        print("  %s ready=%s restarts=%s state=%s last=%s" % (cs["name"], cs.get("ready"), cs.get("restartCount"), json.dumps(cs.get("state"))[:600], json.dumps(cs.get("lastState"))[:400]))
'
  local since=${SETUP_CHECK_SINCE:-12h}
  say "DNS the setup pods would use"
  kubectl -n kube-system get svc kube-dns -o wide 2>&1 || true
  kubectl -n kube-system get pods -l k8s-app=kube-dns -o wide --show-labels 2>&1 | cut -c1-300 || true
  kubectl -n kube-system get daemonset node-local-dns 2>&1 | cut -c1-200 || true
  kubectl -n kube-system get configmap kube-dns -o jsonpath='{.data}' 2>&1 | cut -c1-400; echo
  gc container clusters describe "$CLUSTER" --zone "$ZONE" --format 'yaml(networkConfig.dnsConfig,addonsConfig.dnsCacheConfig,networkPolicy,addonsConfig.networkPolicyConfig)' 2>&1 || true
  kubectl -n "$ns" get deploy setup-egress -o jsonpath='dnsPolicy={.spec.template.spec.dnsPolicy} dnsConfig={.spec.template.spec.dnsConfig}{"\n"}' || true
  say "Cloud Monitoring: setup-browser memory, last $since"
  python3 - "$PROJECT_ID" "$ns" "$since" <<'PY' || true
import json, subprocess, sys, urllib.parse, urllib.request, datetime
proj, ns, since = sys.argv[1:4]
mins = int(since[:-1]) * (60 if since.endswith("h") else 1)
end = datetime.datetime.now(datetime.timezone.utc)
start = end - datetime.timedelta(minutes=mins)
tok = subprocess.run(["gcloud", "auth", "print-access-token"], capture_output=True, text=True, check=True).stdout.strip()
for metric in ("kubernetes.io/container/memory/used_bytes", "kubernetes.io/container/restart_count"):
    q = urllib.parse.urlencode({
        "filter": 'metric.type="%s" AND resource.labels.namespace_name="%s" AND NOT resource.labels.container_name="egress"' % (metric, ns),
        "interval.startTime": start.isoformat(), "interval.endTime": end.isoformat()})
    req = urllib.request.Request("https://monitoring.googleapis.com/v3/projects/%s/timeSeries?%s" % (proj, q),
                                 headers={"Authorization": "Bearer " + tok})
    try:
        data = json.load(urllib.request.urlopen(req, timeout=30))
    except Exception as e:
        print(metric, "error:", str(e)[:200]); continue
    for ts in data.get("timeSeries", []):
        rl = ts.get("resource", {}).get("labels", {}); pod = rl.get("pod_name"); c = rl.get("container_name")
        pts = [(p["interval"]["endTime"], int(p["value"].get("int64Value", p["value"].get("doubleValue", 0)))) for p in ts.get("points", [])]
        if not pts: continue
        peak = max(pts, key=lambda x: x[1])
        extra = ts.get("metric", {}).get("labels", {}).get("memory_type", "")
        print("%s %s %s %s: peak %s at %s (%d points, %s..%s)" % (metric.split("/")[-1], extra, pod, c,
              ("%.0f MiB" % (peak[1] / 1048576)) if "bytes" in metric else peak[1], peak[0], len(pts), pts[-1][0], pts[0][0]))
    if not data.get("timeSeries"):
        print(metric, ": no series")
PY
  say "Cloud Logging: setup-browser containers in $ns, last $since"
  gc logging read "resource.type=k8s_container AND resource.labels.namespace_name=$ns AND NOT resource.labels.container_name=egress" \
    --freshness "$since" --order asc --limit 1500 \
    --format 'value(timestamp,resource.labels.pod_name,resource.labels.container_name,severity,textPayload,jsonPayload)' 2>&1 | cut -c1-900 || true
  say "Cloud Logging: setup-egress lines other than its start, last $since"
  gc logging read "resource.type=k8s_container AND resource.labels.namespace_name=$ns AND resource.labels.container_name=egress AND NOT jsonPayload.msg=\"setup egress started\"" \
    --freshness "$since" --order asc --limit 1000 \
    --format 'value(timestamp,resource.labels.pod_name,severity,textPayload,jsonPayload)' 2>&1 | cut -c1-500 || true
  say "Cloud Logging: Kubernetes events in $ns, last $since"
  gc logging read "logName=\"projects/$PROJECT_ID/logs/events\" AND jsonPayload.involvedObject.namespace=$ns" \
    --freshness "$since" --order asc --limit 100 \
    --format 'value(timestamp,jsonPayload.involvedObject.name,jsonPayload.reason,jsonPayload.message)' 2>&1 | cut -c1-400 || true
  say "Cloud Logging: server lines about the setup browser, last $since"
  gc logging read "resource.type=k8s_container AND resource.labels.namespace_name=$NAMESPACE AND resource.labels.pod_name:\"kagent-controller\" AND (textPayload:\"browser\" OR jsonPayload.msg:\"browser\" OR textPayload:\"integration_setup\" OR jsonPayload.msg:\"setup\")" \
    --freshness "$since" --order asc --limit 100 \
    --format 'value(timestamp,severity,textPayload,jsonPayload)' 2>&1 | cut -c1-500 || true
}

phase_db_rollback() {
  kubeconfig
  deploy_hold
  say "kagent-postgresql -> $KAGENT_POSTGRES_IMAGE"
  db_recreate
  kubectl -n "$NAMESPACE" set image deploy/kagent-postgresql "*=$KAGENT_POSTGRES_IMAGE" >/dev/null
  # Not rollout status: after a failed rollout the deployment keeps its
  # "progress deadline exceeded" condition and rollout status returns at once.
  # Wait for the pod instead (a paused pool takes a few minutes to start).
  local pg ready i
  for i in $(seq 1 90); do
    pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database -o name | head -1)
    ready=$(kubectl -n "$NAMESPACE" get deploy kagent-postgresql -o jsonpath='{.status.readyReplicas}')
    [[ ${ready:-0} -ge 1 ]] && break
    sleep 10
  done
  if [[ ${ready:-0} -lt 1 ]]; then
    phase_db_check
    die "the database did not come back on $KAGENT_POSTGRES_IMAGE"
  fi
  echo "  ${pg#pod/} is Ready"
  kubectl -n "$NAMESPACE" exec "$pg" -c postgresql -- sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "select version()"'
  kubectl -n "$NAMESPACE" exec "$pg" -c postgresql -- sh -c 'psql -U "$POSTGRES_USER" -Atc "select datname from pg_database where not datistemplate order by 1"' | sed 's/^/  database /'
  say "kagent controller"
  kubectl -n "$NAMESPACE" rollout restart deploy/kagent-controller >/dev/null
  kubectl -n "$NAMESPACE" rollout status deploy/kagent-controller --timeout 10m
  kubectl -n "$NAMESPACE" get pods
  kubectl get agents -A
}

# phase_db_check shows kagent's bundled PostgreSQL: its deployment's image,
# pods, the newest pod's state and events, and its containers' last logs.
# Read-only.
phase_db_check() {
  kubeconfig
  deploy_hold
  say "kagent-postgresql deployment"
  kubectl -n "$NAMESPACE" get deploy kagent-postgresql -o wide || true
  kubectl -n "$NAMESPACE" get rs -l app.kubernetes.io/component=database -o wide 2>/dev/null || true
  say "Database pods"
  kubectl -n "$NAMESPACE" get pods -o wide | grep -E '^NAME|postgresql' || true
  local pod
  for pod in $(kubectl -n "$NAMESPACE" get pods -o name | grep postgresql); do
    say "$pod"
    kubectl -n "$NAMESPACE" describe "$pod" | sed -n '/^Init Containers:\|^Containers:/,$p' \
      | grep -viE '^\s+(POSTGRES_PASSWORD|PGPASSWORD)' || true
    local c
    for c in $(kubectl -n "$NAMESPACE" get "$pod" -o jsonpath='{.spec.initContainers[*].name} {.spec.containers[*].name}'); do
      echo "--- logs: $c"
      kubectl -n "$NAMESPACE" logs "$pod" -c "$c" --tail=30 2>&1 | cut -c1-300 || true
      echo "--- previous logs: $c"
      kubectl -n "$NAMESPACE" logs "$pod" -c "$c" --previous --tail=30 2>&1 | cut -c1-300 || true
    done
  done
}

# phase_gateway_check shows why the model gateway is or is not Ready: its
# pods, restarts, events (probe failures, kills) and the previous
# container's last logs. Read-only.
phase_gateway_check() {
  kubeconfig
  deploy_hold
  say "Model gateway pods"
  kubectl -n workbench-system get pods -o wide || true
  say "Gateway pod (describe)"
  kubectl -n workbench-system describe pod -l app.kubernetes.io/name=model-gateway \
    | sed -n '/^Containers:/,$p' | grep -vE '^\s+(master-key|database-url|usage-secret)' || true
  say "Events in workbench-system"
  kubectl -n workbench-system get events --sort-by=.lastTimestamp | tail -40 || true
  say "Previous container's last logs"
  kubectl -n workbench-system logs deploy/model-gateway -c litellm --previous --tail=40 2>&1 | cut -c1-400 || true
  say "Current container's last logs"
  kubectl -n workbench-system logs deploy/model-gateway -c litellm --tail=20 2>&1 | cut -c1-400 || true
}

# phase_gateway_models (read-only, about a cent) calls every chat model the
# gateway serves once, capped at one output token, with the master key, and
# shows whether it answered and the cost LiteLLM put on it: a model it can't
# price is metered at $0, which no budget stops.
phase_gateway_models() {
  kubeconfig
  deploy_hold
  say "The gateway's chat models: one capped call each"
  gateway_ready
  kubectl -n workbench-system exec -i deploy/model-gateway -c litellm -- python3 -c '
import json, os, urllib.request
m = os.environ["LITELLM_MASTER_KEY"]
def req(path, body=None):
    r = urllib.request.Request("http://localhost:4000" + path, data=json.dumps(body).encode() if body else None,
        headers={"Authorization": "Bearer " + m, "Content-Type": "application/json"})
    return urllib.request.urlopen(r, timeout=120)
info = json.load(req("/model/info"))["data"]
for e in sorted(info, key=lambda e: e["model_name"]):
    name, mode = e["model_name"], (e.get("model_info") or {}).get("mode") or "chat"
    if mode not in ("chat", "completion"):
        print("  %-24s skipped (%s)" % (name, mode)); continue
    try:
        r = req("/v1/chat/completions", {"model": name, "max_tokens": 1, "messages": [{"role": "user", "content": "hi"}]})
        print("  %-24s OK   cost %s" % (name, r.headers.get("x-litellm-response-cost", "?")))
    except urllib.error.HTTPError as x:
        print("  %-24s HTTP %d %s" % (name, x.code, x.read().decode()[:160].replace("\n", " ")))
'
}

phase_gateway() {
  kubeconfig
  deploy_hold
  local secrets="$STATE/secrets"
  [[ -s $secrets/usage-secret ]] || die "run up.sh workbench first (it makes the usage secret the gateway signs its reports with)"
  gc services enable aiplatform.googleapis.com >/dev/null

  say "Model gateway (LiteLLM) in workbench-system"
  if secret_missing "$secrets/litellm-master-key" workbench-system model-gateway master-key; then
    (umask 077; printf 'sk-%s' "$(openssl rand -hex 24)" > "$secrets/litellm-master-key")
  fi
  if secret_missing "$secrets/gateway-db-password" workbench-system model-gateway-db password; then
    (umask 077; printf '%s' "$(openssl rand -hex 24)" > "$secrets/gateway-db-password")
  fi
  kubectl create namespace workbench-system --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n workbench-system create secret generic model-gateway-db --dry-run=client -o yaml \
    --from-file=password="$secrets/gateway-db-password" | kubectl apply -f - >/dev/null
  local dburl
  dburl=$(mktemp "$STATE/carry.XXXXXX")
  printf 'postgresql://litellm:%s@model-gateway-db.workbench-system.svc.cluster.local:5432/litellm' \
    "$(<"$secrets/gateway-db-password")" > "$dburl"
  # The master key is also the server's (crews.liteLLM.masterKeyFile): it
  # mints each crew's virtual key.
  kubectl -n workbench-system create secret generic model-gateway --dry-run=client -o yaml \
    --from-file=master-key="$secrets/litellm-master-key" --from-file=database-url="$dburl" \
    --from-file=usage-secret="$secrets/usage-secret" | kubectl apply -f - >/dev/null
  rm -f "$dburl"

  say "Vertex AI for the gateway (its own Workload Identity principal)"
  retry gc projects add-iam-policy-binding "$PROJECT_ID" --condition None --role roles/aiplatform.user \
    --member "$(wi_principal workbench-system model-gateway)"

  kubectl kustomize "$ROOT/deploy/gateway" |
    LITELLM_IMAGE=$LITELLM_IMAGE PROJECT_ID=$PROJECT_ID REGION=$REGION NAMESPACE=$NAMESPACE python3 -c '
import os, re, sys
print(re.sub(r"\$\{(LITELLM_IMAGE|PROJECT_ID|REGION|NAMESPACE)\}", lambda m: os.environ[m.group(1)], sys.stdin.read()))' |
    kubectl apply -f -
  kubectl -n workbench-system rollout status statefulset/model-gateway-db --timeout 5m
  if ! kubectl -n workbench-system rollout status deploy/model-gateway --timeout 10m; then
    kubectl -n workbench-system logs deploy/model-gateway --tail=60 >&2 || true
    die "the model gateway did not start (logs above)"
  fi

  say "Workbench's own gateway keys (ADR 0019, phase 0)"
  # Both name Workbench as the person (person_id $WORKBENCH_PRINCIPAL), so
  # the gateway's usage reports for them are recorded, not refused with
  # HTTP 400 as the lessons key's were when it named no one. An existing key
  # is kept and only its metadata, models and budget are set; a new one is
  # issued only when there is none, the gateway lost it, or
  # ROTATE_GATEWAY_KEYS is set.
  local lessons_before=""
  [[ -s $secrets/gateway-key ]] && lessons_before=$(openssl dgst -sha256 < "$secrets/gateway-key")
  gateway_key "$LESSONS_KEY_ALIAS" "$LESSONS_BUDGET_USD" \
    "{\"person_id\": \"$WORKBENCH_PRINCIPAL\", \"workbench\": \"lessons\"}" \
    "$LESSONS_EMBEDDING_MODEL $LESSONS_CHAT_MODEL" "$secrets/gateway-key"
  local lessons_changed=""
  [[ $lessons_before == "$(openssl dgst -sha256 < "$secrets/gateway-key")" ]] || lessons_changed=1
  if kubectl -n "$NAMESPACE" get secret "$AGENTS_KEY_SECRET" >/dev/null 2>&1; then
    agents_gateway_key
  fi
  # A quick embedding through the key proves the key, the model and Vertex
  # AI. The key goes in on stdin, never on a command line.
  local check='
import json, sys, urllib.request
key = sys.stdin.read().strip()
req = urllib.request.Request("http://127.0.0.1:4000/v1/embeddings",
    json.dumps({"model": sys.argv[1], "input": ["workbench"]}).encode(), method="POST",
    headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"})
with urllib.request.urlopen(req, timeout=60) as r:
    print("  %s: %d dimensions" % (sys.argv[1], len(json.load(r)["data"][0]["embedding"])))'
  gateway_ready
  kubectl -n workbench-system exec -i deploy/model-gateway -c litellm -- python3 -c "$check" "$LESSONS_EMBEDDING_MODEL" \
    < "$secrets/gateway-key" ||
    echo "  warning: the embedding check failed; lessons fall back to text search until it works" >&2
  if [[ -n $lessons_changed ]]; then
    echo "Next: up.sh workbench, so the server uses the gateway (and the new lessons key) for crews' keys and lessons."
  else
    echo "Next: up.sh workbench if the server does not use the gateway for crews' keys and lessons yet."
  fi
  [[ -n $(agents_model) ]] || echo "Then up.sh model and builder, so the agents' model calls go through the gateway."
}

# --- Image spend (plan P0.14) ------------------------------------------------
# Image models bill per image, so they sit behind a hard monthly cap: the
# LiteLLM team IMAGE_SPEND_TEAM, with a budget of IMAGE_SPEND_USD a month,
# kept in the gateway's PostgreSQL so a restart does not reset it. The
# gateway's image guard (agents/model-gateway/workbench_images.py) refuses
# the image alias for every key outside the team, and refuses an image that
# would take the team past its budget, before the call reaches Vertex AI.
# The platform Designer's key (IMAGE_KEY_ALIAS) is the only key under the
# team. Nothing here runs from gateway or all: image-spend is run by hand,
# once the cap is confirmed.
IMAGE_SPEND_TEAM=image-spend
IMAGE_SPEND_PROOF_TEAM=image-spend-proof
IMAGE_SPEND_USD=${IMAGE_SPEND_USD:-20}
IMAGE_MODEL=gemini-nano-banana-3
IMAGE_PRICE_USD=0.034
IMAGE_KEY_ALIAS=workbench:designer-images

# IMAGE_SPEND_PY runs inside the gateway's pod with its master key, like
# GATEWAY_KEY_PY. It reads a request on stdin and, by its "do":
#   ensure: creates the team, or sets its budget, reset period and models,
#           then keeps the key it names if the gateway knows it under the
#           team, or issues a new one under the alias (revoking any other
#           with it). Prints the team line, then "kept", or "new" and the key.
#   check:  free checks: the team's settings, and that a key outside the
#           team is refused the image model with no call made.
#   proof:  paid checks (two images, $0.068): a $0.05 team makes one image
#           and is refused its second with budget_exceeded, then is deleted;
#           the Designer's key (on stdin's "key") makes one image, and its
#           price is recorded against the team.
IMAGE_SPEND_PY='
import json, os, sys, time, urllib.error, urllib.parse, urllib.request
req = json.load(sys.stdin)
MASTER = os.environ["LITELLM_MASTER_KEY"]
def call(path, body=None, key=MASTER, timeout=30):
    data = None if body is None else json.dumps(body).encode()
    r = urllib.request.Request("http://127.0.0.1:4000" + path, data, method="GET" if body is None else "POST",
        headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"})
    with urllib.request.urlopen(r, timeout=timeout) as resp:
        return json.load(resp)
def team_info(team):
    try:
        out = call("/team/info?" + urllib.parse.urlencode({"team_id": team}))
    except urllib.error.HTTPError as e:
        if e.code in (400, 404):
            return None
        sys.exit("cannot read team %s: HTTP %d" % (team, e.code))
    return out.get("team_info") or out
def ensure_team(team, budget, models):
    fields = {"team_id": team, "max_budget": budget, "budget_duration": "1mo", "models": models}
    if team_info(team) is None:
        call("/team/new", dict(fields, team_alias=team))
        return "created"
    call("/team/update", fields)
    return "kept"
def key_team(key):
    try:
        out = call("/key/info?" + urllib.parse.urlencode({"key": key}))
    except urllib.error.HTTPError:
        return None
    return (out.get("info") or {}).get("team_id")
def new_key(alias, team, models, meta, budget):
    try:
        call("/key/delete", {"key_aliases": [alias]})
    except urllib.error.HTTPError:
        pass
    return call("/key/generate", {"key_alias": alias, "team_id": team, "models": models, "metadata": meta,
                                  "max_budget": budget, "budget_duration": "1mo"})["key"]
def image(key, model, tag):
    body = {"model": model, "prompt": "A small flat icon of a paper plane on a plain white background",
            "n": 1, "tags": [tag]}
    try:
        out = call("/v1/images/generations", body, key=key, timeout=120)
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode("utf-8", "replace")[:300]
    got = (out.get("data") or [{}])[0]
    return 200, "an image (%d bytes of base64)" % len(got.get("b64_json") or "") if got.get("b64_json") else got.get("url", "no image data")
do = req["do"]
team, model = req["team"], req["model"]
if do == "ensure":
    state = ensure_team(team, req["budget"], [model])
    t = team_info(team) or {}
    print("team %s %s: $%s a month (%s), spent $%.3f, models %s" % (team, state, t.get("max_budget"),
          t.get("budget_duration"), t.get("spend") or 0, ",".join(t.get("models") or [])))
    if req["key"] and not req["rotate"] and key_team(req["key"]) == team:
        call("/key/update", {"key": req["key"], "models": [model], "metadata": req["metadata"],
                             "max_budget": req["budget"], "budget_duration": "1mo"})
        print("kept")
    else:
        print("new")
        print(new_key(req["alias"], team, [model], req["metadata"], req["budget"]))
    sys.exit(0)
if do == "check":
    t = team_info(team)
    if t is None:
        sys.exit("team %s does not exist: run up.sh image-spend" % team)
    print("  team %s: $%s a month (%s), spent $%.3f, models %s" % (team, t.get("max_budget"), t.get("budget_duration"),
          t.get("spend") or 0, ",".join(t.get("models") or [])))
    bad = []
    if float(t.get("max_budget") or -1) != float(req["budget"]):
        bad.append("budget is not $%s" % req["budget"])
    if t.get("budget_duration") != "1mo":
        bad.append("budget does not reset monthly")
    if (t.get("models") or []) != [model]:
        bad.append("models are not just %s" % model)
    # A key with no team and no models list may call every alias in LiteLLM:
    # the guard must refuse it with 403 before any call to Vertex AI.
    outsider = call("/key/generate", {"key_alias": "workbench:image-spend-outsider", "max_budget": 0.01,
                                      "metadata": req["metadata"]})["key"]
    try:
        code, said = image(outsider, model, "workbench:image-spend-check")
    finally:
        call("/key/delete", {"keys": [outsider]})
    print("  a key outside the team: HTTP %d" % code)
    if code != 403:
        bad.append("a key outside the team was not refused (HTTP %d)" % code)
    if bad:
        sys.exit("image spend check failed: " + "; ".join(bad))
    print("  ok")
    sys.exit(0)
if do == "proof":
    proof = req["proof_team"]
    try:
        call("/team/delete", {"team_ids": [proof]})
    except urllib.error.HTTPError:
        pass
    call("/team/new", {"team_id": proof, "team_alias": proof, "max_budget": 0.05, "budget_duration": "1mo",
                       "models": [model]})
    bad = []
    try:
        pk = call("/key/generate", {"key_alias": "workbench:image-spend-proof", "team_id": proof,
                                    "models": [model], "metadata": req["metadata"]})["key"]
        code1, said1 = image(pk, model, "workbench:image-spend-proof")
        print("  $0.05 proof team, first image: HTTP %d, %s" % (code1, said1))
        code2, said2 = image(pk, model, "workbench:image-spend-proof")
        print("  $0.05 proof team, second image: HTTP %d, %s" % (code2, said2))
        if code1 != 200:
            bad.append("the proof team could not make its first image")
        if code2 == 200 or "budget_exceeded" not in said2:
            bad.append("the proof team was not refused its second image with budget_exceeded")
    finally:
        try:
            call("/key/delete", {"key_aliases": ["workbench:image-spend-proof"]})
        except urllib.error.HTTPError:
            pass
        call("/team/delete", {"team_ids": [proof]})
        print("  deleted the proof team")
    before = float((team_info(team) or {}).get("spend") or 0)
    code, said = image(req["key"], model, "workbench:image-spend-proof")
    print("  the Designer key: HTTP %d, %s" % (code, said))
    if code != 200:
        bad.append("the Designer key could not make an image")
    else:
        # Spend reaches the database in batches: wait for it.
        after = before
        for _ in range(24):
            after = float((team_info(team) or {}).get("spend") or 0)
            if after - before >= req["price"] - 1e-6:
                break
            time.sleep(5)
        print("  team %s spend: $%.3f before, $%.3f after" % (team, before, after))
        if abs(after - before - req["price"]) > 0.001:
            bad.append("the image did not record $%.3f against %s" % (req["price"], team))
    if bad:
        sys.exit("image spend proof failed: " + "; ".join(bad))
    print("  ok")
    sys.exit(0)
sys.exit("unknown request " + do)
'

# image_spend_run DO [KEYFILE] sends IMAGE_SPEND_PY a request in the
# gateway's pod; the key, if any, goes on stdin, never on a command line.
image_spend_run() {
  local do=$1 keyfile=${2:-} req
  req=$(mktemp "$STATE/carry.XXXXXX"); chmod 600 "$req"
  python3 -c '
import json, sys
do, team, proof, budget, model, price, alias, principal, rotate, keyfile = sys.argv[1:]
try:
    key = open(keyfile).read().strip() if keyfile else ""
except OSError:
    key = ""
json.dump({"do": do, "team": team, "proof_team": proof, "budget": float(budget), "model": model,
           "price": float(price), "alias": alias, "key": key, "rotate": bool(rotate),
           "metadata": {"person_id": principal, "workbench": "designer-images"}}, sys.stdout)' \
    "$do" "$IMAGE_SPEND_TEAM" "$IMAGE_SPEND_PROOF_TEAM" "$IMAGE_SPEND_USD" "$IMAGE_MODEL" "$IMAGE_PRICE_USD" \
    "$IMAGE_KEY_ALIAS" "$WORKBENCH_PRINCIPAL" "$ROTATE_GATEWAY_KEYS" "$keyfile" > "$req"
  gateway_ready
  local rc=0
  kubectl -n workbench-system exec -i deploy/model-gateway -c litellm -- python3 -c "$IMAGE_SPEND_PY" < "$req" || rc=$?
  rm -f "$req"
  return $rc
}

# image_gateway_served fails unless the running gateway serves the image
# alias with the guard loaded (a gateway deploy from this commit).
image_gateway_served() {
  kubectl -n workbench-system exec deploy/model-gateway -c litellm -- \
    sh -c 'grep -q "workbench_images.image_guard" /etc/litellm/config.yaml && grep -q "model_name: '"$IMAGE_MODEL"'" /etc/litellm/config.yaml' 2>/dev/null
}

# phase_image_spend creates or updates the team and the Designer's key, and
# writes the key to the state directory for the workbench phase.
phase_image_spend() {
  kubeconfig
  deploy_hold
  usd_budget IMAGE_SPEND_USD "$IMAGE_SPEND_USD"
  [[ $IMAGE_SPEND_USD != none ]] || die "IMAGE_SPEND_USD must be a dollar amount: image calls always have a cap"
  gateway_running || die "the model gateway is not running: run up.sh gateway first"
  image_gateway_served || die "the running gateway does not serve $IMAGE_MODEL behind the image guard: run up.sh gateway first"
  local secrets="$STATE/secrets" out state
  say "Image spend: team $IMAGE_SPEND_TEAM, \$$IMAGE_SPEND_USD a month (plan P0.14)"
  [[ -s $secrets/image-key ]] && mask "$(<"$secrets/image-key")"
  out=$(mktemp "$STATE/carry.XXXXXX"); chmod 600 "$out"
  if ! image_spend_run ensure "$secrets/image-key" > "$out"; then
    rm -f "$out"; die "the model gateway did not set up team $IMAGE_SPEND_TEAM (error above)"
  fi
  echo "  $(sed -n 1p "$out")"
  state=$(sed -n 2p "$out")
  case $state in
    kept) echo "  $IMAGE_KEY_ALIAS: kept; models: $IMAGE_MODEL" ;;
    new)
      (umask 077; sed -n 3p "$out" | tr -d '\n' > "$secrets/image-key")
      mask "$(<"$secrets/image-key")"
      echo "  $IMAGE_KEY_ALIAS: issued a new key under $IMAGE_SPEND_TEAM; models: $IMAGE_MODEL" ;;
    *) rm -f "$out"; die "unexpected answer from the gateway for team $IMAGE_SPEND_TEAM" ;;
  esac
  rm -f "$out"
  echo "Next: up.sh image-spend-check (free), then image-spend-proof (two images, \$0.068), then workbench."
}

# phase_image_spend_check checks the team's settings and that a key outside
# it is refused the image model; it makes no image. Read-only but for a
# throwaway key it deletes.
phase_image_spend_check() {
  kubeconfig
  deploy_hold
  gateway_running || die "the model gateway is not running"
  image_gateway_served || die "the running gateway does not serve $IMAGE_MODEL behind the image guard"
  say "Image spend check (no images made)"
  image_spend_run check || die "the image spend check failed (above)"
}

# phase_image_spend_proof makes two paid images ($0.068) to prove the cap:
# see IMAGE_SPEND_PY's proof.
phase_image_spend_proof() {
  kubeconfig
  deploy_hold
  local secrets="$STATE/secrets"
  [[ -s $secrets/image-key ]] || die "no Designer image key yet: run up.sh image-spend first"
  gateway_running || die "the model gateway is not running"
  image_gateway_served || die "the running gateway does not serve $IMAGE_MODEL behind the image guard"
  mask "$(<"$secrets/image-key")"
  say "Image spend proof (two images, \$0.068)"
  image_spend_run proof "$secrets/image-key" || die "the image spend proof failed (above)"
}

# --- Public exposure (ADR 0005) -------------------------------------------
# Settings persist in the private state directory so every later phase
# renders the same public configuration. up.sh unexpose removes them.
EXPOSE_ENV="$STATE/secrets/expose.env"
EXPOSED=
load_exposure() {
  EXPOSED=
  # The access lists given to this run (the workflow's secrets) win over the
  # ones saved at the last expose, so changing a secret and running
  # `access` or `workbench` is enough.
  local admins=${WORKBENCH_ADMINS:-} users=${WORKBENCH_USERS:-}
  if [[ -s $EXPOSE_ENV ]]; then
    # shellcheck disable=SC1090
    source "$EXPOSE_ENV"
    EXPOSED=1
  fi
  [[ -n $admins ]] && WORKBENCH_ADMINS=$admins
  [[ -n $users ]] && WORKBENCH_USERS=$users
  # The Actions log is public: hide each listed address if an error prints it.
  if [[ -n ${GITHUB_ACTIONS:-} ]]; then
    local e
    for e in ${WORKBENCH_ADMINS//,/ } ${WORKBENCH_USERS//,/ }; do echo "::add-mask::${e,,}"; done
  fi
  return 0
}

# access_list prints one normalised entry per line from comma- or
# space-separated accounts: alice@example.com, or a whole domain written
# @example.com (domain:example.com is accepted too). "none" stands for an
# empty list, so WORKBENCH_USERS=none removes everyone. Anything else stops the run.
access_list() {
  local e out=()
  for e in ${1//,/ }; do
    e=${e,,}
    [[ $e == none ]] && continue   # "none" clears a saved list
    [[ $e == domain:* ]] && e="@${e#domain:}"
    [[ $e =~ ^([a-z0-9._%+-]+)?@[a-z0-9-]+(\.[a-z0-9-]+)+$ ]] ||
      die "not an email address or @domain: '$e' (in WORKBENCH_ADMINS or WORKBENCH_USERS)"
    out+=("$e")
  done
  ((${#out[@]})) || return 0
  printf '%s\n' "${out[@]}" | sort -u
}

# access_email_groups prints the emailGroups lines: admins get every role,
# other users are requesters. An entry in both lists counts as an admin.
access_email_groups() {
  local e admins
  admins=$(access_list "${WORKBENCH_ADMINS:-}")
  for e in $admins; do
    printf '          "%s": [workbench-requesters, workbench-approvers, workbench-platform, workbench-audit]\n' "$e"
  done
  for e in $(access_list "${WORKBENCH_USERS:-}"); do
    grep -qxF -- "$e" <<<"$admins" && continue
    printf '          "%s": [workbench-requesters]\n' "$e"
  done
}

# iam_member turns an access entry into an IAM member.
iam_member() { [[ $1 == @* ]] && printf 'domain:%s' "${1#@}" || printf 'user:%s' "$1"; }

# app_access lets everyone in WORKBENCH_ADMINS and WORKBENCH_USERS through IAP
# to every deployed app (test versions), with one project-level binding of
# roles/iap.httpsResourceAccessor, and removes people and domains an earlier
# run added that are no longer listed. Per-app shares (cloudrun_share_preview)
# and members granted by hand are untouched.
app_access() {
  gc services list --enabled --filter 'config.name=iap.googleapis.com' --format 'value(config.name)' | grep -q . || {
    echo "  IAP is not enabled yet (run the tools phase); skipping app access"
    return 0
  }
  local role=roles/iap.httpsResourceAccessor want have m
  want=$( { access_list "${WORKBENCH_ADMINS:-}"; access_list "${WORKBENCH_USERS:-}"; } | sort -u |
    while read -r m; do iam_member "$m"; echo; done)
  have=$(gc projects get-iam-policy "$PROJECT_ID" --flatten 'bindings[].members' \
    --filter "bindings.role=$role AND -bindings.condition:*" --format 'value(bindings.members)' |
    grep -E '^(user|domain):' || true)
  for m in $want; do
    grep -qxF -- "$m" <<<"$have" && continue
    retry gc projects add-iam-policy-binding "$PROJECT_ID" --member "$m" --role "$role" --condition None --format none
  done
  # Remove only members an earlier run added (kept in the state bucket with
  # the other secrets), never ones someone granted by hand.
  local managed="$STATE/secrets/app-access.members" before=
  [[ -s $managed ]] && before=$(cat "$managed")
  for m in $have; do
    grep -qxF -- "$m" <<<"$want" && continue
    grep -qxF -- "$m" <<<"$before" || continue
    retry gc projects remove-iam-policy-binding "$PROJECT_ID" --member "$m" --role "$role" --condition None --format none
  done
  (umask 077; printf '%s\n' "$want" > "$managed")
  echo "  $(grep -c . <<<"$want") accounts or domains may open deployed apps through IAP"
}

phase_access() {
  kubeconfig
  deploy_hold
  load_exposure
  [[ -n $EXPOSED ]] || die "Workbench is not exposed; run expose first (access lists apply to the public sign-in)"
  [[ -n ${WORKBENCH_ADMINS:-} ]] || die "set WORKBENCH_ADMINS"
  access_list "${WORKBENCH_ADMINS}" >/dev/null
  access_list "${WORKBENCH_USERS:-}" >/dev/null
  say "Who may open deployed apps"
  app_access
  # Persist the lists, so a later workbench run without them keeps them.
  python3 - "$EXPOSE_ENV" "$WORKBENCH_ADMINS" "${WORKBENCH_USERS:-}" <<'PY'
import shlex, sys
path, admins, users = sys.argv[1:]
lines = [l for l in open(path).read().splitlines() if not l.startswith(("WORKBENCH_ADMINS=", "WORKBENCH_USERS="))]
lines += ["WORKBENCH_ADMINS=" + shlex.quote(admins), "WORKBENCH_USERS=" + shlex.quote(users)]
open(path, "w").write("\n".join(lines) + "\n")
PY
  say "Who may sign in to Workbench"
  phase_workbench
  echo "  $(access_list "$WORKBENCH_ADMINS" | grep -c .) admin entries, $(access_list "${WORKBENCH_USERS:-}" | grep -c .) user entries"
}

web_values() {
  if [[ -z $EXPOSED ]]; then
    cat <<W
  host: localhost
  ingress: {enabled: false}
  runtimeConfig:
    apiBaseUrl: /api
    defaultAgent: $NAMESPACE/workbench-smoke
    oidcIssuer: ${OIDC_ISSUER:-https://accounts.google.com}
    oidcClientId: ${OIDC_CLIENT_ID:-unset}
W
    return
  fi
  cat <<W
  host: $EXPOSE_HOST
  ingress: {enabled: true}
  authHandlerUpstream: https://${PROJECT_ID}.firebaseapp.com
  gke:
    staticIPName: workbench-web
    managedCertificate: true
    backendConfig: {securityPolicy: workbench-allowlist}
  runtimeConfig:
    apiBaseUrl: /api
    defaultAgent: $NAMESPACE/workbench-concierge
$(if [[ -n ${WORKBENCH_GOOGLE_CLIENT_ID:-} ]]; then
  printf '    authProvider: google\n    googleClientId: %s\n' "$WORKBENCH_GOOGLE_CLIENT_ID"
else
  printf '    authProvider: identity-platform\n'
fi)
$(if [[ -n ${WORKBENCH_CLI_CLIENT_ID:-} ]]; then
  # Read by `wb login --server`. Google calls this client's secret
  # non-confidential: it ships in every installed app (ADR 0014).
  printf '    cli:\n      issuer: https://accounts.google.com\n      clientId: %s\n' "$WORKBENCH_CLI_CLIENT_ID"
  [[ -z ${WORKBENCH_CLI_CLIENT_SECRET:-} ]] || printf '      clientSecret: %s\n' "$WORKBENCH_CLI_CLIENT_SECRET"
fi)
    identityPlatform:
      apiKey: $(<"$STATE/secrets/browser-api-key")
      # The app's own host: nginx proxies the sign-in handler at /__/.
      authDomain: $EXPOSE_HOST
      projectId: $PROJECT_ID
W
}

# Node pools after up.sh resize: the web app and the waker live on the small
# always-on pool; everything else on the workload pool the waker pauses.
# The always-on pool must hold GKE's own pods (DNS, metrics) while the
# workload pool is at 0, so e2-standard-2 (an e2-medium was 96% reserved).
# Pods find it by label, not by name, so the pool can be replaced.
SYSTEM_POOL=always-on
SYSTEM_MACHINE=e2-standard-2
SYSTEM_LABEL=workbench.dev/always-on
LEGACY_SYSTEM_POOLS="system"
WORKLOAD_POOL=workload
WORKLOAD_NODES=${WORKLOAD_NODES:-2}
IDLE_PAUSE=${IDLE_PAUSE:-1h}
SYSTEM_TAINT=components.gke.io/gke-managed-components=true:NoSchedule

has_pool() { gc container node-pools describe "$1" --cluster "$CLUSTER" --zone "$ZONE" >/dev/null 2>&1; }

waker_values() {
  has_pool "$SYSTEM_POOL" && has_pool "$WORKLOAD_POOL" || return 0
  cat <<W
  nodeSelector: {$SYSTEM_LABEL: "true"}
  tolerations:
    - {key: components.gke.io/gke-managed-components, operator: Equal, value: "true", effect: NoSchedule}
  waker:
    enabled: true
    image: $REGISTRY/waker:$TAG
    project: $PROJECT_ID
    location: $ZONE
    cluster: $CLUSTER
    pool: $WORKLOAD_POOL
    nodes: $WORKLOAD_NODES
    idle: $IDLE_PAUSE
W
}

identity_values() {
  if [[ -z $EXPOSED ]]; then
    cat <<W
  publicUrl: http://localhost:8080
  identity:
    issuers:
      # Test users for the smoke test; tokens are signed with the key in
      # deploy/gcp/.state/secrets/smoke. Never on a public cluster.
      - kind: company
        url: $SMOKE_ISSUER
        audiences: [workbench]
        jwksFile: /var/run/secrets/workbench/smoke-jwks.json
        surface: web
$( [[ -n ${OIDC_CLIENT_ID:-} ]] && printf '      - kind: company\n        url: %s\n        audiences: [%s]\n        surface: web\n' "${OIDC_ISSUER:-https://accounts.google.com}" "$OIDC_CLIENT_ID" )
W
    return
  fi
  cat <<W
  publicUrl: https://$EXPOSE_HOST
  publicExposure: true
  identity:
    issuers:
      # Google Identity Platform. Its tokens carry no groups, so roles come
      # by verified email: WORKBENCH_ADMINS get every role, WORKBENCH_USERS
      # are requesters ("@example.com" means everyone at that domain).
      - kind: company
        url: https://securetoken.google.com/$PROJECT_ID
        audiences: [$PROJECT_ID]
        jwksUrl: https://www.googleapis.com/service_accounts/v1/jwk/securetoken@system.gserviceaccount.com
        surface: web
        emailGroups:
W
  access_email_groups
  local google_audiences
  google_audiences=$(printf '%s\n' "${WORKBENCH_GOOGLE_CLIENT_ID:-}" "${WORKBENCH_CLI_CLIENT_ID:-}" | sed '/^$/d' | paste -sd, -)
  [[ -n $google_audiences ]] || return 0
  cat <<W
      # Google ID tokens for the web app's OAuth client ("Sign in with
      # Google") and the CLI's device-flow client. Same roles by verified email.
      - kind: company
        url: https://accounts.google.com
        audiences: [$google_audiences]
        surface: web
        emailGroups:
W
  access_email_groups
}

# idp calls the Identity Platform admin API as the deploying account.
idp() {
  local method=$1 path=$2 body=${3:-}
  curl -s -o "$STATE/idp.json" -w '%{http_code}' -X "$method" \
    -H "Authorization: Bearer $(gcloud auth print-access-token)" -H "X-Goog-User-Project: $PROJECT_ID" \
    -H 'Content-Type: application/json' ${body:+-d "$body"} \
    "https://identitytoolkit.googleapis.com/$path"
}

phase_expose() {
  kubeconfig
  deploy_hold
  [[ -n ${WORKBENCH_ADMINS:-} ]] || die "set WORKBENCH_ADMINS to the comma-separated Google accounts that may sign in"
  access_list "$WORKBENCH_ADMINS" >/dev/null
  access_list "${WORKBENCH_USERS:-}" >/dev/null
  [[ -n ${WORKBENCH_ALLOWED_RANGES:-} ]] || die "set WORKBENCH_ALLOWED_RANGES to the comma-separated source CIDRs allowed through Cloud Armor
  (your public IP as a.b.c.d/32; 0.0.0.0/0 deliberately opens it to everyone)"
  mkdir -p "$STATE/secrets"
  gc services enable compute.googleapis.com identitytoolkit.googleapis.com apikeys.googleapis.com >/dev/null

  say "Static IP and hostname"
  gc compute addresses describe workbench-web --global >/dev/null 2>&1 ||
    gc compute addresses create workbench-web --global >/dev/null
  local ip host
  ip=$(gc compute addresses describe workbench-web --global --format 'value(address)')
  host="${ip//./-}.sslip.io"
  echo "  $ip -> https://$host"

  say "Cloud Armor allowlist"
  gc compute security-policies describe workbench-allowlist >/dev/null 2>&1 ||
    gc compute security-policies create workbench-allowlist --description "Workbench: allowed source ranges (ADR 0005)" >/dev/null
  gc compute security-policies rules update 2147483647 --security-policy workbench-allowlist --action deny-403 >/dev/null
  if gc compute security-policies rules describe 1000 --security-policy workbench-allowlist >/dev/null 2>&1; then
    gc compute security-policies rules update 1000 --security-policy workbench-allowlist \
      --src-ip-ranges "$WORKBENCH_ALLOWED_RANGES" --action allow >/dev/null
  else
    gc compute security-policies rules create 1000 --security-policy workbench-allowlist \
      --src-ip-ranges "$WORKBENCH_ALLOWED_RANGES" --action allow >/dev/null
  fi
  echo "  allowing $(tr ',' '\n' <<<"$WORKBENCH_ALLOWED_RANGES" | wc -l | tr -d ' ') source range(s); everything else gets 403"
  load_platform
  load_teams
  # The Teams bot's endpoint (ADR 0015): the Bot Framework posts from
  # Azure's addresses, which no people's allowlist holds. The messaging
  # listener refuses anything without a valid Bot Framework signature, and
  # nginx answers 404 there while the bot is off.
  local teams_rule="request.path == '/bot/teams/messages' && request.method == 'POST'"
  if [[ -n $TEAMS ]]; then
    if gc compute security-policies rules describe 900 --security-policy workbench-allowlist >/dev/null 2>&1; then
      gc compute security-policies rules update 900 --security-policy workbench-allowlist \
        --expression "$teams_rule" --action allow >/dev/null
    else
      gc compute security-policies rules create 900 --security-policy workbench-allowlist \
        --expression "$teams_rule" --action allow --description "Teams bot (ADR 0015)" >/dev/null
    fi
    echo "  allowing POST /bot/teams/messages from anywhere (signature-checked by the server)"
  elif gc compute security-policies rules describe 900 --security-policy workbench-allowlist >/dev/null 2>&1; then
    gc compute security-policies rules delete 900 --security-policy workbench-allowlist >/dev/null
  fi
  if [[ -n $PLATFORM ]]; then
    # Work-ingestion webhooks (ADR 0009) reach only the receivers, through
    # their own backend and policy. With WORKBENCH_INGEST_RANGES (the
    # sources' published egress ranges) only those may post; without it any
    # source may, and each delivery is still authenticated by its secret.
    say "Cloud Armor for work-ingestion webhooks"
    gc compute security-policies describe workbench-ingest >/dev/null 2>&1 ||
      gc compute security-policies create workbench-ingest --description "Workbench: webhook sources (ADR 0009)" >/dev/null
    if [[ -n ${WORKBENCH_INGEST_RANGES:-} ]]; then
      gc compute security-policies rules update 2147483647 --security-policy workbench-ingest --action deny-403 >/dev/null
      if gc compute security-policies rules describe 1000 --security-policy workbench-ingest >/dev/null 2>&1; then
        gc compute security-policies rules update 1000 --security-policy workbench-ingest \
          --src-ip-ranges "$WORKBENCH_INGEST_RANGES" --action allow >/dev/null
      else
        gc compute security-policies rules create 1000 --security-policy workbench-ingest \
          --src-ip-ranges "$WORKBENCH_INGEST_RANGES" --action allow >/dev/null
      fi
      echo "  /hooks/ingest/* from $(tr ',' '\n' <<<"$WORKBENCH_INGEST_RANGES" | wc -l | tr -d ' ') source range(s)"
    else
      gc compute security-policies rules update 2147483647 --security-policy workbench-ingest --action allow >/dev/null
      echo "  /hooks/ingest/* from any address (set WORKBENCH_INGEST_RANGES to narrow it)"
    fi
  fi

  say "Identity Platform"
  local code
  code=$(idp POST "v2/projects/$PROJECT_ID/identityPlatform:initializeAuth" '{}')
  [[ $code == 200 ]] || grep -qi "already" "$STATE/idp.json" ||
    echo "  initializeAuth: HTTP $code $(head -c 300 "$STATE/idp.json" | tr '\n' ' ')" >&2
  code=$(idp GET "admin/v2/projects/$PROJECT_ID/config")
  [[ $code == 200 ]] || die "cannot read Identity Platform config: HTTP $code $(head -c 300 "$STATE/idp.json")"
  local domains
  domains=$(python3 -c 'import json,sys; c=json.load(open(sys.argv[1])); d=c.get("authorizedDomains",[]);
for x in sys.argv[2:]:
    d.append(x) if x not in d else None
print(json.dumps({"authorizedDomains": d}))' "$STATE/idp.json" "$host" "${PROJECT_ID}.firebaseapp.com" localhost)
  code=$(idp PATCH "admin/v2/projects/$PROJECT_ID/config?updateMask=authorizedDomains" "$domains")
  [[ $code == 200 ]] || die "cannot set authorized domains: HTTP $code $(head -c 300 "$STATE/idp.json")"
  echo "  authorized domains include $host"
  local google_ready=
  code=$(idp GET "admin/v2/projects/$PROJECT_ID/defaultSupportedIdpConfigs/google.com")
  [[ $code == 200 ]] && python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1])).get("enabled") else 1)' "$STATE/idp.json" && google_ready=1
  rm -f "$STATE/idp.json"

  say "Browser API key (public by design: Identity Toolkit only, from $host and the auth domain)"
  local keyfile="$STATE/secrets/browser-api-key" name
  if [[ ! -s $keyfile ]]; then
    revoke_keys workbench-web-browser
    name=$(gc services api-keys create --display-name workbench-web-browser \
      --api-target service=identitytoolkit.googleapis.com --api-target service=securetoken.googleapis.com \
      --allowed-referrers "https://$host/*,https://${PROJECT_ID}.firebaseapp.com/*" --format 'value(response.name)' 2>"$STATE/apikey.err") || {
      grep -vi keystring "$STATE/apikey.err" >&2; rm -f "$STATE/apikey.err"; die "cannot create the browser API key"
    }
    rm -f "$STATE/apikey.err"
    (umask 077; gc services api-keys get-key-string "$name" --format 'value(keyString)' > "$keyfile" 2>/dev/null)
  fi
  # The sign-in popup runs on the auth domain's handler page, which calls
  # Identity Toolkit with the same key, so both sites must be allowed.
  for name in $(gc services api-keys list --filter "displayName=workbench-web-browser" --format 'value(name)'); do
    gc services api-keys update "$name" --format none \
      --allowed-referrers "https://$host/*,https://${PROJECT_ID}.firebaseapp.com/*" 2>"$STATE/apikey.err" || {
      grep -vi keystring "$STATE/apikey.err" >&2; rm -f "$STATE/apikey.err"; die "cannot update the browser API key's allowed sites"
    }
  done
  rm -f "$STATE/apikey.err"

  # Keep a previously configured client ID if this run was not given one.
  # (unexpose keeps the last settings as expose.env.off.)
  local v prev=$EXPOSE_ENV
  [[ -s $prev ]] || prev=$EXPOSE_ENV.off
  for v in WORKBENCH_USERS WORKBENCH_GOOGLE_CLIENT_ID WORKBENCH_CLI_CLIENT_ID WORKBENCH_CLI_CLIENT_SECRET; do
    if [[ -z ${!v:-} && -s $prev ]]; then
      printf -v "$v" '%s' "$(source "$prev"; printf '%s' "${!v:-}")"
    fi
  done
  (umask 077; printf 'EXPOSE_HOST=%q\nWORKBENCH_ADMINS=%q\nWORKBENCH_USERS=%q\nWORKBENCH_GOOGLE_CLIENT_ID=%q\nWORKBENCH_CLI_CLIENT_ID=%q\nWORKBENCH_CLI_CLIENT_SECRET=%q\n' \
    "$host" "$WORKBENCH_ADMINS" "${WORKBENCH_USERS:-}" "${WORKBENCH_GOOGLE_CLIENT_ID:-}" "${WORKBENCH_CLI_CLIENT_ID:-}" "${WORKBENCH_CLI_CLIENT_SECRET:-}" > "$EXPOSE_ENV")
  phase_workbench
  say "Who may open deployed apps"
  app_access

  say "Load balancer"
  local addr=
  for _ in $(seq 1 60); do
    addr=$(kubectl -n "$NAMESPACE" get ingress workbench-web -o jsonpath='{.status.loadBalancer.ingress[0].ip}' 2>/dev/null || true)
    [[ -n $addr ]] && break
    sleep 10
  done
  [[ -n $addr ]] || die "the load balancer did not get an address in 10 minutes: kubectl -n $NAMESPACE describe ingress workbench-web"
  echo "  load balancer up at $addr"
  echo "  certificate: $(kubectl -n "$NAMESPACE" get managedcertificate workbench-web -o jsonpath='{.status.certificateStatus}' 2>/dev/null || echo unknown)"
  echo "  (a new Google-managed certificate takes 15-60 minutes to become Active)"
  if [[ -n $(preview_host) ]]; then
    echo "  preview certificate: $(kubectl -n "$NAMESPACE" get managedcertificate workbench-preview -o jsonpath='{.status.certificateStatus}' 2>/dev/null || echo unknown)"
    echo "  (until it is Active, the preview pane shows a certificate error; Workbench itself is unaffected)"
  fi
  echo
  echo "Workbench: https://$host"
  if [[ -z $google_ready ]]; then
    cat <<M

Sign-in needs one step in the console before it works:
  1. APIs & Services > OAuth consent screen: set it up (External, add yourself as a test user;
     to let WORKBENCH_USERS in, add them as test users or publish the app: docs/access.md).
  2. APIs & Services > Credentials > Create OAuth client ID > Web application, with redirect URIs
       https://$host/__/auth/handler and https://${PROJECT_ID}.firebaseapp.com/__/auth/handler
  3. Identity Platform > Providers > Add a provider > Google: paste that client ID and secret, enable it.
Then open https://$host and sign in with an account in WORKBENCH_ADMINS.
M
  fi
}

phase_unexpose() {
  kubeconfig
  deploy_hold
  load_exposure
  [[ -n $EXPOSED ]] || { echo "not exposed"; return 0; }
  say "Removing public exposure (the static IP, allowlist and keys stay for next time)"
  mv -f "$EXPOSE_ENV" "$EXPOSE_ENV.off"
  # The deploy workflow keeps .state/secrets in a bucket and its sync never
  # deletes, so remove the bucket's copy too, or the next run is "exposed".
  if [[ -n ${STATE_BUCKET:-} ]]; then
    gcloud storage rm --quiet "$STATE_BUCKET/secrets/expose.env" 2>/dev/null || true
  fi
  phase_workbench
}

# phase_gitlab_find lists Google Cloud's GitLab connections (Developer
# Connect and Cloud Build repositories) and the Secret Manager secrets they
# reference. Read-only: it enables nothing and reads no secret values.
phase_gitlab_find() {
  local enabled api tok
  enabled=$(gc services list --enabled --format 'value(config.name)')
  tok=$(gcloud auth print-access-token)
  say "GitLab connections in $PROJECT_ID"
  local found=
  for api in developerconnect cloudbuild; do
    if ! grep -qx "$api.googleapis.com" <<<"$enabled"; then
      echo "  $api.googleapis.com is not enabled; no connections there"
      continue
    fi
    local url="https://developerconnect.googleapis.com/v1/projects/$PROJECT_ID/locations/-/connections"
    [[ $api == cloudbuild ]] && url="https://cloudbuild.googleapis.com/v2/projects/$PROJECT_ID/locations/-/connections"
    local code
    code=$(curl -s -o "$STATE/conn.json" -w '%{http_code}' -H "Authorization: Bearer $tok" "$url")
    if [[ $code != 200 ]]; then
      echo "  $api: HTTP $code $(head -c 200 "$STATE/conn.json" | tr '\n' ' ')"
      continue
    fi
    python3 - "$STATE/conn.json" "$api" <<'PY' && found=1 || true
import json, sys
data = json.load(open(sys.argv[1]))
api = sys.argv[2]
hits = 0
for c in data.get("connections", []):
    for kind in ("gitlabConfig", "gitlabEnterpriseConfig"):
        g = c.get(kind)
        if not g:
            continue
        hits += 1
        print(f"  [{api}] {c['name']}")
        print(f"      kind: {kind}, host: {g.get('hostUri', 'https://gitlab.com')}")
        for role in ("authorizerCredential", "readAuthorizerCredential"):
            cred = g.get(role) or {}
            if cred:
                print(f"      {role}: user={cred.get('username', '?')} secret={cred.get('userTokenSecretVersion', '?')}")
        print(f"      state: {c.get('installationState', {}).get('stage', c.get('state', '?'))}, disabled: {c.get('disabled', False)}")
sys.exit(0 if hits else 1)
PY
  done
  rm -f "$STATE/conn.json"
  [[ -n $found ]] || echo "  no GitLab connections found"
  echo
  echo "authorizerCredential is the token with the api scope; that is the one the builder needs."
}

# phase_gitlab_check verifies GITLAB_TOKEN against GITLAB_BASE_URL and lists
# what it can reach. Read-only; the token is never printed.
GITLAB_BASE_URL=${GITLAB_BASE_URL:-https://gitlab.com}
gitlab_api() {
  curl -s -o "$STATE/gitlab.json" -w '%{http_code}' -H "PRIVATE-TOKEN: $GITLAB_TOKEN" "$GITLAB_BASE_URL/api/v4/$1"
}
phase_gitlab_check() {
  [[ -n ${GITLAB_TOKEN:-} ]] || die "GITLAB_TOKEN is not set (the deploy environment's GITLAB_TOKEN secret)"
  [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::$GITLAB_TOKEN"
  say "GitLab token at $GITLAB_BASE_URL"
  local code
  local out="$STATE/gitlab-report"; mkdir -p "$out"
  code=$(gitlab_api user); [[ $code == 200 ]] || die "GET /user: HTTP $code $(head -c 200 "$STATE/gitlab.json")"
  mv "$STATE/gitlab.json" "$out/user.json"
  gitlab_api personal_access_tokens/self >/dev/null; mv "$STATE/gitlab.json" "$out/token.json"
  gitlab_api "groups?min_access_level=30&per_page=100&order_by=path" >/dev/null; mv "$STATE/gitlab.json" "$out/groups.json"
  python3 - "$out" <<'PY'
import json, os, sys
d = sys.argv[1]
def load(name):
    try:
        return json.load(open(os.path.join(d, name)))
    except Exception:
        return None
u = load("user.json") or {}
print("  acts as: %s (bot: %s)" % (u.get("username"), u.get("bot", False)))
t = load("token.json")
if isinstance(t, dict) and "scopes" in t:
    print("  scopes: %s; expires: %s" % (",".join(t["scopes"]), t.get("expires_at")))
g = load("groups.json")
print("  groups with Developer or higher:")
if isinstance(g, list) and g:
    for x in g:
        print("    " + x["full_path"])
else:
    print("    (none)")
PY
  rm -rf "$out"
  rm -f "$STATE/gitlab.json"
}

# phase_integration_access reports what each GitLab integration's stored
# token may do on its project: its scopes and its role (reading issues needs
# Reporter and read_api; bots commenting and opening merge requests need api
# and Developer). The server binary runs the check in its own pod, which
# holds the credential key; tokens are never printed. INTEGRATION_ID narrows
# it to one integration. Read-only.
phase_integration_access() {
  kubeconfig
  deploy_hold
  local pg ids id rc=0
  pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database --field-selector=status.phase=Running -o name | head -1)
  [[ -n $pg ]] || die "kagent's database pod not found"
  ids=${INTEGRATION_ID:-$(kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- \
    sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -v ON_ERROR_STOP=1' <<'SQL'
select id from workbench.integration where kind = 'gitlab' and credential is not null order by created_at;
SQL
)}
  [[ -n $ids ]] || { say "No GitLab integration has a stored token"; return 0; }
  for id in $ids; do
    say "GitLab integration $id"
    kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -F " " -v id="$1"' sh "$id" <<'SQL' | sed 's/^/  /' || true
select 'name=' || i.name, 'target=' || i.target, 'status=' || i.status, 'webhook=' || i.webhook_mode,
       'default_bot=' || coalesce(nullif(i.default_bot, ''), '(none)'), 'crew=' || coalesce(c.name, '(none)')
  from workbench.integration i left join workbench.crew c on c.id = i.crew_id where i.id = :'id';
select '  bot ' || b.name || ' ' || b.status || ' agent=' || b.agent_ref
  from workbench.bot b join workbench.integration i on i.crew_id = b.crew_id where i.id = :'id' order by b.name;
SQL
    kubectl -n "$NAMESPACE" exec deploy/kagent-controller -- /app --check-integration-access="$id" 2>&1 | sed 's/^/  /' || rc=1
  done
  return $rc
}

# phase_vertex_models lists what this project can call on Vertex AI, from
# the model gateway's pod and with its identity: Gemini, Claude, partner and
# open models, and image models, each with its Model Garden entry, the
# answer to one request capped at one output token (image models are never
# called), and LiteLLM's price. Enables nothing and accepts no terms.
# VERTEX_FAMILIES narrows it (gemini claude open image).
phase_vertex_models() {
  kubeconfig
  deploy_hold
  say "Vertex AI models this project can call (through the gateway's identity)"
  gateway_ready
  kubectl -n workbench-system exec -i deploy/model-gateway -c litellm -- \
    python3 - ${VERTEX_FAMILIES:-} < "$ROOT/deploy/model/vertex_models.py"
}

# phase_gitlab_setup creates <GITLAB_GROUP>, its apps and templates
# subgroups, and publishes the scaffolds as template projects. The group
# paths (not secret) are kept in the state directory for later phases.
GITLAB_GROUP=${GITLAB_GROUP:-thehaymaker-workbench}
phase_gitlab_setup() {
  [[ -n ${GITLAB_TOKEN:-} ]] || die "GITLAB_TOKEN is not set (the deploy environment's GITLAB_TOKEN secret)"
  [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::$GITLAB_TOKEN"
  mkdir -p "$STATE/secrets"
  say "GitLab groups and scaffold templates"
  local out
  out=$(GITLAB_BASE_URL=$GITLAB_BASE_URL python3 "$ROOT/deploy/gitlab/setup.py" --group "$GITLAB_GROUP" ${GITLAB_REPUBLISH:+--republish})
  grep -v '^GITLAB_' <<<"$out"
  { echo "GITLAB_BASE_URL=$GITLAB_BASE_URL"; grep '^GITLAB_' <<<"$out"; } > "$STATE/secrets/gitlab.env"
  grep '^GITLAB_' <<<"$out" | sed 's/^/  /'
}

# phase_gitlab_sample creates <GITLAB_GROUP>/apps/<GITLAB_SAMPLE_NAME> from
# the python-fastapi-cloudrun scaffold, with labels, milestones and issues
# describing an example app. Safe to re-run: nothing is duplicated.
phase_gitlab_sample() {
  [[ -n ${GITLAB_TOKEN:-} ]] || die "GITLAB_TOKEN is not set (the deploy environment's GITLAB_TOKEN secret)"
  [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::$GITLAB_TOKEN"
  say "GitLab sample app project and issues"
  GITLAB_BASE_URL=$GITLAB_BASE_URL python3 "$ROOT/deploy/gitlab/sample.py" --group "$GITLAB_GROUP" \
    --name "${GITLAB_SAMPLE_NAME:-workbench-sample}"
}

# phase_connector_ci lets connector projects' GitLab CI build and push their
# images (scaffolds/python-mcp-server/IAM.md), with no keys and no service
# account. Images are built in the GitLab runner, not by Cloud Build, so the
# project's default build accounts never come into it. In Google Cloud: a
# Workload Identity pool whose provider trusts only GitLab's tokens for
# <GITLAB_GROUP>/apps, and two kinds of pipeline kept apart by IAM, whatever
# a project's .gitlab-ci.yml says:
#   reviewed       a protected branch or tag, not a merge request: may write
#                  to CONNECTOR_REPOSITORY
#   merge request  everything else: may write only to CONNECTOR_MR_REPOSITORY
# Those two repository grants are all the pool gets. Then
# deploy/gitlab/connector_ci.py turns on GitLab's Google Cloud IAM
# integration for <GITLAB_GROUP>/apps, sets the CONNECTOR_* CI variables
# there, and opens a merge request in each connector project whose CI file
# is older than the scaffold's. Run after workbench (it makes the
# repositories) and gitlab-setup; then gitlab-republish, so new connector
# projects get the scaffold's CI.
CONNECTOR_CI_POOL=${CONNECTOR_CI_POOL:-gitlab-connectors}
CONNECTOR_CI_PROVIDER=${CONNECTOR_CI_PROVIDER:-gitlab}

phase_connector_ci() {
  [[ -n ${GITLAB_TOKEN:-} ]] || die "GITLAB_TOKEN is not set (the deploy environment's GITLAB_TOKEN secret)"
  [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::$GITLAB_TOKEN"
  [[ -n ${CONNECTOR_REPOSITORY:-} && -n ${CONNECTOR_MR_REPOSITORY:-} ]] ||
    die "CONNECTOR_REPOSITORY and CONNECTOR_MR_REPOSITORY are not set"
  [[ $CONNECTOR_MR_REPOSITORY != "$CONNECTOR_REPOSITORY" ]] ||
    die "CONNECTOR_MR_REPOSITORY and CONNECTOR_REPOSITORY must differ: unreviewed builds go only to the first"
  local repo
  for repo in "$CONNECTOR_REPOSITORY" "$CONNECTOR_MR_REPOSITORY"; do
    gc artifacts repositories describe "$repo" --location "$REGION" >/dev/null 2>&1 ||
      die "Artifact Registry repository $repo is missing: run the workbench phase first"
  done
  local top=${GITLAB_GROUP%%/*} apps="$GITLAB_GROUP/apps" number
  number=$(gc projects describe "$PROJECT_ID" --format 'value(projectNumber)')
  local pool_name="projects/$number/locations/global/workloadIdentityPools/$CONNECTOR_CI_POOL"
  local set="principalSet://iam.googleapis.com/$pool_name"

  # The pool should hold nothing at project level: a project role would
  # reach both repositories, and builds, whatever the CI file says.
  local roles
  roles=$(gc projects get-iam-policy "$PROJECT_ID" --flatten 'bindings[].members' \
    --format 'value(bindings.role,bindings.members)' |
    awk -v a="principalSet://iam.googleapis.com/$pool_name/" -v b="principal://iam.googleapis.com/$pool_name/" \
      'index($2, a) == 1 || index($2, b) == 1 { print $1 }' | sort -u)
  [[ -z $roles ]] || die "the $CONNECTOR_CI_POOL pool holds project roles ($(echo $roles)); remove them first, connector pipelines need only their repository"

  say "Workload Identity for GitLab CI in $apps"
  gc services enable iam.googleapis.com iamcredentials.googleapis.com sts.googleapis.com \
    artifactregistry.googleapis.com >/dev/null
  gc iam workload-identity-pools describe "$CONNECTOR_CI_POOL" --location global >/dev/null 2>&1 ||
    gc iam workload-identity-pools create "$CONNECTOR_CI_POOL" --location global \
      --display-name "GitLab CI (Workbench connectors)" >/dev/null
  # GitLab's tokens for Google Cloud come from an issuer per top-level group.
  # Only tokens for projects directly in the apps group are accepted, and
  # "reviewed" is decided here from the token, not from the CI file.
  local issuer="https://auth.gcp.gitlab.com/oidc/$top"
  local condition="assertion.namespace_path == \"$apps\""
  local mapping='google.subject="project_id:" + assertion.project_id + ":job_id:" + assertion.job_id'
  mapping+=',attribute.project_path=assertion.project_path,attribute.namespace_path=assertion.namespace_path'
  mapping+=',attribute.reviewed=(assertion.ref_protected == "true" && assertion.pipeline_source != "merge_request_event") ? "true" : "false"'
  local verb=create-oidc
  gc iam workload-identity-pools providers describe "$CONNECTOR_CI_PROVIDER" --location global \
    --workload-identity-pool "$CONNECTOR_CI_POOL" >/dev/null 2>&1 && verb=update-oidc
  retry gc iam workload-identity-pools providers "$verb" "$CONNECTOR_CI_PROVIDER" --location global \
    --workload-identity-pool "$CONNECTOR_CI_POOL" --display-name "GitLab ($top)" \
    --issuer-uri "$issuer" --attribute-mapping "$mapping" --attribute-condition "$condition" >/dev/null
  echo "  pool $CONNECTOR_CI_POOL, provider $CONNECTOR_CI_PROVIDER: $issuer, $apps only"

  say "Roles: which pipelines may push where"
  # Writer includes reading, so a pipeline can also read back its image.
  retry gc artifacts repositories add-iam-policy-binding "$CONNECTOR_REPOSITORY" --location "$REGION" \
    --member "$set/attribute.reviewed/true" --role roles/artifactregistry.writer --format none
  retry gc artifacts repositories add-iam-policy-binding "$CONNECTOR_MR_REPOSITORY" --location "$REGION" \
    --member "$set/attribute.reviewed/false" --role roles/artifactregistry.writer --format none
  echo "  reviewed builds -> $CONNECTOR_REPOSITORY, merge requests -> $CONNECTOR_MR_REPOSITORY"

  say "GitLab: Google Cloud IAM integration, CI variables and CI file updates on $apps"
  GITLAB_BASE_URL=$GITLAB_BASE_URL python3 "$ROOT/deploy/gitlab/connector_ci.py" --group "$GITLAB_GROUP" \
    --gcp-project "$PROJECT_ID" --gcp-project-number "$number" --region "$REGION" \
    --pool "$CONNECTOR_CI_POOL" --provider "$CONNECTOR_CI_PROVIDER" \
    --repository "$CONNECTOR_REPOSITORY" --mr-repository "$CONNECTOR_MR_REPOSITORY" \
    --ci-file "$ROOT/scaffolds/python-mcp-server/.gitlab-ci.yml"
  echo "  next: gitlab-republish, so new connector projects get the scaffold's CI"
}

# phase_tools creates the Google Cloud resources the builder's tools use and
# deploys the tool servers (gitlab, build, cloudrun, artifactregistry, browser
# and, when configured, jira) with their RemoteMCPServers in the agents'
# namespace. Needs gitlab-setup first.
phase_tools() {
  kubeconfig
  deploy_hold
  [[ -s $STATE/secrets/gitlab.env ]] || die "run up.sh gitlab-setup first"
  [[ -n ${GITLAB_TOKEN:-} ]] || die "GITLAB_TOKEN is not set"
  [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::$GITLAB_TOKEN"
  # shellcheck disable=SC1091
  source "$STATE/secrets/gitlab.env"
  local number pool build_sa preview_sa bucket
  number=$(gc projects describe "$PROJECT_ID" --format 'value(projectNumber)')
  pool="principal://iam.googleapis.com/projects/$number/locations/global/workloadIdentityPools/$PROJECT_ID.svc.id.goog/subject/ns/workbench-tools/sa"
  build_sa="workbench-builds@$PROJECT_ID.iam.gserviceaccount.com"
  preview_sa="workbench-preview@$PROJECT_ID.iam.gserviceaccount.com"
  bucket="$PROJECT_ID-workbench-build-sources"

  say "Google Cloud resources for builds and previews"
  gc services enable cloudbuild.googleapis.com run.googleapis.com artifactregistry.googleapis.com logging.googleapis.com >/dev/null
  gc artifacts repositories describe builds --location "$REGION" >/dev/null 2>&1 ||
    gc artifacts repositories create builds --location "$REGION" --repository-format docker \
      --description "Workbench app images built by build-mcp" >/dev/null
  gcloud storage buckets describe "gs://$bucket" >/dev/null 2>&1 ||
    gcloud storage buckets create "gs://$bucket" --project "$PROJECT_ID" --location "$REGION" \
      --uniform-bucket-level-access --public-access-prevention >/dev/null
  echo '{"rule":[{"action":{"type":"Delete"},"condition":{"age":7}}]}' > "$STATE/lifecycle.json"
  gcloud storage buckets update "gs://$bucket" --lifecycle-file "$STATE/lifecycle.json" >/dev/null
  rm -f "$STATE/lifecycle.json"
  local sa
  for sa in workbench-builds:"Workbench app image builds" workbench-preview:"Workbench preview apps (Firestore only)"; do
    gc iam service-accounts describe "${sa%%:*}@$PROJECT_ID.iam.gserviceaccount.com" >/dev/null 2>&1 ||
      gc iam service-accounts create "${sa%%:*}" --display-name "${sa#*:}" >/dev/null
  done
  echo "  builds repository, staging bucket (7-day lifecycle), build and preview service accounts"

  say "Roles (Workload Identity for the tool servers)"
  grant_project() { retry gc projects add-iam-policy-binding "$PROJECT_ID" --member "$1" --role "$2" --condition None; }
  grant_project "serviceAccount:$build_sa" roles/logging.logWriter
  retry gc artifacts repositories add-iam-policy-binding builds --location "$REGION" \
    --member "serviceAccount:$build_sa" --role roles/artifactregistry.writer
  retry gcloud storage buckets add-iam-policy-binding "gs://$bucket" --member "serviceAccount:$build_sa" \
    --role roles/storage.objectViewer
  # build-mcp: start builds as workbench-builds, write sources.
  grant_project "$pool/build-mcp" roles/cloudbuild.builds.editor
  # Read its builds' logs, so a failed build or a check run can say why.
  grant_project "$pool/build-mcp" roles/logging.viewer
  retry gcloud storage buckets add-iam-policy-binding "gs://$bucket" --member "$pool/build-mcp" \
    --role roles/storage.objectCreator
  retry gc iam service-accounts add-iam-policy-binding "$build_sa" --member "$pool/build-mcp" \
    --role roles/iam.serviceAccountUser
  # cloudrun-mcp: manage preview services running as workbench-preview, read their logs.
  grant_project "$pool/cloudrun-mcp" roles/run.admin
  grant_project "$pool/cloudrun-mcp" roles/logging.viewer
  retry gc iam service-accounts add-iam-policy-binding "$preview_sa" --member "$pool/cloudrun-mcp" \
    --role roles/iam.serviceAccountUser
  # Cloud Run checks that whoever deploys an image may download it.
  retry gc artifacts repositories add-iam-policy-binding builds --location "$REGION" \
    --member "$pool/cloudrun-mcp" --role roles/artifactregistry.reader
  # artifactregistry-mcp: read the builds repository.
  retry gc artifacts repositories add-iam-policy-binding builds --location "$REGION" \
    --member "$pool/artifactregistry-mcp" --role roles/artifactregistry.reader
  # The Verifier (ADR 0016) opens test versions in browser-mcp as its own
  # Google identity. It needs no role: cloudrun-mcp grants it IAP access on
  # each test version, and it acts through Workload Identity (a GSA, since
  # passing IAP takes an ID token, which the metadata server mints for one).
  gc iam service-accounts describe "$VERIFIER_GSA" >/dev/null 2>&1 ||
    gc iam service-accounts create wb-verifier --display-name "Workbench Verifier (opens test versions)" >/dev/null
  retry gc iam service-accounts add-iam-policy-binding "$VERIFIER_GSA" --role roles/iam.workloadIdentityUser \
    --member "serviceAccount:$PROJECT_ID.svc.id.goog[workbench-tools/browser-mcp]"
  echo "  granted"

  # Test versions that keep data use Firestore (Native mode): one shared
  # (default) database, each app in collections prefixed with its name. The
  # preview identity may read and write it, and nothing else in the project.
  say "Firestore for test versions"
  gc services enable firestore.googleapis.com >/dev/null
  if ! gc firestore databases describe --database='(default)' >/dev/null 2>&1; then
    retry gc firestore databases create --database='(default)' --location="$REGION" --type=firestore-native >/dev/null
    echo "  created the (default) database in $REGION"
  else
    echo "  the (default) database exists"
  fi
  grant_project "serviceAccount:$preview_sa" roles/datastore.user

  # Test versions open in a browser behind IAP (Google sign-in, access per
  # person or group). IAP calls Cloud Run as its service agent; cloudrun-mcp
  # grants access on each test version.
  say "IAP for test versions"
  gc services enable iap.googleapis.com >/dev/null
  # Create IAP's service agent (gcloud's command for this is beta-only).
  local code
  code=$(curl -s -o "$STATE/iap-identity.json" -w '%{http_code}' -X POST \
    -H "Authorization: Bearer $(gcloud auth print-access-token)" -H 'Content-Type: application/json' -d '{}' \
    "https://serviceusage.googleapis.com/v1beta1/projects/$number/services/iap.googleapis.com:generateServiceIdentity")
  [[ $code == 200 ]] || { head -c 300 "$STATE/iap-identity.json" >&2; die "cannot create IAP's service agent (HTTP $code)"; }
  rm -f "$STATE/iap-identity.json"
  grant_project "serviceAccount:service-$number@gcp-sa-iap.iam.gserviceaccount.com" roles/run.invoker
  grant_project "$pool/cloudrun-mcp" roles/iap.admin
  # Without a Google Workspace organization, IAP needs its own OAuth client
  # for personal Google accounts. The client secret comes from the deploy
  # environment and is written only to a private temporary file.
  if [[ -n ${IAP_OAUTH_CLIENT_SECRET:-} && -n ${WORKBENCH_GOOGLE_CLIENT_ID:-} ]]; then
    [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::$IAP_OAUTH_CLIENT_SECRET"
    local iapfile="$STATE/iap-settings.yaml"
    (umask 077; printf 'access_settings:\n  oauth_settings:\n    client_id: %s\n    client_secret: %s\n' \
      "$WORKBENCH_GOOGLE_CLIENT_ID" "$IAP_OAUTH_CLIENT_SECRET" > "$iapfile")
    if gc iap settings set "$iapfile" --resource-type=iap_web >/dev/null 2>"$STATE/iap.err"; then
      echo "  IAP uses the web app's OAuth client (personal Google accounts can sign in)"
    else
      grep -vi secret "$STATE/iap.err" >&2 || true
      echo "  warning: could not set IAP's OAuth client; personal Google accounts may be refused" >&2
    fi
    rm -f "$iapfile" "$STATE/iap.err"
  else
    echo "  note: IAP_OAUTH_CLIENT_SECRET is not set; without a Workspace organization, IAP sign-in may fail"
  fi

  say "Tool servers"
  kubectl create namespace workbench-tools --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n workbench-tools create secret generic gitlab-mcp-token --from-literal=token="$GITLAB_TOKEN" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  NAMESPACE=$NAMESPACE REGISTRY=$REGISTRY TAG=$TAG PROJECT_ID=$PROJECT_ID REGION=$REGION \
    GITLAB_BASE_URL=$GITLAB_BASE_URL GITLAB_ALLOWED_GROUP=$GITLAB_ALLOWED_GROUP GITLAB_TEMPLATE_GROUP=$GITLAB_TEMPLATE_GROUP \
    BUILD_BUCKET=$bucket BUILD_SA=$build_sa PREVIEW_SA=$preview_sa VERIFIER_SA=$VERIFIER_GSA \
    PREVIEW_PROXY_SA="$(gc iam service-accounts describe "$SERVER_GSA" --format 'value(email)' 2>/dev/null || true)" \
    python3 -c 'import os,string,sys; print(string.Template(sys.stdin.read()).substitute(os.environ))' \
    < "$ROOT/deploy/tools/tools.yaml.tmpl" | kubectl apply -f -
  local servers="gitlab-mcp build-mcp cloudrun-mcp artifactregistry-mcp browser-mcp"
  # jira-mcp (ADR 0016) needs a Jira site and a bot account's API token.
  if [[ -n ${JIRA_BASE_URL:-} && -n ${JIRA_USER:-} && -n ${JIRA_TOKEN:-} && -n ${JIRA_ALLOWED_PROJECTS:-} ]]; then
    [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::$JIRA_TOKEN"
    kubectl -n workbench-tools create secret generic jira-mcp-token --from-literal=token="$JIRA_TOKEN" \
      --dry-run=client -o yaml | kubectl apply -f - >/dev/null
    NAMESPACE=$NAMESPACE REGISTRY=$REGISTRY TAG=$TAG JIRA_BASE_URL=$JIRA_BASE_URL JIRA_FLAVOR=${JIRA_FLAVOR:-cloud} \
      JIRA_USER=$JIRA_USER JIRA_ALLOWED_PROJECTS=$JIRA_ALLOWED_PROJECTS \
      python3 -c 'import os,string,sys; print(string.Template(sys.stdin.read()).substitute(os.environ))' \
      < "$ROOT/deploy/tools/jira.yaml.tmpl" | kubectl apply -f -
    servers="$servers jira-mcp"
  else
    echo "  jira-mcp skipped: set JIRA_BASE_URL, JIRA_USER, JIRA_TOKEN and JIRA_ALLOWED_PROJECTS to deploy it"
  fi
  local d ok=1
  for d in $servers; do
    if ! kubectl -n workbench-tools rollout status "deploy/$d" --timeout 3m; then
      ok=
      kubectl -n workbench-tools logs "deploy/$d" --tail=30 >&2 || true
    fi
  done
  [[ -n $ok ]] || die "a tool server did not start (logs above)"
}

# phase_builder deploys the Gemini builder agent (needs model and tools).
phase_builder() {
  kubeconfig
  deploy_hold
  kubectl -n "$NAMESPACE" get modelconfig workbench-gemini >/dev/null 2>&1 || die "run up.sh model first"
  [[ -n $(agents_model) ]] || die "ModelConfig workbench-gemini calls Vertex AI directly, so the builder would not be
  metered: run up.sh gateway (if not yet), then up.sh model, which routes it through the gateway (ADR 0019, phase 0)"
  gateway_running || die "the model gateway is not running (up.sh gateway-check says why)"
  say "The platform agents' model gateway key ($AGENTS_KEY_ALIAS)"
  agents_gateway_key
  kubectl -n "$NAMESPACE" get remotemcpserver gitlab-mcp >/dev/null 2>&1 || die "run up.sh tools first"
  atelet_registry_check
  say "Builder agent and its helpers (Gemini)"
  local a args=()
  for a in builder planner tester reviewer; do
    args+=(--from-file="$a.md=$ROOT/deploy/agents/$a-gemini.md")
  done
  # The Verifier's prompt is the same for both harnesses (agents/prompts).
  args+=(--from-file="verifier.md=$ROOT/agents/prompts/verifier.md")
  kubectl -n "$NAMESPACE" create configmap workbench-builder-prompt "${args[@]}" --dry-run=client -o yaml | kubectl apply -f -
  NAMESPACE=$NAMESPACE python3 -c 'import os,string,sys; print(string.Template(sys.stdin.read()).substitute(os.environ))' \
    < "$ROOT/deploy/agents/builder-gemini.yaml.tmpl" | kubectl apply -f -
  if ! kubectl -n "$NAMESPACE" wait agent/workbench-builder --for=condition=Ready --timeout 5m; then
    kubectl -n "$NAMESPACE" get agent workbench-builder -o jsonpath='{.status}' >&2; echo >&2
    for a in builder planner tester reviewer; do
      echo "--- agenttemplate/workbench-$a" >&2
      kubectl -n "$NAMESPACE" get agenttemplate "workbench-$a" -o jsonpath='{.status}' >&2 || true; echo >&2
    done
    local r
    for r in workbench-api gitlab-mcp build-mcp artifactregistry-mcp cloudrun-mcp; do
      echo "--- remotemcpserver/$r" >&2
      kubectl -n "$NAMESPACE" get remotemcpserver "$r" -o jsonpath='{.status.conditions}' >&2 || true; echo >&2
    done
    return 1
  fi
  apply_verifier
  # Once here, so each agent's render_agent pipeline reuses it.
  skills_image
  # The Analyst and the Designer before the Concierge: it hands report
  # questions and screen reviews to them.
  apply_analyst
  apply_designer
  apply_agent_builder
  apply_concierge
  apply_connector_builder
  load_exposure
  [[ -n $EXPOSED ]] && echo "The Concierge is the web app's default agent at https://$EXPOSE_HOST (after the next workbench or expose run); it hands goals' tasks to the builder."
  # The crews' bots need the same model, harness and tool servers.
  apply_bot_pack
}

# apply_verifier deploys the Verifier (deploy/agents/verifier-gemini.yaml.tmpl,
# ADR 0016) on the builder's gateway ModelConfig. It uses a phase's test
# version in browser-mcp, which up.sh tools deploys, and reads PLAN.md
# through gitlab-mcp. phase_builder has already applied its prompt.
apply_verifier() {
  kubectl -n "$NAMESPACE" get remotemcpserver browser-mcp >/dev/null 2>&1 ||
    die "RemoteMCPServer browser-mcp is missing: run up.sh tools first (the Verifier opens test versions in it)"
  # Evidence (P2.9): browser-mcp, as wb-verifier, keeps every screenshot
  # create-only as screenshots/<sha256>.png; the server reads the ones a
  # check cites, for the goal's people. Kept 90 days.
  local evidence="$PROJECT_ID-workbench-evidence"
  say "Evidence bucket gs://$evidence"
  gcloud storage buckets describe "gs://$evidence" >/dev/null 2>&1 ||
    gcloud storage buckets create "gs://$evidence" --project "$PROJECT_ID" --location "$REGION" \
      --uniform-bucket-level-access --public-access-prevention >/dev/null
  echo '{"rule":[{"action":{"type":"Delete"},"condition":{"age":90}}]}' > "$STATE/evidence-lifecycle.json"
  gcloud storage buckets update "gs://$evidence" --lifecycle-file "$STATE/evidence-lifecycle.json" >/dev/null
  rm -f "$STATE/evidence-lifecycle.json"
  retry gcloud storage buckets add-iam-policy-binding "gs://$evidence" --member "serviceAccount:$VERIFIER_GSA" \
    --role roles/storage.objectCreator >/dev/null
  retry gcloud storage buckets add-iam-policy-binding "gs://$evidence" --member "serviceAccount:$SERVER_GSA" \
    --role roles/storage.objectViewer >/dev/null
  echo "  written by $VERIFIER_GSA (create only), read by $SERVER_GSA; set work.evidenceBucket: $evidence"
  say "Verifier agent (Gemini, through the gateway)"
  NAMESPACE=$NAMESPACE python3 -c 'import os,string,sys; print(string.Template(sys.stdin.read()).substitute(os.environ))' \
    < "$ROOT/deploy/agents/verifier-gemini.yaml.tmpl" | kubectl apply -f -
  if ! kubectl -n "$NAMESPACE" wait agent/workbench-verifier --for=condition=Ready --timeout 5m; then
    kubectl -n "$NAMESPACE" get agent workbench-verifier -o jsonpath='{.status}' >&2; echo >&2
    echo "--- agenttemplate/workbench-verifier" >&2
    kubectl -n "$NAMESPACE" get agenttemplate workbench-verifier -o jsonpath='{.status}' >&2 || true; echo >&2
    echo "--- remotemcpserver/browser-mcp" >&2
    kubectl -n "$NAMESPACE" get remotemcpserver browser-mcp -o jsonpath='{.status.conditions}' >&2 || true; echo >&2
    return 1
  fi
}

# render_prompt OUT PROMPT writes PROMPT to OUT with ${NAMESPACE} filled in.
render_prompt() {
  NAMESPACE=$NAMESPACE python3 -c 'import os,sys; open(sys.argv[2], "w").write(open(sys.argv[1]).read().replace("${NAMESPACE}", os.environ["NAMESPACE"]))' "$2" "$1"
}

# BEGIN render_agent
# skills_pin sets SKILLS_COMMIT, the last commit that changed agents/skills
# (P2.26, option D; Brett, 15 Dec 2026). The platform agents' skills image is
# built from that commit (skills_image), so a deploy that changes no skill
# restarts no agent, and a skill changes only through a reviewed pull
# request. It refuses a working tree whose skills differ from that commit,
# and a commit the remote does not have yet.
skills_pin() {
  [[ -n ${SKILLS_COMMIT:-} ]] && return 0
  [[ $(git -C "$ROOT" rev-parse --is-shallow-repository) == false ]] ||
    die "this checkout is shallow, so the last commit that changed agents/skills is unknown (fetch the full history: actions/checkout fetch-depth: 0)"
  local dir=agents/skills commit
  commit=$(git -C "$ROOT" log -1 --format=%H -- "$dir")
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || die "cannot find the last commit that changed $dir"
  git -C "$ROOT" diff --quiet "$commit" -- "$dir" ||
    die "$dir has changes that are not committed; commit and push them first (the skills image is built from a reviewed commit)"
  [[ -z $(git -C "$ROOT" ls-files --others --exclude-standard -- "$dir") ]] ||
    die "$dir has files that are not committed; commit and push them first (the skills image is built from a reviewed commit)"
  [[ -n $(git -C "$ROOT" branch -r --contains "$commit" 2>/dev/null) ]] ||
    die "commit $commit (the last change to $dir) is not on the remote yet; push it first (the skills image is built from a reviewed commit)"
  SKILLS_COMMIT=$commit
}

# skills_image sets SKILLS_IMAGE, the platform agents' skills image pinned by
# digest: $REGISTRY/workbench-skills, tagged with SKILLS_COMMIT and built from
# agents/skills by agents/image/skills.Dockerfile (FROM scratch, plugin.json
# and skills/). kagent's Substrate mounts it read-only before the agent's
# golden build, with no download from inside the agent. Git sources would be
# fetched during that build, which may reach only kagent itself, so the
# agent crashed (16 Dec 2026). The image is built once per skills commit and
# reused after, so its digest stays the same until a skill changes. Everything
# it says goes to stderr: render_agent's stdout is the manifest kubectl applies.
skills_image() {
  [[ -n ${SKILLS_IMAGE:-} ]] && return 0
  skills_pin
  local repo="$REGISTRY/workbench-skills" digest id status
  digest=$(gc artifacts docker images describe "$repo:$SKILLS_COMMIT" --format 'value(image_summary.digest)' 2>/dev/null || true)
  if [[ -z $digest ]]; then
    echo "  Building the skills image $repo:$SKILLS_COMMIT" >&2
    id=$(gc builds submit "$ROOT" --region "$REGION" --config "$ROOT/deploy/gcp/skills-cloudbuild.yaml" \
      --substitutions "_IMAGE=$repo:$SKILLS_COMMIT" --async --format='value(id)')
    build_wait "$id" >&2
    digest=$(gc artifacts docker images describe "$repo:$SKILLS_COMMIT" --format 'value(image_summary.digest)')
  fi
  [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || die "no digest for the skills image $repo:$SKILLS_COMMIT"
  SKILLS_IMAGE="$repo@$digest"
  echo "  Skills from $SKILLS_IMAGE (agents/skills at ${SKILLS_COMMIT:0:7})" >&2
}

# render_agent TEMPLATE renders a platform agent's manifest: ${NAMESPACE} and
# ${SKILLS_IMAGE} (skills_image). Its stdout is piped into kubectl apply, so
# it prints the manifest and nothing else (deploy/gcp/test_render_agent.sh).
# Call skills_image first in the calling shell, so a pipeline's subshell does
# not look the image up again.
render_agent() {
  skills_image
  NAMESPACE=$NAMESPACE SKILLS_IMAGE=$SKILLS_IMAGE \
    python3 -c 'import os,string,sys; print(string.Template(sys.stdin.read()).substitute(os.environ))' < "$1"
}
# END render_agent

# apply_analyst deploys the Analyst (P3.1): bigquery-mcp, read-only
# (deploy/tools/bigquery.yaml.tmpl), and the Analyst agent
# (deploy/agents/analyst-gemini.yaml.tmpl) on the builder's gateway
# ModelConfig. bigquery-mcp acts as wb-analyst, a Google service account
# with BigQuery Job User on the project and READER only on the datasets in
# ANALYST_DATASETS (comma or space separated, in this project). Without
# any, the Analyst can read Google's public datasets and nothing of the
# company's. Workbench's own audit dataset is never one of them.
# ANALYST_BQ_LOCATION (default US) is where its queries run and must match
# those datasets; ANALYST_MAX_BYTES_BILLED caps each query (default 1 GiB).
apply_analyst() {
  local ds rc datasets=() location=${ANALYST_BQ_LOCATION:-US}
  local ANALYST_GSA="wb-analyst@${PROJECT_ID}.iam.gserviceaccount.com"
  IFS=', ' read -ra datasets <<<"${ANALYST_DATASETS:-}"
  for ds in "${datasets[@]}"; do
    [[ -z $ds ]] && continue
    [[ $ds == "$AUDIT_DATASET" ]] && die "ANALYST_DATASETS names $AUDIT_DATASET, Workbench's audit trail; the Analyst may not read it"
    [[ $ds =~ ^[A-Za-z0-9_]+$ ]] || die "ANALYST_DATASETS: $ds is not a dataset ID in $PROJECT_ID"
  done
  say "bigquery-mcp for the Analyst (read-only, as $ANALYST_GSA)"
  gc iam service-accounts describe "$ANALYST_GSA" >/dev/null 2>&1 ||
    gc iam service-accounts create wb-analyst --display-name "Workbench Analyst (reads BigQuery)" >/dev/null
  retry gc iam service-accounts add-iam-policy-binding "$ANALYST_GSA" --role roles/iam.workloadIdentityUser \
    --member "serviceAccount:$PROJECT_ID.svc.id.goog[workbench-tools/bigquery-mcp]" >/dev/null
  retry gc projects add-iam-policy-binding "$PROJECT_ID" --member "serviceAccount:$ANALYST_GSA" \
    --role roles/bigquery.jobUser --condition None >/dev/null
  # Dataset access is BigQuery's own list; READER is BigQuery Data Viewer.
  for ds in "${datasets[@]}"; do
    [[ -z $ds ]] && continue
    bq --project_id "$PROJECT_ID" show --format=prettyjson "$PROJECT_ID:$ds" > "$STATE/analyst-dataset.json" ||
      die "cannot read dataset $PROJECT_ID:$ds (ANALYST_DATASETS)"
    rc=0
    python3 - "$STATE/analyst-dataset.json" "$ANALYST_GSA" <<'PY' || rc=$?
import json, sys
path, email = sys.argv[1], sys.argv[2]
d = json.load(open(path))
acc = d.setdefault("access", [])
if any(a.get("userByEmail") == email for a in acc):
    sys.exit(3)
acc.append({"role": "READER", "userByEmail": email})
json.dump(d, open(path, "w"))
PY
    case $rc in
      0) retry bq --project_id "$PROJECT_ID" update --source "$STATE/analyst-dataset.json" "$PROJECT_ID:$ds" >/dev/null ;;
      3) ;;
      *) die "cannot read $ds's access list" ;;
    esac
    rm -f "$STATE/analyst-dataset.json"
    echo "  reads $PROJECT_ID:$ds"
  done
  [[ -n ${datasets[*]:-} ]] || echo "  ANALYST_DATASETS is not set: the Analyst reads public datasets only"
  kubectl create namespace workbench-tools --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  NAMESPACE=$NAMESPACE REGISTRY=$REGISTRY TAG=$TAG PROJECT_ID=$PROJECT_ID BQ_LOCATION=$location ANALYST_SA=$ANALYST_GSA \
    BQ_MAX_BYTES_BILLED=${ANALYST_MAX_BYTES_BILLED:-1073741824} \
    python3 -c 'import os,string,sys; print(string.Template(sys.stdin.read()).substitute(os.environ))' \
    < "$ROOT/deploy/tools/bigquery.yaml.tmpl" | kubectl apply -f -
  if ! kubectl -n workbench-tools rollout status deploy/bigquery-mcp --timeout 3m; then
    kubectl -n workbench-tools logs deploy/bigquery-mcp --tail=30 >&2 || true
    die "bigquery-mcp did not start (logs above)"
  fi
  say "Analyst agent (Gemini, through the gateway)"
  render_prompt "$STATE/analyst.md" "$ROOT/deploy/agents/analyst-gemini.md"
  kubectl -n "$NAMESPACE" create configmap workbench-analyst-prompt --from-file="analyst.md=$STATE/analyst.md" \
    --dry-run=client -o yaml | kubectl apply -f -
  render_agent "$ROOT/deploy/agents/analyst-gemini.yaml.tmpl" | kubectl apply -f -
  if ! kubectl -n "$NAMESPACE" wait agent/workbench-analyst --for=condition=Ready --timeout 5m; then
    kubectl -n "$NAMESPACE" get agent workbench-analyst -o jsonpath='{.status}' >&2; echo >&2
    echo "--- agenttemplate/workbench-analyst" >&2
    kubectl -n "$NAMESPACE" get agenttemplate workbench-analyst -o jsonpath='{.status}' >&2 || true; echo >&2
    echo "--- remotemcpserver/bigquery-mcp" >&2
    kubectl -n "$NAMESPACE" get remotemcpserver bigquery-mcp -o jsonpath='{.status.conditions}' >&2 || true; echo >&2
    return 1
  fi
}

# apply_designer deploys the Designer (deploy/agents/designer-gemini.yaml.tmpl,
# P2.16) on the builder's gateway ModelConfig. It reviews and comments on
# an app's screens through browser-mcp and gitlab-mcp's read tools, and
# makes no images (Brett, 13 Dec 2026).
apply_designer() {
  kubectl -n "$NAMESPACE" get remotemcpserver browser-mcp >/dev/null 2>&1 ||
    die "RemoteMCPServer browser-mcp is missing: run up.sh tools first (the Designer walks test versions in it)"
  say "Designer agent (Gemini, through the gateway)"
  render_prompt "$STATE/designer.md" "$ROOT/deploy/agents/designer-gemini.md"
  kubectl -n "$NAMESPACE" create configmap workbench-designer-prompt --from-file="designer.md=$STATE/designer.md" \
    --dry-run=client -o yaml | kubectl apply -f -
  render_agent "$ROOT/deploy/agents/designer-gemini.yaml.tmpl" | kubectl apply -f -
  if ! kubectl -n "$NAMESPACE" wait agent/workbench-designer --for=condition=Ready --timeout 5m; then
    kubectl -n "$NAMESPACE" get agent workbench-designer -o jsonpath='{.status}' >&2; echo >&2
    echo "--- agenttemplate/workbench-designer" >&2
    kubectl -n "$NAMESPACE" get agenttemplate workbench-designer -o jsonpath='{.status}' >&2 || true; echo >&2
    return 1
  fi
}

# apply_agent_builder deploys the agent builder
# (deploy/agents/agent-builder-gemini.yaml.tmpl) on the builder's gateway
# ModelConfig, before the Concierge, which hands "make me a bot" to it. It
# saves new bots as drafts the person owns in their crew (bot_draft), and
# turns nothing on.
apply_agent_builder() {
  say "Agent builder (Gemini, through the gateway)"
  render_prompt "$STATE/agent-builder.md" "$ROOT/deploy/agents/agent-builder-gemini.md"
  kubectl -n "$NAMESPACE" create configmap workbench-agent-builder-prompt --from-file="agent-builder.md=$STATE/agent-builder.md" \
    --dry-run=client -o yaml | kubectl apply -f -
  render_agent "$ROOT/deploy/agents/agent-builder-gemini.yaml.tmpl" | kubectl apply -f -
  if ! kubectl -n "$NAMESPACE" wait agent/workbench-agent-builder --for=condition=Ready --timeout 5m; then
    kubectl -n "$NAMESPACE" get agent workbench-agent-builder -o jsonpath='{.status}' >&2; echo >&2
    echo "--- agenttemplate/workbench-agent-builder" >&2
    kubectl -n "$NAMESPACE" get agenttemplate workbench-agent-builder -o jsonpath='{.status}' >&2 || true; echo >&2
    return 1
  fi
}

# apply_concierge deploys the Concierge (deploy/agents/concierge-gemini.yaml.tmpl,
# ADR 0021), the agent a new chat starts with, on the builder's gateway
# ModelConfig. Its goals' tasks go to the builder and the Verifier.
apply_concierge() {
  say "Concierge agent (Gemini, through the gateway)"
  render_prompt "$STATE/concierge.md" "$ROOT/deploy/agents/concierge-gemini.md"
  kubectl -n "$NAMESPACE" create configmap workbench-concierge-prompt --from-file="concierge.md=$STATE/concierge.md" \
    --dry-run=client -o yaml | kubectl apply -f -
  render_agent "$ROOT/deploy/agents/concierge-gemini.yaml.tmpl" | kubectl apply -f -
  if ! kubectl -n "$NAMESPACE" wait agent/workbench-concierge --for=condition=Ready --timeout 5m; then
    kubectl -n "$NAMESPACE" get agent workbench-concierge -o jsonpath='{.status}' >&2; echo >&2
    echo "--- agenttemplate/workbench-concierge" >&2
    kubectl -n "$NAMESPACE" get agenttemplate workbench-concierge -o jsonpath='{.status}' >&2 || true; echo >&2
    return 1
  fi
}

# apply_connector_builder deploys the connector builder and its reviewer
# (deploy/agents/connector-builder-gemini.yaml.tmpl, P4.3) on the builder's
# gateway ModelConfig. It builds a connector (an MCP server) as a GitLab
# project from the python-mcp-server template, which up.sh gitlab-setup or
# gitlab-republish publishes, and runs its checks through build-mcp. It
# deploys nothing: no cluster or Cloud Run tool is bound to it.
apply_connector_builder() {
  say "Connector builder agent and its reviewer (Gemini, through the gateway)"
  render_prompt "$STATE/connector-builder.md" "$ROOT/deploy/agents/connector-builder-gemini.md"
  kubectl -n "$NAMESPACE" create configmap workbench-connector-builder-prompt \
    --from-file="connector-builder.md=$STATE/connector-builder.md" \
    --from-file="connector-reviewer.md=$ROOT/deploy/agents/connector-reviewer-gemini.md" \
    --dry-run=client -o yaml | kubectl apply -f -
  render_agent "$ROOT/deploy/agents/connector-builder-gemini.yaml.tmpl" | kubectl apply -f -
  if ! kubectl -n "$NAMESPACE" wait agent/workbench-connector-builder --for=condition=Ready --timeout 5m; then
    kubectl -n "$NAMESPACE" get agent workbench-connector-builder -o jsonpath='{.status}' >&2; echo >&2
    local a
    for a in connector-builder connector-reviewer; do
      echo "--- agenttemplate/workbench-$a" >&2
      kubectl -n "$NAMESPACE" get agenttemplate "workbench-$a" -o jsonpath='{.status}' >&2 || true; echo >&2
    done
    return 1
  fi
}

# The bot pack (agents/bots, ADRs 0010 and 0021): each bot's AgentTemplate,
# Agent and the shared prompts ConfigMap, applied into every active crew's
# namespace (crew-<slug>), which the crew provisioner labels
# workbench.dev/crew. BOT_CREWS (slugs, namespaces or names, comma or space
# separated) limits it to some crews; BOTS_WAIT=2m is how long to wait for
# each crew's Agents to be Ready.
BOT_PACK="$ROOT/agents/bots"
BOT_LABEL=workbench.dev/bot

# bot_pack_py MODE ARGS... works on the rendered pack (kubectl kustomize):
#   needs PACK          what each bot needs in its namespace: "bot kind name"
#   names PACK          the bots' names
#   render PACK NS PRESENT OUT [MANAGED]
#                       writes to OUT the pack re-targeted at NS, without the
#                       bots whose needs are not all in PRESENT ("kind name"
#                       lines) and without those MANAGED names (bots whose
#                       Agent the Workbench server applies, P1.29), and prints
#                       which bots it left out and why
bot_pack_py() {
  python3 - "$@" <<'PY'
import sys, yaml

mode, path = sys.argv[1], sys.argv[2]
docs = [d for d in yaml.safe_load_all(open(path)) if d]

def walk(node, where):
    # The pack refers to everything by local name. A namespace anywhere but
    # an object's own metadata would point outside the crew: refuse it.
    if isinstance(node, dict):
        for k, v in node.items():
            if k == "namespace" and where != "metadata":
                sys.exit("agents/bots: a namespace outside metadata (%s); the pack must use local names" % where)
            walk(v, k)
    elif isinstance(node, list):
        for v in node:
            walk(v, where)

def bot(d):
    return ((d.get("metadata") or {}).get("labels") or {}).get("workbench.dev/bot")

needs = {}
for d in docs:
    walk(d.get("spec") or {}, "spec")
    b, spec = bot(d), d.get("spec") or {}
    if not b:
        continue
    n = needs.setdefault(b, set())
    if d["kind"] == "AgentTemplate":
        n.add(("ModelConfig", (spec.get("modelConfig") or {}).get("name") or "default-model-config"))
        for t in spec.get("tools") or []:
            s = (t.get("mcp") or {}).get("server") or {}
            if s.get("name"):
                n.add((s.get("kind") or "RemoteMCPServer", s["name"]))
    elif d["kind"] == "Agent":
        h = (spec.get("harnessRef") or {}).get("name")
        if h:
            n.add(("Harness", h))

if mode == "needs":
    for b in sorted(needs):
        for kind, name in sorted(needs[b]):
            print(b, kind, name)
elif mode == "names":
    print(" ".join(sorted(needs)))
elif mode == "render":
    ns, present, out = sys.argv[3], sys.argv[4], sys.argv[5]
    have = {tuple(l.split()) for l in open(present) if l.strip()}
    # The server applies these bots' Agents from the same pack, with the
    # bot record's tools and model (P1.29): applying the pack's over them
    # would undo a crew's edits, so they are left to it.
    managed = set(open(sys.argv[6]).read().split()) if len(sys.argv) > 6 else set()
    left = {b for b in needs if b in managed}
    for b in sorted(left):
        print("    %s: the Workbench server applies its Agent (workbench.dev/managed-by=workbench-server); left to it" % b)
    skip = {b: sorted(needs[b] - have) for b in sorted(needs) if b not in left and needs[b] - have}
    if not left and len(skip) == len(needs):
        lacks = sorted(set().union(*needs.values()) - have)
        print("    skipped: the namespace lacks %s" % ", ".join("%s %s" % m for m in lacks))
    else:
        for b, missing in skip.items():
            print("    %s left out: needs %s" % (b, ", ".join("%s %s" % m for m in missing)))
    keep = []
    for d in docs:
        if bot(d) in skip or bot(d) in left:
            continue
        d.setdefault("metadata", {})["namespace"] = ns
        keep.append(d)
    ready = len(needs) - len(skip) - len(left)
    with open(out, "w") as f:
        if ready:
            yaml.safe_dump_all(keep, f, sort_keys=False)
    print("READY %d" % ready)
    print("LEFT %d" % len(left))
PY
}

# bundled_pg_pod prints kagent's bundled PostgreSQL pod, if it runs.
bundled_pg_pod() {
  kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database \
    --field-selector=status.phase=Running -o name 2>/dev/null | head -1
}

# bot_crews prints "namespace<TAB>crew name" for every active crew: the
# crews Workbench's database lists as not archived whose namespace exists
# with the provisioner's label. Without the database, every labelled
# namespace. Notes go to stderr.
bot_crews() {
  local labelled rows pg ns name
  labelled=$(kubectl get ns -l workbench.dev/crew \
    -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.metadata.labels.workbench\.dev/crew}{"\n"}{end}')
  pg=$(bundled_pg_pod)
  if [[ -n $pg ]] && rows=$(kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- \
      sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -v ON_ERROR_STOP=1' 2>/dev/null <<'SQL'
select namespace || E'\t' || name from workbench.crew where not archived order by name;
SQL
  ); then
    while IFS=$'\t' read -r ns name; do
      [[ -n $ns ]] || continue
      if grep -q "^$ns"$'\t' <<<"$labelled"; then
        printf '%s\t%s\n' "$ns" "$name"
      else
        echo "  $name ($ns): skipped, its namespace is not there yet (the crew is not provisioned)" >&2
      fi
    done <<<"$rows"
    while IFS=$'\t' read -r ns name; do
      [[ -n $ns ]] || continue
      grep -q "^$ns"$'\t' <<<"$rows" || echo "  $ns: skipped, no active crew uses it (archived?)" >&2
    done <<<"$labelled"
  else
    echo "  note: could not read crews from Workbench's database; using every namespace labelled workbench.dev/crew" >&2
    while IFS=$'\t' read -r ns name; do
      [[ -n $ns ]] && printf '%s\t%s\n' "$ns" "$name"
    done <<<"$labelled"
  fi
}

# bot_crew_wanted NS NAME says whether BOT_CREWS (if set) names this crew.
bot_crew_wanted() {
  [[ -n ${BOT_CREWS:-} ]] || return 0
  local c
  for c in ${BOT_CREWS//,/ }; do
    [[ $c == "$1" || "crew-$c" == "$1" || $c == "$2" ]] && return 0
  done
  return 1
}

# bot_pack_status NS EXPECTED prints the crew's bot AgentTemplates and
# Agents and whether each Agent is Ready (AgentTemplates carry no status:
# kagent reports on the Agent). EXPECTED names the pack's bots. Read-only.
bot_pack_status() {
  local f; f=$(mktemp)
  kubectl -n "$1" get agenttemplates,agents -l "$BOT_LABEL" -o json > "$f" 2>/dev/null || echo '{"items": []}' > "$f"
  python3 - "$f" "$2" <<'PY' || true
import json, sys
items = json.load(open(sys.argv[1]))["items"]
expected = sys.argv[2].split()
tpl = {i["metadata"]["name"] for i in items if i["kind"] == "AgentTemplate"}
agents = {i["metadata"]["name"]: i for i in items if i["kind"] == "Agent"}
print("    AgentTemplates (%d): %s" % (len(tpl), " ".join(sorted(tpl)) or "none"))
ready = 0
for name in sorted(set(expected) | set(agents)):
    a = agents.get(name)
    if a is None:
        print("    %-22s no Agent%s" % (name, "" if name in tpl else ", no AgentTemplate"))
        continue
    cond = {c["type"]: c for c in (a.get("status") or {}).get("conditions") or []}
    r = cond.get("Ready") or {}
    if r.get("status") == "True":
        ready += 1
        print("    %-22s Ready" % name)
    else:
        why = (r.get("reason") or "no status yet") + (": " + r["message"][:200] if r.get("message") else "")
        print("    %-22s not Ready (%s)" % (name, why))
print("    %d of %d Agents Ready" % (ready, len(agents)))
PY
  rm -f "$f"
}

# crew_runtime_status NS PG prints why a crew's Agents may not become Ready
# (ActorTemplatePending): each WorkerPool's readiness and the selector
# labels kagent's ActorTemplates match workers by (they must name the pool
# and NS, or no golden snapshot is ever built), the namespace's pods, the
# ActorTemplates kagent recorded for NS in its database (PG is the bundled
# PostgreSQL pod; ActorTemplates live in Substrate's API, not Kubernetes)
# with kagent's golden-build failures from its log, and the last 10
# Warning events. Read-only.
crew_runtime_status() {
  local ns=$1 pg=${2:-} f
  f=$(mktemp)
  echo "    WorkerPools:"
  kubectl -n "$ns" get workerpools -o json > "$f" 2>/dev/null || echo '{"items": []}' > "$f"
  python3 - "$f" "$ns" <<'PY' || true
import json, sys
ns = sys.argv[2]
items = json.load(open(sys.argv[1]))["items"]
if not items:
    print("      none (kagent cannot place Agents here: the Harness's workerPoolRef resolves in this namespace)")
for p in items:
    md, spec, st = p["metadata"], p.get("spec") or {}, p.get("status") or {}
    labels = md.get("labels") or {}
    want = {"kagent.dev/worker-pool-name": md["name"], "kagent.dev/worker-pool-namespace": ns}
    bad = ["%s=%s (want %s)" % (k, labels.get(k, "<unset>"), v) for k, v in want.items() if labels.get(k) != v]
    sa = (spec.get("template") or {}).get("serviceAccountName") or "ateworker (Substrate's default)"
    print("      %s: %s/%s ready (spec %s), runs as %s" % (md["name"], st.get("readyReplicas", 0), st.get("replicas", 0),
          spec.get("replicas", "?"), sa))
    print("        selector labels: %s" % ("OK" if not bad else "WRONG, no ActorTemplate here selects its workers: " + ", ".join(bad)))
    for sc in st.get("sandboxClasses") or []:
        for c in sc.get("conditions") or []:
            print("        sandbox class %s: %s=%s %s %s" % (sc.get("name"), c.get("type"), c.get("status"),
                  c.get("reason", ""), (c.get("message") or "")[:160]))
PY
  echo "    Pods:"
  kubectl -n "$ns" get pods -o json > "$f" 2>/dev/null || echo '{"items": []}' > "$f"
  python3 - "$f" <<'PY' || true
import json, sys
items = json.load(open(sys.argv[1]))["items"]
if not items:
    print("      none (a WorkerPool with replicas > 0 should have worker pods here)")
for p in items:
    st = p.get("status") or {}
    cs = st.get("containerStatuses") or []
    restarts = sum(c.get("restartCount", 0) for c in cs)
    reasons = [st.get("reason")] if st.get("reason") else []
    for c in cs:
        s = c.get("state") or {}
        for k in ("waiting", "terminated"):
            if s.get(k, {}).get("reason"):
                reasons.append("%s %s" % (c["name"], s[k]["reason"]))
    for c in st.get("conditions") or []:
        if c.get("type") == "PodScheduled" and c.get("status") != "True":
            reasons.append("unschedulable: " + (c.get("message") or c.get("reason") or "")[:160])
    print("      %-48s %-9s restarts %-3d %s" % (p["metadata"]["name"], st.get("phase", "?"), restarts, "; ".join(reasons)))
PY
  echo "    ActorTemplates kagent recorded for $ns (golden snapshot builds):"
  if [[ -n $pg ]]; then
    kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- \
      sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -F " " -v ON_ERROR_STOP=1 -v ns="$1"' sh "$ns" 2>&1 <<'SQL' | sed 's/^/      /' | head -20 || true
select r.actor_template_name, 'uid=' || coalesce(nullif(r.actor_template_uid, ''), '(not created yet)'),
       'golden_retries=' || r.golden_retries,
       'golden_failed_at=' || coalesce(r.golden_failed_at::text, '-'),
       case when r.deleted_at is null then '' else 'deleted' end
  from kagent.runtime_revision r where r.namespace = :'ns' order by r.created_at desc limit 12;
SQL
  else
    echo "      (kagent's database pod not found)"
  fi
  kubectl -n "$NAMESPACE" logs deploy/kagent-controller --since=6h 2>/dev/null \
    | grep -E 'golden build failed|ActorTemplate' | grep -F "$ns" | tail -5 | cut -c1-300 | sed 's/^/      log: /' || true
  echo "    Last 10 Warning events:"
  kubectl -n "$ns" get events --field-selector type=Warning --sort-by=.lastTimestamp \
    -o custom-columns='LAST:.lastTimestamp,OBJECT:.involvedObject.kind,NAME:.involvedObject.name,REASON:.reason,MESSAGE:.message' \
    2>/dev/null | tail -n 10 | cut -c1-220 | sed 's/^/      /' || true
  rm -f "$f"
}

# apply_bot_pack applies the bot pack to every active crew namespace (see
# BOT_PACK above). A crew without what a bot needs (ModelConfig
# workbench-gemini, Harness kagent-default, the RemoteMCPServers its
# template binds) gets the other bots; a crew none can run in is skipped
# with the reason. Skipping never fails the phase. Idempotent; no secrets.
apply_bot_pack() {
  need python3
  local pack needs crews present managed out report expected ns name kind item applied=0 skipped=0 left=0
  pack=$(mktemp); present=$(mktemp); managed=$(mktemp); out=$(mktemp)
  kubectl kustomize "$BOT_PACK" > "$pack"
  needs=$(bot_pack_py needs "$pack")
  expected=$(bot_pack_py names "$pack")
  say "Bot pack (agents/bots: $expected) in crew namespaces"
  crews=$(bot_crews)
  [[ -n $crews ]] || echo "  no active crew namespaces (label workbench.dev/crew): nothing to apply"
  while IFS=$'\t' read -r ns name; do
    [[ -n $ns ]] || continue
    bot_crew_wanted "$ns" "$name" || continue
    echo "  $name ($ns)"
    : > "$present"
    while read -r kind item; do
      kubectl -n "$ns" get "${kind,,}" "$item" >/dev/null 2>&1 && echo "$kind $item" >> "$present"
    done < <(cut -d' ' -f2- <<<"$needs" | sort -u)
    kubectl -n "$ns" get agents -l workbench.dev/managed-by=workbench-server \
      -o jsonpath='{range .items[*]}{.metadata.labels.workbench\.dev/bot}{"\n"}{end}' > "$managed" 2>/dev/null || : > "$managed"
    report=$(bot_pack_py render "$pack" "$ns" "$present" "$out" "$managed")
    grep -v '^READY \|^LEFT ' <<<"$report" || true
    if [[ $(sed -n 's/^READY //p' <<<"$report") == 0 && $(sed -n 's/^LEFT //p' <<<"$report") != 0 ]]; then
      echo "    every bot here is applied by the Workbench server"
      left=$((left + 1))
      continue
    fi
    if [[ $(sed -n 's/^READY //p' <<<"$report") == 0 ]]; then
      echo "    (the server writes the ModelConfig once the model gateway is configured, and copies the Harness,"
      echo "    its WorkerPool and the RemoteMCPServers from $NAMESPACE once they exist there, at start and every"
      echo "    crews.syncInterval (10m); the phase goes on with other crews)"
      skipped=$((skipped + 1))
      continue
    fi
    kubectl apply -f "$out" | sed 's/^/    /'
    applied=$((applied + 1))
    kubectl -n "$ns" wait agent -l "$BOT_LABEL" --for=condition=Ready --timeout "${BOTS_WAIT:-2m}" >/dev/null 2>&1 || true
  done <<<"$crews"
  rm -f "$pack" "$present" "$managed" "$out"
  say "Bot pack summary"
  while IFS=$'\t' read -r ns name; do
    [[ -n $ns ]] || continue
    bot_crew_wanted "$ns" "$name" || continue
    echo "  $name ($ns)"
    bot_pack_status "$ns" "$expected"
  done <<<"$crews"
  echo "  applied in $applied crew(s), skipped $skipped, left to the server in $left"
  echo "  A bot appears in Workbench once its seed is imported into the crew (BotService.ImportBot with"
  echo "  agents/bots/seeds/<name>.bot.yaml; its crew-pilot/<name> agent lands in the crew's namespace)."
}

# crew_credential_policy lets each crew's agents use their own namespace's
# Secrets through Substrate's credential provider. A crew's ModelConfig names
# its gateway key (crew-<slug>/litellm-key), which Substrate's egress gateway
# adds to the agent's model calls; the provider hands a Secret only to an
# atespace its namespace policy allows, and kagent's install sets that policy
# to the kagent atespace alone. Without an entry, every crew bot's model call
# is refused with HTTP 403 ("atespace not permitted for namespace").
#
# The policy is kagent's own entry plus one per crew namespace (label
# workbench.dev/crew), each allowed only its own namespace. kagent install
# (phase workbench) puts the chart's policy back, so this runs after it and
# after the bot pack. The provider reads the policy at start, so it is
# restarted only when the policy changed.
crew_credential_policy() {
  local cm=k8s-credential-provider-namespace-policy want cur
  kubectl -n ate-system get configmap "$cm" >/dev/null 2>&1 || { echo "  no $cm in ate-system: Substrate is not installed; skipped"; return 0; }
  want=$( { echo "$NAMESPACE"; kubectl get ns -l workbench.dev/crew -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}'; } |
    sort -u | python3 -c '
import json, sys
names = [n.strip() for n in sys.stdin if n.strip()]
print(json.dumps([{"atespace": n, "allowedNamespaces": [n]} for n in names], separators=(",", ":"), sort_keys=True))')
  cur=$(kubectl -n ate-system get configmap "$cm" -o jsonpath='{.data.namespace-policy\.yaml}')
  if [[ $cur == "policies: $want" ]]; then
    echo "  credential provider policy already allows: $(python3 -c 'import json,sys;print(", ".join(p["atespace"] for p in json.loads(sys.argv[1])))' "$want")"
    return 0
  fi
  echo "  credential provider policy was: ${cur#policies: }"
  kubectl -n ate-system patch configmap "$cm" --type merge \
    -p "$(python3 -c 'import json,sys;print(json.dumps({"data":{"namespace-policy.yaml":"policies: "+sys.argv[1]+"\n"}}))' "$want")" >/dev/null
  kubectl -n ate-system rollout restart deploy/k8s-credential-provider >/dev/null
  kubectl -n ate-system rollout status deploy/k8s-credential-provider --timeout 3m
  echo "  credential provider policy now: $want"
}

phase_crew_credentials() {
  kubeconfig
  deploy_hold
  say "Crews' credential access (Substrate's credential provider)"
  crew_credential_policy
}

phase_bots() {
  kubeconfig
  deploy_hold
  apply_bot_pack
  say "Crews' credential access (Substrate's credential provider)"
  crew_credential_policy
}

# phase_web_check fetches the sign-in handler's pages through the web
# service (as the browser would, via nginx's /__/ proxy) and directly from
# Google, and shows nginx's recent errors. Read-only.
phase_web_check() {
  kubeconfig
  deploy_hold
  local up="https://${PROJECT_ID}.firebaseapp.com"
  say "Sign-in handler through workbench-web and directly"
  kubectl -n "$NAMESPACE" run web-check --rm -i --restart=Never --quiet \
    --image=curlimages/curl:8.11.1 --command -- sh -c '
      for base in "http://workbench-web" "'"$up"'"; do
        for p in /__/auth/handler /__/auth/iframe /__/auth/iframe.js /__/firebase/init.json; do
          printf "%-45s " "$base$p"
          curl -s -o /tmp/b -D /tmp/h -w "%{http_code} %{content_type} %{size_download}B\n" "$base$p"
          grep -iE "^(x-frame-options|content-security-policy|location):" /tmp/h | sed "s/^/    /"
          case "$p" in *init.json) head -c 300 /tmp/b | sed "s/^/    /"; echo;; esac
        done
      done' || true
  say "workbench-web nginx errors (last 30; access lines are never printed)"
  kubectl -n "$NAMESPACE" logs -l app.kubernetes.io/name=workbench-web --tail=200 2>&1 |
    grep -E "\[(error|warn|crit)\]" | tail -30 || true
  say "Rejected sign-in tokens (last 15; reasons only)"
  kubectl -n "$NAMESPACE" logs deploy/kagent-controller --all-containers --since=2h 2>&1 |
    grep '"token rejected"' | sed -E 's/"(email|sub|ip|remote_addr)":"[^"]*"/"\1":"…"/g' | tail -15 || true
  kubectl -n "$NAMESPACE" get configmap workbench-web-config -o jsonpath='{.data.config\.json}' |
    python3 -c 'import json,sys; c=json.load(sys.stdin); ip=c.get("identityPlatform",{}); print("config: authProvider=%s authDomain=%s projectId=%s" % (c.get("authProvider"), ip.get("authDomain"), ip.get("projectId")))'
}

# phase_tools_check shows the tool servers' recent failed calls (their
# tool_call audit lines, already redacted) and the preview services' state.
# Read-only.
phase_tools_check() {
  kubeconfig
  deploy_hold
  local d
  for d in cloudrun-mcp build-mcp gitlab-mcp artifactregistry-mcp browser-mcp jira-mcp; do
    say "$d: failed calls in the last 3 hours (newest last)"
    kubectl -n workbench-tools logs "deploy/$d" --since=3h 2>&1 |
      grep '"outcome":"error"' | python3 -c '
import json, sys
for line in sys.stdin:
    try:
        e = json.loads(line)
    except ValueError:
        continue
    print("  %s %s: %s" % (e.get("time", "")[11:19], e.get("tool"), e.get("error", "")[:600]))
' | tail -12 || true
  done
  say "cloudrun-mcp: calls that changed something in the last 3 hours"
  kubectl -n workbench-tools logs deploy/cloudrun-mcp --since=3h 2>&1 |
    grep '"read_only":false' | python3 -c '
import json, sys
for line in sys.stdin:
    try:
        e = json.loads(line)
    except ValueError:
        continue
    print("  %s %s %s" % (e.get("time", "")[11:19], e.get("tool"), e.get("outcome")))
' | tail -12 || true
  say "Preview services"
  gc run services list --region "$REGION" --format 'table(metadata.name,status.conditions[0].status,status.conditions[0].message)' 2>&1 | head -20 || true
  # Who may open each preview through IAP. Emails are masked (the Actions log
  # is public); an admin from WORKBENCH_ADMINS is named as such.
  local svc
  for svc in $(gc run services list --region "$REGION" --format 'value(metadata.name)' 2>/dev/null | grep '^wb-preview-'); do
    echo "  $svc: iap=$(gc run services describe "$svc" --region "$REGION" --format 'value(metadata.annotations["run.googleapis.com/iap-enabled"])' 2>/dev/null || echo '?')"
    gc iap web get-iam-policy --resource-type=cloud-run --service="$svc" --region="$REGION" --format=json 2>&1 |
      ADMINS="${WORKBENCH_ADMINS:-}" python3 -c '
import json, os, sys
raw = sys.stdin.read()
try:
    pol = json.loads(raw)
except ValueError:
    print("    could not read the IAP policy: " + raw.strip().splitlines()[-1][:300] if raw.strip() else "    empty answer")
    sys.exit(0)
admins = {a.strip().lower() for a in os.environ.get("ADMINS", "").split(",") if a.strip()}
def mask(m):
    kind, _, who = m.partition(":")
    if who.lower() in admins:
        return kind + ":<a workbench admin>"
    user, _, dom = who.partition("@")
    return "%s:%s…@%s" % (kind, user[:2], dom) if dom else m
found = False
for b in pol.get("bindings", []):
    print("    %s%s: %s" % (b.get("role"), " (conditional)" if b.get("condition") else "", ", ".join(mask(m) for m in b.get("members", []))))
    found = True
if not found:
    print("    no bindings: nobody may open it")
' || true
    echo "    recent errors (emails masked):"
    gc logging read "resource.type=cloud_run_revision AND resource.labels.service_name=$svc AND severity>=ERROR" \
      --freshness=3h --limit=3 --format=json 2>&1 | python3 -c '
import json, re, sys
raw = sys.stdin.read()
try:
    entries = json.loads(raw or "[]")
except ValueError:
    print(raw[-400:]); sys.exit(0)
for e in entries:
    jp = e.get("jsonPayload") or {}
    text = e.get("textPayload") or jp.get("message", "")
    st = jp.get("stack_trace", "")
    out = (e.get("timestamp", "")[11:19] + " " + text + ("\n" + "\n".join(st.splitlines()[-12:]) if st else ""))
    print(re.sub(r"[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+", "<email>", out))
' | sed 's/^/      /' || true
  done
}

# phase_resize moves the cluster to two Spot node pools and lets the web
# app's waker resize the workload pool. Idempotent; the old default pool is
# drained (pods move to the new pools) and deleted.
phase_resize() {
  kubeconfig
  say "Node pools: $SYSTEM_POOL (always on) and $WORKLOAD_POOL (paused when idle), both Spot"
  wait_operations
  if ! has_pool "$SYSTEM_POOL"; then
    # GKE's own pods (DNS, metrics) tolerate this taint; ours do not, except
    # the web app, so only they run here and it stays small.
    gc container node-pools create "$SYSTEM_POOL" --cluster "$CLUSTER" --zone "$ZONE" \
      --machine-type "$SYSTEM_MACHINE" --num-nodes 1 --spot --disk-size 30 --disk-type pd-balanced \
      --workload-metadata GKE_METADATA --node-taints "$SYSTEM_TAINT" --node-labels "$SYSTEM_LABEL=true"
  fi
  if ! has_pool "$WORKLOAD_POOL"; then
    # One node while the old pool still exists: both together can exceed the
    # project's CPU quota. It grows to WORKLOAD_NODES once the old pool is gone.
    local first=$WORKLOAD_NODES
    has_pool default-pool && first=1
    gc container node-pools create "$WORKLOAD_POOL" --cluster "$CLUSTER" --zone "$ZONE" \
      --machine-type e2-standard-4 --num-nodes "$first" --spot --disk-size 50 --disk-type pd-balanced \
      --workload-metadata GKE_METADATA
  fi
  local legacy
  for legacy in $LEGACY_SYSTEM_POOLS; do
    if has_pool "$legacy"; then
      # The web app moves to the new pool on the next expose/workbench run
      # (it selects nodes by label); until then it is briefly unavailable.
      say "Replacing the old always-on pool $legacy"
      gc container node-pools delete "$legacy" --cluster "$CLUSTER" --zone "$ZONE" --quiet
    fi
  done
  if has_pool default-pool; then
    say "Moving pods off the old default pool"
    local n
    for n in $(kubectl get nodes -l cloud.google.com/gke-nodepool=default-pool -o name); do
      kubectl cordon "$n"
    done
    for n in $(kubectl get nodes -l cloud.google.com/gke-nodepool=default-pool -o name); do
      kubectl drain "$n" --ignore-daemonsets --delete-emptydir-data --force --timeout 10m || true
    done
    gc container node-pools delete default-pool --cluster "$CLUSTER" --zone "$ZONE" --quiet
  fi
  local now
  now=$(kubectl get nodes -l "cloud.google.com/gke-nodepool=$WORKLOAD_POOL" -o name | wc -l | tr -d ' ')
  if (( now < WORKLOAD_NODES )); then
    say "Growing $WORKLOAD_POOL to $WORKLOAD_NODES nodes"
    resize_workload "$WORKLOAD_NODES"
  fi

  say "The waker's right to resize the workload pool"
  local number role="projects/$PROJECT_ID/roles/workbenchNodePoolResizer"
  number=$(gc projects describe "$PROJECT_ID" --format 'value(projectNumber)')
  gc iam roles describe workbenchNodePoolResizer --project "$PROJECT_ID" >/dev/null 2>&1 ||
    gc iam roles create workbenchNodePoolResizer --project "$PROJECT_ID" --title "Workbench node pool resizer" \
      --description "Pause and start Workbench's workload node pool" \
      --permissions container.clusters.get,container.clusters.update,container.operations.get >/dev/null
  retry gc projects add-iam-policy-binding "$PROJECT_ID" --condition None --role "$role" \
    --member "principal://iam.googleapis.com/projects/$number/locations/global/workloadIdentityPools/$PROJECT_ID.svc.id.goog/subject/ns/$NAMESPACE/sa/workbench-web" >/dev/null
  kubectl get nodes -L cloud.google.com/gke-nodepool
  echo "Now run up.sh expose (or workbench) so the web app moves to $SYSTEM_POOL with the waker."
}

# wait_operations waits (up to 75 minutes) for running GKE operations, such as
# a node pool drain, which block any other change to the cluster.
wait_operations() {
  local i running
  for i in $(seq 1 150); do
    running=$(gc container operations list --zone "$ZONE" --filter "status=RUNNING" --format 'value(name)' 2>/dev/null | head -1)
    [[ -z $running ]] && return 0
    (( i == 1 )) && echo "  waiting for GKE operation $running to finish"
    sleep 30
  done
  die "a GKE operation is still running after 75 minutes"
}

phase_pause() { resize_workload 0; }
phase_resume() { resize_workload "$WORKLOAD_NODES"; }
resize_workload() {
  has_pool "$WORKLOAD_POOL" || die "no $WORKLOAD_POOL pool; run up.sh resize first"
  wait_operations
  gc container clusters resize "$CLUSTER" --zone "$ZONE" --node-pool "$WORKLOAD_POOL" --num-nodes "$1" --quiet
}

phase_status() {
  kubeconfig
  kubectl -n "$NAMESPACE" get pods,svc
  kubectl get agents -A 2>/dev/null || true
  say "Web app and waker"
  kubectl -n "$NAMESPACE" get pods -l app.kubernetes.io/name=workbench-web -o wide || true
  kubectl -n "$NAMESPACE" logs deploy/workbench-web -c waker --tail=20 2>/dev/null || echo "  (no waker container)"
  # Capacity: what the nodes cost for and what the pods reserve and use.
  say "Disruption budgets (they can hold up draining a node)"
  kubectl get pdb -A 2>/dev/null || true
  say "Pending pods"
  kubectl get pods -A --field-selector=status.phase=Pending 2>/dev/null || true
  say "Running cluster operations"
  gc container operations list --zone "$ZONE" --filter "status=RUNNING" \
    --format 'table(name,operationType,targetLink.basename(),startTime)' 2>/dev/null || true
  say "Node pools"
  gc container node-pools list --cluster "$CLUSTER" --zone "$ZONE" \
    --format 'table(name,config.machineType,initialNodeCount,autoscaling.enabled,config.spot,config.preemptible)' || true
  say "Reserved (requests and limits) per node"
  kubectl describe nodes | grep -E '^Name:|^  (cpu|memory) ' || true
  say "Actually used now"
  kubectl top nodes 2>&1 || true
  say "Heaviest pods by CPU and memory reserved"
  kubectl get pods -A -o json | python3 -c '
import json, sys
def cpu(v):
    return float(v[:-1]) / 1000 if v.endswith("m") else float(v)
def mem(v):
    units = {"Ki": 2**10, "Mi": 2**20, "Gi": 2**30, "K": 1e3, "M": 1e6, "G": 1e9}
    for u, f in units.items():
        if v.endswith(u):
            return float(v[:-len(u)]) * f / 2**30
    return float(v) / 2**30
rows = []
for p in json.load(sys.stdin)["items"]:
    if p["status"].get("phase") not in ("Running", "Pending"):
        continue
    c = m = 0.0
    for k in p["spec"]["containers"]:
        r = (k.get("resources") or {}).get("requests") or {}
        c += cpu(r.get("cpu", "0")); m += mem(r.get("memory", "0"))
    rows.append((c, m, p["metadata"]["namespace"] + "/" + p["metadata"]["name"]))
rows.sort(reverse=True)
print("  %d pods; %.2f vCPU and %.1f GiB requested in total" % (len(rows), sum(r[0] for r in rows), sum(r[1] for r in rows)))
for c, m, n in rows[:15]:
    print("  %5.2f vCPU %6.2f GiB  %s" % (c, m, n))
' || true
  kubectl top pods -A --sort-by=cpu 2>/dev/null | head -15 || true
}

# waker_activity tells the web pod's waker (loopback only) about activity, so
# it starts the workload pool if paused and holds off pausing for its idle
# period. Without the waker (no resize phase yet) it does nothing.
waker_activity() {
  kubectl -n "$NAMESPACE" get deploy workbench-web -o jsonpath='{.spec.template.spec.containers[*].name}' 2>/dev/null \
    | grep -qw waker || return 0
  local log; log=$(mktemp)
  kubectl -n "$NAMESPACE" port-forward deploy/workbench-web 18081:8081 >"$log" 2>&1 &
  local pf=$!
  local i
  for i in $(seq 1 20); do
    if curl -fsS -o /dev/null http://127.0.0.1:18081/activity 2>/dev/null; then
      echo "  told the waker about this run"
      kill "$pf" 2>/dev/null; wait "$pf" 2>/dev/null || true; rm -f "$log"; return 0
    fi
    sleep 1
  done
  kill "$pf" 2>/dev/null; wait "$pf" 2>/dev/null || true
  cat "$log" >&2; rm -f "$log"
  die "cannot reach the waker"
}

# deploy_hold holds off the waker's pauses while this run uses the cluster
# (deploy/gcp/README.md, "The waker and deploy runs"). A pause that starts
# under a run cannot be undone until GKE finishes the shrink, and the
# platform's own disruption budgets in ate-system (ALLOWED DISRUPTIONS 0;
# not ours to change) can stall that shrink for an hour. The hold goes to
# the waker's loopback-only listener through a port-forward, lasts
# DEPLOY_HOLD_TTL, is renewed in the background while the run lasts and
# released on exit; a run that dies leaves a hold that expires by itself.
# Then it waits up to DEPLOY_HOLD_WAIT minutes for the workload pool's nodes.
# Without the waker (no pool split) it does nothing; idempotent.
DEPLOY_HOLD_TTL=${DEPLOY_HOLD_TTL:-90m}
DEPLOY_HOLD_WAIT=${DEPLOY_HOLD_WAIT:-20}
HOLD_HOLDER=$(printf '%s' "${GITHUB_RUN_ID:+github-$GITHUB_RUN_ID-}$(hostname 2>/dev/null || echo host)-$$" | tr -c 'A-Za-z0-9._-' '-' | cut -c1-90)
HOLD_RENEWER=""
has_waker() {
  kubectl -n "$NAMESPACE" get deploy workbench-web -o jsonpath='{.spec.template.spec.containers[*].name}' 2>/dev/null \
    | grep -qw waker
}
deploy_hold() {
  [[ -z $HOLD_RENEWER ]] || return 0
  has_waker || return 0
  local view
  if ! view=$(waker_hold POST "for=$DEPLOY_HOLD_TTL&holder=$HOLD_HOLDER"); then
    # A waker from before holds: at least reset its idle clock.
    echo "  warning: the waker takes no deploy holds (an older image?); telling it about this run instead" >&2
    waker_activity
    return 0
  fi
  echo "  holding off the waker's pauses for this run ($HOLD_HOLDER, $DEPLOY_HOLD_TTL, renewed while it runs)"
  local parent=$$ ttl=$DEPLOY_HOLD_TTL holder=$HOLD_HOLDER
  (
    trap - EXIT
    while :; do
      for _ in $(seq 1 60); do sleep 10; kill -0 "$parent" 2>/dev/null || exit 0; done
      waker_hold POST "for=$ttl&holder=$holder" >/dev/null 2>&1 ||
        echo "  warning: could not renew the deploy hold; it lasts $ttl from the last renewal" >&2
    done
  ) &
  HOLD_RENEWER=$!
  trap release_hold EXIT
  wait_workload_pool "$view"
}
release_hold() {
  [[ -n $HOLD_RENEWER ]] || return 0
  kill "$HOLD_RENEWER" 2>/dev/null || true
  wait "$HOLD_RENEWER" 2>/dev/null || true
  HOLD_RENEWER=""
  if waker_hold DELETE "holder=$HOLD_HOLDER" >/dev/null 2>&1; then
    echo "  released the deploy hold"
  else
    echo "  warning: could not release the deploy hold; it expires by itself within $DEPLOY_HOLD_TTL" >&2
  fi
}
# waker_hold METHOD QUERY calls the waker's hold listener (loopback 8082 in
# the web pod) through a port-forward on a free local port and prints its
# JSON answer, the waker's view.
waker_hold() {
  local log port out i
  log=$(mktemp)
  kubectl -n "$NAMESPACE" port-forward deploy/workbench-web :8082 >"$log" 2>&1 &
  local pf=$!
  for i in $(seq 1 20); do
    port=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "$log" | head -1)
    if [[ -n $port ]] && out=$(curl -fsS -X "$1" "http://127.0.0.1:$port/hold?$2" 2>/dev/null); then
      kill "$pf" 2>/dev/null || true; wait "$pf" 2>/dev/null || true; rm -f "$log"
      printf '%s\n' "$out"
      return 0
    fi
    kill -0 "$pf" 2>/dev/null || break
    sleep 1
  done
  kill "$pf" 2>/dev/null || true; wait "$pf" 2>/dev/null || true
  cat "$log" >&2; rm -f "$log"
  return 1
}
# wait_workload_pool waits until the workload pool has the waker's running
# size of Ready nodes (from its view, $1), or fails with what it sees.
wait_workload_pool() {
  local want ready=0 i
  want=$(python3 -c 'import json, sys; print(json.load(sys.stdin)["poolSize"])' <<<"$1" 2>/dev/null) || want=$WORKLOAD_NODES
  for ((i = 0; i < DEPLOY_HOLD_WAIT * 6; i++)); do
    ready=$(kubectl get nodes -l "cloud.google.com/gke-nodepool=$WORKLOAD_POOL" \
      -o jsonpath='{range .items[*]}{.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}' 2>/dev/null | grep -c '^True$' || true)
    if (( ready >= want )); then
      (( i == 0 )) || echo "  $WORKLOAD_POOL pool: $ready nodes Ready"
      return 0
    fi
    (( i == 0 )) && echo "  waiting for the $WORKLOAD_POOL pool: $ready of $want nodes Ready (up to $DEPLOY_HOLD_WAIT minutes)"
    sleep 10
  done
  echo "The waker's view:" >&2
  waker_hold GET "" >&2 || true
  kubectl -n "$NAMESPACE" logs deploy/workbench-web -c waker --tail=20 >&2 2>/dev/null || true
  echo "Running cluster operations:" >&2
  gc container operations list --zone "$ZONE" --filter "status=RUNNING" \
    --format 'table(name,operationType,targetLink.basename(),startTime)' >&2 2>/dev/null || true
  die "the $WORKLOAD_POOL pool has $ready of $want nodes Ready after $DEPLOY_HOLD_WAIT minutes (a pause may be stuck draining; see up.sh status)"
}

# --- Network policy enforcement (Calico) --------------------------------------
# The cluster is created without network policy enforcement, so every
# NetworkPolicy in it (Workbench's chart, the model gateway, connectors,
# Substrate's own) is stored but does nothing. network-policy turns
# enforcement on, only where it is missing:
#   - Autopilot and GKE Dataplane V2 (ADVANCED_DATAPATH) clusters always
#     enforce: nothing to do.
#   - A Standard cluster with enforcement on: nothing to change; it checks
#     every node runs Calico.
#   - Otherwise it enables the NetworkPolicy add-on on the control plane, then
#     enforcement on the nodes. GKE recreates every node of every pool to
#     install Calico (with each pool's upgrade settings, a pool at a time,
#     honoring maintenance windows and exclusions), so every pod restarts on
#     a new node. Expect roughly 10 minutes a node and the web app briefly unavailable while the
#     always-on node is replaced; a node whose pods' disruption budgets allow
#     no eviction (Substrate's in ate-system) can take up to an hour, after
#     which GKE evicts anyway.
# It is never part of `all`: run it on purpose, in a quiet window, after
# `backup`. network-policy-check reports the same things and changes
# nothing; network-policy-off turns enforcement off again (nodes recreated
# again). See deploy/gcp/README.md, "Network policy enforcement".
# 75: with the deploy hold's wait it fits the deploy workflow's 120 minutes.
NETWORK_POLICY_WAIT=${NETWORK_POLICY_WAIT:-75}
# Calico's documented footprint: about 300 millicores and 128 MB in
# kube-system. A node with less unreserved than that may have to preempt one
# of our pods (Calico's pods are system-node-critical).
NETWORK_POLICY_CPU_M=300
NETWORK_POLICY_MEM_MI=128
CALICO_READY_LABEL=projectcalico.org/ds-ready=true

# np_state reads `gcloud container clusters describe --format json` on stdin
# and prints one word: autopilot, dataplane-v2, enforced (add-on and nodes),
# addon-only (add-on on, nodes not yet), nodes-only (should not happen) or
# off. (Marker lines, around np_nodes_done too, for
# deploy/gcp/test_network_policy.sh.)
# BEGIN np_state
np_state() {
  python3 -c '
import json, sys
c = json.load(sys.stdin)
if (c.get("autopilot") or {}).get("enabled"):
    print("autopilot"); sys.exit()
if (c.get("networkConfig") or {}).get("datapathProvider") == "ADVANCED_DATAPATH":
    print("dataplane-v2"); sys.exit()
# An enabled add-on reads networkPolicyConfig: {}; a disabled one
# {disabled: true}; no entry at all means it was never enabled.
npc = (c.get("addonsConfig") or {}).get("networkPolicyConfig")
addon = npc is not None and not npc.get("disabled", False)
nodes = bool((c.get("networkPolicy") or {}).get("enabled"))
print({(True, True): "enforced", (True, False): "addon-only",
       (False, True): "nodes-only", (False, False): "off"}[(addon, nodes)])
'
}
# np_nodes_done WANT TOTAL READY: every node runs Calico (WANT=yes) or none
# does (WANT=no).
np_nodes_done() {
  if [[ $1 == yes ]]; then (( $2 > 0 && $3 == $2 )); else (( $3 == 0 )); fi
}
# END np_state

np_cluster_json() { gc container clusters describe "$CLUSTER" --zone "$ZONE" --format json; }

# np_report prints, read-only, what network-policy would act on: the
# cluster's setting, maintenance policy, node pools and their surge settings,
# CPU quota, Calico on each node, each node's unreserved capacity, the
# namespace label Substrate's API policy needs, and every NetworkPolicy that
# applies once enforcement is on.
np_report() {
  local json state
  json=$(np_cluster_json)
  state=$(np_state <<<"$json")
  say "Network policy on $CLUSTER: $state"
  python3 -c '
import json, sys
c = json.load(sys.stdin)
nc = c.get("networkConfig") or {}
print("  datapath: %s" % (nc.get("datapathProvider") or "LEGACY_DATAPATH (the default)"))
npc = (c.get("addonsConfig") or {}).get("networkPolicyConfig")
print("  add-on (control plane): %s" % ("enabled" if npc is not None and not npc.get("disabled", False) else "disabled"))
np = c.get("networkPolicy") or {}
print("  enforcement (nodes): %s%s" % ("on" if np.get("enabled") else "off", (" (" + np["provider"] + ")") if np.get("provider") else ""))
mp = c.get("maintenancePolicy") or {}
w = mp.get("window") or {}
if not w:
    print("  maintenance window: none (GKE recreates the nodes straight away)")
else:
    print("  maintenance policy: %s" % json.dumps(w))
    print("    GKE recreates nodes only inside the window; to do it now, upgrade each pool to the version it runs (see README)")
for p in c.get("nodePools") or []:
    u = p.get("upgradeSettings") or {}
    print("  pool %-10s %-15s initial size %s, version %s, surge %s, unavailable %s" % (
        p["name"], (p.get("config") or {}).get("machineType", "?"), p.get("initialNodeCount", "?"),
        p.get("version", "?"), u.get("maxSurge", 1), u.get("maxUnavailable", 0)))
' <<<"$json"
  local cpus
  cpus=$(gc compute regions describe "$REGION" --format json 2>/dev/null | python3 -c '
import json, sys
q = [q for q in json.load(sys.stdin).get("quotas", []) if q.get("metric") == "CPUS"]
print("%d %d" % (q[0]["usage"], q[0]["limit"]) if q else "")' 2>/dev/null || true)
  if [[ -n $cpus ]]; then
    echo "  regional CPU quota: ${cpus% *} of ${cpus#* } vCPUs in use (a surge e2-standard-4 node needs 4 more)"
    (( ${cpus#* } - ${cpus% *} >= 4 )) ||
      echo "  warning: not enough CPU quota for a surge node; the recreation may stall until quota frees up" >&2
  fi

  say "Nodes: Calico and unreserved capacity"
  # The node and pod lists go through files: as arguments or environment
  # variables they pass the kernel's per-string limit (128 KiB) on a full cluster.
  kubectl get nodes -o json >"$STATE/np-nodes.json"
  kubectl get pods -A --field-selector=status.phase!=Succeeded,status.phase!=Failed -o json >"$STATE/np-pods.json"
  NODES_FILE=$STATE/np-nodes.json PODS_FILE=$STATE/np-pods.json CPU_M=$NETWORK_POLICY_CPU_M MEM_MI=$NETWORK_POLICY_MEM_MI python3 -c '
import json, os
def cpu(v):
    v = str(v)
    return float(v[:-1]) if v.endswith("m") else float(v) * 1000
def mem(v):
    v = str(v)
    for u, f in {"Ki": 1/1024, "Mi": 1, "Gi": 1024, "K": 1e3/2**20, "M": 1e6/2**20, "G": 1e9/2**20}.items():
        if v.endswith(u):
            return float(v[:-len(u)]) * f
    return float(v) / 2**20
used = {}
for p in json.load(open(os.environ["PODS_FILE"]))["items"]:
    n = p["spec"].get("nodeName")
    if not n:
        continue
    c = m = 0.0
    for k in p["spec"]["containers"]:
        r = (k.get("resources") or {}).get("requests") or {}
        c += cpu(r.get("cpu", "0")); m += mem(r.get("memory", "0"))
    uc, um = used.get(n, (0.0, 0.0)); used[n] = (uc + c, um + m)
tight = 0
for n in json.load(open(os.environ["NODES_FILE"]))["items"]:
    name = n["metadata"]["name"]; labels = n["metadata"].get("labels", {})
    a = n["status"]["allocatable"]
    fc = cpu(a["cpu"]) - used.get(name, (0, 0))[0]; fm = mem(a["memory"]) - used.get(name, (0, 0))[1]
    low = fc < float(os.environ["CPU_M"]) or fm < float(os.environ["MEM_MI"])
    tight += low
    print("  %-48s pool %-10s calico %-3s unreserved %5dm CPU %6d Mi%s" % (
        name, labels.get("cloud.google.com/gke-nodepool", "?"),
        "yes" if labels.get("projectcalico.org/ds-ready") == "true" else "no", fc, fm, "  <- tight" if low else ""))
print("TIGHT=%d" % tight)
' | tee "$STATE/np-nodes.txt" | grep -v '^TIGHT='

  say "Substrate API access for $NAMESPACE"
  # Substrate's ate-system policies admit API clients only from namespaces
  # labelled ate.dev/api-access=true; kagent install sets it on its own.
  if [[ $(kubectl get ns "$NAMESPACE" -o jsonpath='{.metadata.labels.ate\.dev/api-access}' 2>/dev/null) == true ]]; then
    echo "  $NAMESPACE has ate.dev/api-access=true"
  else
    echo "  warning: $NAMESPACE lacks ate.dev/api-access=true; once enforced, Substrate's API refuses the Workbench server (run up.sh kagent to set it)" >&2
  fi

  say "NetworkPolicies that apply once enforcement is on"
  kubectl get networkpolicy -A -o json | python3 -c '
import json, sys
items = json.load(sys.stdin)["items"]
if not items:
    print("  none")
for p in sorted(items, key=lambda p: (p["metadata"]["namespace"], p["metadata"]["name"])):
    s = p["spec"]; sel = s.get("podSelector") or {}
    what = ",".join("%s=%s" % kv for kv in (sel.get("matchLabels") or {}).items()) or ("(expressions)" if sel.get("matchExpressions") else "every pod")
    print("  %-30s %-40s %-14s %s" % (p["metadata"]["namespace"], p["metadata"]["name"], "/".join(s.get("policyTypes") or ["Ingress"]), what))
'
}

np_tight() { sed -n 's/^TIGHT=//p' "$STATE/np-nodes.txt" 2>/dev/null || echo 0; }

# np_wait_nodes waits up to NETWORK_POLICY_WAIT minutes until every node
# carries Calico's ready label (want=yes) or none does (want=no) and no GKE
# operation is running. kubeconfig is renewed each round: its token lasts
# an hour and the wait can be longer.
np_wait_nodes() {
  local want=$1 i total ready running
  for ((i = 0; i < NETWORK_POLICY_WAIT * 2; i++)); do
    kubeconfig
    total=$(kubectl get nodes -o name 2>/dev/null | wc -l | tr -d ' ')
    ready=$(kubectl get nodes -l "$CALICO_READY_LABEL" -o name 2>/dev/null | wc -l | tr -d ' ')
    running=$(gc container operations list --zone "$ZONE" --filter "status=RUNNING" --format 'value(operationType)' 2>/dev/null | head -1)
    if [[ -z $running ]] && np_nodes_done "$want" "$total" "$ready"; then
      echo "  $ready of $total nodes run Calico"
      return 0
    fi
    (( i % 10 == 0 )) && echo "  $(date -u +%H:%M) $ready of $total nodes run Calico${running:+; GKE is running $running}"
    sleep 30
  done
  echo "Running cluster operations:" >&2
  gc container operations list --zone "$ZONE" --filter "status=RUNNING" \
    --format 'table(name,operationType,targetLink.basename(),startTime)' >&2 2>/dev/null || true
  kubectl get nodes -L cloud.google.com/gke-nodepool,projectcalico.org/ds-ready >&2 || true
  die "the nodes are still being recreated after $NETWORK_POLICY_WAIT minutes. GKE carries on by itself; run this phase again to check (it does not start the change twice). With a maintenance window, see deploy/gcp/README.md"
}

# np_health lists what is not running or not ready after the change, so a
# policy that now blocks something shows up straight away. Never fails.
np_health() {
  say "Workloads not fully available"
  kubectl get deploy,statefulset -A -o json | python3 -c '
import json, sys
bad = 0
for d in json.load(sys.stdin)["items"]:
    want = d["spec"].get("replicas", 1) or 0
    have = d.get("status", {}).get("readyReplicas", 0) or 0
    if have < want:
        bad += 1
        print("  %s/%s %s: %d of %d ready" % (d["metadata"]["namespace"], d["metadata"]["name"], d["kind"], have, want))
print("  none" if not bad else "  (pods may still be starting; look again in a few minutes, then run smoke and features-check)")
' || true
  kubectl -n kube-system get pods -l k8s-app=calico-node -o wide 2>/dev/null || true
}

phase_network_policy_check() {
  kubeconfig
  np_report
  has_pool "$WORKLOAD_POOL" && echo "(A paused $WORKLOAD_POOL pool shows no nodes here; network-policy wakes it first.)"
  local state
  state=$(np_cluster_json | np_state)
  case $state in
    autopilot|dataplane-v2|enforced) echo "Enforced: the policies above apply." ;;
    *) echo "Not enforced: the policies above are stored but do nothing. up.sh network-policy turns it on (recreates every node)." ;;
  esac
}

phase_network_policy() {
  kubeconfig
  local state
  state=$(np_cluster_json | np_state)
  case $state in
    autopilot|dataplane-v2)
      np_report
      echo "This cluster enforces network policy already ($state); nothing to do."
      return 0 ;;
    enforced)
      np_report
      echo "Enforcement is already on; checking every node runs Calico."
      np_wait_nodes yes
      np_health
      return 0 ;;
  esac
  # Hold off the waker and wake a paused workload pool first, so the report
  # and the room check see every node that will be recreated.
  deploy_hold
  np_report
  if (( $(np_tight) > 0 )) && [[ ${NETWORK_POLICY_TIGHT_OK:-} != 1 ]]; then
    die "$(np_tight) node(s) have less than ${NETWORK_POLICY_CPU_M}m CPU or ${NETWORK_POLICY_MEM_MI} Mi unreserved (marked tight above). Calico's pods would preempt ours there. Free some room (or grow the pool), or set NETWORK_POLICY_TIGHT_OK=1 to go on anyway"
  fi
  wait_operations
  if [[ $state == off || $state == nodes-only ]]; then
    say "Enabling the NetworkPolicy add-on (control plane)"
    gc container clusters update "$CLUSTER" --zone "$ZONE" --update-addons=NetworkPolicy=ENABLED
    wait_operations
  fi
  say "Enabling network policy enforcement: GKE recreates every node"
  gc container clusters update "$CLUSTER" --zone "$ZONE" --enable-network-policy
  np_wait_nodes yes
  np_health
  echo "Enforced. Run up.sh smoke and features-check to confirm Workbench works under the policies."
}

phase_network_policy_off() {
  kubeconfig
  local state
  state=$(np_cluster_json | np_state)
  case $state in
    autopilot|dataplane-v2) die "a $state cluster always enforces network policy; it cannot be turned off" ;;
    off) echo "Network policy is off already; nothing to do."; return 0 ;;
  esac
  # The guided setup browser's only fence is network policy: it goes first.
  if setup_browser_on || kubectl get namespace workbench-setup >/dev/null 2>&1; then
    die "the guided setup browser is on (SETUP_BROWSER, or its workbench-setup namespace is there), and network policy is all that keeps it off the cluster. Turn it off first: unset SETUP_BROWSER and run the workbench phase, then this one"
  fi
  deploy_hold
  wait_operations
  if [[ $state == enforced || $state == nodes-only ]]; then
    say "Turning network policy enforcement off: GKE recreates every node"
    gc container clusters update "$CLUSTER" --zone "$ZONE" --no-enable-network-policy
    np_wait_nodes no
  fi
  say "Disabling the NetworkPolicy add-on (control plane)"
  wait_operations
  gc container clusters update "$CLUSTER" --zone "$ZONE" --update-addons=NetworkPolicy=DISABLED
  wait_operations
  np_health
}

# phase_backup dumps every database in kagent's bundled PostgreSQL (roles
# included) to a private, versioned bucket in the project, then reads the
# object back and checks it: gzip intact, pg_dumpall's closing line present.
# The dump is never printed.
phase_backup() {
  kubeconfig
  deploy_hold
  local bucket="gs://${PROJECT_ID}-workbench-backups"
  local obj; obj="$bucket/postgres/kagent-postgresql-$(date -u +%Y%m%dT%H%M%SZ).sql.gz"
  local pg; pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database -o name 2>/dev/null | head -1)
  [[ -n $pg ]] || pg=$(kubectl -n "$NAMESPACE" get pod -o name | grep postgresql | head -1)
  [[ -n $pg ]] || die "cannot find kagent's bundled PostgreSQL pod"
  # deploy_hold (above) started the pool if paused and waited for its
  # nodes; dump once the database is ready.
  kubectl -n "$NAMESPACE" wait --for=condition=Ready "$pg" --timeout 10m >/dev/null \
    || die "${pg#pod/} is not ready (is the workload pool paused? run resume)"

  say "Backup bucket $bucket"
  gcloud storage buckets describe "$bucket" >/dev/null 2>&1 ||
    gcloud storage buckets create "$bucket" --project "$PROJECT_ID" --location "$REGION" \
      --uniform-bucket-level-access --public-access-prevention
  gcloud storage buckets update "$bucket" --versioning >/dev/null

  say "Dumping ${pg#pod/} (pg_dumpall)"
  local tmp; tmp=$(mktemp -d); chmod 700 "$tmp"
  trap 'rm -rf "$tmp"' RETURN
  kubectl -n "$NAMESPACE" exec "$pg" -c postgresql -- sh -c 'pg_dumpall -U "$POSTGRES_USER"' \
    | gzip -9 > "$tmp/dump.sql.gz" || die "pg_dumpall failed"
  gcloud storage cp --quiet "$tmp/dump.sql.gz" "$obj"

  say "Reading the backup back"
  gcloud storage cp --quiet "$obj" "$tmp/check.sql.gz"
  cmp -s "$tmp/dump.sql.gz" "$tmp/check.sql.gz" || die "the stored backup differs from the dump"
  gzip -t "$tmp/check.sql.gz" || die "the stored backup is not valid gzip"
  local bytes lines dbs
  bytes=$(gzip -dc "$tmp/check.sql.gz" | wc -c)
  lines=$(gzip -dc "$tmp/check.sql.gz" | wc -l)
  dbs=$(gzip -dc "$tmp/check.sql.gz" | grep -c '^\\connect ' || true)
  [[ $(gzip -dc "$tmp/check.sql.gz" | tail -5) == *"PostgreSQL database cluster dump complete"* ]] \
    || die "the backup does not end with pg_dumpall's closing line"
  (( bytes > 0 )) || die "the backup is empty"
  echo "  $obj"
  echo "  $(stat -c %s "$tmp/check.sql.gz") bytes gzipped, $bytes bytes / $lines lines of SQL, $dbs databases"
  gcloud storage objects describe "$obj" --format='value(generation,md5_hash)' | sed 's/^/  generation, md5: /'
}

phase_down() {
  say "Deleting cluster $CLUSTER (images and the registry stay)"
  gc container clusters delete "$CLUSTER" --zone "$ZONE"
}

case ${1:-} in
  check) phase_check ;;
  infra) phase_check; phase_infra ;;
  images) phase_check; phase_images ;;
  kagent) phase_check; phase_kagent ;;
  workbench) phase_check; phase_workbench ;;
  smoke) phase_check; phase_smoke ;;
  model) phase_check; phase_model ;;
  gitlab-find) phase_check; phase_gitlab_find ;;
  gitlab-check) phase_gitlab_check ;;
  gitlab-setup) phase_gitlab_setup ;;
  gitlab-republish) GITLAB_REPUBLISH=1 phase_gitlab_setup ;;
  gitlab-sample) phase_gitlab_sample ;;
  connector-ci) phase_check >/dev/null; phase_connector_ci ;;
  integration-access) phase_check >/dev/null; phase_integration_access ;;
  vertex-models) phase_check >/dev/null; phase_vertex_models ;;
  tools) phase_check; phase_tools ;;
  platform) phase_check; phase_platform ;;
  gateway) phase_check; phase_gateway ;;
  gateway-check) phase_check >/dev/null; phase_gateway_check ;;
  gateway-models) phase_check >/dev/null; phase_gateway_models ;;
  image-spend) phase_check; phase_image_spend ;;
  image-spend-check) phase_check >/dev/null; phase_image_spend_check ;;
  image-spend-proof) phase_check >/dev/null; phase_image_spend_proof ;;
  db-check) phase_check >/dev/null; phase_db_check ;;
  controller-check) phase_check >/dev/null; phase_controller_check ;;
  features-check) phase_check >/dev/null; phase_features_check ;;
  approval-check) phase_check >/dev/null; phase_approval_check ;;
  connector-check) phase_check >/dev/null; phase_connector_check ;;
  drafts-check) phase_check >/dev/null; phase_drafts_check ;;
  setup-check) phase_check >/dev/null; phase_setup_check ;;
  db-rollback) phase_check; phase_db_rollback ;;
  builder) phase_check; phase_builder ;;
  bots) phase_check; phase_bots ;;
  crew-credentials) phase_check >/dev/null; phase_crew_credentials ;;
  web-check) phase_web_check ;;
  tools-check) phase_check >/dev/null; phase_tools_check ;;
  expose) phase_check; phase_expose ;;
  access) phase_check; phase_access ;;
  unexpose) phase_check; phase_unexpose ;;
  all) phase_check; phase_infra; phase_images; phase_kagent; phase_workbench; phase_smoke ;;
  resize) phase_check; phase_resize ;;
  network-policy-check) phase_check >/dev/null; phase_network_policy_check ;;
  network-policy) phase_check; phase_network_policy ;;
  network-policy-off) phase_check; phase_network_policy_off ;;
  pause) phase_pause ;;
  resume) phase_resume ;;
  status) phase_status ;;
  backup) phase_backup ;;
  down) phase_down ;;
  *) sed -n '2,80p' "$0"; exit 2 ;;
esac
