# Tool servers, integrations and connectors

This doc is for engineers who change or debug what Workbench's agents can reach outside the model. It covers:

- the MCP tool servers under [`tools/`](../../tools/): what each exposes, how it is built and deployed, its identity and credentials, and the limits it enforces on itself;
- integrations (ADR 0017), the sources that send work into Workbench;
- connectors: MCP servers that people build in the app, tested in a drafts namespace and deployed to crews;
- crew secrets;
- the integration setup agent (ADR 0022): the Connect button and the guided setup browser, with its known failure modes.

Agents, bots, skills and models are covered in [agents-and-bots.md](agents-and-bots.md). The per-tool reference (every flag and argument) stays in [`tools/README.md`](../../tools/README.md). Parts of that file are out of date; see [What tools/README.md gets wrong](#what-toolsreadmemd-gets-wrong).

## Contents

- [The tool servers at a glance](#the-tool-servers-at-a-glance)
- [Building and deploying the tool servers](#building-and-deploying-the-tool-servers)
- [Identity and credentials](#identity-and-credentials)
- [What each server refuses to do](#what-each-server-refuses-to-do)
- [Approval classes](#approval-classes)
- [Workbench's own MCP endpoint](#workbenchs-own-mcp-endpoint)
- [Integrations](#integrations)
- [Connectors](#connectors)
- [Crew secrets](#crew-secrets)
- [The integration setup agent](#the-integration-setup-agent)
- [The guided setup browser](#the-guided-setup-browser)
- [Setup browser failure modes](#setup-browser-failure-modes)
- [What tools/README.md gets wrong](#what-toolsreadmemd-gets-wrong)

## The tool servers at a glance

All servers are Go programs under [`tools/cmd/`](../../tools/cmd/), sharing code in [`tools/internal/`](../../tools/internal/). They speak MCP over streamable HTTP on `:8080` at `/mcp`. Tool counts below come from [`tools/policy/table.json`](../../tools/policy/table.json).

| Server | What it exposes | Tools | Deployed by | RemoteMCPServer timeout |
| --- | --- | --- | --- | --- |
| `gitlab-mcp` | GitLab projects in one allowed group: make from a template, read files, commit, branches, merge requests, pipeline status | 16 | `up.sh tools` ([`deploy/tools/tools.yaml.tmpl`](../../deploy/tools/tools.yaml.tmpl)) | 60s |
| `build-mcp` | Cloud Build: an app's image (`build_start_image`), its CI checks (`build_run_checks`), status and log tail (`build_get_status`) | 3 | `up.sh tools` | 60s |
| `cloudrun-mcp` | Preview services on Cloud Run: deploy, delete, get, revisions, logs, invoker IAM, share | 7 | `up.sh tools` | 300s |
| `artifactregistry-mcp` | Read the builds repository: images, tags, digests | 3 | `up.sh tools` | 30s |
| `browser-mcp` | A headless Chromium for the Verifier and Designer: open, read, click, fill, wait, screenshot, screen size, accessibility check (axe-core, #256) | 9 | `up.sh tools` | 90s |
| `bigquery-mcp` | BigQuery for the Analyst: list, schema, dry run, run a read-only query; create a dataset and delete a table (not bound by any agent) | 7 | `up.sh builder` (`apply_analyst`, [`deploy/tools/bigquery.yaml.tmpl`](../../deploy/tools/bigquery.yaml.tmpl)) | 90s |
| `jira-mcp` | Jira write-back: get, search (`jira_search_issues`), comment, link, transition, update fields. Never deletes | 6 | `up.sh tools`, only when `JIRA_BASE_URL`, `JIRA_USER`, `JIRA_TOKEN` and `JIRA_ALLOWED_PROJECTS` are set ([`deploy/tools/jira.yaml.tmpl`](../../deploy/tools/jira.yaml.tmpl)) | 30s |
| `setup-browser` | Not an MCP server. One pod per guided setup run: full Chrome under Xvfb, with an HTTP API the Workbench server drives | n/a | The Workbench server, per run ([`server/internal/integration/browserkube.go`](../../server/internal/integration/browserkube.go)) | n/a |
| `setup-egress` | Not an MCP server. The setup browsers' only way out: a CONNECT proxy | n/a | The Helm chart ([`deploy/helm/workbench/templates/setup-browser.yaml`](../../deploy/helm/workbench/templates/setup-browser.yaml)) | n/a |
| `waker` | Not an MCP server. Pauses the workload node pool after an idle hour and starts it on the next request. Runs beside nginx in the web pod | n/a | The Helm chart | n/a |

The MCP servers' Deployments and Services are in namespace `workbench-tools`, with 1 replica each. Their RemoteMCPServer objects are in kagent's namespace (`${NAMESPACE}`, default `kagent`) and point at `http://<server>.workbench-tools.svc.cluster.local:8080/mcp`. Crews get copies of the RemoteMCPServers (see [agents-and-bots.md](agents-and-bots.md#the-prerequisites-the-server-copies-into-each-crew)).

## Building and deploying the tool servers

### Images

One Dockerfile builds every server: [`tools/Dockerfile`](../../tools/Dockerfile), with build arg `SERVER=<name>`.

| Target | Base | Used by |
| --- | --- | --- |
| default (final stage) | distroless static, nonroot | every server except the two below |
| `browser` | `chromedp/headless-shell` 160.0.8195.19, pinned by digest | `browser-mcp` |
| `setup-browser` | Debian bookworm-slim (by digest), plus Chrome for Testing 160.0.8195.19 (zip checked by SHA-256) and Xvfb. Sets `BROWSER_CHROME_PATH=/opt/chrome/chrome` and `SETUP_BROWSER_XVFB=/usr/bin/Xvfb` | `setup-browser` |

`up.sh images` runs [`deploy/gcp/cloudbuild.yaml`](../../deploy/gcp/cloudbuild.yaml), which builds them all into `${_REGISTRY}/<server>:${_TAG}`. The tag is the commit's short SHA unless the workflow's `tag` input reuses an earlier build.

To build one image locally:

```sh
docker build --build-arg SERVER=gitlab-mcp -t gitlab-mcp:dev tools
docker build --build-arg SERVER=setup-browser --target setup-browser -t setup-browser:dev tools
```

### Deploying

`up.sh tools` (`phase_tools` in [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh)) does the following:

1. Creates the Artifact Registry repository `builds`, the bucket `$PROJECT_ID-workbench-build-sources` (7-day lifecycle), and service accounts `workbench-builds` (runs builds) and `workbench-preview` (runs preview services).
2. Grants roles to the tool servers' Workload Identity principals (see [Identity and credentials](#identity-and-credentials)).
3. Creates Firestore `(default)` for previews, and gives the preview service account `roles/datastore.user`.
4. Sets up IAP for previews: the IAP service agent gets `roles/run.invoker`. With `IAP_OAUTH_CLIENT_SECRET` and `WORKBENCH_GOOGLE_CLIENT_ID` set, it also sets the IAP OAuth settings.
5. Creates Secret `gitlab-mcp-token` in `workbench-tools` from `GITLAB_TOKEN`.
6. Applies `deploy/tools/tools.yaml.tmpl`, and `jira.yaml.tmpl` if the Jira settings are present.

```sh
deploy/gcp/up.sh tools        # deploy
deploy/gcp/up.sh tools-check  # read-only checks of the tool servers
```

`tools/deploy/` (a kustomization) is not used by `up.sh`. CI only renders it as a check ([`.github/workflows/ci.yaml`](../../.github/workflows/ci.yaml)).

### Running and testing locally

Each server reads flags or the matching env vars ([`tools/internal/config/`](../../tools/internal/config/)), listed per server in [`tools/README.md`](../../tools/README.md). `REQUIRE_REQUESTER=true` makes a server reject write tools that come without an `X-User-Id` header. The deployed servers set it to `false`, and use the header only for attribution, never for authorization.

```sh
cd tools && go test ./...
```

The browser tests look for `BROWSER_TEST_CHROME`, then Playwright's Chromium, then `chromium` on the PATH, and skip if none is found.

## Identity and credentials

`phase_tools` grants project roles to Workload Identity principals directly. The form is `principal://.../subject/ns/workbench-tools/sa/<server>`, with no Google service account in between, except where the table says otherwise. Identities are not shared between servers.

| Server | Google identity | Roles | Other credentials |
| --- | --- | --- | --- |
| `gitlab-mcp` | none | none | `gitlab-mcp-token` Secret, mounted at `/var/run/secrets/workbench/gitlab/token`. It is re-read from the file and sent only in the `PRIVATE-TOKEN` header |
| `build-mcp` | Its WI principal | `roles/cloudbuild.builds.editor`, `roles/logging.viewer`, object creator on the build-sources bucket, `roles/iam.serviceAccountUser` on `workbench-builds` | The same GitLab token, to fetch source |
| (builds run as) `workbench-builds` | Google service account | `roles/logging.logWriter`, writer on `builds`, object viewer on the bucket | none |
| `cloudrun-mcp` | Its WI principal | `roles/run.admin`, `roles/logging.viewer`, `roles/iap.admin`, `roles/iam.serviceAccountUser` on `workbench-preview`, reader on `builds` | none |
| `artifactregistry-mcp` | Its WI principal | reader on `builds` | none |
| `browser-mcp` | KSA annotated with `wb-verifier` (`VERIFIER_GSA`) | No project role. `workbench-tools/browser-mcp` is a Workload Identity user on it. Object creator on the evidence bucket (`apply_verifier`) | Asks the metadata server for an ID token for `wb-verifier` and sends it only to the session's origin (`BROWSER_IAP_ID_TOKEN=true`). cloudrun-mcp gives that account IAP access on each preview |
| `bigquery-mcp` | KSA bound to `wb-analyst` (`apply_analyst`) | `roles/bigquery.jobUser`, plus READER on each dataset in `ANALYST_DATASETS` | none |
| `jira-mcp` | none | none | Jira token Secret, mounted at `/var/run/secrets/workbench/jira/token`. `JIRA_ALLOW_ASSIGN=false` |

How agents reach the servers: actor traffic leaves the microVM through Substrate's egress gateway in `ate-system`, and kagent adds every bound server's origin to the actor's egress. A RemoteMCPServer can carry Secret-backed headers that Substrate injects on egress. Agents never see them.

## What each server refuses to do

The servers enforce their own limits and don't trust tool arguments. The main ones are below; the full rules are in [`tools/README.md`](../../tools/README.md).

| Server | Self-enforced limits |
| --- | --- |
| `gitlab-mcp` | Works only inside `GITLAB_ALLOWED_GROUP`. Templates come only from `GITLAB_TEMPLATE_GROUP`. A merge request targets the same project, never the template upstream. Bots are granted `gitlab_create_draft_merge_request`, never the non-draft one. `gitlab_mark_merge_request_ready` works only on a Workbench-opened MR whose head pipeline passed. Nothing merges or approves. Comments state the pipeline's real state. Branches under `bot/` must follow the bot naming (`bot/<bot>/<issue>-...`) |
| `build-mcp` | Builds only projects in the allowed group, only into `builds`, as `workbench-builds`. Limits count across restarts, from what Cloud Build reports: at most 8 unfinished builds, 2 per app, and 20 started per app in the last hour. If Cloud Build can't be asked, nothing starts. `build_get_status` refuses builds not tagged `workbench` |
| `cloudrun-mcp` | Preview only. Project and region come from config, never arguments. Names are forced into `wb-preview-<name>`. Images must start with `${REGION}-docker.pkg.dev/${PROJECT_ID}/builds/` and be pinned by digest. Only services labelled `wb-managed=true` can be deployed or deleted. A new service needs `allow_create: true`. `CLOUDRUN_MAX_INSTANCES=2`. `allUsers` and `allAuthenticatedUsers` are refused (`CLOUDRUN_ALLOW_PUBLIC_INVOKER=false`). IAP is on (`CLOUDRUN_IAP=true`). There is no production deploy tool; production goes through the server's approval-gated promotion |
| `artifactregistry-mcp` | One repository (`builds`), read only, no delete |
| `browser-mcp` | Only origins matching `BROWSER_ALLOWED_ORIGINS=https://wb-preview-*.${REGION}.run.app`. Each session is pinned to its first origin. Requests elsewhere are failed and reported under `blocked`. A dead proxy catches pop-ups, workers and WebSockets. Downloads are refused, and file inputs can't be filled. `BROWSER_MAX_SESSIONS=2`, `BROWSER_IDLE_TIMEOUT=10m`, 1 replica (`Recreate`), because sessions live in memory. Evidence goes to `${PROJECT_ID}-workbench-evidence` |
| `bigquery-mcp` | `bigquery_run_query` takes a single read-only SELECT, capped by `BQ_MAX_BYTES_BILLED`, row and size limits, and labelled `wb-requester`. Deletes are allowed only in datasets it created |
| `jira-mcp` | Only `JIRA_ALLOWED_PROJECTS`. No delete. Assigning is off |

## Approval classes

[`tools/policy/table.json`](../../tools/policy/table.json) is the one table of every tool and its class. A byte-identical copy lives at [`server/internal/policy/toolservers.json`](../../server/internal/policy/toolservers.json), and tests on both sides compare them: [`tools/policy/policy_test.go`](../../tools/policy/policy_test.go) and [`server/internal/policy/toolservers_test.go`](../../server/internal/policy/toolservers_test.go). Edit `tools/policy/table.json`, then copy it over.

These are the always-ask tools. Every other tool is `ordinary`.

| Tool | Class |
| --- | --- |
| `bigquery_create_dataset` | new spend |
| `bigquery_delete_table` | data deletion |
| `cloudrun_deploy_preview` | new spend, only when `allow_create` is `true` |
| `cloudrun_delete_preview_service` | data deletion |
| `cloudrun_set_iam_invoker`, `cloudrun_share_preview` | IAM change |
| `jira_transition_issue` | workflow change |
| `jira_update_fields` | workflow change, only when `assignee` is set |

An agent template should bind an always-ask tool with `requireApproval`, which pauses the run for a person in Workbench chat. Build tools are deliberately not in a class: bots run checks on every push, and build-mcp's own limits bound the spend.

### Adding a tool

1. Register the tool in its server under `tools/internal/`.
2. Add a row to `tools/policy/table.json` and copy the file to `server/internal/policy/toolservers.json`.
3. Bind it in the agent templates that need it, with `requireApproval` if its class is not `ordinary`.
4. Rebuild the image (`up.sh images`), then run `up.sh tools` and `up.sh builder`.

## Workbench's own MCP endpoint

The server serves its own tools as RemoteMCPServer `workbench-api` on kagent's `/mcp` ([`server/internal/mcptools/`](../../server/internal/mcptools/)). `up.sh smoke` creates it from [`deploy/smoke/smoke.yaml.tmpl`](../../deploy/smoke/smoke.yaml.tmpl):

- url `${CONTROL_PLANE_URL}/mcp`;
- label `kagent.dev/discovery: disabled`;
- an `Authorization` header placeholder that Substrate replaces with the caller's credential.

Tool groups:

| Group | Tools |
| --- | --- |
| Apps | `workbench_list_apps`, `workbench_get_app`, `workbench_register_app`, `workbench_record_deployment`, `workbench_request_promotion`, `workbench_whoami`, `workbench_get_requester`, `workbench_show` |
| Work | `work_plan`, `work_board`, `work_report`, `work_items_list`, `work_item_start`, `work_item_ignore`, `work_item_handoff`, `list_work_items`, `workbench_reply_to_work_item`, `read_board`, `create_goal`, `start_bot` |
| Bots and workflows | `bot_options`, `bot_draft`, `bot_milestone`, `bot_request_change`, `workflow_blocks`, `workflow_draft`, `approval_review_get`, `approval_review_decide` (kinds `data_sharing`, `connector_deploy`, `workflow_publish`) |
| Library and lessons | `library_search`, `library_offers`, `memory_recall`, `lesson_propose` |
| Reports and design | `report_schedule`, `report_make_dashboard`, `design_make_image` |
| Connectors | `connector_test_copy`, `connector_try_tool`, `connector_status`, `connector_request_deploy`, `connector_share`, `connector_list` |
| Integrations | `integration_setup_offer` |

The names above come from the tool name constants in `server/internal/mcptools/` (for example `ToolConnectorTestCopy` in [`connectors.go`](../../server/internal/mcptools/connectors.go)). Read them there before binding a tool, because file names differ from tool names.

## Integrations

An integration connects one source to one crew, so that its events become work items. Sources are GitLab, Jira and alerts (Cloud Monitoring, Grafana). The design is ADR 0017 ([docs/adr/0017-integrations.md](../adr/0017-integrations.md)), and the code is [`server/internal/integration/`](../../server/internal/integration/).

| Concern | How it works | Code |
| --- | --- | --- |
| Creating | A person pastes a URL (`Parse` calls nothing). `Create` records the integration. With a credential, it checks access and adds the webhook. If the webhook can't be added, the integration is still created, in manual mode, with the reason | [`service.go`](../../server/internal/integration/service.go), [`parse.go`](../../server/internal/integration/parse.go) |
| Webhook address | Per integration: `/hooks/ingest/<source>/<id>.<generation>` on the public host (`integrations.publicUrl`). The secret is an HMAC under the integration key (`ingest.integrationKeyFile`, `/var/run/secrets/workbench-ingest/integration-key`). The receivers run on their own as `workbench-ingest` | ADR 0017, `platform_config` in up.sh, [`deploy/helm/workbench/templates/ingest.yaml`](../../deploy/helm/workbench/templates/ingest.yaml) |
| Credentials | A GitLab token, a Jira Cloud email and API token, or a Jira Data Center token. Sealed with AES-256-GCM under `integration-credential-key` (`credentialKeyFile`). Shown only as a hint (account and last four characters) | [`crypto.go`](../../server/internal/integration/crypto.go) |
| Outbound calls | Every call to an address a person typed goes through `Guard`. It refuses plain http, hosts outside `integrations.allowedHosts` (empty means any public host; up.sh doesn't set it), and private, loopback or link-local addresses (SSRF). `allowInsecure` turns this off, for tests | [`guard.go`](../../server/internal/integration/guard.go) |
| Who may | Crew roles decide who sees and manages an integration. A new default bot must be active | [`access.go`](../../server/internal/integration/access.go), `checkRouting` in `service.go` |
| Routing | The integration's label filter applies first, then its repository's `.workbench/routing.yaml`, then the central rules. See [agents-and-bots.md](agents-and-bots.md#routing-rules) | [`reporouting.go`](../../server/internal/integration/reporouting.go) |
| Write-back | A GitLab integration with a stored credential posts replies to its work items | `WriteBackAdapter` in `service.go` |
| Jira polling | Optional. `JIRA_POLL_JQL` makes up.sh write `ingest.jira.pollJql` with a 5-minute interval | [`poller.go`](../../server/internal/integration/poller.go), `platform_config` in up.sh |
| Audit | Events start `integration.` and name the integration, never a credential | `service.go` |

The `integrations` config block is written by `platform_config` in [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh): `publicUrl` (only when exposed), `credentialKeyFile`, and `setupBrowser` when it is on. ADR 0017's status line still says "proposed, not yet deployed". The code and up.sh configure integrations, but whether they are in use live is not confirmed in the repo.

## Connectors

A connector is an MCP server that the connector builder agent makes in a GitLab project from a scaffold. The code is in [`server/internal/connector/`](../../server/internal/connector/). A connector moves through four stages.

### 1. Building in CI

Connector images are built by the connector projects' own GitLab CI with a federated identity, not by Cloud Build (#246).

`up.sh connector-ci` (`phase_connector_ci`) sets up a Workload Identity pool for `<GITLAB_GROUP>/apps`. It keeps two kinds of pipeline apart by IAM, whatever the project's `.gitlab-ci.yml` says:

| Pipeline | May push to |
| --- | --- |
| Reviewed: a protected branch or tag, not a merge request | `CONNECTOR_REPOSITORY` (default `connectors`) |
| Merge request: everything else | `CONNECTOR_MR_REPOSITORY` (default `connectors-mr`), whose images are deleted after `CONNECTOR_MR_KEEP_DAYS` (7) |

[`deploy/gitlab/connector_ci.py`](../../deploy/gitlab/connector_ci.py) then:

- turns on GitLab's Google Cloud IAM integration for `<GITLAB_GROUP>/apps`;
- sets the `CONNECTOR_*` CI variables there;
- opens a merge request in each connector project whose CI file is older than the scaffold's.

`up.sh workbench` creates both repositories (`connector_registry`) and gives each node pool's service account read access to both, and nothing else.

### 2. Test copies

Test copies run in namespace `workbench-connector-drafts` (P4.5, ADR 0018), which is kept apart from crews' real tools.

- The chart's [`connector-drafts.yaml`](../../deploy/helm/workbench/templates/connector-drafts.yaml) refuses a `crew-` namespace. It gives kagent's controller (where the server runs) rights to manage Deployments, Services, NetworkPolicies and Secrets there, and to list pods. It gives no rights in crew namespaces.
- Test copies are on only when both connector repositories are named. In that case up.sh writes `connectors: {drafts: {enabled: true}}` for the chart and a `connectors` block for the server:
  - `draftNamespace`;
  - `testImagePrefixes`: both repositories;
  - `deployImagePrefixes`: the reviewed repository only;
  - `callerNamespace`: kagent's namespace;
  - `callerPodLabels`: the kagent controller.
- Each test copy has its own NetworkPolicy, written by the server, that lets in only calls from the server.
- Writes are off in every test copy.
- The agent uses `connector_test_copy` to start a copy and `connector_try_tool` to call a tool. The server makes the call and shows the result in chat. `connector_status` waits at most `MaxReadyTimeout` (20s).
- `credentialsForUnreviewedBuilds` is off by default. A test copy of a merge request's build doesn't get the crew's real credential, because the code is not merged and a test copy can reach any public host. A connector that needs a credential is tested from its default branch's build.

### 3. Sharing

Only the connector's maker, or a platform engineer, can share it with `connector_share` ([`share.go`](../../server/internal/connector/share.go)), and only once every read-only tool passed on a default-branch build. Sharing shows the connector's tools and the hosts it calls, never a credential. It adds the connector nowhere.

### 4. Deploying to a crew

The deploy flow (P4.6, [`deploy.go`](../../server/internal/connector/deploy.go)):

1. A crew member asks with `connector_request_deploy`.
2. The crew's approval reviewer looks first and sends anything risky, above all a new data source, to a maintainer who isn't the requester.
3. Once approved, the server writes the connector's Secrets into the crew namespace, with the credential taken from the crew's secret store, because credentials never go into Git.
4. The server opens a merge request in the crew's GitOps project with everything else. Merging it is the deploy.

Writes stay off in the deployed copy too. A crew's copy serves exactly the read-only tools that passed on the test copy, on the same image. If a maintainer reverses the approval, they get a merge request that removes the connector.

Both test copies and deploys need `crews.kubernetes` in the server config ([`server/cmd/workbench/main.go`](../../server/cmd/workbench/main.go)).

## Crew secrets

Crew secrets are named values that belong to one crew, such as `gitlab-token` or a connector's API key. Code is in [`server/internal/api/secrets.go`](../../server/internal/api/secrets.go), and the table comes from migration [`server/migrations/000025_crew_secret.sql`](../../server/migrations/000025_crew_secret.sql).

| Function | What it does |
| --- | --- |
| `PutCrewSecret` | A maintainer sets a value from the app |
| `CrewSecretValue` | Reads a value. Server use only; it is never returned to a client or an agent |
| `StoreSetupSecret` | Used by integration setup. It stores under the given name or, if taken, the first free `name-2` to `name-9`, and returns the name used |

Values are sealed at rest. Audit records name the secret, never its value. A secret reaches a running connector only as a Kubernetes Secret written by the deploy flow.

## The integration setup agent

ADR 0022 ([docs/adr/0022-integration-setup-agent.md](../adr/0022-integration-setup-agent.md)) adds a guided way to connect a GitLab project to a crew. No model is in the token path, and there is no setup agent Deployment.

The Concierge calls `integration_setup_offer` with the project URL and the crew ([`server/internal/mcptools/setup.go`](../../server/internal/mcptools/setup.go)). That posts a Setup card. From then on, the server does the work ([`server/internal/integration/setup.go`](../../server/internal/integration/setup.go), [`setuprun.go`](../../server/internal/integration/setuprun.go)).

### The plan

Every run makes the same thing by default (`setuprun.go`):

- A GitLab project access token named `workbench-<crew>`, role Developer, scope `api`, lasting 90 days (`DefaultTokenDays`).
- A webhook on the project, added under the maintainer's own sign-in, because GitLab lets only maintainers add webhooks.
- The token stored as crew secret `gitlab-token`, or `gitlab-token-2` to `-9` if taken.

Project access tokens on GitLab.com need a Premium or Ultimate plan (ADR 0022 caveat).

### Ways in

`planSteps` picks the way in when the run is created:

| Way in | When | What happens |
| --- | --- | --- |
| Connect (OAuth plus API) | `integrations.gitlabConnect` is configured for the project's host | See below |
| Browser | The setup browser is on and Connect isn't configured for that host | See [The guided setup browser](#the-guided-setup-browser) |
| Manual | Neither | The card lists the steps for a person to do by hand. The run finishes when an integration for the project appears |

The Connect flow ([`connect.go`](../../server/internal/integration/connect.go)):

1. A crew maintainer presses Start on the card. `StartSetupConnect` sends them to GitLab with Workbench's OAuth application (PKCE with S256, `scope=api`). They have 10 minutes (`signInTime`).
2. GitLab sends them back to `<publicUrl>/integrations/setup/gitlab/callback` (`CompleteSetupConnect`).
3. `runConnect` checks that their role on the project is Maintainer, and stops without making anything if not. It then creates the project token through the API.
4. `connectWithToken` connects the project with that token. The webhook is added with the person's sign-in.
5. The token goes from GitLab's answer straight into sealed storage as the crew secret. It never reaches the chat, a model, a log or the run record.
6. The server revokes the OAuth sign-in.

Connect configuration is `integrations.gitlabConnect` in [`server/internal/config/config.go`](../../server/internal/config/config.go) (`GitLabConnectConfig`), with three fields:

- `baseUrl` (https, for example `https://gitlab.com`);
- `clientId`;
- `clientSecretFile`.

It also needs `integrations.publicUrl`. `up.sh` does not write this block, and the Deploy workflow passes no OAuth variables for it. The OAuth application must be registered in GitLab by hand with the callback address above. Whether Connect is on live is not confirmed in the repo (set by hand; check live). ADR 0022 also notes that it is unconfirmed whether the OAuth token may call GitLab's project token endpoint.

Run state is stored by migration [`000041_integration_setup.sql`](../../server/migrations/000041_integration_setup.sql), and the browser columns by [`000044_integration_setup_browser.sql`](../../server/migrations/000044_integration_setup_browser.sql). Later changes to the webhook are made by hand.

## The guided setup browser

Phase 2 of ADR 0022 gives the person a real browser, shown in a picture-in-picture panel in Workbench. They sign in to GitLab there themselves, and the server's recipes fill in the token and webhook forms. The person presses Create every time.

### Turning it on

The browser's only fence from the cluster is NetworkPolicy. So it can be turned on only when the cluster enforces it.

| Setting | Where | Effect |
| --- | --- | --- |
| `SETUP_BROWSER=on` | GitHub deploy environment variable | Turns it on. `setup_browser_on` also needs crews on |
| `SETUP_BROWSER_SIGN_IN_HOSTS` | variable, comma separated | Your company's SSO hosts, added to the allowed hosts (`setup_browser_sign_in_hosts` checks each is a host name). GitLab's own hosts need none |
| `SETUP_BROWSER_HEADLESS=true` | variable | Test switch only; see [Headless test switch](#headless-test-switch) |

`up.sh workbench` (`phase_workbench`) runs these checks when it is on:

1. NetworkPolicy must be enforced: Autopilot, Dataplane V2, or `enforced` with Calico ready on every node. Otherwise it stops and tells you to run `up.sh network-policy`.
2. It pins `SETUP_BROWSER_IMAGE` and `SETUP_EGRESS_IMAGE` by digest (`setup_browser_image`), so a later push of the tag can't change them.
3. It reads the cluster's own ranges (`setup_browser_cluster_ranges`) for the egress proxy to block, and kube-dns's ClusterIP (`SETUP_BROWSER_DNS`) for the proxy's DNS rule.
4. It writes `integrations.setupBrowser` (`namespace: workbench-setup`, `image`, `signInHosts`, and `headless: true` only if `SETUP_BROWSER_HEADLESS` is `true`) and the chart values (`setup_browser_values`).

`up.sh network-policy-off` refuses while the setup browser is on or the `workbench-setup` namespace exists. Whether `SETUP_BROWSER` is on in the live deploy environment is not confirmed in the repo (set by hand; check live).

The server needs `crews.kubernetes` for the browser. It adds `BrowserReaper` to its workers ([`server/cmd/workbench/main.go`](../../server/cmd/workbench/main.go)).

### What the chart creates

[`deploy/helm/workbench/templates/setup-browser.yaml`](../../deploy/helm/workbench/templates/setup-browser.yaml) renders only when `config.integrations.setupBrowser` is set. Defaults are in [`deploy/helm/workbench/values.yaml`](../../deploy/helm/workbench/values.yaml) under `setupBrowser`.

- **Namespace** `workbench-setup`, with pod security `restricted`. The chart refuses `crew-*`, `kube-*`, the release namespace, `default` and the drafts namespace.
- **Role** `workbench-setup-browser` for kagent's controller: pods create, get, list and delete; Secrets create and delete. No other rights.
- **LimitRange and ResourceQuota**: `maxBrowsers` (5) browsers at once, plus the egress replicas.
- **setup-egress** Deployment (2 replicas) and Service on port 3128. Image required, pinned by digest.
- **NetworkPolicies**:
  - default deny;
  - browser ingress only from kagent controller pods on 8080;
  - browser egress only to setup-egress on 3128;
  - egress ingress only from browsers;
  - egress out: DNS (port 53) to kube-dns pods plus `dnsAddresses` and `extraDnsAddresses`, and 443 to the internet except `blockedRanges` and `extraBlockedRanges`.

  The ranges are listed in `values.yaml`, not here.
- **The proxy's host list** (`SETUP_EGRESS_HOSTS`): `setupBrowser.gitlabHosts`, the `gitlabConnect` host, and `signInHosts`.

`gitlabHosts` covers:

- GitLab.com and `*.gitlab-static.net`;
- the Cloudflare check: `challenges.cloudflare.com` and `*.challenges.cloudflare.com`;
- Google sign-in: `accounts.google.com`, `ssl.gstatic.com`, `www.gstatic.com`, `fonts.gstatic.com`, `fonts.googleapis.com`.

### The browser pod

The server starts one pod per run, `setup-browser-<run>` (`KubeBrowsers` in [`browserkube.go`](../../server/internal/integration/browserkube.go)).

| Area | Settings |
| --- | --- |
| Pod | `restartPolicy: Never`, no service account token, no service links, `activeDeadlineSeconds` 4500 (75 minutes) |
| Security | Non-root uid 65532, seccomp `RuntimeDefault`, read-only root filesystem, all capabilities dropped |
| Resources | Requests 250m CPU, 768Mi memory, 64Mi ephemeral storage. Limits 1 CPU, 2Gi, 256Mi. `/tmp` is a 512Mi memory `emptyDir` |
| Env | `LISTEN_ADDR=:8080`, `SETUP_BROWSER_START_URL`, `SETUP_BROWSER_HOSTS`, `SETUP_BROWSER_PROXY`, `SETUP_BROWSER_RELAY_KEY_FILE`, `BROWSER_NO_SANDBOX=true` |
| Proxy address | The server resolves the egress proxy's name itself (`EgressProxy`, default `setup-egress.<ns>.svc:3128`), so the browser needs no DNS |
| Relay key | A per-run Secret, immutable and owned by the pod, so it is deleted with the pod |
| Readiness | `/healthz` |

The host list the server gives each pod ([`browserrun.go`](../../server/internal/integration/browserrun.go)) is:

- the project's host;
- for `gitlab.com` only, `gitlabStaticHosts` (`*.gitlab-static.net` and the two Cloudflare challenge entries) and `googleSignInHosts`;
- `signInHosts`.

The browser enforces this list itself (Fetch interception), and the proxy enforces the chart's list. **A host must be on both lists.**

Inside the pod ([`tools/cmd/setup-browser/main.go`](../../tools/cmd/setup-browser/main.go), [`tools/internal/setupbrowser/`](../../tools/internal/setupbrowser/)):

- **Start checks.**
  - With a proxy set, `ProbeClosed` must show that direct connections are closed (`SETUP_BROWSER_PROBE`: a public address and the API server by default), or the browser refuses to start.
  - The relay key must be at least 32 characters.
  - With `SETUP_BROWSER_XVFB` set, it starts Xvfb on display `:99` with `-nolisten tcp` ([`xvfb.go`](../../tools/internal/setupbrowser/xvfb.go)).
- **Limits.** Screen 1280x800, JPEG quality 60, idle timeout 15 minutes, lifetime 1 hour.
- **Why full Chrome, not headless.** GitLab.com puts a Cloudflare check before sign-in. It never passed headless Chromium: it spun forever, with a `HeadlessChrome` user agent and `navigator.webdriver` true (#250). So the image runs Chrome for Testing under Xvfb (`ozone-platform=x11`, not headless). `launchFlags` in [`browser.go`](../../tools/internal/setupbrowser/browser.go) drops `--enable-automation` and sets `disable-blink-features=AutomationControlled`, so `navigator.webdriver` is false. The user agent stays Chrome's own.
- **Quieter Chrome.** Incognito, component updates off, pings off, domain reliability off (#251). Chrome's own background traffic would otherwise be refused and logged.
- **Page events.**
  - Downloads are denied, the file chooser is intercepted, and dialogs are dismissed.
  - A refused document request sets `State.Blocked` to the host. Other refused requests are logged at debug level only (#253).
  - `Navigate` waits up to 30s (`ActionTimeout`) for the load event, then carries on, so a slow page doesn't end the run (#251).
- **Screencast.** A CDP screencast sends JPEG frames. While a field that may show a secret (a token or a masked selector) is on screen, the frame is held back rather than sent. With a window, `SetDeviceMetricsOverride` pins the viewport.
- **Who drives.** `agent` (the recipes) or `person`, with turn channels between them.

### The pod's HTTP API

Every route takes `Authorization: Bearer <relay key>`, compared in constant time ([`http.go`](../../tools/internal/setupbrowser/http.go), [`recipes.go`](../../tools/internal/setupbrowser/recipes.go)).

| Route | What it does |
| --- | --- |
| `GET /healthz` | Readiness |
| `GET /v1/state` | Current state (driver, URL, blocked host) |
| `GET /v1/events` | Server-sent events: frames and state |
| `POST /v1/input` | Mouse, wheel, key and text events from the person. Text is at most 4096 characters and is never logged ([`input.go`](../../tools/internal/setupbrowser/input.go)) |
| `POST /v1/control` | Take or hand back control |
| `POST /v1/stop` | End the session |
| `POST /v1/recipe` | Run `gitlab-project-token` or `gitlab-webhook` |
| `POST /v1/recipe/stop` | Stop the running recipe |
| `POST /v1/capture` | Return the captured token once. 409 if there is none, 410 if it was already taken |

The recipes (#242) are:

- **Sign-in step.** It hands the page to the person ("Your turn: sign in to <host>") and waits up to 10 minutes. It detects sign-in by `gon.current_username` or the user menu.
- **`gitlab-project-token`.** It opens `/<project>/-/settings/access_tokens` and fills in name, expiry, role and scopes. It hands over for the person to press Create, then finds the new token on the page by its pattern.
- **`gitlab-webhook`.** It opens `/<project>/-/hooks` and fills in the URL, the secret (masked) and the events. It hands over for Add webhook and detects success.

Each recipe logs how it ended (#251).

### How the server drives a run

`browserrun.go` holds a lease on the run (90s, renewed every 30s), so only one server replica drives it. The steps are:

1. Start the pod and wait for it to be ready, at most 3 minutes. The run lasts at most 65 minutes.
2. Run the token recipe (person's turn: at most 30 minutes), then `Capture`.
3. `checkToken` compares the token against the plan through the GitLab API, and revokes it if it differs.
4. `connectWithToken`, as in the Connect flow.
5. Run the webhook recipe (at most 15 minutes).
6. Store the crew secret and remove the pod.

Audit events: `integration_setup.browser_started`, `control_taken`, `control_returned`. `BrowserReaper` runs every minute. It ends browser runs whose driving server has gone (the lease ran out) and removes setup browser pods that no run holds.

### The panel and the stream

The web app's panel is [`web/src/a2ui/SetupBrowserPanel.tsx`](../../web/src/a2ui/SetupBrowserPanel.tsx). It talks to the server, never to the pod. The RPCs are in [`proto`](../../proto/) (`integrations.proto`), with handlers in [`server/internal/api/integration_setup_browser.go`](../../server/internal/api/integration_setup_browser.go):

- `WatchSetupBrowser`: a server stream of frames, state and keepalives that rechecks the run as it goes;
- `SendSetupBrowserInput`;
- `SetSetupBrowserControl`.

| Fix | What changed |
| --- | --- |
| Tap offset (#252) | `pagePoint` maps a tap against the `object-fit: contain` letterboxed picture, so taps land where the person pressed. Mouse moves are throttled to `MOVE_MS` 33 (about 30 a second). A test checks that a click inside a cross-site frame counts as trusted |
| Phone typing (#253) | A hidden textarea takes phone keyboards. Keys reported as `Unidentified`, keyCode 229 or `isComposing` are skipped, and the text arrives as text events |
| Google sign-in (#254) | Google's sign-in hosts were added to both host lists, for GitLab.com's "Sign in with Google" |

The buttons are Take control, Hand back and Stop.

### Headless test switch

`SETUP_BROWSER_HEADLESS` (#255) is off by default. It exists only to test once whether Cloudflare now passes a headless browser, now that taps land correctly. The chain is:

1. Workflow variable [`.github/workflows/deploy.yaml`](../../.github/workflows/deploy.yaml).
2. `headless: true` in `platform_config` ([`deploy/gcp/up.sh`](../../deploy/gcp/up.sh)).
3. `SetupBrowserConfig.Headless` ([`config.go`](../../server/internal/config/config.go)).
4. `KubeBrowsers{Headless}` ([`server/cmd/workbench/main.go`](../../server/cmd/workbench/main.go), which logs it).

When it is set, `browserkube.go` adds env `SETUP_BROWSER_XVFB=""`. Config reads env with `os.LookupEnv`, so the empty value wins over the image's `ENV`. Xvfb is not started, and chromedp's default headless flag applies. Whether the test has been run, and its result, is not confirmed in the repo.

## Setup browser failure modes

| Symptom | Likely cause | What to check |
| --- | --- | --- |
| The pod never gets ready; its log says the probe is open | NetworkPolicy isn't enforced on the node (Calico missing) | `up.sh network-policy-check`. Both the browser and the proxy refuse to run when what the rules close is open |
| The page never loads; proxy logs `tunnel failed` with a lookup error; the browser shows 502 "the host could not be looked up" | The proxy can't resolve names. On clusters with NodeLocal DNSCache, node-local-dns answers on the kube-dns Service IP without DNAT, so the policy must allow that address (`SETUP_BROWSER_DNS`, `extraDnsAddresses`) (#248) | `kubectl -n workbench-setup logs deploy/setup-egress`. The proxy resolves each name itself with a 5s timeout |
| The Cloudflare check spins or fails to load; the proxy logs `tunnel failed` for a `*.challenges.cloudflare.com` host | The same DNS failure for a challenge subdomain, or the host missing from one of the two lists (#249, #251) | Proxy log for the host. Then check that the host is in both `setupBrowser.gitlabHosts` and `gitlabStaticHosts`. A specific occurrence of a lookup failure for a challenge host is not confirmed in the repo |
| The proxy logs `tunnel refused` (403) | Host not on the proxy's list, a port other than 443, an IP literal, or a name that resolves to a blocked address | Add a real sign-in host through `SETUP_BROWSER_SIGN_IN_HOSTS`. The proxy dials only the address it checked |
| The panel shows a blocked host | The browser refused a document request to a host not on the server's per-pod list | `State.Blocked`; add the host on both lists |
| The Cloudflare box ignores clicks | The browser is running headless (`SETUP_BROWSER_HEADLESS=true`), or the user agent changed | Unset the switch. ADR 0022 records that headless never passed |
| Taps land in the wrong place | A panel build older than #252 | Web app version |
| Typing on a phone does nothing | A panel build older than #253 | Web app version |
| The run ends while a page is loading | A browser image older than #251 | Image digest in the pod spec |
| `www.google.com` requests refused in the log | Chrome's search warm-up, which has no switch. Harmless | none |
| Token step fails: role or plan | The person isn't a Maintainer, or the GitLab.com plan lacks project access tokens | Card message. Use the manual way in |
| Pod left running | The server stopped mid-run | `BrowserReaper` removes it within a minute of the lease running out. The pod also has a 75-minute hard deadline |

Known limits:

- The person must press Create and Add webhook themselves, every time.
- Only GitLab is supported. GitHub comes next in the plan.
- Later webhook changes are made by hand.
- The browser reaches only listed hosts, so a company SSO host must be added in `SETUP_BROWSER_SIGN_IN_HOSTS` before a run.

## What tools/README.md gets wrong

[`tools/README.md`](../../tools/README.md) is still the reference for each tool's arguments, but these parts are out of date:

- It says the servers serve Claude Code builder agents. They now serve the Gemini platform agents and crew bots on `kagent-default`.
- Its table gives gitlab-mcp 9 tools, but lists 16. It also leaves out `build-mcp`, `setup-browser`, `setup-egress` and `waker`.
- Its "Build and deploy" section uses `kubectl apply -k tools/deploy` with 2 replicas and RemoteMCPServers in `workbench-tools`. The real deploy is `up.sh tools` with [`deploy/tools/tools.yaml.tmpl`](../../deploy/tools/tools.yaml.tmpl): 1 replica each, and RemoteMCPServers in kagent's namespace.
- It names per-server service accounts such as `wb-cloudrun-mcp` and `wb-bigquery-mcp`. `up.sh` grants roles to Workload Identity principals directly. The BigQuery server runs as `wb-analyst` with `roles/bigquery.jobUser` and dataset READER only, not `roles/bigquery.user`, so `bigquery_create_dataset` would fail as deployed. No agent binds it.
