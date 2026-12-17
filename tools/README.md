# Workbench tool servers

MCP servers that let Workbench builder agents (Claude Code in a kagent
sandbox) scaffold apps in GitLab and deploy them to a Google Cloud **preview**
environment. Each runs in-cluster, speaks MCP over Streamable HTTP, and holds
the credentials itself. Credentials never reach the conversation or the
sandbox.

| Binary | Upstream API | Tools |
| --- | --- | --- |
| `cmd/gitlab-mcp` | GitLab REST v4 | 9 |
| `cmd/cloudrun-mcp` | Cloud Run Admin v2, Cloud Logging v2 | 6 |
| `cmd/artifactregistry-mcp` | Artifact Registry v1 | 3 (read-only) |
| `cmd/bigquery-mcp` | BigQuery v2 | 7 |
| `cmd/jira-mcp` | Jira REST v2 (Cloud or Data Center) | 6 (never deletes) |
| `cmd/browser-mcp` | headless Chromium (chromedp) | 7 (preview origins only) |

jira-mcp and browser-mcp serve bots and the Verifier (ADR 0016). browser-mcp
also adds the module's one larger dependency, `github.com/chromedp/chromedp`
(pure Go, Chrome DevTools Protocol), and its image carries Chromium.

Module: `github.com/thehaymaker/kagent-porcelain/tools` (Go 1.26). Dependencies
are kept small: `github.com/modelcontextprotocol/go-sdk` v1.8.0 (the version
kagent uses) and `golang.org/x/oauth2`. No Google Cloud client libraries are
used; the servers call the REST APIs through `net/http` with an ADC token
source.

```
cmd/<server>/main.go          flags/env -> config -> register tools -> serve
internal/mcpx                 shared MCP wrapper: identity, audit log, error redaction, annotations, /mcp + /healthz
internal/mcpx/mcpxtest        test harness: real MCP client over httptest Streamable HTTP
internal/httpx                Doer interface, bounded JSON calls, readable upstream errors
internal/validate             argument validation helpers
internal/{gitlab,cloudrun,artifactregistry,bigquery}   clients + tools + tests
policy/                       machine-readable always-ask classification (importable)
deploy/                       Kubernetes + kagent manifests
Dockerfile                    distroless, one image per server via --build-arg SERVER
```

## Always-ask classification

Tool names follow `<server>_<verb>_<noun>`; registration panics otherwise. The
approval classes live in one table, [`policy/table.json`](policy/table.json),
which lists every registered tool with its class. Workbench's approval policy
(`server/internal/policy`) embeds a byte-identical copy,
`toolservers.json`, and builds its tool-server rules from it, so the tool
servers and Workbench can never disagree about what always asks. To add or
reclassify a tool, edit `policy/table.json` and copy it to
`server/internal/policy/toolservers.json`. Tests on both sides check:

- every registered tool is in the table, and every table tool is registered;
- the two copies are identical;
- the annotations match the classes (deletions and IAM changes are destructive,
  read-only tools are never always-ask);
- a tool whose name matches an always-ask pattern carries that class;
- Workbench's default policy gives every table tool exactly its class.

The name patterns (`*_delete_*`, `*_iam_*`, `*_share_*`, `*_create_dataset`,
`*_transition_*`) only classify tools the table does not list.

| Class | Tools |
| --- | --- |
| Data deletion | `cloudrun_delete_preview_service`, `bigquery_delete_table` |
| IAM change | `cloudrun_set_iam_invoker`, `cloudrun_share_preview` |
| New spend | `bigquery_create_dataset` |
| New spend (conditional) | `cloudrun_deploy_preview` with `allow_create: true` |
| Workflow change | `jira_transition_issue` |
| Workflow change (conditional) | `jira_update_fields` with a non-empty `assignee` |

Workflow change is new with jira-mcp: moving or reassigning a ticket changes
what other people see and act on at once, outside Workbench. Workbench's
approval policy (`server/internal/policy`) has the matching `workflow_change`
kind. Bind jira-mcp with `requireApproval: true` so its calls pause at all
(kagent gates per server); Workbench then asks every time for transitions and
reassignments, and treats reads and comments as ordinary calls a person can
answer once (ADR 0016).

`cloudrun_deploy_preview` updates an existing preview service without any
flag. It refuses to create a service unless `allow_create` is `true`. A policy
that sees tool arguments should ask when `allow_create == true`. A policy that
sees only tool names must treat every `cloudrun_deploy_preview` call as
always-ask. `policy.Classify(tool, nil)` gives that conservative answer.

Every other tool is not always-ask. That includes `gitlab_commit_files`: its
`delete` actions remove files from a branch, but git history keeps them, and
the change reaches the default branch only through a merge request.

## Shared behaviour

- **Transport.** Streamable HTTP at `POST /mcp`. The server is stateless and
  returns plain JSON responses, so replicas need no session affinity.
  `GET /healthz` is the liveness endpoint. Listen address: `-listen` /
  `LISTEN_ADDR` (default `:8080`).
- **Caller identity.** The `X-User-Id` request header is sanitized (control
  characters stripped, max 128 chars) and becomes `Call.Requester`. If the
  header is absent the requester is `"unknown"`. It is used for:
  - the audit log;
  - the GitLab commit trailer `Workbench-Requester: <id>`, plus a note in
    merge request and project descriptions;
  - the `wb-requester` label on Cloud Run services and revisions, BigQuery
    datasets and query jobs. Label values are lower-cased with invalid
    characters replaced by `_`, so `alice@example.com` becomes
    `alice_example_com`.

  `-require-requester` / `REQUIRE_REQUESTER=true` makes non-read-only tools
  fail when the header is missing. The header is **asserted by the caller**:
  use it for attribution only, never for authorization.
- **Audit log.** One JSON line per call on stdout with
  `audit=workbench.tool`, `tool`, `requester`, `read_only`, `outcome`,
  `duration` and the redacted error. Arguments are not logged.
- **Errors.** Tool failures come back as MCP tool errors (`isError: true`) with
  readable text:
  - `invalid argument: <field>: <reason>` for validation failures, which never
    reach the upstream API;
  - `<tool> failed: upstream returned HTTP 404 NOT_FOUND: ...` for upstream
    errors. Upstream messages are flattened to one line and truncated to 600
    bytes.

  Panics become `internal error`.
- **Secret redaction.** Before any error text leaves the server or is logged,
  it is scrubbed of:
  - the current GitLab or Jira token (re-read from its file), and the Jira
    basic-auth value built from it;
  - GitLab token shapes (`glpat-…` and similar);
  - Google access tokens (`ya29.…`), Atlassian API tokens (`ATATT…`) and
    JWTs such as Google ID tokens;
  - `Bearer …` and `PRIVATE-TOKEN: …` values.

  No tool takes a credential argument; a test asserts that no input schema
  mentions a token.
- **Structured output.** Every tool has a typed output schema and returns
  `structuredContent`; the SDK mirrors it as JSON text. Unknown arguments are
  rejected by the input schema (`additionalProperties: false`). That rejection
  is how passing `project: <prod>` to Cloud Run fails.
- **Bounds.** Every server limits:
  - page sizes;
  - log entries: 200 entries, 2 000 bytes per entry, 64 KiB total;
  - query results: rows, 2 000-byte cells, total bytes;
  - schema columns: 500;
  - pipeline jobs: 50;
  - commit payloads: 100 actions, 5 MiB;
  - upstream response bodies: 8 MiB.
- **Annotations.** Every tool sets `readOnlyHint`, `destructiveHint`,
  `idempotentHint` and `openWorldHint` explicitly. `openWorldHint` is `false`
  except on the two BigQuery query tools. Those can read any table the service
  account can see, including public datasets, and return arbitrary data. Every
  other tool works inside one configured group, project or repository.

## gitlab-mcp

Projects must sit under one configured group. A `project` argument is either a
bare name (`my-app`, which means `<group>/my-app`) or a full path inside the
group. The server resolves every project through the API and re-checks its
canonical `path_with_namespace`, which catches renames and redirects out of
the group. Writes then use the numeric id.

| Tool | Does | readOnly | destructive | idempotent | openWorld | Always-ask |
| --- | --- | --- | --- | --- | --- | --- |
| `gitlab_list_templates` | the template group's direct projects: exact names to pass as `template`, descriptions, and `published` (false while a template has no files) | yes | no | yes | no | no |
| `gitlab_create_project` | Fork `<template-group>/<template>` into the group as a private project (`mr_default_target_self`); returns `import_status`. `name` and `template` may also be full paths inside their groups; an unknown template's error lists the real ones; an unpublished template is refused | no | no | no | no | no |
| `gitlab_get_project` | id, path, URL, default branch, import status, fork origin | yes | no | yes | no | no |
| `gitlab_list_branches` | branches with `next_page` pagination (max 100/page) | yes | no | yes | no | no |
| `gitlab_list_files` | file paths at a ref, recursive, optionally under a directory, paginated | yes | no | yes | no | no |
| `gitlab_get_file` | one text file at a ref (≤256 KiB; binary refused) | yes | no | yes | no | no |
| `gitlab_create_branch` | branch from ref (default: default branch); a name under `bot/` must be `bot/<bot>/<issue>-<short-name>` (and `<bot>` the caller's `X-Workbench-Bot` when sent), as must a branch `gitlab_commit_files` creates with `start_branch` | no | no | no | no | no |
| `gitlab_commit_files` | one commit with ≤100 create/update/delete/move actions, ≤5 MiB; text or base64; appends `Workbench-Requester` trailer | no | yes | no | no | no |
| `gitlab_restore_from_template` | puts ≤20 files (≤4 MiB) back as the project's template has them, in one commit; the template is the project the app was forked from and must be in the template group; for lockfiles and build files an agent cannot regenerate | no | yes | no | no | no |
| `gitlab_create_merge_request` | MR within the same project (`target_project_id` pinned, never the template upstream); optional draft | no | no | no | no | no |
| `gitlab_create_draft_merge_request` | as `gitlab_create_merge_request`, but always a draft (no switch); `issue_iid` adds `Closes #<iid>`. Bots are granted this one, never the other (ADR 0021, autonomy dial) | no | no | no | no | no |
| `gitlab_list_merge_requests` | the project's merge requests (state, branches, search), newest activity first, paginated | yes | no | yes | no | no |
| `gitlab_get_merge_request` | one merge request: description, draft state, head pipeline, labels; with `include_diffs`, ≤50 file diffs (≤32 KiB each, ≤256 KiB in all) | yes | no | yes | no | no |
| `gitlab_comment_merge_request` | adds a comment (≤20,000 bytes) ending "Posted via Workbench by <bot> for crew <crew>" (from `X-Workbench-Bot`/`X-Workbench-Crew`; "for <requester>" when only `X-User-Id` is sent); unless the latest pipeline on the MR's head commit succeeded, the comment ends with that pipeline's real state ("Checks, as Workbench read them: …"), whatever its wording, and a recognised claim that checks passed is also struck through; never approves or merges | no | no | no | no | no |
| `gitlab_mark_merge_request_ready` | removes the draft marker from a merge request Workbench opened for the same requester (author is the token's user, description has the "Opened via Workbench for" line), only once its head pipeline succeeded; never merges | no | no | yes | no | no |
| `gitlab_get_pipeline_status` | latest pipeline for a ref (or by id) + ≤50 jobs with failure reasons | yes | no | yes | no | no |

Validation:
- paths are relative, with no `..`, empty segments, `.git` or control
  characters;
- branch names follow git's rules;
- actions are unique per path, and `delete` actions carry no content.

The token goes only into the `PRIVATE-TOKEN` header. It is re-read from its
file on every call, so Secret rotation needs no restart.

| Flag | Env | Default | |
| --- | --- | --- | --- |
| `-gitlab-url` | `GITLAB_BASE_URL` | – | required |
| `-allowed-group` | `GITLAB_ALLOWED_GROUP` | – | required, e.g. `workbench/apps` |
| `-template-group` | `GITLAB_TEMPLATE_GROUP` | – | required, e.g. `workbench/templates` |
| `-token-file` | `GITLAB_TOKEN_FILE` | `/var/run/secrets/workbench/gitlab/token` | mounted Secret; the process exits at start if it is missing |

The token needs the `api` scope. Use a group access token on the apps group
with Developer or Maintainer role, plus Reporter on the template group (enough
to fork).

## cloudrun-mcp (preview only)

The server works only on the preview environment. It enforces this itself and
does not rely on tool arguments:

- The project and region come from configuration only. No tool has a
  `project` or `region` argument, and unknown arguments are rejected.
- Service names are forced into `wb-preview-<name>`. You may pass `my-app` or
  `wb-preview-my-app`. Anything other than a plain DNS label of up to 49
  characters in total is rejected (`/`, `..`, `%`, uppercase), so arguments
  cannot inject resource paths.
- Startup fails if the preview project is listed in `WB_PRODUCTION_PROJECTS`.
- Images must start with the configured builds-repository prefix and be
  pinned by digest.
- Deploy and delete refuse services that lack the `wb-managed=true` label.
  The deploy tool sets that label.
- There is no production deploy tool. Production is reached only through
  Workbench's approval-gated promotion, which runs in the Workbench server
  with credentials that neither this server nor the sandbox has.

| Tool | Does | readOnly | destructive | idempotent | openWorld | Always-ask |
| --- | --- | --- | --- | --- | --- | --- |
| `cloudrun_deploy_preview` | Create (needs `allow_create: true`) or update a preview service; waits for the operation (`wait: false` to skip); labels `wb-managed`, `wb-requester`; min 0 / max ≤ cap instances; memory 256Mi–2Gi, cpu 1–2; plain env only (reserved `PORT`, `K_*`, `GOOGLE_*` rejected) | no | yes (replaces config/traffic) | no | no | **new spend when `allow_create: true`** |
| `cloudrun_get_service` | URL, ready, message, image, latest ready/created revision, traffic, requester | yes | no | yes | no | no |
| `cloudrun_list_revisions` | revisions with image, ready, message; `page_token` pagination | yes | no | yes | no | no |
| `cloudrun_read_logs` | Logging entries for the service (since ≤ 7 days, min severity, revision, `contains` → `SEARCH("…")` safely quoted), newest first, bounded | yes | no | yes | no | no |
| `cloudrun_delete_preview_service` | delete a managed preview service and wait | no | yes | yes | no | **data deletion** |
| `cloudrun_set_iam_invoker` | add/remove `roles/run.invoker` for one member (`user:`/`group:`/`serviceAccount:`/`domain:`); policy v3, etag round-trip; no-op if unchanged | no | yes | yes | no | **IAM change** |

`cloudrun_set_iam_invoker` also has limits:
- `allUsers` and `allAuthenticatedUsers` are refused unless
  `CLOUDRUN_ALLOW_PUBLIC_INVOKER=true`;
- if `CLOUDRUN_INVOKER_DOMAINS` is set, members must belong to those domains.
  The preview project's own service accounts are always allowed.

| Flag | Env | Default | |
| --- | --- | --- | --- |
| `-preview-project` | `CLOUDRUN_PREVIEW_PROJECT` | – | required |
| `-region` | `CLOUDRUN_REGION` | – | required |
| `-production-projects` | `WB_PRODUCTION_PROJECTS` | – | comma list, guard only |
| `-image-prefix` | `CLOUDRUN_IMAGE_PREFIX` | – | required, e.g. `europe-west1-docker.pkg.dev/wb-builds/builds/` |
| `-runtime-service-account` | `CLOUDRUN_RUNTIME_SERVICE_ACCOUNT` | – | runtime SA of preview revisions |
| `-max-instances` | `CLOUDRUN_MAX_INSTANCES` | `2` | cap |
| `-allow-public-invoker` | `CLOUDRUN_ALLOW_PUBLIC_INVOKER` | `false` | |
| `-invoker-domains` | `CLOUDRUN_INVOKER_DOMAINS` | – | comma list |
| `-iap` | `CLOUDRUN_IAP` | `false` | deploy previews with IAP on; `viewers` on deploy and `cloudrun_share_preview` grant browser access |
| `-verifier-service-account` | `CLOUDRUN_VERIFIER_SERVICE_ACCOUNT` | – | with `-iap`: the Verifier's GSA email; every deploy lets it through IAP (listed in `viewers` of the result), and it is the only service account `cloudrun_share_preview` accepts |
| `-deploy-wait` | `CLOUDRUN_DEPLOY_WAIT` | `3m` | keep below the RemoteMCPServer `timeout` |

## jira-mcp (write-back, never deletes)

Bots read and search tickets and write results back to them. Every issue a
tool touches must be in one of the configured projects: keys are checked
before any call, and the fetched issue's project again (Jira follows a moved
issue to its new key). Searches are rewritten as
`project in (<allowed>) AND (<your JQL>) ORDER BY <your order>`; the JQL's
quotes and parentheses must balance, so it cannot close the parenthesis and
widen the search, and results outside the projects are dropped anyway.

| Tool | Does | readOnly | destructive | idempotent | openWorld | Always-ask |
| --- | --- | --- | --- | --- | --- | --- |
| `jira_get_issue` | summary, status, type, priority, people, labels, components, story points, estimate, description (≤16 KiB), last 20 comments, links | yes | no | yes | no | no |
| `jira_search_issues` | JQL confined to the projects; ≤50 per page; `next_page_token` | yes | no | yes | no | no |
| `jira_add_comment` | comment (≤16 KiB) with an attribution line: "Posted by <bot> (Workbench bot), directed by <person>" | no | no | no | no | no |
| `jira_link_issues` | link two issues with an allowed type (default `Duplicate`: "issue duplicates related_issue"), optional attributed comment; no-op if the link exists | no | no | yes | no | no |
| `jira_update_fields` | add/remove labels and components, story points, original estimate; an `assignee` is posted as an attributed suggestion comment unless `JIRA_ALLOW_ASSIGN=true`; no other field exists in the schema | no | yes | yes | no | **workflow change when `assignee` is set** |
| `jira_transition_issue` | apply a workflow transition by name or id (optionally only the allowed ones), optional attributed comment; lists the available ones when it does not match | no | yes | no | no | **workflow change** |

The person in the attribution is the caller's `X-User-Id` when there is one,
otherwise the `directed_by` argument; the bot is the `bot` argument or
`JIRA_BOT_NAME`. Both are caller-asserted, like `X-User-Id`, and used for
attribution only.

| Flag | Env | Default | |
| --- | --- | --- | --- |
| `-jira-url` | `JIRA_BASE_URL` | – | required |
| `-flavor` | `JIRA_FLAVOR` | `cloud` | `cloud`: basic auth with `JIRA_USER` and an API token; `datacenter`: a personal access token as bearer |
| `-user` | `JIRA_USER` | – | bot account email (cloud) |
| `-allowed-projects` | `JIRA_ALLOWED_PROJECTS` | – | required, comma list of project keys |
| `-token-file` | `JIRA_TOKEN_FILE` | `/var/run/secrets/workbench/jira/token` | mounted Secret, re-read on every call; the process exits at start if it is missing |
| `-bot-name` | `JIRA_BOT_NAME` | `Workbench` | |
| `-link-types` | `JIRA_LINK_TYPES` | `Duplicate,Relates` | |
| `-transitions` | `JIRA_ALLOWED_TRANSITIONS` | – | empty: any transition the workflow offers (each still asks) |
| `-allow-assign` | `JIRA_ALLOW_ASSIGN` | `false` | |
| `-story-points-field` | `JIRA_STORY_POINTS_FIELD` | – | e.g. `customfield_10016`; empty disables story points |

The bot account needs Browse, Add Comments, Link Issues, Edit Issues and
Transition Issues on the allowed projects, and nothing else; in particular
not Delete Issues or Delete Comments.

## browser-mcp (preview origins only)

A headless Chromium driven with chromedp, for the Verifier. Each session is
its own browser process and profile, pinned to the one origin it opened
first; the session id comes back from `browser_open_page` and goes into
every later call. Sessions live in the pod's memory, so the Deployment runs
one replica; they close after 10 idle minutes.

Two layers keep the browser on the preview:

1. **Request interception** (DevTools `Fetch` domain) in the page: a request
   to any origin other than the session's fails, and is reported under
   `blocked` in the next result. A redirect to Google sign-in therefore shows
   up as "the verifier's identity is not allowed through IAP".
2. **A dead proxy** for the whole browser, with only the allowed origin
   patterns bypassing it. This covers what interception does not see: pop-ups,
   workers and WebSockets. Downloads are refused; file inputs cannot be
   filled.

With `BROWSER_IAP_ID_TOKEN=true`, browser-mcp asks the GKE metadata server
for a Google ID token for its own service account (`wb-verifier`) and adds
it as `Authorization: Bearer` to requests to the session's origin only
(never when the app sends its own Authorization). cloudrun-mcp gives that
account IAP access on each preview (`CLOUDRUN_VERIFIER_SERVICE_ACCOUNT`).

| Tool | Does | readOnly | destructive | idempotent | openWorld | Always-ask |
| --- | --- | --- | --- | --- | --- | --- |
| `browser_open_page` | open a URL on an allowed origin; new session unless `session` is given; returns title, HTTP status, blocked requests | no | no | no | no | no |
| `browser_click_element` | click a control found by visible text (exact, then partial) or CSS selector, with a real mouse event | no | no | no | no | no |
| `browser_fill_field` | type into a field found by label/placeholder or selector; choose a `<select>` option | no | no | yes | no | no |
| `browser_read_text` | visible text of the page or an element (≤32 KiB) | yes | no | yes | no | no |
| `browser_take_screenshot` | PNG (viewport or full page, ≤4 MiB) as base64 with a `sha256:` ref; a copy in `BROWSER_ARTIFACT_DIR` if set | yes | no | yes | no | no |
| `browser_wait_for` | wait ≤30 s for text or a visible selector; `found: false` on timeout | yes | no | yes | no | no |
| `browser_set_screen_size` | emulate a `phone` (390×844, mobile, touch), `tablet` (820×1180) or `desktop` screen, or a width and height (320 to 2560); reports the layout width, sideways scrolling and a missing viewport tag | no | no | yes | no | no |
| `browser_check_accessibility` | run [axe-core](internal/browser/axe/README.md) for WCAG 2.2 A and AA (and best practices on ask) over the page or one element, in an isolated world the page's scripts cannot touch; rules broken, most serious first, ≤40, with three examples each | yes | no | yes | no | no |
| `browser_close_session` | close the browser and its profile | no | no | yes | no | no |

`browser-mcp -run steps.json -out DIR` runs the same actions from a script
(`open`, `click`, `fill`, `wait_for`, `read_text`, `screenshot`,
`set_screen_size`, `check_accessibility`) and writes `results.json` and the
screenshots, for scripted checks. Accessibility problems are findings in
the result, not a failed step. The
SandboxTemplate that ran it for the Claude-harness Verifier was retired with
that pack on 15 Dec 2026 (`agents/README.md`).

| Flag | Env | Default | |
| --- | --- | --- | --- |
| `-allowed-origins` | `BROWSER_ALLOWED_ORIGINS` | – | required; `scheme://host[:port]`, `*` within one host label, e.g. `https://wb-preview-*.europe-west1.run.app` |
| `-chrome` | `BROWSER_CHROME_PATH` | looked up | the image sets `/headless-shell/headless-shell` |
| `-no-sandbox` | `BROWSER_NO_SANDBOX` | `false` | needed in pods without user namespaces |
| `-max-sessions` | `BROWSER_MAX_SESSIONS` | `4` | |
| `-idle-timeout` | `BROWSER_IDLE_TIMEOUT` | `10m` | |
| `-action-timeout` | `BROWSER_ACTION_TIMEOUT` | `30s` | keep below the RemoteMCPServer `timeout` (90s) |
| `-iap-id-token` | `BROWSER_IAP_ID_TOKEN` | `false` | |
| `-iap-audience` | `BROWSER_IAP_AUDIENCE` | the session's origin | |
| `-artifact-dir` | `BROWSER_ARTIFACT_DIR` | – | |

The browser tests drive a real Chromium against an `httptest` app; they look
for `BROWSER_TEST_CHROME`, then Playwright's Chromium in `/opt/pw-browsers`,
then `chromium` on the PATH, and skip if there is none.

## artifactregistry-mcp (read-only)

Covers one repository, the builds repository. There is no delete tool.

| Tool | Does | readOnly | destructive | idempotent | openWorld | Always-ask |
| --- | --- | --- | --- | --- | --- | --- |
| `artifactregistry_list_images` | images (packages), newest first, paginated | yes | no | yes | no | no |
| `artifactregistry_list_tags` | tags of an image with the digest each points to | yes | no | yes | no | no |
| `artifactregistry_get_digest` | tag → `sha256:` digest and the digest-pinned `ref` to pass to `cloudrun_deploy_preview` | yes | no | yes | no | no |

An image is named by its bare name (`my-app`, `team/svc`) or by its full
reference inside the repository. Tags and digests in the image name, and
references to other repositories, are rejected.

| Flag | Env | Default |
| --- | --- | --- |
| `-project` | `AR_PROJECT` | – |
| `-location` | `AR_LOCATION` | – |
| `-repository` | `AR_REPOSITORY` | `builds` |

## build-mcp

Builds a Workbench app's container image from its GitLab project with Cloud
Build, in place of a GitLab CI pipeline that would need Google credentials.
The source is fetched through the same GitLab client as gitlab-mcp, so only
projects in the allowed group can be built; the tree at one commit is uploaded
to a staging bucket and built as a plain `docker build` of the repository
root, as a dedicated service account, into the builds repository only.
Reading build logs needs `roles/logging.viewer` for the server's own identity.

Build starts are bounded, both kinds together, by what Cloud Build reports for
the builds this server tagged, so the limits hold across restarts: at most 8
unfinished builds in all, 2 of one app, and 20 started for one app in the
last hour. A start for a commit whose build of the same kind is still running
returns that build (`already_running: true`) instead of starting another.
When Cloud Build can't be asked, nothing starts. Builds stay out of the
approval classes: bots run checks on every push, and these limits bound the
spend instead.

| Tool | Does | readOnly | destructive | idempotent | openWorld | Always-ask |
| --- | --- | --- | --- | --- | --- | --- |
| `build_start_image` | resolve ref → commit, upload the tree, start the build; returns `build_id` and the `<repo>/<project>:<commit12>` tag | no | no | no | no | no |
| `build_run_checks` | the project's CI checks at a commit, one Cloud Build step each: `uv sync`, `ruff check`, `ruff format --check`, `pytest` for a uv project; `npm ci`, `npm run check`, `npm test` for an npm project; no image | no | no | no | no | no |
| `build_get_status` | status of a Workbench build (tagged `workbench`; others are refused); on an image build's SUCCESS the digest-pinned `image_ref` for `cloudrun_deploy_preview`; for a finished check run or any failure, `output` (the end of the log, from Cloud Logging) and `failed_step` | yes | no | yes | no | no |

| Flag | Env | Default |
| --- | --- | --- |
| `-gitlab-url`, `-allowed-group`, `-template-group`, `-token-file` | as gitlab-mcp | |
| `-project` | `BUILD_PROJECT` | – |
| `-location` | `BUILD_LOCATION` | – |
| `-repository` | `BUILD_REPOSITORY` | `builds` |
| `-bucket` | `BUILD_BUCKET` | – |
| `-service-account` | `BUILD_SERVICE_ACCOUNT` | – |
| `-max-active` | `BUILD_MAX_ACTIVE` | `8` |
| `-max-active-per-app` | `BUILD_MAX_ACTIVE_PER_APP` | `2` |
| `-max-per-hour-per-app` | `BUILD_MAX_PER_HOUR_PER_APP` | `20` |

## bigquery-mcp

All jobs run, and are billed, in one configured project and location.

| Tool | Does | readOnly | destructive | idempotent | openWorld | Always-ask |
| --- | --- | --- | --- | --- | --- | --- |
| `bigquery_list_datasets` | datasets in the project, paginated | yes | no | yes | no | no |
| `bigquery_list_tables` | tables/views of a dataset, paginated | yes | no | yes | no | no |
| `bigquery_get_schema` | flattened columns (≤500), rows, bytes, partitioning | yes | no | yes | no | no |
| `bigquery_dry_run_query` | statement type, bytes estimate, whether it fits the cap and would be accepted by `run_query`, referenced tables | yes | no | yes | yes | no |
| `bigquery_run_query` | single read-only SELECT; `maximumBytesBilled` cap; ≤ `max-rows` rows, 2 000-byte cells, 256 KiB total; labels `wb-requester` | yes | no | yes | yes | no |
| `bigquery_create_dataset` | dataset `<prefix>…` in the configured location, labels `wb-managed`/`wb-requester`, optional default table expiration | no | no | no | no | **new spend** |
| `bigquery_delete_table` | delete a table, only from `<prefix>` datasets; no `$` decorators | no | yes | yes | no | **data deletion** |

`bigquery_run_query` rejects DML, DDL and scripts in three layers:
1. **Lexical check** (`CheckReadOnly`). String literals, comments and
   backtick-quoted identifiers are skipped. The statement must start with
   `SELECT`, `WITH` or `(`, contain at most one trailing `;`, and contain none
   of these keywords:
   `INSERT UPDATE DELETE MERGE TRUNCATE CREATE DROP ALTER UNDROP RENAME GRANT REVOKE EXPORT LOAD COPY CALL EXECUTE IMMEDIATE DECLARE SET BEGIN COMMIT ROLLBACK TRANSACTION ASSERT RAISE LOOP WHILE`.
   A column with one of these names must be backtick-quoted.
2. **Dry run.** BigQuery must report `statementType == "SELECT"`, and the
   estimated bytes must fit the cap. This check is authoritative.
3. **Job cap.** The job runs with `maximumBytesBilled` set, so BigQuery
   enforces the cap itself.

| Flag | Env | Default |
| --- | --- | --- |
| `-project` | `BQ_PROJECT` | – |
| `-location` | `BQ_LOCATION` | – |
| `-max-bytes-billed` | `BQ_MAX_BYTES_BILLED` | `1073741824` (1 GiB) |
| `-max-rows` | `BQ_MAX_ROWS` | `200` |
| `-dataset-prefix` | `BQ_DATASET_PREFIX` | `wb_` |
| `-query-timeout` | `BQ_QUERY_TIMEOUT` | `60s` |

## Common flags

| Flag | Env | Default |
| --- | --- | --- |
| `-listen` | `LISTEN_ADDR` | `:8080` |
| `-require-requester` | `REQUIRE_REQUESTER` | `false` |
| `-log-level` | `LOG_LEVEL` | `info` |

## Credentials and Google IAM

The Google servers use Application Default Credentials. In GKE that is
Workload Identity, and each server's Kubernetes ServiceAccount is annotated
with its own Google service account. Suggested least-privilege grants:

| GSA | Grants |
| --- | --- |
| `wb-cloudrun-mcp` | On the **preview project only**: `roles/run.admin`, needed for `setIamPolicy` on services (or a custom role with `run.services.{get,create,update,delete,getIamPolicy,setIamPolicy}`, `run.revisions.list`, `run.operations.get`); `roles/logging.viewer`; `roles/iam.serviceAccountUser` on the preview runtime SA. Nothing on production. |
| `wb-artifactregistry-mcp` | `roles/artifactregistry.reader` on the builds repository |
| `wb-bigquery-mcp` | `roles/bigquery.jobUser` and `roles/bigquery.user` on the data project. With `bigquery.user` it owns the datasets it creates, so it can delete tables only there. Add `roles/bigquery.dataViewer` on the source datasets agents may read. |
| `wb-verifier` (browser-mcp) | No project role. `roles/iap.httpsResourceAccessor` on each preview's IAP resource, which cloudrun-mcp grants on deploy (`CLOUDRUN_VERIFIER_SERVICE_ACCOUNT`); see `deploy/gcp/README.md`, "Letting the Verifier through IAP". |

The preview project's Cloud Run service agent also needs
`roles/artifactregistry.reader` on the builds repository so it can pull
images.

The GitLab token lives in the Secret `gitlab-mcp-token` (key `token`), mounted
read-only at `/var/run/secrets/workbench/gitlab/token`. Create it out of band:
```sh
kubectl -n workbench-tools create secret generic gitlab-mcp-token --from-file=token=./token
```

The Jira token lives likewise in `jira-mcp-token` (key `token`), mounted at
`/var/run/secrets/workbench/jira/token`.

## Build and deploy

```sh
# one image per server
for s in gitlab-mcp cloudrun-mcp artifactregistry-mcp bigquery-mcp jira-mcp; do
  docker build --build-arg SERVER=$s --build-arg VERSION=$(git rev-parse --short HEAD) \
    -t REGISTRY/workbench/$s:TAG tools/
done
# browser-mcp carries Chromium: a different final stage
docker build --build-arg SERVER=browser-mcp --target browser -t REGISTRY/workbench/browser-mcp:TAG tools/
kubectl apply -k tools/deploy   # after replacing REGISTRY and WB_* placeholders (use an overlay)
gcloud iam service-accounts add-iam-policy-binding wb-cloudrun-mcp@WB_PLATFORM_PROJECT.iam.gserviceaccount.com \
  --role roles/iam.workloadIdentityUser \
  --member "serviceAccount:WB_PLATFORM_PROJECT.svc.id.goog[workbench-tools/cloudrun-mcp]"   # likewise for the others
```

For each server, `deploy/<server>.yaml` contains:
- a ServiceAccount (with the Workload Identity annotation for the Google
  servers);
- a Deployment: 2 replicas, distroless nonroot, read-only root filesystem, all
  capabilities dropped, `/healthz` probes;
- a ClusterIP Service on port 8080;
- a kagent `RemoteMCPServer` (`api.kagent.dev/v1alpha3`):

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: RemoteMCPServer
metadata: {name: cloudrun-mcp, namespace: workbench-tools}
spec:
  description: "Workbench Cloud Run PREVIEW deployments ..."
  protocol: STREAMABLE_HTTP
  url: http://cloudrun-mcp.workbench-tools.svc.cluster.local:8080/mcp
  timeout: 300s            # deploy waits up to CLOUDRUN_DEPLOY_WAIT (3m)
  allowedNamespaces:
    from: Selector
    selector: {matchLabels: {workbench.dev/builder-agents: "true"}}
```

The RemoteMCPServer `timeout` values are: gitlab 60s, cloudrun 300s,
artifactregistry 30s, bigquery 120s, jira 30s, browser 90s. Agent namespaces opt in with the label
`workbench.dev/builder-agents=true`. An AgentTemplate binds the tools across
namespaces. kagent's `MCPToolBinding` has `tools` and `requireApproval`, so the
always-ask tools can be split into their own approval-gated binding:

```yaml
spec:
  tools:
    - mcp:
        server: {kind: RemoteMCPServer, name: cloudrun-mcp, namespace: workbench-tools}
        tools: [cloudrun_get_service, cloudrun_list_revisions, cloudrun_read_logs, cloudrun_deploy_preview]
    - mcp:
        server: {kind: RemoteMCPServer, name: cloudrun-mcp, namespace: workbench-tools}
        tools: [cloudrun_delete_preview_service, cloudrun_set_iam_invoker]
        requireApproval: true
```

kagent cannot approve per argument. So with a binding like the one above,
`cloudrun_deploy_preview` with `allow_create: true` is gated only by
Workbench's own policy. Otherwise put `cloudrun_deploy_preview` in the
approval binding.

## Caller identity

kagent sends `X-User-Id` to MCP servers only from the Go kagent runtime with
`runtime.token_propagation.enabled=true` (`go/adk/pkg/mcp/registry.go`).
Claude and Codex harnesses may not forward it. In that case the requester is
`unknown`. The manifests ship with `REQUIRE_REQUESTER=false` for that reason.
Set it to `"true"` once identity is forwarded.

An alternative is a per-user or per-app RemoteMCPServer whose `headersFrom`
holds a literal `X-User-Id` value set by Workbench. kagent allows that for
literal headers; credential-injection rules apply only to Secret-backed ones.

Workbench does that for the crew: its copy of each RemoteMCPServer in a
crew's namespace (server/internal/crew, `WithCrewHeader`) sends a literal
`X-Workbench-Crew: <crew slug>`, so every call from that crew's bots says
which crew it is for. The servers log it with `crew` (and `bot`, from
`X-Workbench-Bot` when a caller sends it) and gitlab-mcp names them in its
comment footer. Like `X-User-Id` they are asserted by the caller:
attribution and naming checks only, never authorization.

## Tests

```sh
cd tools && go build ./... && go vet ./... && go test ./...
```

The tests run a real MCP client against each server over Streamable HTTP
(`mcpxtest.Connect`). Each upstream API is an `httptest` fake behind the
`httpx.Doer` interface. They cover:
- tool lists, annotations and output schemas;
- input validation, and that invalid input never reaches the API;
- GitLab group enforcement, including redirects out of the group;
- preview-only enforcement: every recorded Cloud Run or Logging request must
  target the preview project and region, `project`/`region` arguments are
  rejected, and the production-project guard holds;
- the `allow_create` gate and the unmanaged-service refusal;
- DML/DDL rejection at the lexical layer and at the dry-run layer, and the
  bytes cap;
- secret redaction (a fake GitLab echoes the token back in its error);
- pagination, output bounds, and IAM add/remove/no-op;
- Jira project confinement, JQL scoping, attribution, the field allowlist, assignee suggestion and transitions against a fake Jira;
- the browser against a real headless Chromium and an `httptest` app: a walkthrough, origin pinning and blocking, the IAP token only to the app, and scripts;
- that the `policy` catalog matches the servers and their annotations.
