# Access and security

This is for the platform and security engineers who own Workbench in
production. It explains who can reach the system and how: the edge
(Cloud Armor and IAP), sign-in, roles, webhook and CLI access, how the
services authenticate to each other, where every secret lives and how to
rotate it, the tamper-evident audit trail, and the gaps we know about. The
Google Cloud resources named here are listed with their check commands in
[gcp-setup-map.md](gcp-setup-map.md). No secret values, email addresses or
address ranges appear in this document; look them up where it says they
live.

## Contents

- [Entry points at a glance](#entry-points-at-a-glance)
- [The edge: Cloud Armor](#the-edge-cloud-armor)
- [Sign-in](#sign-in)
- [Roles and who gets them](#roles-and-who-gets-them)
- [Changing who has access](#changing-who-has-access)
- [Test versions: Cloud Run behind IAP](#test-versions-cloud-run-behind-iap)
- [Webhooks into Workbench](#webhooks-into-workbench)
- [The `wb` command line](#the-wb-command-line)
- [Service-to-service authentication](#service-to-service-authentication)
- [GitHub deploy environment](#github-deploy-environment)
- [Secrets: where each one lives](#secrets-where-each-one-lives)
- [Rotating secrets](#rotating-secrets)
- [The audit trail and its export](#the-audit-trail-and-its-export)
- [Known security gaps](#known-security-gaps)

## Entry points at a glance

Everything public goes through one Google Cloud external Application Load
Balancer, built by GKE from the Ingress `kagent/workbench-web`
([`deploy/helm/workbench/templates/web.yaml`](../../deploy/helm/workbench/templates/web.yaml))
and only present after `up.sh expose` ([ADR 0005](../adr/0005-public-exposure.md)).
Before `expose`, Workbench is reached only with `kubectl port-forward`.

| Entry point | Who may reach it | What checks the caller |
| --- | --- | --- |
| `https://<host>/` (web app, `/api/` gRPC-Web, `/__/` sign-in handler) | Addresses in `WORKBENCH_ALLOWED_RANGES` (Cloud Armor `workbench-allowlist`) | A bearer ID token from a trusted issuer on every API call; then the person's role |
| `https://<host>/mcp` | Same allowlist | Same bearer token and role checks as the web app (ADR 0005 amendment) |
| `https://<host>/bot/teams/messages` (only with Teams on) | Any address, POST only (Cloud Armor rule 900) | The Bot Framework token on each activity ([`server/internal/messaging/teams/auth.go`](../../server/internal/messaging/teams/auth.go)), then the sender's identity link |
| `https://<host>/hooks/ingest/<source>` | Addresses in `WORKBENCH_INGEST_RANGES`, or everyone if it is unset (Cloud Armor `workbench-ingest`) | The source's own secret on each delivery ([webhooks](#webhooks-into-workbench)) |
| `https://preview.<host>/` (preview proxy for test versions, when on) | Same allowlist as the web app | The Workbench session, then per-app access (`server/internal/preview`) |
| Cloud Run `wb-preview-*` URLs (`*.run.app`) | Anyone on the internet can reach the URL (`INGRESS_TRAFFIC_ALL`) | IAP: a Google sign-in holding `roles/iap.httpsResourceAccessor` on that service or the project |
| GKE control plane | Public endpoint (no private cluster or authorized networks set by `infra`) | Google IAM (`container.*` permissions) |
| Internal listeners (hooks `:8090` for kagent pushes and gateway usage, tool servers, model gateway `:4000`) | Pods in the cluster; not on the Ingress | See [service-to-service](#service-to-service-authentication). NetworkPolicy limits pod-to-pod traffic only once Calico is on |

## The edge: Cloud Armor

Both policies are written by `expose` (`phase_expose` in
[`deploy/gcp/up.sh`](../../deploy/gcp/up.sh)) and attached through the
chart's BackendConfigs.

| Policy | Rules | Source of the ranges |
| --- | --- | --- |
| `workbench-allowlist` (BackendConfig `workbench-web`) | Default rule: deny with 403. Rule 1000: allow the listed ranges. Rule 900, only when Teams is on: allow POST to `/bot/teams/messages` from anywhere (the Bot Framework's addresses are not a published, stable list) | `WORKBENCH_ALLOWED_RANGES`, a GitHub secret (comma-separated CIDRs) |
| `workbench-ingest` (BackendConfig `workbench-ingest`) | With ranges: default deny 403, rule 1000 allows them. Without ranges: default rule allow | `WORKBENCH_INGEST_RANGES`, a GitHub secret. Build it from each source's published ranges (GitLab.com webhooks, Atlassian, Google Cloud Monitoring, your Grafana) ([`docs/setup-checklist.md`](../setup-checklist.md) section 6) |

What to know:

- Ranges are read only when `expose` runs. Changing the secret alone
  changes nothing.
- `expose` refuses to run without `WORKBENCH_ALLOWED_RANGES`, but accepts
  any value, including one that allows every address.
  [`docs/setup-checklist.md`](../setup-checklist.md) section 1 says the live
  value still allows everyone and needs narrowing (set by hand; check live).
- The allowlist is a coarse first gate. Sign-in and roles are what decide
  access; Cloud Armor only cuts the internet down to your networks.
- Test versions on Cloud Run do not pass through the load balancer, so Cloud
  Armor does not cover them. IAP does.

Check (keep the output private, it prints the ranges):
`gcloud compute security-policies describe workbench-allowlist --project gen-lang-client-0163423705`.

## Sign-in

Workbench's server authenticates every request itself from a bearer ID
token ([ADR 0004](../adr/0004-identity.md), [`server/internal/identity`](../../server/internal/identity/identity.go)).
The issuers it trusts are written into the chart values by `identity_values`
in [`up.sh`](../../deploy/gcp/up.sh).

### When exposed (the live setup)

| Issuer | Audience | Used by | Roles from |
| --- | --- | --- | --- |
| `https://accounts.google.com` | The web OAuth client ID (`WORKBENCH_GOOGLE_CLIENT_ID`) and the CLI client ID (`WORKBENCH_CLI_CLIENT_ID`) | "Sign in with Google" in the web app (Google Identity Services, the default `authProvider: google`), and `wb login` | `emailGroups` built from the access lists |
| `https://securetoken.google.com/PROJECT_ID` (Identity Platform), keys from Google's `securetoken@system` JWKS | `PROJECT_ID` | The Identity Platform path (`authProvider: identity-platform`), kept as an alternative | `emailGroups`, the same lists |

Rules the server applies:

- **Groups by email only when the email is verified.** `emailGroups` grants
  groups to an address, or to every address at a domain when the key is
  `@domain`, and only when the token's `email_verified` claim is true
  (`groupsFor` in [`identity.go`](../../server/internal/identity/identity.go)).
  Google and Identity Platform tokens carry no directory groups, which is
  why the lists exist.
- **No test issuers in public.** With `publicExposure: true`, the server
  refuses to start if any issuer reads its keys from a file (the smoke-test
  issuer does) ([`server/internal/config/config.go`](../../server/internal/config/config.go)),
  and `smoke` refuses to run on an exposed cluster (`phase_smoke`).
- **Signed in is not allowed in.** A person who signs in but holds no role
  can reach only a few methods and otherwise sees "your account has no
  Workbench role yet" ([`server/internal/api/guard.go`](../../server/internal/api/guard.go)).
- **The OAuth consent screen** gates sign-in too: while it is in Testing,
  only its listed test users can sign in (set by hand; [`docs/access.md`](../access.md)).

### When not exposed (port-forward)

The server trusts the smoke-test issuer `https://smoke.workbench.test`
(keys in the generated `smoke/jwks.json`, test users only) and, if
`OIDC_CLIENT_ID` is set for that run, a company issuer at `OIDC_ISSUER`
(default `https://accounts.google.com`). `OIDC_CLIENT_ID` is not passed by
the deploy workflow.

### A company directory (production target)

ADR 0004 designs for a company OIDC issuer (Entra ID or Google Workspace,
still an open question in the ADR) whose tokens carry a groups claim.
Each issuer may name its claim (`groupsClaim`, default `groups`), so roles
can come from directory groups instead of `emailGroups`. To switch: add the
company issuer to `identity.issuers` with its audience and `groupsClaim`,
map your directory's groups in `authorization` (below), and drop the email
lists. up.sh does not template this today; it is a values change (not
confirmed live).

### Teams

Teams messages come from the Microsoft issuer of kind `linked`. A linked
issuer never signs anyone in by itself: its token resolves to a Workbench
person only through an identity link that the person made once from a
company sign-in (`IdentityService.LinkIdentity`), and their groups are the
ones from their last company sign-in (ADR 0004).

## Roles and who gets them

Roles come from directory groups through the `authorization` block
([`server/internal/authz/authz.go`](../../server/internal/authz/authz.go)),
written by `phase_workbench` in [`up.sh`](../../deploy/gcp/up.sh).

| Role | Granted by group (as deployed) | What it allows |
| --- | --- | --- |
| requester | `requesterGroups: [workbench-requesters]`; platform engineers too. An empty list would mean every signed-in person | Use agents in `agentNamespaces` (`kagent`, `workbench-builders`): read agents, model configs and memory; create and manage their own sessions, shares, checkpoints and scheduled runs |
| approver | The approval policy's groups (`defaultApproverGroup: workbench-approvers`), read from the policy so the two cannot drift | Decide approvals ([ADR 0002](../adr/0002-approvals.md)) |
| platform | `platformGroups: [workbench-platform]` (at least one is required) | Everything, including agents, models, tools, routing and Library review (`library.reviewerGroups: [workbench-platform]`) |
| auditor | `auditorGroups: [workbench-audit]`; platform engineers too | Read every conversation across creators and the whole audit trail, run `AuditService.VerifyChain` |

How the access lists map to groups (`access_email_groups`):

| List (GitHub secret) | Groups given | Effect |
| --- | --- | --- |
| `WORKBENCH_ADMINS` (required by `expose` and `access`) | `workbench-requesters`, `workbench-approvers`, `workbench-platform`, `workbench-audit` | Every role |
| `WORKBENCH_USERS` (optional) | `workbench-requesters` | Requester only. An address in both lists is treated as an admin |

Entries are comma-separated emails or `@domain`. The value `none` clears a
list. When run in Actions, up.sh masks each entry in the log
(`load_exposure`). Crew-level roles
(maintainers, members) are set inside Workbench on each crew and are not
part of this deployment config ([ADR 0007](../adr/0007-crews.md)).

Being on either list also gives the account `roles/iap.httpsResourceAccessor`
on the whole project, so they can open every test version (`app_access`;
see [test versions](#test-versions-cloud-run-behind-iap)).

## Changing who has access

1. Edit `WORKBENCH_ADMINS` or `WORKBENCH_USERS` in the GitHub `deploy`
   environment.
2. Run the workflow with phase `access` (`phase_access`). It needs `expose`
   to have run. It saves the lists to the state file `expose.env`, rewrites
   the identity config (`phase_workbench`) and updates the project IAP
   binding (`app_access`), removing only members an earlier run added
   (tracked in state file `app-access.members`).
3. If the OAuth consent screen is in Testing, add the new people as test
   users, or publish the app (set by hand; [`docs/access.md`](../access.md)).
   Google refuses consumer domains such as `@gmail.com` as IAP `domain:`
   members, so list consumer accounts one by one.

To remove someone fast: take them off the lists and run `access`. Their
existing ID token stays valid until it expires (about an hour for Google ID
tokens), and the CLI's refresh token keeps working until Google revokes it,
but the server re-reads roles from config, so with no group they get no
role. Revoke their Google session too if it matters.

## Test versions: Cloud Run behind IAP

Apps the builder deploys run on Cloud Run as `wb-preview-<app>` services,
created by cloudrun-mcp ([`tools/internal/cloudrun/tools.go`](../../tools/internal/cloudrun/tools.go)).

- **IAP is on for every service** (`iapEnabled: true`), and no public
  invoker is set. IAP calls the service as its service agent, which holds
  `roles/run.invoker` (`phase_tools`).
- **Who may open one:** the requester (passed as a viewer at deploy time),
  anyone added through `cloudrun_share_preview` (an approval-gated tool),
  everyone on the access lists (project-level binding by `app_access`), the
  Verifier's `wb-verifier` account and the server's `workbench-server`
  account (both per service).
- **Personal Google accounts** can sign in to IAP because `phase_tools`
  sets IAP's OAuth client to the web client (`gc iap settings set`, when
  `IAP_OAUTH_CLIENT_SECRET` and `WORKBENCH_GOOGLE_CLIENT_ID` are set).
- **The preview proxy** (`preview.<host>`, when on) lets the web app show a
  test version without a second sign-in: the server signs a JWT as
  `workbench-server` with IAM `signJwt` (it holds Token Creator on itself)
  and sends it to IAP (`server/internal/preview`, `phase_workbench`).
- **The Verifier** (browser-mcp) gets a Google ID token for `wb-verifier`
  from the metadata server and sends it to IAP (`BROWSER_IAP_ID_TOKEN`).
  Services deployed before cloudrun-mcp granted it need a grant by hand
  ([`deploy/gcp/README.md`](../../deploy/gcp/README.md), "Letting the
  Verifier through IAP").
- **What a test version can touch:** it runs as `workbench-preview`, which
  holds only `roles/datastore.user` on the project's one Firestore
  database. All test versions share that identity and that database (each
  app prefixes its collections).

## Webhooks into Workbench

Deliveries go to the `workbench-ingest` receivers through the
`/hooks/ingest/` route and the `workbench-ingest` Cloud Armor policy. Each
receiver authenticates every delivery itself; a source with no secret
configured is not mounted ([`server/internal/ingest/receivers.go`](../../server/internal/ingest/receivers.go)).
Authentic deliveries become work items on Pub/Sub ([ADR 0009](../adr/0009-work-ingestion.md)).

| Path | How the sender proves itself | Secret (state file under `.state/secrets/ingest/`) |
| --- | --- | --- |
| `/hooks/ingest/gitlab` | `X-Gitlab-Token` header equals the secret | `gitlab-token` |
| `/hooks/ingest/jira` | `X-Hub-Signature: sha256=<HMAC-SHA256 of the body>` | `jira-secret` |
| `/hooks/ingest/cloudmonitoring` | Basic auth password, or `auth_token` query parameter, equals the secret | `cloudmonitoring-token` |
| `/hooks/ingest/grafana` | `X-Grafana-Alerting-Signature` HMAC with a timestamp header | `grafana-secret` |
| `/hooks/ingest/<source>/<integration>.<generation>` | The same scheme as the source, with a per-integration secret `HMAC-SHA256(integration-key, "<source>/<id>.<generation>")`; the server checks the integration when it takes the item off the queue ([ADR 0017](../adr/0017-integrations.md)) | derived from `integration-key` |

The deployment-wide secrets are generated by `phase_workbench` (array
`INGEST_SECRETS` in [`up.sh`](../../deploy/gcp/up.sh)) and stored in the
Kubernetes Secret `kagent/workbench-ingest`. The sources themselves are set
up by hand at GitLab, Jira, Cloud Monitoring and Grafana
([`docs/setup-checklist.md`](../setup-checklist.md) sections 2 to 5), or
from the app's Integrations page.

The Jira poll (the backstop for missed webhooks) and `jira-mcp` call out to
Jira with the deployment's Jira account and token (`JIRA_USER`,
`JIRA_TOKEN`).

## The `wb` command line

`wb login` uses the OAuth 2.0 device authorization grant (RFC 8628) against
the same Google issuer the web app trusts ([ADR 0014](../adr/0014-cli.md)).

- The client is a Google OAuth client of type "TVs and Limited Input
  devices", created by hand. Its ID (`WORKBENCH_CLI_CLIENT_ID`, a GitHub
  variable) is added to the Google issuer's audiences, and its ID and secret
  (`WORKBENCH_CLI_CLIENT_SECRET`) are published to every browser in the web
  app's `/config.json` (`runtimeConfig.cli`). Google documents this kind of
  client secret as not confidential; treat it as public.
- `wb` discovers the issuer and client from `https://<host>/config.json`, so
  engineers configure nothing but the host.
- Tokens and settings are stored in `$WB_CONFIG_DIR` or the user's config
  directory under `workbench` (for example `~/.config/workbench` on Linux),
  written with mode 0600 ([`server/cmd/wb/settings.go`](../../server/cmd/wb/settings.go)).
- Calls carry `X-Workbench-Surface: cli` so the audit trail and usage show
  the surface. Roles are the same as on the web.

## Service-to-service authentication

| From → to | Mechanism | Secret or identity |
| --- | --- | --- |
| Server's own loopback calls (acting as a person) | HMAC-signed tokens naming principal and actor, two-minute lifetime, never leave the process (ADR 0004) | `internal-key` |
| Server → kagent and upstreams | The caller's token is never forwarded; only `X-User-Id` is sent (ADR 0004, `UpstreamAuth`) | - |
| kagent → server hooks (`/hooks/a2a` push notifications) | A JWT in `Authorization: Bearer`, signed by kagent with the push signing key, checked for issuer `https://workbench-dev.PROJECT_ID.invalid`, audience = the exact callback URL, 30 s skew ([`server/internal/hooks/hooks.go`](../../server/internal/hooks/hooks.go) `verifyPush`) | `push-private-key.pem`, in Secret `kagent/workbench-push-signing` |
| Model gateway → server hooks (`/hooks/usage`) | `X-Workbench-Signature` HMAC of the body (`usage`) | `usage-secret` (Secrets `kagent/workbench-secrets` and `workbench-system/model-gateway`) |
| Agents, bots, lessons, image calls → model gateway | LiteLLM virtual keys, one per alias, each with its own monthly budget (ADR 0019 phase 0) | `workbench-gateway-key` (agents), `gateway-key` (lessons), `image-key` (Designer images), one key per crew minted by the server |
| Server → model gateway admin API | The LiteLLM master key, to mint and budget crew keys (`crews.liteLLM.masterKeyFile`) | `litellm-master-key` |
| Model gateway → Vertex AI | Workload Identity, KSA principal with `roles/aiplatform.user`; no key | - |
| Agents → tool servers (`workbench-tools`) | **None.** Tool servers accept any caller that can reach them; identity headers are informational and "never for authorization" ([`tools/internal/mcpx`](../../tools/internal/mcpx)). The approval gate lives in Workbench, in front of the agent's tool call | NetworkPolicy, once enforced |
| Agents → connector MCP servers | A bearer caller token, required by the connector (`CONNECTOR_CALLER_TOKEN_FILE`, Secrets `<name>-caller`) ([`server/internal/connector/render.go`](../../server/internal/connector/render.go), [`scaffolds/python-mcp-server/IAM.md`](../../scaffolds/python-mcp-server/IAM.md)) | Per connector |
| Pods → Google APIs | Workload Identity (see [gcp-setup-map.md](gcp-setup-map.md#4-service-accounts-roles-and-workload-identity)) | - |
| Crew bots → their crew's credentials | Substrate's credential provider, limited per namespace by the ConfigMap `ate-system/k8s-credential-provider-namespace-policy` (`crew_credential_policy`) | - |
| Stored integration credentials | AES-256-GCM, decrypted only by the server (ADR 0017) | `integration-credential-key` |

## GitHub deploy environment

The deploy workflow ([`.github/workflows/deploy.yaml`](../../.github/workflows/deploy.yaml))
reads these from the `deploy` environment (or the repository). All are set
by hand in GitHub.

| Name | Kind | What it is |
| --- | --- | --- |
| `GCP_SA_KEY_B64` (or the name given as `secret_name`; fallback `GCP_SA_KEY_JSON`) | secret | The deploy service account's JSON key |
| `WORKBENCH_ADMINS`, `WORKBENCH_USERS` | secret | The access lists |
| `WORKBENCH_ALLOWED_RANGES`, `WORKBENCH_INGEST_RANGES` | secret | Cloud Armor ranges |
| `WORKBENCH_GOOGLE_CLIENT_ID` | variable or secret | Web OAuth client ID |
| `IAP_OAUTH_CLIENT_SECRET` | secret | Web OAuth client secret, for IAP |
| `WORKBENCH_CLI_CLIENT_ID` / `WORKBENCH_CLI_CLIENT_SECRET` | variable / secret | CLI OAuth client |
| `GITLAB_TOKEN` | secret | GitLab token for setup, gitlab-mcp, GitOps pushes and connector CI setup |
| `TEAMS_APP_PASSWORD` | secret | Azure Bot client secret |
| `JIRA_TOKEN` | secret | Jira API token |
| `GITLAB_BASE_URL`, `TEAMS_BOT_APP_ID`, `TEAMS_TENANT_ID`, `JIRA_BASE_URL`, `JIRA_USER`, `JIRA_ALLOWED_PROJECTS`, `JIRA_POLL_JQL`, `CREW_PROJECT`, `GITLAB_GITOPS_PROJECT`, `LITELLM_IMAGE`, `CONNECTOR_REPOSITORY`, `CONNECTOR_MR_REPOSITORY`, `NETWORK_POLICY_TIGHT_OK`, `SETUP_BROWSER`, `SETUP_BROWSER_SIGN_IN_HOSTS`, `SETUP_BROWSER_HEADLESS` | variables | Settings, not secrets |

Not passed by the workflow, so they work only on a local run of `up.sh`:
`WORKBENCH_NEW_SECRETS`, `ROTATE_GATEWAY_KEYS`, `REVOKE_DIRECT_KEYS`,
`ANALYST_DATASETS`, `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `IDLE_PAUSE`,
`WORKLOAD_NODES`.

## Secrets: where each one lives

Generated secrets are written by up.sh to `deploy/gcp/.state/secrets/`
(files created with `umask 077`), copied into Kubernetes Secrets, and saved
by the workflow to the state bucket `gs://PROJECT_ID-workbench-state/secrets/`
after each run that restored cleanly. The bucket has versioning on, uniform
access and public access prevention; it has no lifecycle rule and no IAM of
its own, so anyone with project-level storage read can read every secret.

| Secret | What it protects | Made by | State file | In the cluster | Also in |
| --- | --- | --- | --- | --- | --- |
| `internal-key` | Server loopback tokens | `workbench` | `internal-key` | `kagent/workbench-secrets` | state bucket |
| `usage-secret` | Gateway usage reports | `workbench` | `usage-secret` | `kagent/workbench-secrets`, `workbench-system/model-gateway` | state bucket |
| `integration-credential-key` | Encrypts stored integration credentials | `workbench` | `integration-credential-key` | `kagent/workbench-secrets` | state bucket |
| `push-private-key.pem` | kagent push JWTs | `workbench` | `push-private-key.pem` | `kagent/workbench-push-signing` | state bucket |
| Smoke-test JWKS and signing key | Test users only, never trusted when exposed | `workbench` | `smoke/` | `kagent/workbench-secrets` (`smoke-jwks.json`) | state bucket |
| Ingest secrets `gitlab-token`, `jira-secret`, `cloudmonitoring-token`, `grafana-secret`, `integration-key` | Webhook deliveries; per-integration secrets | `workbench` | `ingest/` | `kagent/workbench-ingest` | state bucket; at each source |
| `litellm-master-key` | The gateway's admin key | `gateway` | `litellm-master-key` | `workbench-system/model-gateway`, `kagent/workbench-secrets` | state bucket |
| `gateway-db-password` | The gateway's PostgreSQL | `gateway` | `gateway-db-password` | `workbench-system/model-gateway-db`, inside `model-gateway` `database-url` | state bucket |
| Agents' gateway key | Platform agents' model calls | `model` | (in the cluster) | `kagent/workbench-gateway-key` (`api-key`) | gateway database |
| `gateway-key` (lessons), `image-key` (Designer images) | Lessons and image calls | `gateway`, `image-spend` | `gateway-key`, `image-key` | `kagent/workbench-secrets` | state bucket; gateway database |
| Crew gateway keys, connector caller tokens | Per crew, per connector | The server at run time | - | Secrets in the crew or connector namespaces | gateway database |
| `browser-api-key` | Identity Platform from the browser; public by design, restricted by API and referrer | `expose` | `browser-api-key` | web app config | state bucket |
| `expose.env` | Host and the access lists (emails) | `expose`, `access` | `expose.env` | - | state bucket |
| `GITLAB_TOKEN` | GitLab | By hand | copied as `gitops-token` | `kagent/workbench-secrets` (`gitops-token`), `workbench-tools/gitlab-mcp-token` | GitHub |
| `TEAMS_APP_PASSWORD`, `JIRA_TOKEN` | Teams bot, Jira | By hand | - | `kagent/workbench-secrets` (`teams-app-password`, `ingest-jira-token`), `workbench-tools/jira-mcp-token` | GitHub |
| `IAP_OAUTH_CLIENT_SECRET`, `WORKBENCH_CLI_CLIENT_SECRET` | OAuth clients | By hand | CLI secret in `expose.env` | IAP settings; web app config (CLI, public) | GitHub |
| Legacy direct model keys (`workbench-gemini`, `workbench-vertex` Secrets; API keys `workbench-gemini`, `workbench-vertex-key`) | Unused since the gateway | An earlier up.sh | - | may still exist in `kagent` | API keys in the project |
| kagent's bundled PostgreSQL credentials | kagent and Workbench data | kagent's install (not in up.sh) | - | kagent's chart Secrets | - |

`secret_missing` in [`up.sh`](../../deploy/gcp/up.sh) refuses to make a new
secret when its file is missing from the state but the live Kubernetes
Secret already holds it, unless `WORKBENCH_NEW_SECRETS=1`. The workflow
also stops if it cannot read the state bucket. Both exist so a run can never
silently replace a live secret.

## Rotating secrets

There is no automatic rotation. Each secret is rotated by hand.

**A generated secret** (`internal-key`, `usage-secret`, `push-private-key.pem`,
the ingest secrets, `litellm-master-key`, `gateway-db-password`):

1. Take a backup (`up.sh backup`).
2. Restore the state locally: `gcloud storage rsync -r gs://PROJECT_ID-workbench-state/secrets deploy/gcp/.state/secrets`.
3. Delete the one file, then run the phase that makes it with
   `WORKBENCH_NEW_SECRETS=1` (locally: the workflow does not pass that
   variable). For example `WORKBENCH_NEW_SECRETS=1 PROJECT_ID=... deploy/gcp/up.sh workbench`.
4. Save the state back: `gcloud storage rsync -r deploy/gcp/.state/secrets gs://PROJECT_ID-workbench-state/secrets`.
   The old version stays in the bucket's history; delete that noncurrent
   version if the old value must be gone.
5. For an ingest secret, update the source (GitLab, Jira, Cloud Monitoring,
   Grafana) with the new value at once; deliveries fail until you do.

Effects to plan for:

- A new `integration-credential-key` makes every stored integration
  credential unreadable; people must reconnect their integrations.
- A new `integration-key` changes every per-integration webhook secret
  (ADR 0017); every integration's source must be updated.
- A new `litellm-master-key` or `gateway-db-password` needs the gateway
  restarted with both sides updated; `gateway` does this (not tested in the
  repo; check live).

**Gateway keys** for the platform (agents, builder, lessons): run `model`
and `builder` locally with `ROTATE_GATEWAY_KEYS=1`. Crew keys are minted by
the server.

**The browser API key:** delete the state file `browser-api-key` (local and
bucket) and run `expose`; it revokes the key of that name and makes a new
one. It is public, so rotate it when its restrictions are in doubt rather
than on a schedule.

**Secrets from GitHub** (`GITLAB_TOKEN`, `TEAMS_APP_PASSWORD`, `JIRA_TOKEN`,
the OAuth client secrets): rotate at the source, update the GitHub secret,
then rerun the phase that reads it: `workbench` (Teams, Jira poll, GitOps
token), `tools` (gitlab-mcp, jira-mcp, IAP OAuth settings), `expose` (CLI
client).

**The deploy key** (`GCP_SA_KEY_B64`): make a new key on the deploy
service account, update the secret, run `check`, then delete the old key.
Better, replace it with Workload Identity Federation
([gcp-setup-map.md](gcp-setup-map.md#recommendation-workload-identity-federation-instead-of-a-key)).

**Legacy direct model keys:** `REVOKE_DIRECT_KEYS=1 deploy/gcp/up.sh model`
(locally) revokes the `workbench-gemini` and `workbench-vertex-key` API keys
and deletes their Secrets. Then delete the `workbench-vertex` service
account by hand.

## The audit trail and its export

Design: [ADR 0013](../adr/0013-audit-hash-chain.md).

- **Append-only in the database.** `audit_event` refuses UPDATE, DELETE and
  TRUNCATE by trigger, and `phase_workbench` also revokes those privileges
  from the application role (`REVOKE UPDATE, DELETE, TRUNCATE ON
  workbench.audit_event FROM kagent_readwrite`).
- **Hash chain.** Each row carries `prev_hash` and
  `hash = SHA-256("workbench.audit.v1" || prev_hash || fields)`, computed by
  a BEFORE INSERT trigger under a lock on `audit_chain_head`, so every writer
  is chained and inserts cannot fork the chain.
- **Verification.** `AuditService.VerifyChain` (auditors and platform
  engineers) recomputes every hash in Go, reports the first changed,
  deleted, inserted or reordered event and a removed tail, and records a
  break as `audit.chain_broken`. It accepts anchors (seq and hash) to check
  against.
- **Export as anchors.** The server streams every event to BigQuery
  `PROJECT_ID:workbench_audit.events` every 30 seconds with
  `tabledata.insertAll`, including `prev_hash` and `hash`, and logs each head
  it ships. Those copies are what catch a full rewrite of the database.
- **Not covered** (ADR 0013): an attacker who controls the database and
  every anchor. Signing heads with a Cloud KMS key held outside the database
  is the named next step; it is not built.

To check the chain against BigQuery, read the latest rows' `seq` and `hash`
from the table and pass them as anchors to `VerifyChain`:

```sh
bq query --use_legacy_sql=false --project_id gen-lang-client-0163423705 \
  'SELECT seq, hash FROM `gen-lang-client-0163423705.workbench_audit.events` ORDER BY seq DESC LIMIT 5'
```

## Known security gaps

This repository is public, so the list of known security gaps and their fixes
is kept outside it. Ask the project owner for the current list before you
change access, networking or secrets.
