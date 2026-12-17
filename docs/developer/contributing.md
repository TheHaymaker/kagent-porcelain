# Contributing

This page is for anyone who changes this repository, people and builder sessions alike: how branches and pull requests work here, how parallel work is split into lanes, the decision records and how to add one, migration numbering, what must pass before a merge, how a merge reaches the test project, and the code, copy and naming conventions the repo follows. Setting up tools and running checks locally is in [local-development.md](local-development.md).

## Contents

- [Branches](#branches)
- [Pull requests](#pull-requests)
- [Parallel lanes](#parallel-lanes)
- [Shared files and their owners](#shared-files-and-their-owners)
- [What must never be committed](#what-must-never-be-committed)
- [Before a merge: checks that must pass](#before-a-merge-checks-that-must-pass)
- [Migrations](#migrations)
- [From merge to the test project](#from-merge-to-the-test-project)
- [Decision records (ADRs)](#decision-records-adrs)
- [Code conventions](#code-conventions)
- [Copy and naming](#copy-and-naming)
- [Scaffolds](#scaffolds)

## Branches

| Branch | Role |
| --- | --- |
| `ccr-e02e5fe5-8sc5bp` | The base branch: the repository's default branch (`origin/HEAD`), which every change merges into and which is deployed |
| `main` | Exists, and CI runs on pushes to it. PR #1 proposes the base branch into `main`; leave it alone ([`docs/plan/parallel-lanes.md`](../plan/parallel-lanes.md) "Off limits", [`docs/plan/two-users-build.md`](../plan/two-users-build.md) "Standing limits"). Whether and when `main` takes over is not decided in the repo |
| `lane-<lane>/<item>-<short>` | One branch per work item, from the latest base |

The merge history (`git log --merges`) shows the naming in practice. Most merged PRs come from `lane-*` branches, for example `lane-e/p2.18-design-tokens` as the plan suggests, or `lane-setup/p2-web`, `lane-r6-4/l12-build-caps`, `lane-u1/browser-viewport-axe`. Earlier work used `feature/...`, `fix/...`, `docs/...` and `claude/...` branches. Lanes seen in merges so far: `a`, `b`, `c`, `d`, `f`, `g`, `h`, `i`, `j`, `k`, `l`, `m`, `n`, `o`, `v`, `w`, `x`, `s`, `t1` to `t5`, `r1` to `r10` (with `r6-4`), `u1`, `u2`, `home`, `setup`, `ab`.

A stack of dependent items is a chain of branches, each merged into the next (for example `lane-setup/p1-setup-run` into `lane-setup/p1-setup-card` into `lane-setup/p1-concierge-tool`), with each PR against the base.

## Pull requests

From [`docs/plan/parallel-lanes.md`](../plan/parallel-lanes.md) "Rules for a builder session" and "Rules so lanes don't collide":

1. Branch from the latest `ccr-e02e5fe5-8sc5bp`. One branch and one PR per item.
2. Open the PR against `ccr-e02e5fe5-8sc5bp`. The plan asks for titles `<plan id>: <what>` (task ids such as `P1.3` are stable, [`two-users-build.md`](../plan/two-users-build.md)). Many merged PRs instead use `<area>: <what>`, with the plan or review id in parentheses, for example "build-mcp: bound Cloud Build starts and reuse a running build (R6-4, L12)". Either way, say what changes in plain words.
3. Before each push, merge the latest base, and run what CI runs ([Before a merge](#before-a-merge-checks-that-must-pass)). If CI fails, fix it on your branch.
4. If you need a file another lane owns, say so in the PR instead of editing it.
5. A builder session never merges or deploys. One deploy session merges on green CI and deploys; it holds back PRs that change IAM, secrets or the cluster until the project owner has looked at them (PR titles marked "held for ..." in the history are such PRs).
6. When a PR leaves follow-up work, say so in its description rather than in a code comment that nobody reads.

Commit messages in the history are one plain sentence saying what changed and why it matters, sometimes prefixed with the area (`setup-browser:`, `up.sh backup:`, `Home:`).

## Parallel lanes

Work from the build plan is split into lanes so several builder sessions can work at once without editing the same files.

- [`docs/plan/two-users-build.md`](../plan/two-users-build.md) breaks [ADR 0021](../adr/0021-two-users-and-fleet.md) into phases 0 to 6 and PR-sized tasks with stable ids (P0.x to P6.x). Its status column is not kept up to date; [`docs/status.md`](../status.md) and the code are better guides to what is built.
- [`docs/plan/parallel-lanes.md`](../plan/parallel-lanes.md) assigns those tasks to lanes A to M and V, each with the areas (folders and files) it owns, the order of its items, and which items wait on another lane or on a decision (marked **[B]**).
- Later lanes in the merge history (`r*`, `u*`, `s`, `t*`, `w`, `x`, `setup`, `home`) are not in `parallel-lanes.md`; they came from later plans, such as a review fix plan and the integration setup plan behind [ADR 0022](../adr/0022-integration-setup-agent.md) (not confirmed in the repo which documents define each).

Read the lane's rows in the plan, and the ADRs and code they name, before starting an item.

## Shared files and their owners

Some files are touched by many features. One lane owns each at a time ([`parallel-lanes.md`](../plan/parallel-lanes.md) "Rules so lanes don't collide"):

| Shared file | Owner lane (at the time of the plan) |
| --- | --- |
| `proto/workbench/v1/crews.proto` | H |
| `proto/workbench/v1/ingest.proto` | C |
| `proto/workbench/v1/work.proto` | D |
| `proto/workbench/v1/usage.proto` | A |
| `web/src/a2ui/Renderer.tsx` and both `catalog.json` copies | F |
| `web/src/layout/AppShell.tsx` | E |
| `deploy/gcp/up.sh` | lanes B, G and L only, each in its own functions |

Files that exist in more than one place, and the check that keeps them equal:

| Original | Copy | Check |
| --- | --- | --- |
| `catalogue/catalog.json` | `server/internal/components/catalog.json` | CI `cmp`; `TestEmbeddedCatalogMatchesRepository` |
| `scaffolds/_shared/workbench-app.css` | in `python-fastapi-cloudrun` and `node-react-cloudrun` | CI `cmp` |
| `agents/bots/` | `server/internal/bot/templates`, `server/internal/bot/pack` | Go tests in `server/internal/bot` (`templates_test.go`, `agents_test.go`, `seeds_test.go`) |
| `internal/audit/bigquery.go` `TableSchema` | `deploy/gcp/audit-schema.json` | CI Python check in the `server` job |
| Generated code | `server/gen`, `web/src/gen/workbench` | Regenerated in each PR; on conflict, merge the base and run `buf generate` again |

## What must never be committed

The repository is public. From [`parallel-lanes.md`](../plan/parallel-lanes.md) and the deploy scripts:

- No secrets, tokens, keys, passwords or service account keys, in files or commit messages. Secrets live in the GitHub deploy environment and the GCS state bucket; name a secret or variable, never its value.
- No people's email addresses and no `WORKBENCH_USERS` or `WORKBENCH_ADMINS` values. No IP ranges or allowlist entries.
- Local state stays in git-ignored paths: `deploy/gcp/.state/`, `.env` ([`.gitignore`](../../.gitignore)).

Off limits without the project owner's say-so: token handling in `deploy/gcp/up.sh`, the deploy workflow ([`.github/workflows/deploy.yaml`](../../.github/workflows/deploy.yaml)), and PR #1. Migrations only add things: no deletes or rewrites of existing data, and nothing that restores over or deletes kagent's data.

## Before a merge: checks that must pass

CI ([`.github/workflows/ci.yaml`](../../.github/workflows/ci.yaml)) runs on every pull request. All jobs must be green before the deploy session merges:

| Job | Run it locally |
| --- | --- |
| API contract (buf lint and breaking, catalogue and stylesheet copies) | [local-development.md: api](local-development.md#api) |
| Server (grants, gofmt, vet, `go test -race` with PostgreSQL, `--check-config`, audit schema) | [local-development.md: server](local-development.md#server) |
| GCP tool servers | [local-development.md: tools](local-development.md#tools) |
| Tool image builds | [local-development.md: tool-images](local-development.md#tool-images) |
| Model gateway | [local-development.md: model-gateway](local-development.md#model-gateway) |
| Web app (lint, typecheck, unit tests, build, Playwright with axe) | [local-development.md: web](local-development.md#web) |
| Scaffolds (`make lint test` each) | [local-development.md: scaffolds](local-development.md#scaffolds) |
| Helm (chart lint and render, kustomize, deploy script tests) | [local-development.md: deploy (Helm)](local-development.md#deploy-helm) |

What a change needs beyond CI:

- New behaviour has a test beside it. Server tests that need the database use `testdb.New(t)`; screens are tested with the mock world (`useMockWorld`) or with `useServices` fakes.
- A proto change regenerates `server/gen` and `web/src/gen` in the same PR, and does not break the API (`buf breaking`) unless the PR says why.
- A new user-visible screen passes the axe scan in `web/e2e/pages.spec.ts` if it is in the rail, and works at phone width.
- A change to a deploy script keeps `bash -n` and the `deploy/gcp/test_*.sh` tests passing.
- A change that needs a live check (a "live" done check in the plan) is checked on the test project after deploy.

## Migrations

Workbench's tables are goose SQL migrations in [`server/migrations`](../../server/migrations), embedded by `migrations.go`, applied by kagent's migration runner after kagent's own, into the `workbench` schema, tracked in table `workbench_migrations` ([`server/cmd/workbench/main.go`](../../server/cmd/workbench/main.go) `ExtraMigrations`). Each file starts with `-- +goose Up` and a comment saying what the change is for.

Numbering:

- Files are `NNNNNN_short_name.sql`, six digits. The highest today is `000044_integration_setup_browser.sql`; `000042` and `000043` are not present.
- Take the next free number above the highest on the base when you open the PR. If two open PRs take the same number, the deploy session renumbers one at merge ([`parallel-lanes.md`](../plan/parallel-lanes.md)). Rebase onto the base and renumber yourself if you see the clash first.
- Do not add a number below one that is already applied to a live database. Whether kagent's runner allows out-of-order migrations is not confirmed in the repo, so treat it as unsupported.
- Only add: new tables, columns with defaults, constraints that hold for existing rows, new indexes. Never delete or rewrite existing data, and never touch kagent's schema.
- Database tests migrate a fresh schema from `000001` for every test, so a migration that fails on an empty database fails CI.

## From merge to the test project

Full detail is in [../platform/deploy-pipeline.md](../platform/deploy-pipeline.md). In short:

1. The deploy session merges a green PR into `ccr-e02e5fe5-8sc5bp`. By working agreement it does not merge while a deploy runs (not confirmed in the repo).
2. It runs the `deploy` workflow ([`.github/workflows/deploy.yaml`](../../.github/workflows/deploy.yaml)) by hand (`workflow_dispatch`) with an `up.sh` phase, the GCP project and region, and an image `tag` (empty means the commit's short SHA; set it to reuse images from an earlier run). Runs for one project are serialised (`concurrency: deploy-<project>`).
3. The workflow restores deploy state from `gs://<project>-workbench-state`, runs `deploy/gcp/up.sh <phase>`, and saves the state back.
4. Typical phases after a code change: `images` (build images in Cloud Build), then `workbench` (Helm upgrade), then checks such as `smoke`, `web-check`, `features-check`.

Release labels such as "deploy-pin" that appear in project notes are not defined anywhere in the repository (not confirmed in the repo); go by the workflow inputs above.

## Decision records (ADRs)

Decisions that shape the system are recorded in [`docs/adr/`](../adr). Read the ones a change touches before starting, and keep them true.

| ADR | Decision in one line | Status line says |
| --- | --- | --- |
| [0001](../adr/0001-embed-kagent.md) | The Workbench server is kagent's controller, built as a library (`app.Run` with every hook filled) | accepted (Nov 2026) |
| [0002](../adr/0002-approvals.md) | Approvals wrap kagent's HITL pauses; Workbench classifies, routes and answers them, recording who decided | accepted (Nov 2026) |
| [0003](../adr/0003-components.md) | One A2UI catalogue, carried three ways (DataPart, `workbench_show`, `ListSurfaces`) and validated by the server | accepted (Nov 2026) |
| [0004](../adr/0004-identity.md) | Every surface sends a bearer token; linked issuers (Teams) resolve to a company person only through a link | accepted (Nov 2026), pending the directory question |
| [0005](../adr/0005-public-exposure.md) | Only the web service is public; nginx proxies `/api/`; amendments add Google sign-in and IAP for previews, public `/mcp`, and the Teams endpoint | accepted (Nov 2026) for test clusters |
| [0006](../adr/0006-agent-roster.md) | The builder plans, tests and reviews with helper agents, in phases | accepted (Nov 2026) |
| [0007](../adr/0007-crews.md) | Crews: shared workspaces with their own identity, budget and policy ceiling | accepted (Dec 2026) |
| [0008](../adr/0008-work-ledger.md) | A conductor and work ledger: goals split into tasks, each done only when an independent check passes | accepted (Dec 2026) |
| [0009](../adr/0009-work-ingestion.md) | Work ingestion from GitLab, Jira, alerts and Teams, routing rules, and write-back | proposed (Dec 2026), with a deployment amendment |
| [0010](../adr/0010-bots.md) | Bots that own a responsibility over time, asking approval to change themselves | accepted (Dec 2026) |
| [0011](../adr/0011-lessons.md) | Lessons: a learning loop in Workbench's PostgreSQL with pgvector | accepted (Dec 2026) |
| [0012](../adr/0012-library.md) | The Library: one registry, one lifecycle, one review gate for skills, agents, MCP servers and workflows | accepted (Dec 2026) |
| [0013](../adr/0013-audit-hash-chain.md) | A hash chain over the audit trail, so changes to the record are detectable | accepted (Dec 2026) |
| [0014](../adr/0014-cli.md) | `wb`, a thin command-line client in the server module that decides nothing | accepted (Dec 2026) |
| [0015](../adr/0015-messaging-layer.md) | A channel-neutral messaging layer, with Teams as its first channel | accepted (Dec 2026) |
| [0016](../adr/0016-jira-and-verifier.md) | jira-mcp for write-back, and a Verifier agent that tests the preview in a browser | proposed (Dec 2026) |
| [0017](../adr/0017-integrations.md) | Integrations: bring your own Jira or GitLab, set up in the app | proposed (Dec 2026) |
| [0018](../adr/0018-in-app-apply-path.md) | Agents and MCP servers defined in the app: drafts apply directly, promotion goes through GitOps | accepted (Dec 2026) |
| [0019](../adr/0019-model-choice.md) | Model choice: an organisation list, crew defaults and per-agent overrides, every agent through the gateway | accepted (Dec 2026) |
| [0020](../adr/0020-issue-to-bot.md) | From an imported issue to a working bot (Triage, Implementer, hand-off, readiness) | accepted (Dec 2026) through ADR 0021 |
| [0021](../adr/0021-two-users-and-fleet.md) | Two users, one goal, one fleet: the 18 decisions behind the two-users build plan | accepted (11 Dec 2026) |
| [0022](../adr/0022-integration-setup-agent.md) | Integration setup from chat: a setup run, a Connect button, and a guided setup browser | accepted (16 Dec 2026) |

Several status lines are older than the code (for example 0016 and 0017 say "not yet deployed", and 0018 says it is "not built yet" on this branch); check [`docs/status.md`](../status.md) and the code before relying on a status line.

### Adding an ADR

There is no template file. Follow the existing records:

1. Take the next number (`0023` at the time of writing) and name the file `NNNN-short-title.md`.
2. Start with `# ADR NNNN: <the decision as a sentence>`, then a `Status:` line: `proposed` or `accepted`, the month, and which requirement or plan item it answers.
3. Use `## Context`, `## Decision` and `## Consequences`; add `## Considered` for the options turned down. Number decisions inside `## Decision` when there are several, so code and plans can cite them ("ADR 0019 decision 4").
4. Cite files and functions by path, so a reader can check them.
5. When a later change amends a decision, add a dated `## Amendment (<date>): <what>` section to the same ADR rather than editing the original text; when it replaces one, say so in both.
6. Link the ADR from the code it governs (package comments do this, for example `// ... (ADR 0009)`).
7. Land it in its own PR, or in the PR that builds it, and update the table above.

## Code conventions

These are inferred from the code as it is; follow the surrounding code where it differs.

### Go (`server/`, `tools/`)

- Two modules: `server` (module `github.com/thehaymaker/kagent-porcelain/server`) and `tools` (`.../tools`). Commands in `cmd/<name>`, everything else in `internal/<domain>`.
- One package per domain in [`server/internal`](../../server/internal): `approval`, `audit`, `bot`, `crew`, `ingest`, `integration`, `ledger`, `lesson`, `library`, `workflow`, and so on. Cross-cutting packages: `api` (the `workbench.v1` gRPC handlers), `store` (all SQL, on `pgxpool`), `config` (the Workbench configuration), `identity` and `authz` (who is calling and what they may do), `mcptools` (the MCP tools agents and people call), `kagent` (the client to kagent's own API), `testdb` (fresh migrated schemas for tests).
- Every package starts with a package comment that says what it is for and cites its ADR or requirement.
- The API's access mode comes from the method name: `Get`, `List`, `Verify`, `Watch`, `Export`, `Parse`, `Check` read; `Create`, `Request`, `Register`, `Link`, `Import` create; `Delete`, `Unlink`, `Forget`, `Archive` delete; anything else updates (`accessFor` in [`server/internal/api/api.go`](../../server/internal/api/api.go)). Name new RPCs so the prefix matches what they do. A new service must be added to the `MethodPolicies` list in the same file, or it gets no policy.
- The server rechecks every rule; clients only decide what to show. Never move a permission check into a client.
- Errors reach people as plain sentences. Map domain errors to gRPC codes with a message a person can act on, and log the detail, rather than passing database text through.
- Tests sit beside the code (`*_test.go`), use fakes for outside services (GitLab, Jira, kagent, GCP), and run with `-race`. Golden files live in `testdata/` with an `-update` flag (for example `server/internal/messaging/teams`).
- `gofmt` and `go vet` clean; no other linter is configured.

### TypeScript (`web/`)

- Strict TypeScript with `noUncheckedIndexedAccess`. Avoid `any`; the few uses outside generated code are at library boundaries.
- Screens call the server only through `api` in `web/src/api/clients.ts`, read with `useRpc`, and show errors with `friendlyError`.
- Keep logic out of page components: put it in a `logic.ts` (or similar) in the domain folder and test it without rendering, as `approvals/logic.ts`, `work/logic.ts`, `lessons/logic.ts` and `library/logic.ts` do.
- Use the primitives in `web/src/ui/` and the tokens in `styles/tokens.css`; no new component kit or CSS framework.
- Every service the app calls has a mock in `web/src/mock/` that follows the server's rules. Add or update it with the feature.
- Use `useConfirm`, not `window.confirm`; use the `States` components for loading, empty and error.
- ESLint (`react-hooks`, `jsx-a11y`) must be clean. A rule turned off for one file needs a comment saying why, as in [`web/eslint.config.js`](../../web/eslint.config.js).
- Files adapted from kagent keep their Apache-2.0 NOTICE line.

### Comments

Comments in this repo say why, in full sentences, and cite the ADR, plan item or requirement (`(ADR 0005)`, `(P2.13)`, `(requirement 32)`). Keep that habit; it is how the next person finds the decision.

## Copy and naming

What people read in Workbench follows a few rules, enforced in part by tests:

- **One name for each thing.** [`web/src/lib/words.ts`](../../web/src/lib/words.ts) `WORDS` lists the name to use and the names to avoid. Examples: "goal" (not request or project), "conversation" (not session), "test version" (not preview), "live" (not production), "Refuse" (not reject), "connector" (not MCP server), "Activity" (not audit trail), "budget" for a crew, "limit" for a person, "cap" for a bot. Some names in the code and API stay as they were (sessions, previews); the rule is for what people read.
- **No em dashes, en dashes or arrow characters** in user-facing source. [`web/src/lib/words.test.ts`](../../web/src/lib/words.test.ts) fails the build if one appears outside comments, generated code, mocks and tests.
- **Plain sentences that say what to do next.** Errors name what happened and the way forward ("This isn't turned on in this Workbench yet. A platform engineer can turn it on.", [`web/src/api/errors.ts`](../../web/src/api/errors.ts)), never raw server text.
- **Say who can help** in the agreed words: "a crew maintainer, or a platform engineer for Workbench setup" (`WORDS.whoCanHelp`).
- **What bots never do** is said one way everywhere: `BOTS_NEVER`.
- **Old addresses keep working.** When a page is renamed, keep a redirect (`layout/Renamed.tsx` and the `/apps/*`, `/work/*`, `/work-items/*` routes in `App.tsx`).

[`docs/ux-audit.md`](../ux-audit.md) records why these rules exist and what is still open (for example engineer pages that still say "session" where they mean an agent's run).

## Scaffolds

The golden-path app and connector templates, how the builder agents use them, and how to change them are in [scaffolds.md](scaffolds.md).
