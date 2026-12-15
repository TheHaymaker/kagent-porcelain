# Parallel lanes for builder sessions

**Read this first if you are a builder session.**

**Assigned (Brett, 12 Dec 2026):** four builder sessions, one each for lanes **E** (web shell), **F** (chat components), **H** (crews and bots) and **M** (fleet graph). No other lane has a builder; the deploy session handles the rest.

**Rules for a builder session:**
- **Base and branches.** Branch from the latest `ccr-e02e5fe5-8sc5bp` (the base branch everything merges into). Use one branch per item, named `lane-<letter>/<plan id>-<short>`, e.g. `lane-e/p2.18-design-tokens`.
- **PRs.** Open a PR against `ccr-e02e5fe5-8sc5bp`, titled `<plan id>: <what>`. Never merge or deploy: the deploy session is the only one that merges and deploys, on green CI.
- **Read first:**
  - the plan rows for your lane in `docs/plan/two-users-build.md` (on this branch, `docs/plan-design-bot-models`);
  - the ADRs and code they name.
- **Before each push:** merge the latest base. If CI fails, fix it on your branch.
- **Run what CI runs** (`.github/workflows/ci.yaml`): `gofmt`, `go vet` and `go test -race` (with Postgres, `WORKBENCH_TEST_DATABASE_URL`) in `server/` and `tools/`; and npm lint, typecheck, test and build in `web/`. If you touch a proto, also run buf lint and breaking.
- **The repo is public.** No secrets, tokens, emails or `WORKBENCH_USERS` values in any file or commit.
- **Off limits:** don't change token handling in `deploy/gcp/up.sh`, the deploy workflow, or PR #1. Migrations only add things (no deletes or rewrites of existing data).
- **Shared files:** stay inside your lane's files. If you need a file another lane owns (table below), say so in your PR instead of editing it.


Source: the plan on PR #21 (docs/plan/two-users-build.md), audited against the code on the base branch ccr-e02e5fe5-8sc5bp, plus docs/setup-checklist.md.

The plan's status column is out of date. These rows are already built and only need their status changed:
- P0.1, P0.4, P0.5;
- P1.1–P1.4, P1.7–P1.9, P1.13;
- P1.23, P1.24, P1.28, P1.29 (merged and deployed).

P1.30 is being built now.

**[B]** marks an item that needs Brett: a secret, a GCP/GitLab/Teams/Jira setting, or a decision.

## Rules so lanes don't collide
- **One branch and one PR per item**, from the latest base. I'm the only one who merges and deploys.
- **Shared files have one owner lane at a time.** A lane that needs one of these files outside its own ownership waits, or asks for that change to be made inside the owner lane.

  | Shared file | Owner lane |
  |---|---|
  | `proto/workbench/v1/crews.proto` | H |
  | `ingest.proto` | C |
  | `work.proto` | D |
  | `usage.proto` | A |
  | `web/src/a2ui/Renderer.tsx` and both `catalog.json` | F |
  | `web/src/layout/AppShell.tsx` | E |

- **Generated code** (`server/gen`, `web/src/gen`) is regenerated in each PR. Conflicts there are resolved by re-running buf after merging the base.
- **Migrations:** take the next free number when the PR opens (the last is 000016). I renumber at merge if two collide.
- **`deploy/gcp/up.sh`:** only lanes B, G and L edit it, and each only in its own functions.
- **Copies:** `agents/bots/` has embedded copies in `server/internal/bot/templates` and `server/internal/bot/pack`. Keep them in sync; tests enforce it.

## Lane A: budgets and spend
Areas: `server/internal/usage`, `store/usage.go`, bot start checks, `usage.proto`, `UsagePage`.
1. **P0.6:** refuse a bot or ledger start when over budget (`Meter.CheckCrew` has no callers today). Touches `bot/runs.go`, `ingest/consumer.go` (Refused hook), `ledger/ledger.go`, `usage/usage.go`.
2. **P0.13:** per-bot monthly cap that stops the bot ("bot cap reached"). Touches `usage`, `store/usage.go`, `bot/runs.go`, `BotDetailPage`. Depends on P0.6.
3. **P0.7:** spend per bot in the crew API and on the crew page. Touches `store/usage.go`, `api/crews.go`, `CrewDetailPage`. Its `crews.proto` field goes through lane H's owner rule.
4. **P0.8:** features-check fails, instead of only warning, on unmetered ModelConfigs, and the Usage hint is fixed. Touches `up.sh` `phase_features_check` and `UsagePage`.
5. **P0.12:** the Usage screen: crew and maker budget cards, per-bot bars, paused bots. Depends on 1–3, and on P2.23 (lane E).

## Lane B: models and gateway
Areas: `agents/model-gateway`, the up.sh model and gateway functions, `bot/definition.go`, `crew/ceiling.go`.
1. **P0.10:** a short priced model list per family, with defaults switched off gemini-3-flash (`GEMINI_CANDIDATES`). Touches `litellm-config.yaml`, up.sh, `crew/provision.go` (`ModelConfigFor`). **[B]** Claude quota, Kimi terms, and approval for per-image billing (Nano Banana).
2. **P0.11:** a per-crew allowed model list, refused by the server. Touches `bot/definition.go`, `crew/ceiling.go`, `api/bots.go` (`ListBotModels`). Depends on P0.10.
3. **P0.2:** who pays for a conversation (attribution spike). Touches `model-gateway/workbench_usage.py` and `hooks/hooks.go`. **[B]** choose the attribution path.
4. **P0.3:** the builder's spend attributed to the requester and app. Touches the builder template and up.sh `phase_builder`. Depends on P0.2.

## Lane C: work items and the MR flow (starts after P1.30 merges)
Areas: `server/internal/ingest`, `ingest.proto`, `WorkItemsPage` and `WorkItemDetailPage`.
1. **P1.21:** a work item's MR link, draft state and CI-watcher fix count, shown in the Inbox and on Bot detail. Touches `ingest.proto`, `ingest/`, `WorkItemsPage`, `BotDetailPage`.
2. **P1.19:** a "Review panel" bot that reviews on request, with several model families. Touches `agents/bots/seeds`, prompts, `bot/templates`, and the `ingest` note events from P1.28. **[B]** a third family needs Claude or Kimi (P0.10).
3. **P1.20:** the MR diff preview screen. Touches `tools/internal/gitlab`, a new `api` read, and a new page. Depends on P2.23. **[B]** per-person GitLab access, so a person can merge as themselves.
4. **P5.5:** the Routing page, with a dry run and Replay. Touches `ingest/routing.go` and `ingest.proto`. Depends on P5.16. **[B]** needs a design.

## Lane D: goals and the board
Areas: `server/internal/ledger`, `mcptools/ledger.go`, `work.proto`, `WorkPage`, `web/src/work`.
1. **P2.1:** `work_plan` takes a crew and app names, plus `workbench_list_apps`. Touches `mcptools/ledger.go` and `mcptools.go`.
2. **P2.2:** a New goal form on the Board. Touches `WorkPage.tsx` and `web/src/work`.
3. **P2.3:** deliverables on goals (app, report, connector, change). Touches a migration, `ledger.go`, `work.proto` and `Board.tsx`.
4. **P5.3:** Plan as a goal from a work item, a ListGoals filter, and Inbox ↔ Board links. Touches `WorkItemDetailPage`, `api/work.go` and `work.proto`. Coordinate `WorkItemDetailPage` with lane C.

## Lane E: web shell and design system (web only, apart from E5 and E6)
Areas: `web/src/styles`, `web/src/layout`, `web/src/ui`.
1. **P2.18:** design tokens, self-hosted Inter and Spline Sans Mono, Material Symbols. Touches `tokens.css`, `app.css`, `web/public/fonts`, `index.html`.
2. **P2.13:** the rail and nav per the design, with renames and redirects. Touches `AppShell.tsx` and `App.tsx`. Depends on P2.18.
3. **P2.23:** a shared confirm dialog and Undo toast. Touches `web/src/ui`. No dependencies.
4. **P2.25:** breadcrumbs and board naming. Touches `ui/Breadcrumbs.tsx`, `WorkPage`, and the library pages. Depends on P2.13. Coordinate `WorkPage` with lane D.
5. **P2.22:** the crew switcher and Maker/Engineer mode kept across screens. Touches `AppShell`, a preference API and a migration. Depends on P2.13.
6. **P2.21:** global search and Ctrl/Cmd+K. Touches a new `Search` RPC in a new proto file, and `layout/CommandBar.tsx`. Depends on P2.13.
7. **P2.24:** loading, empty and error states for each screen. `ui/States.tsx` exists; each page gets its states and tests. Do it last, as it touches many pages.

## Lane F: chat components (A2UI)
Areas: `catalogue/catalog.json`, `server/internal/components/catalog.json`, `web/src/a2ui/Renderer.tsx`, the `emitting-components` skill.
1. **P2.7:** Table and Chart components. No dependencies.
2. **P2.5:** the Goal card, with readiness reasons.
3. **P2.6:** the Board card. Also touches `web/src/work/logic.ts` (coordinate with lane D).
4. **P2.20:** an inline approval card and preview card in chat. Also touches `pages/conversation`.
5. **P2.10:** the "Try it" card. Depends on P2.8 (lane G).

## Lane G: platform agents and skills
Areas: `deploy/agents`, `agents/prompts`, `agents/skills/skills`, and the agent functions in up.sh.
1. **P2.8:** deploy the Verifier from up.sh on the gateway ModelConfig (`verifier.yaml` still names `workbench-claude`).
2. **P2.26:** skills reach live agents: build and push the `builder-skills` image, pin its digest, and add the skills plugin to the deployed AgentTemplates (first check the default harness can mount it). Before P2.4, P3.1 and P2.16, which all ship skills. Also touches `.github/workflows/deploy.yaml`. **Decided (Brett, 13 Dec 2026): deferred.** Skills stay prompt sections from `agents/skills` (up.sh `prompt_with_skills`); binding the plugin on the default harness would also give agents a shell. **Corrected (15 Dec 2026):** every agent had that shell anyway; Brett decided bash stays off in every agent, and code a skill needs to run is an MCP tool bound with `requireApproval`. **Decided (Brett, 15 Dec 2026): A and D:** platform agents load the repo skills from Git at a pinned commit; Library skills reach crew bots as pinned prompt sections. See the P2.26 row.
3. **P2.4:** the Concierge agent with its `shaping-a-goal` and `explaining-in-plain-words` skills. Depends on P0.3 for metering; it can start on the shared key.
4. **P3.1:** the Analyst agent with read-only `bigquery-mcp` and the `building-reports` skill. Depends on P2.7 (lane F).
5. **P2.16:** the Designer agent and its `designing-screens` skill. Depends on P2.4. **[B]** whether it also makes images (billed per image) or Figma files.
6. **P2.9:** where Verifier screenshot evidence is stored. Touches `ledger`, `tools/internal/browser` and `api/work.go`. Depends on P2.8.

## Lane H: crews and bots
Areas: `server/internal/crew`, `bot`, `autocreate`, and the agents/bots seeds. Owns `crews.proto`.
1. **P1.27:** duplicate a crew, without secrets or history. Touches `crew/`, `bot/`, `crews.proto`, and the crew page.
2. **P1.25:** default crews and bots per kind of user (the Platform crew, the Team crew template, a "My work" crew per maker), with a new `agents/crews/defaults.yaml`, seeded at deploy and on first sign-in. Depends on P2.4, P2.16 and P3.1 for the maker bots; the engineers' crews can go first.
3. **P5.6:** "Software factory" and "Maker workspace" presets. Depends on P1.25.
4. **P2.17:** a Designer bot template. Depends on P2.16 and P2.9.
5. **P1.26:** a bot library (use, copy, pin a version). Touches `library`, `bot`, a migration and `bots.proto`. Depends on P4.7.

## Lane I: approvals and settings
Areas: `server/internal/approval`, `policy`, `ApprovalsPage`, `SettingsPage`.
1. **P3.10:** an approval reviewer bot (seed, prompt, and approval logic). Touches `approval/`, `policy.go`, and the seeds.
2. **P5.13:** the Settings screen: crew autonomy ceiling tiles, start policy, locked rules. Touches `crew/`, `SettingsPage`, and `crews.proto` (through lane H).
3. **P3.8:** the full Approvals screen (report-sharing kind, steward verdict, decider). Depends on P3.10 and P3.4.

## Lane J: apps linked to repos
Areas: `server/internal/registry`, `integration`, a migration, `AppsPage` and `AppDetailPage`.
1. **P5.1:** link a project as an app (`app.origin`, `integration.app_id`, `work_item.app_id`).
2. **P5.16:** routing rules in each repo (`.workbench/routing.yaml`). Touches `ingest/routing.go` (coordinate with lane C). Depends on P5.1.
3. **P2.12:** the "Made" screen. Touches `AppsPage` and `api/apps.go`. Depends on P2.13 (lane E).
4. **P5.2:** an Inbox tab on each app, and a Linked repos filter. Depends on P5.1 and P2.12.
5. **P5.4:** Ask an engineer. Depends on P5.1 and P2.12.
6. **P5.7:** the "Set up a software factory" screen. Depends on P5.1 and P5.6.
7. **P1.22:** the Dependency maintainer is report-only on makers' apps, enforced by the server. Depends on P5.1.

## Lane K: personal access (`/mcp`, CLI, activity)
Areas: `server/internal/identity`, `server/cmd/wb`, `mcptools` (person path), `audit`.
1. **P5.14:** the CLI and `/mcp` screen, with tokens and keys and `wb auth login`. Touches `identity`, `cmd/wb` and a new proto file. **[B]** the `WORKBENCH_CLI_CLIENT_ID` and `WORKBENCH_CLI_CLIENT_SECRET` OAuth client (setup checklist §9).
2. **P5.8:** person-facing work tools on `/mcp`, authorized as the person. Depends on P5.14.
3. **P2.11:** `work_item_start` and `work_item_ignore` for the requester from chat. Touches `mcptools/workitems.go`. Depends on P2.4.
4. **P5.12:** the Activity screen, with surface pills. Touches `audit`, `audit.proto` and `AuditPage`. Depends on P5.8.

## Lane L: connectors (MCP servers)
Areas: `scaffolds/`, the CI scaffold matrix, skills, `deploy/agents` (new files only).
1. **P4.1:** an MCP server scaffold, read-only by default.
2. **P4.2:** the `building-mcp-servers` skill, and `using-scaffolds` learns the new scaffold. Depends on P4.1.
3. **P4.3:** a connector builder agent. Depends on P4.2.
4. **P4.5:** the tester calls each tool against a draft target. Depends on P4.3.
5. **P4.8:** the Concierge plans connector asks as a goal for the connector builder, and the `building-mcp-servers` skill lists checked public sources (US Census data first) so a public connector needs no address from the requester (Brett, 15 Dec 2026).
6. **P4.9:** the connector builder as a crew bot template, so a crew can add one and route `connector` work items to it. Depends on P4.3.
7. **Later:** P4.4 (a credential form, **[B]** design), P4.6 (register and deploy with an approver; depends on P3.10), and P4.7 (the Library listing, **[B]** design of who may use it).

## Lane M: fleet graph
1. **P5.10:** a read-only `GetFleetGraph` API, in a new `graph.proto`. No dependencies.
2. **P5.11:** a read-only graph drawn under Crews (adds xyflow to `web/package.json`). Depends on P5.10 and P5.5.

## Lane V: images behind a $20 monthly cap (P0.14)
Brett approved image spend on 15 Dec 2026, capped at $20 a month. Read P0.14 in `docs/plan/two-users-build.md` first.
1. **The cap.**
   - Create a LiteLLM team `image-spend` with `max_budget: 20` and `budget_duration: 1mo` from up.sh's gateway functions, idempotently, beside the existing key code (`GATEWAY_KEY_PY`). Don't change how existing keys or tokens are minted or rotated.
   - Don't use `max_budget` in the model's `litellm_params`: without Redis it counts per worker in memory and resets when the gateway restarts, which happened on 15 Dec.
2. **The alias.**
   - Add `gemini-nano-banana-3` (Vertex AI, global endpoint) to `litellm-config.yaml` with `model_info.output_cost_per_image: 0.034`, pinned like the other prices.
   - Only keys under `image-spend` may call it. Keys with no `models` list can call every alias, so either give every other key an explicit list (crew keys, the platform agents' keys) or block the alias for them another way. A test must show a key outside the team being refused.
   - Do not add it to `deploy/model/models.yaml`: that list is offered to every crew's bots.
3. **The Designer.** Give the platform Designer (P2.16) a key under `image-spend` and a way to make an image, and keep crew bots off it. Generated images are stored where the chat can load them behind sign-in (no public URL).
4. **Images in chat** (web, lane E rules for `app.css`): in `ConversationPage.tsx` `PartView`, an image file part (by MIME type, `url` or inline bytes) renders inline with a tap to enlarge, instead of the link chip. Other files keep the chip.
5. **Proof before it's on.** In your PR, give the deployer the steps to run once it is deployed:
   - one test image through the Designer's key records $0.034 against `image-spend`;
   - a temporary test team capped at $0.05 is refused its second image (`budget_exceeded`), then is deleted;
   - features-check shows the alias metered.

   Until those pass, the deployer keeps the alias out of the live config.

## Not yet startable (dependencies outside one lane)
- P3.2–P3.7 and P3.9 (report schedules, delivery, the steward, dashboards). They wait on P3.1, P3.10 and P2.16.
  - **[B]** P3.3 needs the Teams app live.
  - **[B]** P3.4 needs a written policy for what counts as "personal" data.
- P2.14, P2.15 and P2.19 (the New goal, Goal in chat and phone screens). They wait on lanes F, G and A.
- P5.9 (the Concierge offers Library items) waits on P2.4 and P4.7.
- P5.15 (Lessons into conventions) waits on P2.8.
- P6.1–P6.6 (the workflow canvas) wait on P5.11, P5.16 and P3.10.
- **[B]** P1.14: the live end-to-end factory run on workbench-sample. It needs your go-ahead, after P1.30.

## Setup checklist (docs/setup-checklist.md): all need Brett
1. **[B]** Narrow who can reach Workbench: set the `WORKBENCH_ALLOWED_RANGES` secret, then I run `expose`. Add people to `WORKBENCH_USERS`, then publish the OAuth consent screen or add them as test users.
2. GitLab group or project webhook with pipeline, merge request, issue and comment events. Done for workbench-sample: Comments is ticked.
3. **[B]** Jira webhook (needs a Jira administrator).
4. **[B]** Jira settings: the variables `JIRA_BASE_URL`, `JIRA_USER`, `JIRA_ALLOWED_PROJECTS` and `JIRA_POLL_JQL`, and the secret `JIRA_TOKEN`. Then I run `tools` and `workbench`.
5. **[B]** Cloud Monitoring and Grafana alert webhooks (a channel and a contact point).
6. **[B]** Optional: the `WORKBENCH_INGEST_RANGES` secret, then I run `expose`.
7. **[B]** A GitOps agent (Config Sync, Flux or Argo CD) syncing `crews-gitops`, with a `read_repository` deploy token. Until then, merged Library installs change nothing.
8. **[B]** Teams bot: an Azure Bot, then the variables `TEAMS_BOT_APP_ID` and `TEAMS_TENANT_ID` and the secret `TEAMS_APP_PASSWORD`. Then I run `workbench` and `expose`, and you upload the app package.
9. **[B]** Housekeeping:
   - pin `LITELLM_IMAGE` to the digest now running;
   - create the `WORKBENCH_CLI_CLIENT_ID` and `WORKBENCH_CLI_CLIENT_SECRET` OAuth client, which lane K's P5.14 needs.

## Suggested first wave (no Brett input needed, no shared files)
These can all start in parallel:
- A1 (P0.6), after P1.30 merges
- C1 (P1.21), after P1.30 merges
- D1 (P2.1)
- E1 (P2.18), with E3 (P2.23) alongside
- F1 (P2.7)
- G1 (P2.8)
- H1 (P1.27)
- I1 (P3.10)
- J1 (P5.1)
- L1 (P4.1)
- M1 (P5.10)

B1 (P0.10) can go as far as switching the defaults to models that answer and are priced today.
