# Golden-path scaffolds

Three complete, minimal app templates the Workbench builder starts every app
from, and one for connectors (MCP servers). Each is runnable and tested as-is, and each carries the same platform
contract so every app built from it is deployable, observable and reviewable
the same way. `deploy/gcp/up.sh gitlab-setup` publishes them as templates in
GitLab, and the builder creates each app's project from one of them.

## Which one

| | `python-fastapi-cloudrun` | `streamlit-bigquery` | `node-react-cloudrun` |
| --- | --- | --- | --- |
| **Build this when the app...** | collects input, tracks a process, replaces a spreadsheet or an email thread | shows charts, tables and filters over data already in BigQuery | needs a rich interactive UI (inline editing, drag-and-drop, many live controls) |
| **Not for** | charts over BigQuery; very interactive UIs | writing data, multi-step workflows, public pages | simple forms (more code to maintain than the Python path) |
| **Stack** | FastAPI, Jinja2 templates, HTMX 2 (vendored) | Streamlit, google-cloud-bigquery, pandas | Express 5 API + React 19 SPA (Vite) |
| **Language / tooling** | Python ≥3.12, uv | Python ≥3.12, uv | Node ≥22, npm |
| **Port / health** | `$PORT` (8080) / `GET /healthz` | `$PORT` (8080) / `GET /_stcore/health` | `$PORT` (8080) / `GET /healthz` |
| **Identity** | IAP JWT, always verified on Cloud Run (audience from `IAP_AUDIENCE` or the metadata server); plain header only off Cloud Run | same, via `st.context.headers` | same, server-side (`google-auth-library`) |
| **Data** | in-memory store behind a small interface (swap for Firestore) | read-only BigQuery via `QueryRunner` | in-memory store behind a small interface |
| **Cost guard** | - | `maximum_bytes_billed` on every query (default 1 GiB), free dry-run first, job labels | - |
| **Runtime SA roles** | none by default | `bigquery.jobUser` (billing project) + `bigquery.dataViewer` (datasets read) | none by default |
| **Cloud Run notes** | defaults | session affinity on, 3600 s timeout (websocket) | defaults |
| **Look** | `workbench-app.css` + a small `app.css` | `[theme]` in `.streamlit/config.toml` | `workbench-app.css` + a small `app.css` |
| **Tests** | 35 pytest (routes and page states, stores, IAP identity, logging) | 17 pytest (query guard rails with a fake client, Streamlit `AppTest`, identity) | 28 vitest (supertest API, React states with jsdom, logger); ESLint with React, hooks and jsx-a11y rules |
| **Relative maintenance** | lowest | low | highest |

When two fit, prefer the left-most.

## Connectors: `python-mcp-server`

Not an app for people: a connector, an MCP server that gives Workbench agents
a few named tools over one other system's HTTP API. Build it when agents need
to look something up (or, if asked by name, change something) in a system that
has an API.

| | `python-mcp-server` |
| --- | --- |
| **Stack** | MCP Python SDK 2 (`MCPServer`), Starlette, httpx |
| **Language / tooling** | Python ≥3.12, uv |
| **Port / health / MCP** | `$PORT` (8080) / `GET /healthz` / Streamable HTTP at `/mcp`, stateless |
| **Read-only by default** | tools are declared with `read_tool` or `write_tool`; write tools are served only when `CONNECTOR_ALLOW_WRITES=true`, and `Upstream.send` refuses too |
| **The other system** | one https base URL; relative paths only, no redirects, a timeout and a 1 MiB answer limit |
| **Credential** | a crew secret mounted as a file (`UPSTREAM_TOKEN_FILE`), read on every call; never in code, chat or logs |
| **`connector.yaml`** | the tools, which only read, the hosts called and the credential's name, for the Library and the deploy approver; a test keeps it in step with the code |
| **Identity** | none: agents call it inside the crew's namespace. `X-User-Id`, `X-Workbench-Crew` and `X-Workbench-Bot` go to the log only |
| **Runs on** | the crew's namespace in the cluster, not Cloud Run; no IAP |
| **Tests** | 51 pytest (tools through an in-memory MCP client, the HTTP endpoint, the read-only contract, the upstream guard rails with a fake, logging). Only `tests/test_tools.py` and the fake in `tests/conftest.py` change with the tools |

It keeps the shared contract below except where a connector differs: no IAP
identity and no browser security headers (nothing is served to a browser), and
`IAM.md` covers what the connector may reach and who may call it.

## The shared contract

Every scaffold has:

- **`scaffold.yaml`** - machine-readable manifest: `name`, `description`,
  `whenToUse` / `whenNotToUse`, `language`, `runtime`, `ports`, `healthCheck`,
  `identity`, `commands` (install/test/run/lint), `rename` (placeholder
  `workbench-app` and the files that contain it), `requiredApis`,
  `runtimeServiceAccount` roles.
- **`Makefile`** - `make install | test | lint | run`, identical verbs across
  stacks, so the builder never needs stack-specific knowledge to verify.
- **Health endpoint** - liveness with no dependencies and no sign-in.
- **IAP identity** - on Cloud Run, the signed-in user's email from the verified
  `X-Goog-IAP-JWT-Assertion`, with `IAP_AUDIENCE` as the audience or, unset, the
  service's own from the metadata server; with neither, every request is
  refused. The plain `X-Goog-Authenticated-User-Email` header and
  `LOCAL_DEV_USER` work only off Cloud Run (`K_SERVICE` unset).
- **Structured logging** - one JSON object per stdout line with `severity`,
  `message`, `time`, request `httpRequest` fields and
  `logging.googleapis.com/trace` (from `X-Cloud-Trace-Context` or `traceparent`
  when `GOOGLE_CLOUD_PROJECT` is set), so Cloud Logging parses levels and
  groups a request's lines. No request bodies or personal data in logs.
- **Security headers** - CSP `default-src 'self'` (no inline scripts, no CDNs),
  `nosniff`, `X-Frame-Options: DENY` (web scaffolds); XSRF on and error details
  hidden (Streamlit).
- **The starter look** - one stylesheet, `_shared/workbench-app.css` (below),
  and a starter screen that shows the states every screen needs: loading,
  empty with a next step, an error with a way forward, input refused in
  plain words next to its field, and a busy indicator while saving.
- **`Dockerfile`** - multi-stage, locked dependencies only (`uv sync --frozen`
  / `npm ci`), non-root user, listens on `$PORT`.
- **`.gitlab-ci.yml`** - `test` (lint + tests with JUnit report) then
  `build-image` (Cloud Build → Artifact Registry
  `$GCP_REGION-docker.pkg.dev/$GCP_PROJECT_ID/$AR_REPOSITORY/$CI_PROJECT_NAME:$CI_COMMIT_SHA`,
  digest exported as `IMAGE_REF` dotenv). Credentials come from GitLab's Google
  Cloud IAM integration (`identity: google_cloud`, Workload Identity
  Federation) - no JSON keys. **No deploy job**: previews are deployed by the
  builder through `cloudrun-mcp`; production only by Workbench after approval.
- **`IAM.md`** - dedicated runtime service account `app-<name>@`, least
  privilege per feature, who may open the app (IAP), who may deploy where.
- **Tests that pass** on a fresh checkout with no cloud credentials.

## `_shared`: the starter stylesheet

`_shared/workbench-app.css` is the look every app starts with: a small,
dependency-free stylesheet built on Workbench's own design tokens
(`../web/src/styles/tokens.css`). Plain HTML already looks right with it, and
a few classes cover the page shell, buttons, forms, tables, rows, badges,
cards and the loading / empty / error / busy states; the comment at its top
lists them. It follows the device's light or dark setting, wraps cleanly at
390px, keeps form text at 16px and touch targets at 44px, respects reduced
motion, and every text colour meets WCAG AA (4.5:1) on the backgrounds it is
used on in both schemes.

`_shared` is not a scaffold (it has no `scaffold.yaml`, so nothing publishes
or offers it). Because an app is a copy of one scaffold directory, the file is
vendored into each web scaffold, and CI (`cmp` in `.github/workflows/ci.yaml`)
fails when a copy differs:

| Scaffold | Copy | App's own layer (loads after it) |
| --- | --- | --- |
| `python-fastapi-cloudrun` | `app/static/workbench-app.css` | `app/static/app.css` |
| `node-react-cloudrun` | `web/src/workbench-app.css` | `web/src/app.css` |
| `streamlit-bigquery` | none: the same colours, radius and font stack as `[theme]` in `.streamlit/config.toml` | - |

To change the look, edit `_shared/workbench-app.css`, check the contrast of
any colour you touch, and copy it over both vendored files:

```sh
cp scaffolds/_shared/workbench-app.css scaffolds/python-fastapi-cloudrun/app/static/
cp scaffolds/_shared/workbench-app.css scaffolds/node-react-cloudrun/web/src/
```

Apps never edit their copy; their own rules go in `app.css`. The builder's
`designing-app-screens` skill (`../agents/skills`) says how to design screens
with it.

## Verified locally

| Scaffold | Command | Result |
| --- | --- | --- |
| python-fastapi-cloudrun | `make test`, `make lint`, uvicorn smoke run (`/healthz`, 401 without IAP, POST with IAP header, JSON log lines with trace) | 35 passed; ruff clean |
| streamlit-bigquery | `make test`, `make lint`, `streamlit run` smoke (`/_stcore/health` = ok; the theme applies in light and dark) | 17 passed; ruff clean |
| node-react-cloudrun | `make test`, `npm run check` (ESLint, server syntax check, production build), `node server/index.js` smoke (`/healthz`, `/api/me`, SPA) | 28 passed; ESLint clean; build ok |
| python-mcp-server | `make test`, `make lint`, uvicorn smoke run (`/healthz`; `tools/list` and a tool call from the SDK's client over HTTP, in both its current and legacy protocol modes) | 51 passed; ruff clean |

Both web scaffolds were also driven in Chromium at 1440x900 and 390x844, in
light and dark (add three items, mark one done, submit an empty name): no
horizontal scrolling, no console errors, and axe-core reports no WCAG 2 A/AA
or 2.2 AA violations.

Also verified: renaming the placeholder (`using-scaffolds` skill steps) and
refreshing the lockfile keeps the suites green. Not verified here: Docker
image builds (no daemon available), CI on a GitLab runner, and the BigQuery /
IAP paths against real Google services (covered by fakes in tests).
