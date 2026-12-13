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
#   up.sh factory-status  a factory run on a GitLab integration: work items,
#                    routing, audit, and the project's issues and MRs (read-only)
#   up.sh vertex-models  what Vertex AI models this project can call, with
#                    prices (one capped call each; enables nothing)
#   up.sh gitlab-setup GitLab group, apps/templates subgroups, scaffolds
#   up.sh gitlab-republish  the same, replacing the template projects' files with scaffolds/
#   up.sh gitlab-sample  a sample app project in the apps group (the
#                    python-fastapi-cloudrun scaffold) with a backlog of
#                    about twenty issues, for trying GitLab integration and
#                    ingestion; GITLAB_SAMPLE_NAME=workbench-sample (needs gitlab-setup)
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
#   up.sh db-check   kagent's bundled PostgreSQL: pods, events, logs (read-only)
#   up.sh db-rollback  the bundled PostgreSQL back on kagent's own image
#   up.sh controller-check  kagent's controller (the Workbench server): pods, events, logs (read-only)
#   up.sh features-check  schema version, pgvector, tables, server errors, gateway, ingest (read-only)
#   up.sh builder    the Gemini builder agent and its planner, tester and reviewer helpers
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
#   CREW_PROJECT=<PROJECT_ID>, where crews' service accounts live
#   BUNDLED_POSTGRES_IMAGE (pgvector; default: workbench-postgres, built by images),
#   LITELLM_IMAGE (pin by digest)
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
  local id status
  id=$(gc builds submit "$ROOT" --region "$REGION" --config "$ROOT/deploy/gcp/cloudbuild.yaml" \
    --substitutions "_REGISTRY=$REGISTRY,_TAG=$TAG" --async --format='value(id)')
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

kagent_install() {
  local cli; cli=$(kagent_cli)
  local provider=${MODEL_PROVIDER:-Ollama}
  # kagent install insists on a key for every provider. With no real model
  # configured, the default is an Ollama ModelConfig nobody calls (the smoke
  # test brings its own scripted model), and Ollama does not check keys.
  if [[ $provider == Ollama && -z ${OLLAMA_API_KEY:-} ]]; then
    export OLLAMA_API_KEY=placeholder-no-model-configured
  fi
  # The CLI config lists values files in order; later files win.
  # A CLI built from source has no release version, so the chart versions
  # are explicit.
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
  [[ -s $secrets/internal-key ]] || openssl rand -base64 48 > "$secrets/internal-key"
  [[ -s $secrets/usage-secret ]] || openssl rand -hex 32 > "$secrets/usage-secret"
  # Encrypts the credentials people give integrations (ADR 0017); only the
  # server reads it. Replacing it makes every stored credential unreadable.
  [[ -s $secrets/integration-credential-key ]] || (umask 077; openssl rand -base64 32 > "$secrets/integration-credential-key")
  [[ -s $secrets/push-private-key.pem ]] || openssl genpkey -algorithm ED25519 -out "$secrets/push-private-key.pem"
  if [[ ! -s $secrets/smoke/jwks.json ]]; then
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
  # Check the access lists here: a bad entry inside the generated values
  # below would otherwise only be reported, not stop the run.
  access_list "${WORKBENCH_ADMINS:-}" >/dev/null
  access_list "${WORKBENCH_USERS:-}" >/dev/null
  WAKER_ON=
  has_pool "$SYSTEM_POOL" && has_pool "$WORKLOAD_POOL" && WAKER_ON=1
  cat > "$STATE/workbench-values.yaml" <<V
kagent: {release: kagent, fullname: kagent}
web:
  image: $REGISTRY/workbench-web:$TAG
$(web_values)
$(waker_values)
$(chart_platform_values)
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

GEMINI_CANDIDATES=${GEMINI_CANDIDATES:-"gemini-3-flash gemini-3-flash-preview gemini-2.5-flash"}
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
LESSONS_CHAT_MODEL=gemini-2.5-flash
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
    "$GEMINI_CANDIDATES ${GEMINI_MODEL:-} $current" "$f"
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
  HAVE_GATEWAY='' HAVE_LESSONS_KEY='' HAVE_GITOPS='' HAVE_TEAMS_PASSWORD='' HAVE_JIRA_POLL=''
  if [[ -s $secrets/litellm-master-key ]]; then
    SECRET_ARGS+=(--from-file=litellm-master-key="$secrets/litellm-master-key"); HAVE_GATEWAY=1
  fi
  if [[ -s $secrets/gateway-key ]]; then
    SECRET_ARGS+=(--from-file=gateway-key="$secrets/gateway-key"); HAVE_LESSONS_KEY=1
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
    [[ -s $secrets/ingest/$name ]] || (umask 077; printf '%s' "$(openssl rand -hex 32)" > "$secrets/ingest/$name")
    args+=(--from-file="$name=$secrets/ingest/$name")
  done
  kubectl -n "$NAMESPACE" create secret generic workbench-ingest --dry-run=client -o yaml "${args[@]}" | kubectl apply -f -
}

# chart_platform_values are the Workbench chart's values for the newer parts.
chart_platform_values() {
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
  if [[ -n $PLATFORM ]]; then
    cat <<W
  # Crews (ADR 0007): crew-<slug> namespaces, service accounts, keys.
  crews:
    kubernetes: true
    gcpProject: $CREW_PROJECT
$( [[ -n $HAVE_GATEWAY ]] && printf '    liteLLM:\n      url: %s\n      masterKeyFile: /var/run/secrets/workbench/litellm-master-key\n      agentModel: %s\n' "$GATEWAY_URL" "$(crew_agent_model)" )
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
  if [[ -n $TEAMS ]]; then
    cat <<W
  # Full chat in Teams (ADR 0015), at /bot/teams/messages on the public host.
  messaging:
    bindAddress: ":8091"
    defaultAgent: $NAMESPACE/workbench-builder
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
                         secret token: $s/gitlab-token (pipeline and merge request events)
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
  # the ones that are not.
  local mcs tpls
  mcs=$(mktemp); tpls=$(mktemp)
  kubectl get modelconfigs -A -o json > "$mcs" 2>/dev/null || echo '{"items": []}' > "$mcs"
  kubectl get agenttemplates -A -o json > "$tpls" 2>/dev/null || echo '{"items": []}' > "$tpls"
  GATEWAY_URL=$GATEWAY_URL NAMESPACE=$NAMESPACE python3 - "$mcs" "$tpls" <<'PY' || true
import collections, json, os, sys
gw = os.environ["GATEWAY_URL"].split("//", 1)[-1].split(":", 1)[0]
users = collections.Counter()
for t in json.load(open(sys.argv[2]))["items"]:
    ref = ((t.get("spec") or {}).get("modelConfig") or {}).get("name") or "default-model-config"
    users[(t["metadata"]["namespace"], ref)] += 1
direct = 0
for m in json.load(open(sys.argv[1]))["items"]:
    meta, spec = m["metadata"], m.get("spec") or {}
    ns, name = meta["namespace"], meta["name"]
    urls = [v.get("baseUrl") or v.get("baseURL") or "" for v in spec.values() if isinstance(v, dict)]
    n = users[(ns, name)]
    used = "used by %d agent template%s" % (n, "" if n == 1 else "s")
    if any(gw in u for u in urls):
        how = "through the gateway with key Secret %s, metered (%s)" % (spec.get("apiKeySecret", "?"), used)
    elif (meta.get("labels") or {}).get("workbench.dev/metering") == "scripted":
        how = "scripted test model in the cluster, no provider: nothing to meter"
    elif n == 0:
        how = "calls the provider directly, not metered, but no agent template uses it"
        if name == "default-model-config":
            how += " (kagent's install default)"
    else:
        direct += 1
        how = "calls the provider directly, NOT metered (%s)" % used
    print("  modelconfig %s/%s (%s %s): %s" % (ns, name, spec.get("provider", "?"), spec.get("model", "?"), how))
if direct:
    print("  %d ModelConfig(s) in use call a provider directly: run up.sh model (platform agents) or let the"
          " server's reconciler point crews' at the gateway (crews.liteLLM.agentModel)" % direct)
PY
  rm -f "$mcs" "$tpls"
  say "Model gateway keys (spend this period and budget, as the gateway enforces them)"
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
}

# phase_db_rollback puts kagent's bundled PostgreSQL back on kagent's own
# image (every container, as the pgvector switch changed every container),
# waits for it, then for kagent's controller to answer again.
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

# phase_gateway_denials (read-only) shows why a crew's model calls are
# refused: the crew's ModelConfigs, its agents' models, the gateway's
# recent errors, and the crew key's models, budget and spend (never the
# key itself).
phase_gateway_denials() {
  kubeconfig
  deploy_hold
  local ns=${CREW_NS:-crew-e2e-test}
  say "ModelConfigs in $ns"
  kubectl -n "$ns" get modelconfig -o jsonpath='{range .items[*]}{.metadata.name} | provider={.spec.provider} | model={.spec.model} | secret={.spec.apiKeySecret} | base={.spec.openAI.baseUrl}{"\n"}{end}' || true
  say "Agents in $ns and their ModelConfig"
  kubectl -n "$ns" get agents -o jsonpath='{range .items[*]}{.metadata.name} | {.spec.declarative.modelConfig}{"\n"}{end}' || true
  say "Platform ModelConfigs in $NAMESPACE"
  kubectl -n "$NAMESPACE" get modelconfig -o jsonpath='{range .items[*]}{.metadata.name} | model={.spec.model}{"\n"}{end}' || true
  say "Gateway env (names and non-secret values)"
  kubectl -n workbench-system get deploy/model-gateway -o jsonpath='{range .spec.template.spec.containers[0].env[*]}{.name}={.value}{"\n"}{end}' | grep -v '^.*KEY=\|DATABASE' || true
  say "Gateway model list"
  kubectl -n workbench-system get configmap -o name | grep -i gateway || true
  say "Gateway log lines with errors in the last 2 hours"
  kubectl -n workbench-system logs deploy/model-gateway -c litellm --since=2h 2>&1 |
    grep -iE '403|forbidden|denied|permission|exceed|budget|error' | grep -vi 'usage report' | tail -40 | cut -c1-700 || true
  say "Agent triage in $ns (spec, no secrets)"
  kubectl -n "$ns" get agent triage -o json | python3 -c '
import json,sys
a=json.load(sys.stdin); s=a.get("spec",{})
s.get("declarative",{}).pop("systemMessage",None)
print(json.dumps({"spec":s,"status":a.get("status")},indent=1)[:4000])' || true
  say "Runtime pods in $ns: env names and model-related values"
  kubectl -n "$ns" get pods -o json | python3 -c '
import json,sys
for p in json.load(sys.stdin)["items"]:
  for c in p["spec"]["containers"]:
    print(p["metadata"]["name"], c["name"], c.get("image"))
    for e in c.get("env",[]):
      v=e.get("value")
      if v and any(k in e["name"].upper() for k in ("URL","BASE","PROXY","HOST","MODEL","ENDPOINT")): print("   ",e["name"],"=",v[:200])
      else: print("   ",e["name"])' || true
  say "Crew pod log lines about 403 or the model in the last 2 hours"
  for pod in $(kubectl -n "$ns" get pods -o name); do
    kubectl -n "$ns" logs "$pod" --all-containers --since=2h 2>&1 |
      grep -iE -B3 -A3 '403|forbidden|STREAM_ERROR|llm error' | tail -60 | cut -c1-700 | sed "s|^|  ${pod#pod/}: |" || true
  done
  say "Substrate (ate-system) pods"
  kubectl -n ate-system get pods -o wide 2>&1 | head -20 || true
  say "ate-system log lines about $ns, the model gateway or 403 in the last 2 hours"
  for pod in $(kubectl -n ate-system get pods -o name 2>/dev/null); do
    kubectl -n ate-system logs "$pod" --all-containers --since=2h 2>&1 |
      grep -iE "$ns|model-gateway|403|forbidden|denied|secret" | grep -v 'level=debug' | tail -40 | cut -c1-600 | sed "s|^|  ${pod#pod/}: |" || true
  done
  say "Can the egress gateway read $ns/litellm-key?"
  for sa in $(kubectl -n ate-system get sa -o name 2>/dev/null); do
    printf '  %s get secrets in %s: %s\n' "${sa#serviceaccount/}" "$ns" \
      "$(kubectl auth can-i get secrets -n "$ns" --as "system:serviceaccount:ate-system:${sa#serviceaccount/}" 2>&1)"
  done
  say "Same for the kagent namespace (platform agents, which work)"
  for sa in $(kubectl -n ate-system get sa -o name 2>/dev/null); do
    printf '  %s get secrets in %s: %s\n' "${sa#serviceaccount/}" "$NAMESPACE" \
      "$(kubectl auth can-i get secrets -n "$NAMESPACE" --as "system:serviceaccount:ate-system:${sa#serviceaccount/}" 2>&1)"
  done
  say "k8s-credential-provider: args, env, mounted config"
  kubectl -n ate-system get deploy k8s-credential-provider -o json | python3 -c '
import json,sys
d=json.load(sys.stdin)["spec"]["template"]["spec"]
for c in d["containers"]:
  print("  image:",c.get("image")); print("  command:",c.get("command")); print("  args:",c.get("args"))
  for e in c.get("env",[]): print("  env",e.get("name"),"=",(e.get("value") or "(from "+str(list((e.get("valueFrom") or {}).keys()))+")")[:200])
  for m in c.get("volumeMounts",[]): print("  mount",m["mountPath"],m["name"])
for v in d.get("volumes",[]): print("  volume",v["name"],{k:v[k] for k in v if k!="name"})' || true
  for cm in $(kubectl -n ate-system get configmap -o name | grep -i -E 'cred|provider'); do
    echo "  --- $cm"; kubectl -n ate-system get "$cm" -o jsonpath='{.data}' | head -c 3000; echo
  done
  say "Namespace labels and annotations: kagent vs $ns"
  for n in "$NAMESPACE" "$ns"; do
    echo "  $n labels: $(kubectl get ns "$n" -o jsonpath='{.metadata.labels}')"
    echo "  $n annotations: $(kubectl get ns "$n" -o jsonpath='{.metadata.annotations}' | cut -c1-400)"
  done
  say "Substrate custom resources that name namespaces or atespaces"
  kubectl api-resources --api-group=ate.dev -o name 2>/dev/null | tr '\n' ' '; echo
  for r in $(kubectl api-resources --api-group=ate.dev -o name 2>/dev/null | grep -iE 'atespace|binding|credential|namespace'); do
    echo "  --- $r"; kubectl get "$r" -A -o yaml 2>&1 | grep -vE '^\s+(uid|resourceVersion|creationTimestamp|generation|managedFields)' | head -80
  done
  say "credential provider's recent decisions"
  kubectl -n ate-system logs deploy/k8s-credential-provider --since=3h 2>&1 | grep -vi 'debug' | tail -25 | cut -c1-400 || true
  say "Crew key: models, budget, spend (key not shown)"
  local key
  key=$(kubectl -n "$ns" get secret litellm-key -o jsonpath='{.data.key}' 2>/dev/null | base64 -d || true)
  if [[ -z $key ]]; then echo "  no litellm-key secret in $ns"; else
    printf '%s' "$key" | kubectl -n workbench-system exec -i deploy/model-gateway -c litellm -- python3 -c '
import json, os, sys, urllib.request, urllib.parse
key = sys.stdin.read().strip()
m = os.environ["LITELLM_MASTER_KEY"]
def get(path):
    r = urllib.request.Request("http://localhost:4000" + path, headers={"Authorization": "Bearer " + m})
    try:
        return json.load(urllib.request.urlopen(r, timeout=20))
    except urllib.error.HTTPError as e:
        return {"http": e.code, "body": e.read().decode()[:300]}
i = get("/key/info?key=" + urllib.parse.quote(key)).get("info", {})
for f in ("key_alias","models","max_budget","budget_duration","budget_reset_at","spend","blocked","expires","team_id","user_id","metadata","model_max_budget","allowed_routes"):
    print("  %s: %s" % (f, json.dumps(i.get(f))))
if i.get("team_id"):
    t = get("/team/info?team_id=" + urllib.parse.quote(i["team_id"])).get("team_info", {})
    print("  team models:", t.get("models"), "max_budget:", t.get("max_budget"), "spend:", t.get("spend"), "blocked:", t.get("blocked"))
# one tiny call with the crew key to the crew model, to see the live answer
import re
model = os.environ.get("CREW_MODEL", "")
' || true
  fi
  say "A one-token call with the crew key to each crew ModelConfig model"
  local models
  models=$(kubectl -n "$ns" get modelconfig -o jsonpath='{range .items[*]}{.spec.model}{"\n"}{end}' | sort -u)
  for mdl in $models; do
    printf '%s\n%s' "$key" "$mdl" | kubectl -n workbench-system exec -i deploy/model-gateway -c litellm -- python3 -c '
import json, sys, urllib.request
key, model = sys.stdin.read().split("\n", 1)
body = json.dumps({"model": model.strip(), "max_tokens": 1, "messages": [{"role": "user", "content": "hi"}]}).encode()
r = urllib.request.Request("http://localhost:4000/v1/chat/completions", data=body, headers={"Authorization": "Bearer " + key.strip(), "Content-Type": "application/json"})
try:
    urllib.request.urlopen(r, timeout=120); print("  %s: OK" % model.strip())
except urllib.error.HTTPError as e:
    print("  %s: HTTP %d %s" % (model.strip(), e.code, e.read().decode()[:600]))
' || true
  done
}

phase_gateway() {
  kubeconfig
  deploy_hold
  local secrets="$STATE/secrets"
  [[ -s $secrets/usage-secret ]] || die "run up.sh workbench first (it makes the usage secret the gateway signs its reports with)"
  gc services enable aiplatform.googleapis.com >/dev/null

  say "Model gateway (LiteLLM) in workbench-system"
  [[ -s $secrets/litellm-master-key ]] || (umask 077; printf 'sk-%s' "$(openssl rand -hex 24)" > "$secrets/litellm-master-key")
  [[ -s $secrets/gateway-db-password ]] || (umask 077; printf '%s' "$(openssl rand -hex 24)" > "$secrets/gateway-db-password")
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
    defaultAgent: $NAMESPACE/workbench-builder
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
  gitlab_api "projects?membership=true&min_access_level=30&per_page=100&simple=true" >/dev/null; mv "$STATE/gitlab.json" "$out/projects.json"
  local g="${GITLAB_GROUP:-thehaymaker-workbench}" enc
  echo "  group lookups (HTTP code = can the token see it):"
  for path in "$g" "$g/apps" "$g/templates"; do
    enc=${path//\//%2F}
    echo "    group $path: HTTP $(gitlab_api "groups/$enc?with_projects=false")"
  done
  enc="$g/apps/${GITLAB_SAMPLE_NAME:-workbench-sample}"; enc=${enc//\//%2F}
  code=$(gitlab_api "projects/$enc"); echo "    project $g/apps/${GITLAB_SAMPLE_NAME:-workbench-sample}: HTTP $code"
  [[ $code == 200 ]] && mv "$STATE/gitlab.json" "$out/sample.json"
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
p = load("projects.json")
print("  projects with Developer or higher:")
if isinstance(p, list) and p:
    for x in p:
        print("    " + x["path_with_namespace"])
else:
    print("    (none)")
s = load("sample.json")
if isinstance(s, dict):
    perms = s.get("permissions") or {}
    lv = {10: "Guest", 15: "Planner", 20: "Reporter", 30: "Developer", 40: "Maintainer", 50: "Owner"}
    def show(k):
        a = perms.get(k) or {}
        n = a.get("access_level")
        return lv.get(n, n) if n is not None else "none"
    print("  workbench-sample access: project %s, group %s" % (show("project_access"), show("group_access")))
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

# phase_e2e_bots shows (e2e-bot-show) or refreshes (e2e-bot-refresh) the
# E2E Test Crew's MR reviewer and CI watcher. The refresh adds, through the
# server's audited bot path (/app --add-bot-tools), only what their
# templates have and they lack for the comment footer and the hand-back:
# workbench_reply_to_work_item on both, and work_item_handoff plus handoff
# on the MR reviewer. Nothing else on either bot changes. The show is read
# only: status, autonomy, model, memory, version, handoff, grants, watcher
# and run count, before and after.
E2E_MR_REVIEWER=${E2E_MR_REVIEWER:-bot_hav5n25t2f3snsaqoblq}
E2E_CI_WATCHER=${E2E_CI_WATCHER:-bot_w7op4a6zhod6525sylra}
phase_e2e_bots_show() {
  kubeconfig
  local pg
  pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database --field-selector=status.phase=Running -o name | head -1)
  [[ -n $pg ]] || die "kagent's database pod not found"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -v ON_ERROR_STOP=1 -v a="$1" -v b="$2"' sh "$E2E_MR_REVIEWER" "$E2E_CI_WATCHER" <<'SQL' | sed 's/^/  /'
select b.id || ' ' || b.name || ' crew=' || coalesce(c.name, b.crew_id) || ' status=' || b.status
       || ' autonomy=' || b.autonomy || ' model=' || coalesce(nullif(b.model, ''), '(agent default)')
       || ' memory=' || coalesce(nullif(b.memory_scope, ''), '(none)') || ' v' || b.version
       || ' handoff=' || b.handoff || ' runs=' || (select count(*) from workbench.bot_run r where r.bot_id = b.id)
       || E'\n    grants=' || b.tool_grants::text
       || E'\n    heartbeat=' || coalesce(b.heartbeat::text, 'null') || ' schedules=' || b.schedules::text
  from workbench.bot b left join workbench.crew c on c.id = b.crew_id
 where b.id in (:'a', :'b') order by b.name;
SQL
}
phase_e2e_bots_refresh() {
  kubeconfig
  deploy_hold
  say "Before"; phase_e2e_bots_show
  say "Refreshing"
  kubectl -n "$NAMESPACE" exec deploy/kagent-controller -- /app --add-bot-tools="$E2E_MR_REVIEWER:workbench-api:workbench_reply_to_work_item,work_item_handoff;$E2E_MR_REVIEWER:+handoff;$E2E_CI_WATCHER:workbench-api:workbench_reply_to_work_item" 2>&1 | sed 's/^/  /'
  local rc=${PIPESTATUS[0]}
  say "After"; phase_e2e_bots_show
  return "$rc"
}

# phase_e2e_ci_watcher_status pauses (e2e-ci-watcher-pause) or resumes
# (e2e-ci-watcher-resume) the E2E Test Crew's CI watcher through the
# server's audited bot path (/app --set-bot-status), showing both E2E bots
# before and after. No other bot changes.
phase_e2e_ci_watcher_status() {
  kubeconfig
  deploy_hold
  say "Before"; phase_e2e_bots_show
  say "Setting the CI watcher $1"
  kubectl -n "$NAMESPACE" exec deploy/kagent-controller -- /app --set-bot-status="$E2E_CI_WATCHER:$1:$2" 2>&1 | sed 's/^/  /'
  local rc=${PIPESTATUS[0]}
  say "After"; phase_e2e_bots_show
  return "$rc"
}

# phase_crew_bots lists every crew and its bots, read only: crew slug,
# archived, and each bot's name, status, autonomy and heartbeat watcher.
# phase_approval_rows (read-only) counts the approval rows that migration
# 000021 (PR #80) would refuse: a bot decider outside the three reviewable
# kinds, or reversal columns already filled. All three counts must be 0.
phase_approval_rows() {
  kubeconfig
  deploy_hold
  local pg i
  for i in $(seq 1 30); do
    pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database --field-selector=status.phase=Running -o name | head -1)
    [[ -n $pg ]] && kubectl -n "$NAMESPACE" wait "$pg" --for=condition=Ready --timeout 10s >/dev/null 2>&1 && break
    pg=; sleep 10
  done
  [[ -n $pg ]] || die "kagent's database pod not found"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -v ON_ERROR_STOP=1' <<'SQL' | sed 's/^/  /'
select 'approvals: ' || count(*) from workbench.approval;
select 'bot deciders outside data_sharing/connector_deploy/workflow_publish: ' || count(*) from workbench.approval
 where decided_by_id like 'bot:%' and kind not in ('data_sharing', 'connector_deploy', 'workflow_publish');
select 'deciders by prefix: ' || coalesce(string_agg(k || '=' || n, ', '), 'none') from (
  select split_part(decided_by_id, ':', 1) as k, count(*) as n from workbench.approval where decided_by_id <> '' group by 1) t;
select 'columns 000021 adds already present: ' || count(*) from information_schema.columns
 where table_schema = 'workbench' and table_name = 'approval' and column_name in ('review', 'reversed_by_id', 'reversed_at', 'reverse_reason');
select 'bot_run triggers: ' || coalesce(string_agg(trigger || '=' || n, ', '), 'none') from (select trigger, count(*) as n from workbench.bot_run group by 1) t;
SQL
}

phase_crew_bots() {
  kubeconfig
  local pg
  pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database --field-selector=status.phase=Running -o name | head -1)
  [[ -n $pg ]] || die "kagent's database pod not found"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -v ON_ERROR_STOP=1' <<'SQL' | sed 's/^/  /'
select 'crew ' || c.slug || ' (' || c.name || ', ' || c.id || ')' || case when c.archived then ' ARCHIVED' else '' end
       || coalesce(E'\n' || string_agg('    ' || b.name || ' ' || b.id || ' ' || b.status || ' ' || b.autonomy
          || ' watcher=' || coalesce(b.heartbeat->>'watcher', '-'), E'\n' order by b.name), '')
  from workbench.crew c left join workbench.bot b on b.crew_id = c.id
 group by c.id, c.slug, c.name, c.archived order by c.slug;
SQL
}

# phase_bots_grant_show lists (bots-show-grant-list) or updates
# (bots-show-grant-apply) every working bot, in every crew, made from the
# implementer, oncall-investigator or dependency-maintainer templates
# (matched by bot name), adding workbench-api workbench_show to match the
# templates (PR #61). It goes through the server's audited bot path
# (/app --add-bot-tools); nothing else on a bot changes.
phase_bots_grant_show() {
  kubeconfig
  local pg ids spec="" id
  pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database --field-selector=status.phase=Running -o name | head -1)
  [[ -n $pg ]] || die "kagent's database pod not found"
  say "Bots from the implementer, oncall-investigator and dependency-maintainer templates"
  kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -v ON_ERROR_STOP=1' <<'SQL' | sed 's/^/  /'
select b.id || ' ' || b.name || ' crew=' || coalesce(c.slug, b.crew_id) || ' ' || b.status || ' v' || b.version
       || ' has_show=' || (b.tool_grants::text like '%"workbench_show"%')
  from workbench.bot b left join workbench.crew c on c.id = b.crew_id
 where b.status <> 'retired' and b.name in ('implementer', 'oncall-investigator', 'dependency-maintainer')
 order by c.slug, b.name;
SQL
  ids=$(kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -v ON_ERROR_STOP=1' <<'SQL'
select b.id from workbench.bot b
 where b.status <> 'retired' and b.name in ('implementer', 'oncall-investigator', 'dependency-maintainer')
   and b.tool_grants::text not like '%"workbench_show"%' order by b.id;
SQL
)
  [[ -n $ids ]] || { say "Every matching bot already has workbench_show"; return 0; }
  for id in $ids; do spec+="${spec:+;}$id:workbench-api:workbench_show"; done
  [[ ${GRANT:-list} == apply ]] || { say "To update: ${ids//$'\n'/ }"; return 0; }
  deploy_hold
  say "Adding workbench_show"
  kubectl -n "$NAMESPACE" exec deploy/kagent-controller -- /app --add-bot-tools="$spec" 2>&1 | sed 's/^/  /'
  return "${PIPESTATUS[0]}"
}

# phase_crews_allow_show (crews-allow-show) allows workbench-api
# workbench_show in the Platform and E2E Test crews, through the server's
# audited crew path (/app --add-crew-tools), so their bots can be granted
# it (PR #61). It removes nothing and changes no other crew.
phase_crews_allow_show() {
  kubeconfig
  deploy_hold
  local pg ids spec="" id
  pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database --field-selector=status.phase=Running -o name | head -1)
  [[ -n $pg ]] || die "kagent's database pod not found"
  ids=$(kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -v ON_ERROR_STOP=1' <<'SQL'
select id from workbench.crew where slug in ('platform', 'e2e-test') and not archived order by slug;
SQL
)
  [[ $(wc -w <<<"$ids") == 2 ]] || die "expected the platform and e2e-test crews, found: $ids"
  for id in $ids; do spec+="${spec:+;}$id:workbench-api:workbench_show"; done
  say "Allowing workbench_show in the Platform and E2E Test crews"
  kubectl -n "$NAMESPACE" exec deploy/kagent-controller -- /app --add-crew-tools="$spec" 2>&1 | sed 's/^/  /'
  return "${PIPESTATUS[0]}"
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
  kubectl -n workbench-system exec -i deploy/model-gateway -c litellm -- \
    python3 - ${VERTEX_FAMILIES:-} < "$ROOT/deploy/model/vertex_models.py"
}

# phase_factory_status shows a factory run on one GitLab integration
# (INTEGRATION_ID, default: the first GitLab one with a default bot): the
# integration's switches, its latest work items with bot, status and error,
# their routing decisions and handoffs, recent audit events, and on GitLab
# (GITLAB_TOKEN, read-only) the project's newest issues, their notes and the
# open merge requests. Read-only.
phase_factory_status() {
  kubeconfig
  deploy_hold
  local pg id proj
  pg=$(kubectl -n "$NAMESPACE" get pod -l app.kubernetes.io/name=kagent,app.kubernetes.io/component=database --field-selector=status.phase=Running -o name | head -1)
  [[ -n $pg ]] || die "kagent's database pod not found"
  psqlq() { kubectl -n "$NAMESPACE" exec -i "$pg" -c postgresql -- sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -At -F " | " -v ON_ERROR_STOP=1 -v id="$1"' sh "$id"; }
  id=${INTEGRATION_ID:-$(id= psqlq <<'SQL'
select id from workbench.integration where kind = 'gitlab' and default_bot <> '' order by created_at limit 1;
SQL
)}
  [[ -n $id ]] || die "no GitLab integration with a default bot"
  say "Integration $id"
  psqlq <<'SQL' 2>&1 | sed 's/^/  /' || true
select name, target, status, 'default_bot=' || default_bot, 'handoff_comments=' || handoff_comments, 'labels=' || array_to_string(label_filter, ',')
  from workbench.integration where id = :'id';
SQL
  proj=$(psqlq <<'SQL'
select target from workbench.integration where id = :'id';
SQL
)
  say "Bot runs in the server's configuration"
  kubectl -n "$NAMESPACE" get configmap workbench-config -o json 2>/dev/null | python3 -c '
import json, sys
d = json.load(sys.stdin)["data"]
text = next((v for k, v in d.items() if k.endswith(".yaml") and "bots:" in v), "")
lines = text.splitlines()
i = next((n for n, l in enumerate(lines) if l.startswith("bots:")), None)
print("  " + (" ".join(l.strip() for l in lines[i:i + 4]) if i is not None else "no bots section: routed work will not start bots"))
' || true
  say "Latest work items (newest first)"
  psqlq <<'SQL' 2>&1 | sed 's/^/  /' || true
select to_char(received_at, 'MM-DD HH24:MI'), external_id, left(title, 50), status, 'bot=' || coalesce(nullif(bot, ''), '-'),
       'attempts=' || attempts, 'session=' || coalesce(nullif(session_id, ''), '-'), left(coalesce(last_error, ''), 160)
  from workbench.work_item where integration_id = :'id' order by received_at desc limit 8;
SQL
  say "Routing decisions for the newest 5 items"
  psqlq <<'SQL' 2>&1 | sed 's/^/  /' | cut -c1-400 || true
select left(row_to_json(d)::text, 380) from workbench.routing_decision d
 where d.work_item_id in (select id from workbench.work_item where integration_id = :'id' order by received_at desc limit 5)
 order by 1 desc limit 15;
SQL
  say "Audit events in the last 3 hours (work items, bots, handoffs)"
  psqlq <<'SQL' 2>&1 | sed 's/^/  /' | cut -c1-300 || true
select to_char(time, 'HH24:MI:SS'), type, surface, left(summary, 200) from workbench.audit_event
 where time > now() - interval '3 hours' and (type like 'work_item%' or type like 'bot%' or type like '%handoff%' or type like 'integration%')
 order by seq desc limit 25;
SQL
  say "Logs in the last 90 minutes for the newest 3 work items, and bot starts"
  local wids
  wids=$(psqlq <<'SQL' 2>/dev/null | paste -sd'|' || true
select id from workbench.work_item where integration_id = :'id' order by received_at desc limit 3;
SQL
)
  if [[ -n $wids ]]; then
    for d in kagent-controller workbench-ingest; do
      kubectl -n "$NAMESPACE" logs deploy/$d --all-containers --since=90m 2>/dev/null \
        | grep -E "$wids|bot run|start bot|StartBot|session start|dispatch" | cut -c1-400 | tail -25 | sed "s/^/  $d: /" || true
    done
  fi
  say "Crew namespaces: pods and recent warnings"
  for ns in $(kubectl get ns -o name | sed -n 's#^namespace/\(crew-.*\)#\1#p'); do
    kubectl -n "$ns" get pods --no-headers 2>/dev/null | sed "s/^/  $ns: /" | head -10 || true
    kubectl -n "$ns" get events --field-selector type=Warning --sort-by=.lastTimestamp 2>/dev/null | tail -5 | cut -c1-250 | sed "s/^/  $ns: /" || true
  done
  if [[ -n ${GITLAB_TOKEN:-} && -n $proj ]]; then
    [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::$GITLAB_TOKEN"
    say "GitLab $proj (read-only)"
    GITLAB_PROJECT=$proj python3 - <<'PY2' || echo "  (GitLab read failed)"
import json, os, urllib.parse, urllib.request
base = os.environ.get("GITLAB_BASE_URL", "https://gitlab.com").rstrip("/") + "/api/v4/projects/" + urllib.parse.quote(os.environ["GITLAB_PROJECT"], safe="")
def get(p):
    r = urllib.request.Request(base + p, headers={"PRIVATE-TOKEN": os.environ["GITLAB_TOKEN"]})
    with urllib.request.urlopen(r, timeout=30) as f:
        return json.load(f)
issues = get("/issues?order_by=created_at&sort=desc&per_page=3")
for i in issues:
    print("  issue #%s %s [%s] %s labels=%s" % (i["iid"], i["title"][:60], i["state"], i["created_at"][:16], ",".join(i.get("labels", []))))
    for n in get("/issues/%s/notes?sort=asc&per_page=20" % i["iid"]):
        if not n.get("system"):
            print("    note by %s %s: %s" % (n["author"]["username"], n["created_at"][11:16], " ".join(n["body"].split())[:200]))
for m in get("/merge_requests?state=opened&order_by=created_at&sort=desc&per_page=5"):
    print("  MR !%s %s draft=%s by %s %s source=%s pipeline=%s" % (m["iid"], m["title"][:60], m.get("draft"), m["author"]["username"],
          m["created_at"][:16], m["source_branch"], (m.get("head_pipeline") or {}).get("status", "-")))
    for n in get("/merge_requests/%s/notes?sort=asc&per_page=20" % m["iid"]):
        if not n.get("system"):
            print("    note by %s %s:" % (n["author"]["username"], n["created_at"][11:16]))
            for line in n["body"][:6000].splitlines():
                print("      " + line)
PY2
  fi
}

# phase_gitlab_test_issue files one small issue in the sample project
# (GITLAB_SAMPLE_NAME, default workbench-sample) to start a factory run.
# It acts as GITLAB_TOKEN's account. Skips if an open issue with the same
# title exists, so a re-run files nothing new.
phase_gitlab_test_issue() {
  [[ -n ${GITLAB_TOKEN:-} ]] || die "GITLAB_TOKEN is not set"
  [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::$GITLAB_TOKEN"
  say "Test issue in $GITLAB_GROUP/apps/${GITLAB_SAMPLE_NAME:-workbench-sample}"
  GITLAB_PROJECT="$GITLAB_GROUP/apps/${GITLAB_SAMPLE_NAME:-workbench-sample}" python3 - <<'PY2'
import json, os, urllib.parse, urllib.request
base = os.environ.get("GITLAB_BASE_URL", "https://gitlab.com").rstrip("/") + "/api/v4/projects/" + urllib.parse.quote(os.environ["GITLAB_PROJECT"], safe="")
def call(method, p, body=None):
    data = json.dumps(body).encode() if body is not None else None
    r = urllib.request.Request(base + p, data=data, method=method,
        headers={"PRIVATE-TOKEN": os.environ["GITLAB_TOKEN"], "Content-Type": "application/json"})
    with urllib.request.urlopen(r, timeout=30) as f:
        return json.load(f)
title = "Show how many books the club has read on the home page"
for i in call("GET", "/issues?state=opened&per_page=100&search=" + urllib.parse.quote(title)):
    if i["title"] == title:
        print("  already open: #%s %s" % (i["iid"], i["web_url"]))
        raise SystemExit(0)
body = """The home page lists the club's books but not how many the club has read so far.

Under the page heading, show "Books read: N", where N is the number of books in the club's list. With no books, show "Books read: 0".

Done when:
- the home page shows the count, including 0;
- a test covers both cases.

(Filed by Workbench's deploy pipeline for the live factory run, P1.14: Triage → Implementer → draft MR → checks → MR reviewer.)"""
i = call("POST", "/issues", {"title": title, "description": body, "labels": "feature"})
print("  filed #%s %s" % (i["iid"], i["web_url"]))
PY2
}

# phase_gitlab_mr_comment posts ONE test comment on workbench-sample's MR !1
# with GITLAB_TOKEN, to test that a review comment wakes the branch's bot
# (P1.28). It posts nothing if a note with the same text is already there,
# so a re-run never posts twice. The token is never printed.
phase_gitlab_mr_comment() {
  [[ -n ${GITLAB_TOKEN:-} ]] || die "GITLAB_TOKEN is not set"
  [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::$GITLAB_TOKEN"
  say "One test comment on $GITLAB_GROUP/apps/${GITLAB_SAMPLE_NAME:-workbench-sample}!1"
  GITLAB_PROJECT="$GITLAB_GROUP/apps/${GITLAB_SAMPLE_NAME:-workbench-sample}" python3 - <<'PYC'
import json, os, urllib.parse, urllib.request
base = os.environ.get("GITLAB_BASE_URL", "https://gitlab.com").rstrip("/") + "/api/v4"
proj = urllib.parse.quote(os.environ["GITLAB_PROJECT"], safe="")
hdr = {"PRIVATE-TOKEN": os.environ["GITLAB_TOKEN"], "Content-Type": "application/json"}
body = ("Please make the review's required fix: in `app/store.py`, `get_next_meeting` "
        "returns the oldest meeting. It should return the first meeting from now on: "
        "keep only meetings whose time is now or later, then take the earliest.")
def call(method, path, data=None):
    req = urllib.request.Request(base + path, method=method, headers=hdr,
                                 data=json.dumps(data).encode() if data is not None else None)
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.load(r)
notes = call("GET", f"/projects/{proj}/merge_requests/1/notes?per_page=100&sort=desc")
for n in notes:
    if n.get("body", "").strip() == body:
        print("  already posted: note %s by %s at %s; nothing posted" % (n["id"], n["author"]["username"], n["created_at"]))
        raise SystemExit(0)
n = call("POST", f"/projects/{proj}/merge_requests/1/notes", {"body": body})
print("  posted note %s by %s (bot: %s) at %s" % (n["id"], n["author"]["username"], n["author"].get("bot", "?"), n["created_at"]))
PYC
}

# phase_gitlab_ci_watcher_mrs lists (gitlab-ci-watcher-mr-list) or closes
# (gitlab-ci-watcher-mr-close) the draft merge requests !12 to !16 that the
# E2E crew's CI watcher opened in the loop set off by closing !2 to !11.
# Only an open draft MR with one of those numbers, authored by the token's
# account, from a bot/ci-watcher/ branch, is closed; never !1. Branches
# are kept.
phase_gitlab_ci_watcher_mrs() {
  [[ -n ${GITLAB_TOKEN:-} ]] || die "GITLAB_TOKEN is not set"
  [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::$GITLAB_TOKEN"
  say "CI watcher loop merge requests on $GITLAB_GROUP/apps/${GITLAB_SAMPLE_NAME:-workbench-sample} (${CLEANUP:-list})"
  CLEANUP=${CLEANUP:-list} IIDS=${LOOP_MR_IIDS:-12 13 14 15 16} GITLAB_PROJECT="$GITLAB_GROUP/apps/${GITLAB_SAMPLE_NAME:-workbench-sample}" python3 - <<'PYW'
import json, os, urllib.parse, urllib.request
base = os.environ.get("GITLAB_BASE_URL", "https://gitlab.com").rstrip("/") + "/api/v4"
proj = urllib.parse.quote(os.environ["GITLAB_PROJECT"], safe="")
hdr = {"PRIVATE-TOKEN": os.environ["GITLAB_TOKEN"], "Content-Type": "application/json"}
close = os.environ["CLEANUP"] == "close"
iids = {int(x) for x in os.environ["IIDS"].split()} - {1}
def call(method, path, data=None):
    req = urllib.request.Request(base + path, method=method, headers=hdr,
                                 data=json.dumps(data).encode() if data is not None else None)
    with urllib.request.urlopen(req, timeout=30) as r:
        b = r.read()
        return json.loads(b) if b else None
me = call("GET", "/user")["username"]
mrs = call("GET", f"/projects/{proj}/merge_requests?state=opened&per_page=100&order_by=created_at&sort=asc")
def ok(m):
    return (m["iid"] in iids and m["draft"] and m["author"]["username"] == me
            and m["source_branch"].startswith("bot/ci-watcher/"))
pick = [m for m in mrs if ok(m)]
print("  open MRs: %d; to close: %s" % (len(mrs), ", ".join("!%d" % m["iid"] for m in pick) or "none"))
for m in mrs:
    print("    %s !%d draft=%s %s | %s -> %s | by %s | %s" % ("CLOSE" if m in pick else "keep ", m["iid"], m["draft"], m["title"][:60],
          m["source_branch"], m["target_branch"], m["author"]["username"], m["created_at"][:16]))
missing = sorted(iids - {m["iid"] for m in pick})
if missing:
    print("  not closing (not open, or not a CI watcher draft by %s): %s" % (me, ", ".join("!%d" % i for i in missing)))
if close:
    for m in pick:
        call("PUT", f"/projects/{proj}/merge_requests/{m['iid']}", {"state_event": "close"})
        print("  closed !%d (branch %s kept)" % (m["iid"], m["source_branch"]))
PYW
}

# phase_gitlab_ci_fix_cleanup lists (CLEANUP=list, the default) or closes
# (gitlab-ci-fix-close) the draft merge requests the CI watcher loop opened
# on workbench-sample from bot/ci-fix/* branches, and deletes those
# branches. Only open MRs whose source branch starts bot/ci-fix/ and whose
# author is the token's own account are touched; MR !1 never is.
phase_gitlab_ci_fix_cleanup() {
  [[ -n ${GITLAB_TOKEN:-} ]] || die "GITLAB_TOKEN is not set"
  [[ -n ${GITHUB_ACTIONS:-} ]] && echo "::add-mask::$GITLAB_TOKEN"
  say "bot/ci-fix merge requests on $GITLAB_GROUP/apps/${GITLAB_SAMPLE_NAME:-workbench-sample} (${CLEANUP:-list})"
  CLEANUP=${CLEANUP:-list} GITLAB_PROJECT="$GITLAB_GROUP/apps/${GITLAB_SAMPLE_NAME:-workbench-sample}" python3 - <<'PYC'
import json, os, urllib.parse, urllib.request, urllib.error
base = os.environ.get("GITLAB_BASE_URL", "https://gitlab.com").rstrip("/") + "/api/v4"
proj = urllib.parse.quote(os.environ["GITLAB_PROJECT"], safe="")
hdr = {"PRIVATE-TOKEN": os.environ["GITLAB_TOKEN"], "Content-Type": "application/json"}
close = os.environ["CLEANUP"] == "close"
def call(method, path, data=None):
    req = urllib.request.Request(base + path, method=method, headers=hdr,
                                 data=json.dumps(data).encode() if data is not None else None)
    with urllib.request.urlopen(req, timeout=30) as r:
        b = r.read()
        return json.loads(b) if b else None
me = call("GET", "/user")["username"]
mrs = call("GET", f"/projects/{proj}/merge_requests?state=opened&per_page=100&order_by=created_at&sort=asc")
pick = [m for m in mrs if m["source_branch"].startswith("bot/ci-fix/") and m["author"]["username"] == me and m["iid"] != 1]
print("  open MRs: %d; to close (bot/ci-fix/*, by %s): %s" % (len(mrs), me, ", ".join("!%d" % m["iid"] for m in pick) or "none"))
for m in mrs:
    tag = "CLOSE" if m in pick else "keep "
    print("    %s !%d %s | %s -> %s | by %s | %s" % (tag, m["iid"], m["title"][:60], m["source_branch"], m["target_branch"], m["author"]["username"], m["created_at"][:16]))
brs = call("GET", f"/projects/{proj}/repository/branches?search=%5Ebot%2Fci-fix%2F&per_page=100")
names = sorted(b["name"] for b in brs if b["name"].startswith("bot/ci-fix/"))
mrb = {m["source_branch"] for m in pick}
print("  bot/ci-fix branches: %d (%d with an MR to close)" % (len(names), len(mrb & set(names))))
for n in names:
    print("    %s %s" % ("delete" if n in mrb else "no-mr ", n))
if not close:
    raise SystemExit(0)
for m in pick:
    call("PUT", f"/projects/{proj}/merge_requests/{m['iid']}", {"state_event": "close"})
    print("  closed !%d" % m["iid"])
for n in sorted(mrb):
    others = [m for m in mrs if m["source_branch"] == n and m not in pick]
    if others:
        print("  kept branch %s (another MR uses it)" % n); continue
    try:
        call("DELETE", f"/projects/{proj}/repository/branches/" + urllib.parse.quote(n, safe=""))
        print("  deleted branch %s" % n)
    except urllib.error.HTTPError as e:
        print("  could not delete %s: HTTP %s" % (n, e.code))
PYC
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
  say "Builder agent and its helpers (Gemini)"
  local a args=()
  for a in builder planner tester reviewer; do
    args+=(--from-file="$a.md=$ROOT/deploy/agents/$a-gemini.md")
  done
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
  load_exposure
  [[ -n $EXPOSED ]] && echo "The builder is the web app's default agent at https://$EXPOSE_HOST (after the next workbench or expose run)."
  # The crews' bots need the same model, harness and tool servers.
  apply_bot_pack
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
#   render PACK NS PRESENT OUT
#                       writes to OUT the pack re-targeted at NS, without the
#                       bots whose needs are not all in PRESENT ("kind name"
#                       lines), and prints which bots it left out and why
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
    skip = {b: sorted(needs[b] - have) for b in sorted(needs) if needs[b] - have}
    if len(skip) == len(needs):
        lacks = sorted(set().union(*needs.values()) - have)
        print("    skipped: the namespace lacks %s" % ", ".join("%s %s" % m for m in lacks))
    else:
        for b, missing in skip.items():
            print("    %s left out: needs %s" % (b, ", ".join("%s %s" % m for m in missing)))
    keep = []
    for d in docs:
        if bot(d) in skip:
            continue
        d.setdefault("metadata", {})["namespace"] = ns
        keep.append(d)
    ready = len(needs) - len(skip)
    with open(out, "w") as f:
        if ready:
            yaml.safe_dump_all(keep, f, sort_keys=False)
    print("READY %d" % ready)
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
  local pack needs crews present out report expected ns name kind item applied=0 skipped=0
  pack=$(mktemp); present=$(mktemp); out=$(mktemp)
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
    report=$(bot_pack_py render "$pack" "$ns" "$present" "$out")
    grep -v '^READY ' <<<"$report" || true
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
  rm -f "$pack" "$present" "$out"
  say "Bot pack summary"
  while IFS=$'\t' read -r ns name; do
    [[ -n $ns ]] || continue
    bot_crew_wanted "$ns" "$name" || continue
    echo "  $name ($ns)"
    bot_pack_status "$ns" "$expected"
  done <<<"$crews"
  echo "  applied in $applied crew(s), skipped $skipped"
  echo "  A bot appears in Workbench once its seed is imported into the crew (BotService.ImportBot with"
  echo "  agents/bots/seeds/<name>.bot.yaml; its crew-pilot/<name> agent lands in the crew's namespace)."
}

phase_bots() {
  kubeconfig
  deploy_hold
  apply_bot_pack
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
  integration-access) phase_check >/dev/null; phase_integration_access ;;
  vertex-models) phase_check >/dev/null; phase_vertex_models ;;
  factory-status) phase_check >/dev/null; phase_factory_status ;;
  gitlab-test-issue) phase_gitlab_test_issue ;;
  gitlab-mr-comment) phase_gitlab_mr_comment ;;
  gitlab-ci-fix-list) phase_gitlab_ci_fix_cleanup ;;
  gitlab-ci-fix-close) CLEANUP=close phase_gitlab_ci_fix_cleanup ;;
  gitlab-ci-watcher-mr-list) phase_gitlab_ci_watcher_mrs ;;
  gitlab-ci-watcher-mr-close) CLEANUP=close phase_gitlab_ci_watcher_mrs ;;
  e2e-bot-show) phase_e2e_bots_show ;;
  crew-bots) phase_crew_bots ;;
  approval-rows) phase_approval_rows ;;
  bots-show-grant-list) phase_bots_grant_show ;;
  bots-show-grant-apply) GRANT=apply phase_bots_grant_show ;;
  crews-allow-show) phase_crews_allow_show ;;
  e2e-bot-refresh) phase_e2e_bots_refresh ;;
  e2e-ci-watcher-pause) phase_e2e_ci_watcher_status paused "stop the CI fix loop from closed merge requests until closed and merged ones are ignored" ;;
  e2e-ci-watcher-resume) phase_e2e_ci_watcher_status active "turned back on after the loop fix" ;;
  tools) phase_check; phase_tools ;;
  platform) phase_check; phase_platform ;;
  gateway) phase_check; phase_gateway ;;
  gateway-check) phase_check >/dev/null; phase_gateway_check ;;
  gateway-denials) phase_check >/dev/null; phase_gateway_denials ;;
  db-check) phase_check >/dev/null; phase_db_check ;;
  controller-check) phase_check >/dev/null; phase_controller_check ;;
  features-check) phase_check >/dev/null; phase_features_check ;;
  db-rollback) phase_check; phase_db_rollback ;;
  builder) phase_check; phase_builder ;;
  bots) phase_check; phase_bots ;;
  web-check) phase_web_check ;;
  tools-check) phase_check >/dev/null; phase_tools_check ;;
  expose) phase_check; phase_expose ;;
  access) phase_check; phase_access ;;
  unexpose) phase_check; phase_unexpose ;;
  all) phase_check; phase_infra; phase_images; phase_kagent; phase_workbench; phase_smoke ;;
  resize) phase_check; phase_resize ;;
  pause) phase_pause ;;
  resume) phase_resume ;;
  status) phase_status ;;
  backup) phase_backup ;;
  down) phase_down ;;
  *) sed -n '2,72p' "$0"; exit 2 ;;
esac
