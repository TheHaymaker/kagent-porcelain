# Local development

This page is for engineers setting up a working dev loop on this repository: the tools and versions you need, how to build and check the server, run the database tests, run the web app in mock mode or against a running server, regenerate API code, lint and format each language, and reproduce every CI job on your machine. It ends with problems people hit and how the repo handles them. For how changes are proposed and merged, see [contributing.md](contributing.md).

## Contents

- [Prerequisites](#prerequisites)
- [Clone](#clone)
- [The server: build, check the configuration, run tests](#the-server-build-check-the-configuration-run-tests)
- [Database tests](#database-tests)
- [The tool servers](#the-tool-servers)
- [The web app](#the-web-app)
- [Regenerate API code after a proto change](#regenerate-api-code-after-a-proto-change)
- [Lint and format](#lint-and-format)
- [What CI runs, and how to run each job locally](#what-ci-runs-and-how-to-run-each-job-locally)
- [Common local problems](#common-local-problems)

## Prerequisites

Versions come from the files named; where nothing pins a version, the table says so.

| Tool | Version | Source of truth | Needed for |
| --- | --- | --- | --- |
| Go | 1.27.3 for `server/`, 1.26.0 for `tools/` (`GOTOOLCHAIN=auto` fetches what a module asks for) | `go` line in [`server/go.mod`](../../server/go.mod) and [`tools/go.mod`](../../tools/go.mod); CI uses `go-version-file` | Server, CLI, tool servers |
| Node and npm | Node 22.12 or later | `engines` in [`web/package.json`](../../web/package.json); CI uses Node 22; the web image uses `node:22-alpine` | Web app, `node-react-cloudrun` scaffold, `protoc-gen-es` |
| PostgreSQL with pgvector | PostgreSQL 16 with the `vector` extension available | CI service image `pgvector/pgvector:pg16` in [`.github/workflows/ci.yaml`](../../.github/workflows/ci.yaml) | Database tests (Lessons need pgvector, ADR 0011) |
| `psql` | any recent | CI grants check | Reproducing the grants check |
| buf | not pinned in the repo; CI uses `bufbuild/buf-action@v1` (latest buf) | [`buf.yaml`](../../buf.yaml), [`buf.gen.yaml`](../../buf.gen.yaml) | Proto lint, breaking check, code generation |
| `protoc-gen-go` | v1.36.12 | header of generated files in `server/gen` | `buf generate` |
| `protoc-gen-go-grpc` | v1.6.2 | header of generated `*_grpc.pb.go` files | `buf generate` |
| `protoc-gen-es` | 2.17.0 | `web/package.json` devDependency (installed by `npm ci` into `web/node_modules/.bin`) | `buf generate`, `npm run gen` |
| Python | 3.12 | CI `setup-python` for the model gateway; scaffolds' `pyproject.toml` (`>=3.12`) | Model gateway tests, Python scaffolds, `deploy/gitlab` tests |
| uv | not pinned; CI uses `astral-sh/setup-uv@v5` | scaffolds' `Makefile` (`uv sync --frozen`) | Python scaffolds |
| Helm | not pinned; CI uses `azure/setup-helm@v4` | CI `Helm` job | Chart lint and render |
| kubectl | any with `kustomize` built in | CI `Kustomizations render` step | Kustomize render checks |
| Docker | any | CI `Tool image` jobs | Building images locally |
| Playwright Chromium | from `@playwright/test` (`npx playwright install chromium`) | `web/package.json` | Web browser tests |

The root [`README.md`](../../README.md) "Develop" section is a shorter version of this list.

## Clone

```sh
git clone <this repository's URL> kagent-porcelain
cd kagent-porcelain
git checkout ccr-e02e5fe5-8sc5bp   # the default branch everything merges into
```

The repository is public. Never commit secrets, tokens, people's email addresses or allowlist entries (see [contributing.md](contributing.md#what-must-never-be-committed)). Local secrets go under `deploy/gcp/.state/` or `.env`, both in [`.gitignore`](../../.gitignore).

## The server: build, check the configuration, run tests

The server is kagent's controller with Workbench compiled in (`server/cmd/workbench` calls kagent's `app.Run`, [ADR 0001](../adr/0001-embed-kagent.md)). It needs a Kubernetes API, kagent's database and its other dependencies to serve, and the repository documents no way to run it outside a cluster. The local loop is: build, validate the configuration, and run the tests. To exercise a real server, use a deployed one (see [Against a deployed server](#against-a-deployed-server)).

```sh
cd server
go build ./...
go build -o bin/workbench ./cmd/workbench
go vet ./...
go test -race ./...            # database tests skip unless WORKBENCH_TEST_DATABASE_URL is set
```

### Validate the configuration (`--check-config`)

The server takes two files ([`server/cmd/workbench/main.go`](../../server/cmd/workbench/main.go), `main` and `run`):

| Flag | Default | What |
| --- | --- | --- |
| `--config` | `/etc/kagent/controller.yaml` | kagent's controller configuration, as kagent documents it. Example: [`deploy/controller.example.yaml`](../../deploy/controller.example.yaml) |
| `--workbench-config` | `/etc/workbench/workbench.yaml` | Workbench's configuration. Example: [`deploy/workbench.example.yaml`](../../deploy/workbench.example.yaml) |
| `--check-config` | false | Load and validate both files, then exit |

The one-off admin flags (`--check-integration-access`, `--add-bot-tools`, `--set-bot-status`, `--add-crew-tools`) run a single task against the configured database and exit; read their help text in `main.go` before using them.

`--check-config` resolves the file paths in the kagent configuration relative to the file, so give it the secret files it names. This is exactly what CI does:

```sh
cd server && go build -o bin/workbench ./cmd/workbench && cd ..
mkdir -p /tmp/smoke/secrets && cd /tmp/smoke
cp "$OLDPWD/deploy/controller.example.yaml" controller.yaml
cp "$OLDPWD/deploy/workbench.example.yaml" workbench.yaml
echo "postgres://postgres:postgres@localhost:5432/workbench_test?sslmode=disable" \
  | tee secrets/database-owner-url > secrets/database-readwrite-url
openssl genpkey -algorithm ED25519 -out secrets/push-private-key.pem
"$OLDPWD/server/bin/workbench" --config controller.yaml --workbench-config workbench.yaml --check-config
```

Run it whenever you change [`server/internal/config`](../../server/internal/config) or either example file.

### Other commands in the server module

| Command | What | Built into |
| --- | --- | --- |
| `cmd/workbench` | The server | `server/Dockerfile` (default `CMD`) |
| `cmd/wb` | The command-line client ([`docs/cli.md`](../cli.md), [ADR 0014](../adr/0014-cli.md)). `go install ./cmd/wb` | not an image |
| `cmd/workbench-ingest` | The work-ingestion webhook receivers alone, for the always-on node pool (ADR 0009) | `server/Dockerfile` with `--build-arg CMD=workbench-ingest` |
| `cmd/workbench-mockllm` | A scripted OpenAI-compatible model for the end-to-end smoke test | `--build-arg CMD=workbench-mockllm` |
| `cmd/workbench-smoke` | End-to-end checks against a deployed server (`keys`, `run`, `chat`) | run by `up.sh smoke` |
| `cmd/library-seed` | Imports `agents/skills` into the Library through `LibraryService` | not an image |

Build an image locally from `server/`:

```sh
docker build -t workbench-server server
docker build --build-arg CMD=workbench-mockllm -t workbench-mockllm server
```

[`server/Dockerfile`](../../server/Dockerfile) stamps the kagent release (`KAGENT_VERSION`, default `v1.0.1`) into the binary, because kagent's controller refuses to start when the chart's harness images belong to another release.

## Database tests

Tests that need PostgreSQL use [`server/internal/testdb`](../../server/internal/testdb/testdb.go): `testdb.New(t)` creates a schema unique to the test, migrates it through kagent's migration runner exactly as the server does, and drops it afterwards. They skip unless `WORKBENCH_TEST_DATABASE_URL` points at a database the test may create schemas in.

Start a database the way CI does:

```sh
docker run -d --name wb-test-pg -p 5432:5432 \
  -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=workbench_test \
  pgvector/pgvector:pg16
export WORKBENCH_TEST_DATABASE_URL='postgres://postgres:postgres@localhost:5432/workbench_test?sslmode=disable'
cd server && go test -race ./...
```

The `pgvector/pgvector` image is for tests only. The deployed database uses kagent's Alpine PostgreSQL image with pgvector compiled in ([`deploy/database/Dockerfile`](../../deploy/database/Dockerfile)); Debian-based pgvector images must not be used on a database kagent created, because the user id and collation differ.

Migrations are goose SQL files in [`server/migrations`](../../server/migrations), embedded by `migrations.go` and applied to the `workbench` schema, tracked in `workbench_migrations`. Numbering rules are in [contributing.md](contributing.md#migrations).

## The tool servers

`tools/` is its own Go module (GCP and GitLab MCP servers, the setup browser and egress proxy, the waker).

```sh
cd tools
test -z "$(gofmt -l .)"
go vet ./...
go test -race ./...
```

Images build from [`tools/Dockerfile`](../../tools/Dockerfile) with `tools/` as the context. From the repository root, the form CI uses is:

```sh
docker build --build-arg SERVER=gitlab-mcp -t gitlab-mcp:ci tools
docker build --build-arg SERVER=browser-mcp --target browser -t browser-mcp:ci tools
docker build --build-arg SERVER=setup-browser --target setup-browser -t setup-browser:ci tools
```

`browser-mcp` and `setup-browser` carry Chromium and use their own Dockerfile targets.

## The web app

Full details are in [web.md](web.md).

```sh
cd web
npm ci                 # .npmrc sets legacy-peer-deps
npm run dev            # http://localhost:5173, mock mode (public/config.json has mock: true)
```

Mock mode needs no backend and no sign-in. Add `?as=platform` or `?as=auditor` to the address to use another role; `?as=requester` goes back. Mock state resets on a full page reload.

Other scripts ([`web/package.json`](../../web/package.json)):

| Script | What |
| --- | --- |
| `npm run typecheck` | `tsc --noEmit` |
| `npm run lint` | ESLint (typescript-eslint, react-hooks, jsx-a11y) |
| `npm test` | Vitest, once |
| `npm run test:watch` | Vitest, watching |
| `npm run build` | Typecheck, then `vite build` into `dist/` |
| `npm run preview` | Serve `dist/` |
| `npm run test:e2e` | Playwright against `vite preview` on port 4173 (run `npm run build` first) |
| `npm run gen` | Regenerate only `web/src/gen` from `proto/` (needs `~/go/bin/buf`) |

### Against a running server

The dev server has no proxy (`server.port: 5173` only, in [`vite.config.ts`](../../web/vite.config.ts)), and the Workbench server sends no CORS headers. The app expects the API on its own origin at `/api`. So to use a real server:

**Use the deployed web app through a port-forward.** This is the documented path ([`deploy/gcp/README.md`](../../deploy/gcp/README.md) "Afterwards"):

```sh
export KUBECONFIG=deploy/gcp/.state/kubeconfig    # written by up.sh
kubectl -n kagent port-forward svc/workbench-web 8080:80
```

`up.sh` installs into namespace `kagent` by default (`NAMESPACE` in [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh)). Sign-in works only for an origin the OAuth client allows (set by hand; check live).

**Serve your own build with the production nginx** (not exercised in the repo). Build the image from the root (`docker build -f web/Dockerfile -t workbench-web:dev .`), port-forward the controller (`kubectl -n kagent port-forward svc/kagent-controller 8083`), and run the image with `API_UPSTREAM` pointing at it and your own `config.json` mounted at `/usr/share/nginx/html/config.json` with `mock: false`. The server accepts only tokens from the issuers and audiences in its `identity.issuers`, so your `config.json` must use a client the server trusts, and that client must allow your local origin (not confirmed in the repo).

**Add a Vite proxy locally** for `/api` to a port-forwarded controller. The repo has none; do not commit one without discussing it, because the same-origin assumption is part of the security model ([ADR 0005](../adr/0005-public-exposure.md)).

### Against a deployed server

- `wb` talks to a deployed server over gRPC-Web on its public host, or with `--transport grpc` to a port-forwarded controller on 8083 ([`docs/cli.md`](../cli.md)).
- `workbench-smoke run` checks a deployed server end to end through the same APIs (`server/cmd/workbench-smoke`).
- Deploys are run by the `deploy` workflow, not from a laptop (see [../platform/deploy-pipeline.md](../platform/deploy-pipeline.md)).

## Regenerate API code after a proto change

The API is in [`proto/workbench/v1`](../../proto/workbench/v1) (buf module `proto`, lint `STANDARD`, breaking `FILE`, in [`buf.yaml`](../../buf.yaml)). [`buf.gen.yaml`](../../buf.gen.yaml) generates three outputs:

| Plugin | Output |
| --- | --- |
| `protoc-gen-go` | `server/gen` (`paths=source_relative`) |
| `protoc-gen-go-grpc` | `server/gen` |
| `web/node_modules/.bin/protoc-gen-es` | `web/src/gen` (`target=ts`) |

```sh
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
(cd web && npm ci)          # provides protoc-gen-es
buf lint
buf generate                # from the repository root
```

`cd web && npm run gen` regenerates only the TypeScript, using `~/go/bin/buf` and an inline template.

Generated code is committed. Commit it in the same PR as the proto change; on a merge conflict in `server/gen` or `web/src/gen`, merge the base and run `buf generate` again rather than editing by hand.

`web/src/gen/kagent`, `web/src/gen/a2a_pb.ts`, `web/src/gen/buf` and `web/src/gen/google` are copied from kagent, not generated here. `buf generate` does not touch them. Update them only when the kagent version changes.

Check that you did not break the API against the base branch, as CI does on pull requests:

```sh
buf breaking --against '.git#branch=origin/ccr-e02e5fe5-8sc5bp'
```

## Lint and format

| Language | Command | Enforced in CI |
| --- | --- | --- |
| Go (`server/`, `tools/`) | `gofmt -l .` must print nothing; `go vet ./...` | yes, `Server` and `GCP tool servers` jobs |
| TypeScript (`web/`) | `npm run lint`, `npm run typecheck` | yes, `Web app` job. There is no Prettier or other formatter in the repo |
| Proto | `buf lint` | yes, `API contract` job (`format: false`: `buf format` is not enforced) |
| Python scaffolds | `make lint` (`ruff check` and `ruff format --check`) | yes, `Scaffold` jobs |
| `node-react-cloudrun` scaffold | `make lint` (ESLint, `node --check`, production build) | yes |
| YAML | parsed only: Helm lint/template, `kubectl kustomize`, and `yaml.safe_load` of `deploy/gcp/cloudbuild.yaml` and `deploy/routing/rules.yaml` | yes, `Helm` job. No yamllint |
| Shell | `bash -n deploy/gcp/up.sh`, `bash -n deploy/teams/package.sh`, plus the `deploy/gcp/test_*.sh` scripts | yes, `Helm` job. No shellcheck |
| Python deploy helpers | `python3 -m py_compile` and `python3 -m unittest discover -s deploy/gitlab` | yes, `Helm` job |

## What CI runs, and how to run each job locally

[`.github/workflows/ci.yaml`](../../.github/workflows/ci.yaml) runs on every pull request and on pushes to `main`. Pushes to `ccr-e02e5fe5-8sc5bp` itself do not trigger it, so the PR run is the check that counts.

| Job (name in GitHub) | What it checks |
| --- | --- |
| `api` (API contract) | buf lint; buf breaking against the PR's base branch when the base has `proto/workbench/v1`; the catalogue copy is identical; the scaffold stylesheet copies are identical |
| `server` (Server) | grants script installs pgvector idempotently; `gofmt`; `go vet`; `go test -race` with PostgreSQL; the binary validates the example configuration; the BigQuery audit schema in `deploy/` matches the exporter's |
| `tools` (GCP tool servers) | `gofmt`, `go vet`, `go test -race` in `tools/` |
| `tool-images` (Tool image ...) | `docker build` (no push) of each tool image: gitlab-mcp, cloudrun-mcp, artifactregistry-mcp, build-mcp, bigquery-mcp, jira-mcp, browser-mcp, setup-browser, setup-egress, waker |
| `model-gateway` (Model gateway) | Python unit tests in `agents/model-gateway`; every model the configuration and `up.sh` name is in `litellm-config.yaml` |
| `web` (Web app) | `npm ci`, lint, typecheck, unit tests, build, then Playwright browser tests (uploads `web/test-results` on failure) |
| `scaffolds` (Scaffold ...) | `make lint test` in each of the four scaffolds |
| `deploy` (Helm) | Chart lint and render with the example config and with every optional part on, with assertions on the rendered Ingress, certificates, preview config and setup-browser network policies; refusal cases; kustomize renders; deploy scripts parse and their shell tests pass; `deploy/gitlab` unit tests |

### `api`

```sh
buf lint
buf breaking --against '.git#branch=origin/ccr-e02e5fe5-8sc5bp'
cmp catalogue/catalog.json server/internal/components/catalog.json
cmp scaffolds/_shared/workbench-app.css scaffolds/python-fastapi-cloudrun/app/static/workbench-app.css
cmp scaffolds/_shared/workbench-app.css scaffolds/node-react-cloudrun/web/src/workbench-app.css
```

### `server`

With the database from [Database tests](#database-tests) running:

```sh
# The grants script, twice, on a scratch database
export PGPASSWORD=postgres
psql -h localhost -U postgres -d postgres -v ON_ERROR_STOP=1 -c "CREATE DATABASE grants_check"
psql -h localhost -U postgres -d grants_check -v ON_ERROR_STOP=1 \
  -c "CREATE ROLE kagent_owner" -c "CREATE ROLE kagent_readwrite"
for i in 1 2; do
  psql -h localhost -U postgres -d grants_check -v ON_ERROR_STOP=1 -q -f deploy/database/grants.sql
done
psql -h localhost -U postgres -d grants_check -Atc \
  "SELECT extnamespace::regnamespace FROM pg_extension WHERE extname = 'vector'"   # prints: extensions

cd server
test -z "$(gofmt -l .)"
go vet ./...
go test -race ./...
```

Then the `--check-config` steps from [above](#validate-the-configuration---check-config). The last step compares `deploy/gcp/audit-schema.json` with `TableSchema` in `server/internal/audit/bigquery.go`; the Python for it is inline in `ci.yaml` and can be pasted as is (run it from `server/`).

### `tools`

See [The tool servers](#the-tool-servers).

### `tool-images`

```sh
for s in gitlab-mcp cloudrun-mcp artifactregistry-mcp build-mcp bigquery-mcp jira-mcp setup-egress waker; do
  docker build --build-arg SERVER=$s -t $s:ci tools
done
docker build --build-arg SERVER=browser-mcp --target browser -t browser-mcp:ci tools
docker build --build-arg SERVER=setup-browser --target setup-browser -t setup-browser:ci tools
```

### `model-gateway`

```sh
cd agents/model-gateway
pip install pyyaml
python3 -m unittest -v
```

The model-list check is inline Python in `ci.yaml`, run from `agents/model-gateway`.

### `web`

```sh
cd web
npm ci && npm run lint && npm run typecheck && npm test && npm run build
npx playwright install --with-deps chromium
npm run test:e2e
```

### `scaffolds`

```sh
for s in python-fastapi-cloudrun streamlit-bigquery node-react-cloudrun python-mcp-server; do
  (cd scaffolds/$s && make lint test)
done
```

### `deploy` (Helm)

The first two steps build values files with inline Python and run `helm lint` and `helm template`; copy them from `ci.yaml`. The quick part:

```sh
python3 -c "import yaml; yaml.safe_dump({'config': yaml.safe_load(open('deploy/workbench.example.yaml'))}, open('/tmp/values.yaml','w'))"
helm lint deploy/helm/workbench -f /tmp/values.yaml
helm template wb deploy/helm/workbench -f /tmp/values.yaml > /dev/null

for k in agents/model-gateway agents/bots tools/deploy deploy/gateway; do kubectl kustomize "$k" > /dev/null; done

bash -n deploy/gcp/up.sh
bash deploy/gcp/test_secret_missing.sh
bash deploy/gcp/test_network_policy.sh
bash deploy/gcp/test_render_agent.sh     # needs full git history (it pins skills to a commit)
bash deploy/gcp/test_atelet_values.sh
bash -n deploy/teams/package.sh
python3 -m unittest discover -s deploy/gitlab
```

## Common local problems

| Symptom | Cause and fix |
| --- | --- |
| `npm ci` or `npm install` fails on peer dependencies | `web/.npmrc` sets `legacy-peer-deps=true` because npm 10's resolver trips on vitest 4 with vite 8. Run npm from `web/` so it is read |
| Database tests all report SKIP | `WORKBENCH_TEST_DATABASE_URL` is not set (`server/internal/testdb`) |
| A migration fails with an error about `vector` | The database lacks pgvector. Use `pgvector/pgvector:pg16` for tests |
| `--check-config` fails on a missing file | The kagent configuration's `urlFile` and key paths are relative to the config file; create `secrets/` beside it as shown above |
| `npm run test:e2e` tests an old build | Playwright reuses a server already on port 4173 outside CI (`reuseExistingServer`). Stop it, `npm run build`, run again |
| A browser test passes alone but state is missing in a longer flow | Mock state lives in memory; `page.goto` reloads it. Navigate in-app with the `nav` helper |
| React Flow components crash under Vitest | Use the shims in `src/test/setup.ts` (it is loaded automatically by `vite.config.ts`) |
| `npm run gen` cannot find buf | The script calls `~/go/bin/buf`; install buf there or run `buf generate` from the root |
| `test_render_agent.sh` fails on a shallow clone | It needs history to find the last commit that changed `agents/skills/skills`; fetch full history |
| CI fails on `cmp` of the catalogue or scaffold CSS | A shared file was changed in one place only; copy it as described in [web.md](web.md#adding-or-changing-a-component) and [scaffolds.md](scaffolds.md#the-shared-stylesheet) |
| A Teams golden test fails after a catalogue change | Run `go test ./internal/messaging/teams -update` in `server/` and review the diff |
| `words.test.ts` fails | An em dash, en dash or arrow is in user-facing source; reword it |
