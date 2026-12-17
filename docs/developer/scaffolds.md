# Scaffolds: the golden-path templates

This page is for engineers who change the app and connector templates in [`scaffolds/`](../../scaffolds), or who need to know how the builder agents use them. It covers what each scaffold is, the contract every scaffold keeps, how scaffolds reach GitLab and the agents, the shared stylesheet, and how to change a scaffold safely. The fuller reference for each scaffold is its own `README.md` and `IAM.md`, and [`scaffolds/README.md`](../../scaffolds/README.md).

## What the scaffolds are

Every app and every connector the builder agents make starts as a copy of exactly one scaffold. Each is a complete, minimal project that runs and passes its tests as is.

| Scaffold | Deliverable | Stack | For | Not for |
| --- | --- | --- | --- | --- |
| [`python-fastapi-cloudrun`](../../scaffolds/python-fastapi-cloudrun) | app on Cloud Run | Python 3.12+, uv, FastAPI, Jinja2, HTMX (vendored) | Forms, trackers, request queues; replacing a spreadsheet or an email thread | Charts over BigQuery; very interactive UIs |
| [`streamlit-bigquery`](../../scaffolds/streamlit-bigquery) | app on Cloud Run | Python 3.12+, uv, Streamlit, `google-cloud-bigquery`, pandas | Charts, tables and filters over data already in BigQuery | Writing data, multi-step workflows |
| [`node-react-cloudrun`](../../scaffolds/node-react-cloudrun) | app on Cloud Run | Node 22+, npm, Express 5 API, React 19 SPA built with Vite | Rich interactive UIs (inline editing, drag and drop) | Simple forms (more code to maintain) |
| [`python-mcp-server`](../../scaffolds/python-mcp-server) | connector (`deliverable: connector` in `scaffold.yaml`) | Python 3.12+, uv, MCP Python SDK, Starlette, httpx | An MCP server giving agents a few named tools over one other system's HTTP API | A page for people; systems with no API |

When two fit, prefer the one with less code (`python-fastapi-cloudrun` before `node-react-cloudrun`). The `whenToUse` and `whenNotToUse` lists in each `scaffold.yaml` are what the agents read.

State: `python-fastapi-cloudrun` ships an in-memory store and a built-in `FirestoreStore`, picked by `APP_STORE` or `DEFAULT_STORE` in [`app/store.py`](../../scaffolds/python-fastapi-cloudrun/app/store.py). `streamlit-bigquery` reads BigQuery only, with `maximum_bytes_billed` on every query. `node-react-cloudrun` has an in-memory store behind a small interface. The connector holds no state.

## The contract every scaffold keeps

From [`scaffolds/README.md`](../../scaffolds/README.md) "The shared contract", checked against each scaffold's files:

| Part | What |
| --- | --- |
| `scaffold.yaml` | Manifest (`apiVersion: workbench.dev/v1`, `kind: Scaffold`): `name`, `description`, `whenToUse`, `whenNotToUse`, `language`, `runtime`, `ports`, `healthCheck`, `identity`, `commands`, `rename` (the placeholder and the exact files that hold it), `requiredApis`, `runtimeServiceAccount`, and for some `state` or `mcp` |
| `Makefile` | The same verbs everywhere: `make install`, `make test`, `make lint`, `make run` |
| Health endpoint | No dependencies, no sign-in: `/healthz` (Streamlit: `/_stcore/health`) |
| Identity (apps) | On Cloud Run, the user's email from the verified `X-Goog-IAP-JWT-Assertion`, audience from `IAP_AUDIENCE` or the service's own from the metadata server; with neither, every request is refused. The plain header and `LOCAL_DEV_USER` work only off Cloud Run (`K_SERVICE` unset). See [`app/identity.py`](../../scaffolds/python-fastapi-cloudrun/app/identity.py) |
| Identity (connector) | None: agents call it inside the crew's namespace; identifying headers go to the log only |
| Logging | One JSON object per stdout line with `severity`, `message`, `time`, `httpRequest` and the Cloud Logging trace field. No request bodies or personal data |
| Security headers | CSP `default-src 'self'`, `nosniff`, `X-Frame-Options: DENY` (web scaffolds); XSRF on and error details hidden (Streamlit) |
| `Dockerfile` | Multi-stage, locked dependencies only (`uv sync --frozen`, `npm ci`), non-root, listens on `$PORT` |
| `.gitlab-ci.yml` | `test` then `build`, credentials from GitLab's Google Cloud IAM integration (Workload Identity Federation), no JSON keys, and no deploy job |
| `IAM.md` | The runtime service account and least-privilege roles per feature, who may open the app, who may deploy where |
| Tests | Pass on a fresh checkout with no cloud credentials |

The connector differs in a few places: tools are declared `read_tool` or `write_tool`, and write tools are served only when `CONNECTOR_ALLOW_WRITES=true`; the upstream is one https base URL with relative paths, no redirects, a timeout and a 1 MiB answer limit; the credential is a crew secret mounted as a file (`UPSTREAM_TOKEN_FILE`); [`connector.yaml`](../../scaffolds/python-mcp-server/connector.yaml) lists the tools, hosts and credential name for the Library and the deploy approver, and a test keeps it in step with the code.

## How the scaffolds reach the agents

```
scaffolds/<name>  --(up.sh gitlab-setup: deploy/gitlab/setup.py)-->  GitLab <group>/templates/<name>
                                                                          |
                     builder: gitlab_list_templates, gitlab_create_project (forks the template)
                                                                          v
                                                         GitLab <group>/apps/<app name>
```

1. **Publishing.** `up.sh gitlab-setup` (`phase_gitlab_setup` in [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh)) runs [`deploy/gitlab/setup.py`](../../deploy/gitlab/setup.py). It creates `<group>/apps`, `<group>/templates` and `<group>/crews-gitops` if missing, and publishes every git-tracked file of each directory under `scaffolds/` that has a `scaffold.yaml` to its own template project, in one commit on `main`. A template that already has commits is left alone. `up.sh gitlab-republish` passes `--republish`, which replaces the files in one new commit. `_shared/` has no `scaffold.yaml`, so it is never published. The group defaults to `GITLAB_GROUP=thehaymaker-workbench`.
2. **Creating an app.** The builder agent ([`deploy/agents/builder-gemini.md`](../../deploy/agents/builder-gemini.md), step 2) calls `gitlab_list_templates`, then `gitlab_create_project` with the plan's template name. gitlab-mcp forks the template into the apps group ([`tools/internal/gitlab/tools.go`](../../tools/internal/gitlab/tools.go)); the fork is asynchronous, so the builder waits for `import_status` "finished". It then reads `scaffold.yaml` and `README.md`, renames the placeholder (`workbench-app`) in exactly the files `rename.files` lists, commits `PLAN.md`, and registers the app with `workbench_register_app` (`scaffold` = the template name).
3. **Building.** The builder keeps the template's structure, framework, Dockerfile, health check and tests, and changes the app one phase at a time with tests. Images are built through build-mcp (Cloud Build), and test versions deployed through cloudrun-mcp as `wb-preview-<app>`; production only after an approval (see [ADR 0002](../adr/0002-approvals.md) and [ADR 0006](../adr/0006-agent-roster.md)).
4. **Repairing.** `gitlab_restore_from_template` puts files (lockfiles, Dockerfile, Makefile, CI file, `pyproject.toml` or `package.json`) back as they are in the template the project was forked from.
5. **Connectors.** The connector builder ([`deploy/agents/connector-builder-gemini.md`](../../deploy/agents/connector-builder-gemini.md)) uses `python-mcp-server` the same way (placeholder `workbench-connector`). A connector is not registered as an app and has no Cloud Run preview; its image is built by its own GitLab CI, which `up.sh connector-ci` sets up (`phase_connector_ci`, [`deploy/gitlab/connector_ci.py`](../../deploy/gitlab/connector_ci.py)).
6. **Sample project.** `up.sh gitlab-sample` creates `<group>/apps/workbench-sample` from `python-fastapi-cloudrun` with labels, milestones and issues ([`deploy/gitlab/sample.py`](../../deploy/gitlab/sample.py)).

The skills that teach agents to use scaffolds are in [`agents/skills/skills`](../../agents/skills/skills): `using-scaffolds`, `building-internal-apps`, `building-mcp-servers`, `designing-app-screens`, `working-with-bigquery-data`. Note that `using-scaffolds` still describes copying from `$WORKBENCH_SCAFFOLDS_DIR`, a directory nothing in the repository sets; the builder's own prompt uses the GitLab template flow above.

## The shared stylesheet

[`scaffolds/_shared/workbench-app.css`](../../scaffolds/_shared/workbench-app.css) is the starter look, built on the web app's design tokens ([`web/src/styles/tokens.css`](../../web/src/styles/tokens.css)). Because an app is a copy of one scaffold directory, the file is vendored into each web scaffold:

| Scaffold | Vendored copy | The app's own layer |
| --- | --- | --- |
| `python-fastapi-cloudrun` | `app/static/workbench-app.css` | `app/static/app.css` |
| `node-react-cloudrun` | `web/src/workbench-app.css` | `web/src/app.css` |
| `streamlit-bigquery` | none: the same colours and fonts are in `.streamlit/config.toml` `[theme]` | |

The CI `API contract` job fails if a copy differs from `_shared`. To change the look, edit `_shared`, check contrast of any colour you touch, and copy it over:

```sh
cp scaffolds/_shared/workbench-app.css scaffolds/python-fastapi-cloudrun/app/static/
cp scaffolds/_shared/workbench-app.css scaffolds/node-react-cloudrun/web/src/
```

Apps never edit their copy; their rules go in `app.css`.

## Changing a scaffold

1. Work in the scaffold directory and keep its tests green:

   ```sh
   cd scaffolds/<name>
   make install
   make test
   make lint
   make run      # local run; apps sign you in as LOCAL_DEV_USER
   ```

   CI runs `make lint test` for all four ([`.github/workflows/ci.yaml`](../../.github/workflows/ci.yaml) `scaffolds` job).
2. Keep `scaffold.yaml` true: if you add a file holding the placeholder name, add it to `rename.files`. Never put the placeholder in the package name in `pyproject.toml` or `package.json`; the lockfile records it, and the agents cannot regenerate a lockfile.
3. Refresh the lockfile yourself if you change dependencies (`uv lock`, `npm install`) and commit it. Agents only ever install with `--frozen` or `npm ci`.
4. For the connector, keep `connector.yaml` in step with the tools (a test checks it).
5. If you change what the agents should do with a scaffold, update the skills above and, if needed, the builder prompts in [`deploy/agents/`](../../deploy/agents).
6. After merge and deploy, existing template projects in GitLab keep their old files until someone runs `up.sh gitlab-republish` (see [../platform/deploy-pipeline.md](../platform/deploy-pipeline.md)). Apps already forked keep their own copy; nothing updates them.
