# Agents, bots, skills and models

This doc is for engineers who change or debug Workbench's agents. It covers:

- the platform agents that `up.sh builder` deploys (Concierge, builder and its helpers, Verifier, Designer, Analyst, agent builder, connector builder);
- the crew bot pack and how bots reach a crew's namespace;
- skills, the Library and lessons;
- how every model call goes through the model gateway, with its keys, budgets and image cap;
- the routing rules that hand incoming work to bots;
- the Claude Code builder pack that was retired, and what replaced it.

Tool servers and integrations have their own doc: [tools-and-integrations.md](tools-and-integrations.md).

## Contents

- [How agents run](#how-agents-run)
- [Platform agents](#platform-agents)
- [Deploying and changing a platform agent](#deploying-and-changing-a-platform-agent)
- [The crew bot pack](#the-crew-bot-pack)
- [Skills](#skills)
- [The Library](#the-library)
- [Lessons](#lessons)
- [Models and the model gateway](#models-and-the-model-gateway)
- [Image generation and its monthly cap](#image-generation-and-its-monthly-cap)
- [Routing rules](#routing-rules)
- [The retired Claude Code builder pack](#the-retired-claude-code-builder-pack)
- [Debugging checklist](#debugging-checklist)

## How agents run

Every agent is a kagent `Agent` made from an `AgentTemplate` (API `api.kagent.dev/v1alpha3`). Each one runs on the `kagent-default` harness (Google ADK) in a Substrate microVM worker. Shared helpers are `subAgent` entries with a `templateRef` (ADR 0006, [docs/adr/0006-agent-roster.md](../adr/0006-agent-roster.md)). They compile into the parent's runtime, and the parent hands over with `transfer_to_agent`.

A template has four parts:

| Part | Where it comes from |
| --- | --- |
| System prompt | `systemPromptFrom`, a key in a ConfigMap that `up.sh` builds from a Markdown file |
| Model | `modelConfig: {name: workbench-gemini}`, a ModelConfig that calls the model gateway |
| Tools | `tools:` entries naming a `RemoteMCPServer` and the tool names bound from it, some with `requireApproval` |
| Skills | `skills:` entries with an `oci` source (the skills image, by digest) and `path: skills/<name>` |

Two runtime defaults apply to every agent. They are set in [`deploy/helm/values-workbench.yaml`](../../deploy/helm/values-workbench.yaml): `config.runtimeDefaults.builtinTools.disableBash` and `disableFileSearch`. The [Skills](#skills) section says why.

## Platform agents

All platform agents live in kagent's namespace (`$NAMESPACE`, default `kagent`). All use ModelConfig `workbench-gemini`. Their templates are in [`deploy/agents/`](../../deploy/agents/). The prompts are the `*-gemini.md` files beside them, except the Verifier's, which is [`agents/prompts/verifier.md`](../../agents/prompts/verifier.md).

There is no separate "setup agent". In ADR 0022 ([docs/adr/0022-integration-setup-agent.md](../adr/0022-integration-setup-agent.md)) no model is in the token path. The Concierge only calls `integration_setup_offer`, and the server does the rest. See [tools-and-integrations.md](tools-and-integrations.md#the-integration-setup-agent).

| Agent (Agent name) | Job | Prompt (ConfigMap / key) | Tools bound | Skills | Template |
| --- | --- | --- | --- | --- | --- |
| Concierge (`workbench-concierge`) | Default chat agent (`messaging.defaultAgent`). Shapes a goal, shows the board, starts and ignores work items, offers Library entries and integration setup, and hands off to helpers | `workbench-concierge-prompt` / `concierge-gemini.md` | workbench-api: `workbench_get_requester`, `workbench_get_app`, `workbench_show`, `work_plan`, `work_board`, `library_offers`, `work_items_list`, `work_item_start`, `work_item_ignore`, `workflow_blocks`, `workflow_draft`, `integration_setup_offer`, `memory_recall`, `lesson_propose` | `shaping-a-goal`, `explaining-in-plain-words` | [`concierge-gemini.yaml.tmpl`](../../deploy/agents/concierge-gemini.yaml.tmpl). Subagents: Analyst, agent builder, Designer |
| Builder (`workbench-builder`) | Builds and changes apps: GitLab projects, checks, images, previews | `workbench-builder-prompt` / `builder.md` | workbench-api (all), gitlab-mcp (all), build-mcp, artifactregistry-mcp, cloudrun-mcp read tools. `cloudrun_deploy_preview`, `cloudrun_delete_preview_service`, `cloudrun_set_iam_invoker` and `cloudrun_share_preview` carry `requireApproval` | none | [`builder-gemini.yaml.tmpl`](../../deploy/agents/builder-gemini.yaml.tmpl) |
| Planner (subagent of builder) | Writes the plan; no tools | `workbench-builder-prompt` / `planner.md` | none | none | same file |
| Tester (subagent of builder) | Writes and runs checks | `workbench-builder-prompt` / `tester.md` | gitlab `get_project`, `list_files`, `get_file`, `commit_files`; build `run_checks`, `get_status` | none | same file |
| Reviewer (subagent of builder) | Reviews the change, read only | `workbench-builder-prompt` / `reviewer.md` | gitlab read tools | none | same file |
| Verifier (`workbench-verifier`) | Opens the preview in a real browser and reports evidence (ADR 0016) | `workbench-builder-prompt` / `verifier.md` | `work_report`, `work_board`; browser-mcp (all, no approval); gitlab `get_project`, `get_file` | none | [`verifier-gemini.yaml.tmpl`](../../deploy/agents/verifier-gemini.yaml.tmpl) |
| Designer (`workbench-designer`) | Looks at screens and drafts designs. It can make images with `design_make_image` | `workbench-designer-prompt` | browser-mcp without `browser_take_screenshot` (`open_page`, `read_text`, `click_element`, `fill_field`, `wait_for`, `set_screen_size`, `check_accessibility`, `close_session`); gitlab read; `workbench_get_app`, `work_report`, `memory_recall`, `lesson_propose`, `design_make_image` | `designing-screens`, `explaining-in-plain-words` | [`designer-gemini.yaml.tmpl`](../../deploy/agents/designer-gemini.yaml.tmpl) |
| Analyst (`workbench-analyst`) | Answers data questions in BigQuery and makes reports and dashboards | `workbench-analyst-prompt` | bigquery `list_datasets`, `list_tables`, `get_schema`, `dry_run_query`, `run_query`; workbench-api `workbench_get_requester`, `workbench_show`, `work_report`, `report_schedule`, `report_make_dashboard`, `memory_recall`, `lesson_propose` | `building-reports` | [`analyst-gemini.yaml.tmpl`](../../deploy/agents/analyst-gemini.yaml.tmpl) |
| Agent builder (`workbench-agent-builder`) | Drafts a crew bot from a conversation | `workbench-agent-builder-prompt` | `bot_options`, `bot_draft`, `library_offers`, `workbench_get_requester`, `memory_recall`, `lesson_propose` | `building-bots`, `explaining-in-plain-words` | [`agent-builder-gemini.yaml.tmpl`](../../deploy/agents/agent-builder-gemini.yaml.tmpl) |
| Connector builder (`workbench-connector-builder`) | Builds an MCP server (a "connector") in GitLab, starts a test copy, tries its tools and asks for deploy | `workbench-connector-builder-prompt` / `connector-builder.md` | workbench-api `work_report`, `memory_recall`, `lesson_propose`, `connector_test_copy`, `connector_try_tool`, `connector_status`, `connector_request_deploy`, `connector_share`, `connector_list`; gitlab `list_templates`, `create_project`, `get_project`, `list_files`, `get_file`, `commit_files`, `restore_from_template`, `get_pipeline_status`; build `run_checks`, `get_status` | `building-mcp-servers` | [`connector-builder-gemini.yaml.tmpl`](../../deploy/agents/connector-builder-gemini.yaml.tmpl) |
| Connector reviewer (subagent of connector builder) | Reviews the connector's code, read only | `workbench-connector-builder-prompt` / `connector-reviewer.md` | gitlab read tools | none | same file |

The `workbench-api` RemoteMCPServer is Workbench's own MCP endpoint, served by the server on kagent's `/mcp`. Its tools are in [`server/internal/mcptools/`](../../server/internal/mcptools/). `up.sh smoke` creates it ([`deploy/smoke/smoke.yaml.tmpl`](../../deploy/smoke/smoke.yaml.tmpl)) with label `kagent.dev/discovery: disabled`. Its `Authorization` header is a placeholder (`Bearer kagent-credential-injected`) that Substrate replaces with the caller's credential on egress.

### What each agent needs before it deploys

| Agent | Needs | Set up by |
| --- | --- | --- |
| Builder and helpers | ModelConfig `workbench-gemini` routed through the gateway, a running gateway, the agents' gateway key, RemoteMCPServer `gitlab-mcp`, Substrate able to pull the skills image | `up.sh builder` checks all of these first (`phase_builder`, `atelet_registry_check`) |
| Verifier | Bucket `$PROJECT_ID-workbench-evidence` (deleted after 90 days); `wb-verifier` service account with object create; the server's service account with object view | `apply_verifier` in [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh) |
| Analyst | Service account `wb-analyst` with `roles/bigquery.jobUser`, Workload Identity for `workbench-tools/bigquery-mcp`, READER on each dataset in `ANALYST_DATASETS` (the audit dataset is refused). `bigquery-mcp` from [`deploy/tools/bigquery.yaml.tmpl`](../../deploy/tools/bigquery.yaml.tmpl) with `ANALYST_BQ_LOCATION` (default `US`) and `ANALYST_MAX_BYTES_BILLED` (default 1 GiB) | `apply_analyst` |
| Designer | RemoteMCPServer `browser-mcp` | `apply_designer` |
| Concierge, agent builder, connector builder | The `workbench-api` RemoteMCPServer and the skills image | `apply_concierge`, `apply_agent_builder`, `apply_connector_builder` |

Which datasets the Analyst may read depends on `ANALYST_DATASETS` at deploy time (set by hand; check live).

## Deploying and changing a platform agent

`up.sh builder` (`phase_builder` in [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh)) does it all in one pass:

1. Builds ConfigMap `workbench-builder-prompt` from `deploy/agents/{builder,planner,tester,reviewer}-gemini.md` and `agents/prompts/verifier.md`.
2. Applies `builder-gemini.yaml.tmpl` and waits for `agent/workbench-builder`.
3. Runs `apply_verifier`, then `skills_image`, `apply_analyst`, `apply_designer`, `apply_agent_builder`, `apply_concierge`, `apply_connector_builder` and `apply_bot_pack`.

Templates are filled by `render_agent`, which runs Python `string.Template` over `${NAMESPACE}` and `${SKILLS_IMAGE}`. Prompts are filled by `render_prompt`, which substitutes `${NAMESPACE}`. The builder template is filled directly, without `render_agent`.

Run it from the Deploy workflow ([`.github/workflows/deploy.yaml`](../../.github/workflows/deploy.yaml), phase `builder`) or locally:

```sh
deploy/gcp/up.sh builder
```

To change a prompt, edit the Markdown file and rerun `builder`. To bind a new tool, add it to the template's `tools:` list. If the tool is in an always-ask class in [`tools/policy/table.json`](../../tools/policy/table.json), add `requireApproval` for it. No test checks the platform templates in `deploy/agents/` against that table (not confirmed in the repo), so check by hand. For the bot pack, `TestSeedsMatchTheirAgents` in [`server/internal/bot/seeds_test.go`](../../server/internal/bot/seeds_test.go) checks that each template binds exactly the tools its seed grants. It doesn't check that the tool names exist on the server.

To check that a deployed template names real skills, [`server/internal/library/repo_skills_test.go`](../../server/internal/library/repo_skills_test.go) (`TestRepoSkillsLoad`) loads every skill through the same ADK skill source the harness uses. It also checks that every `path: skills/<name>` in the templates exists. [`deploy/gcp/test_render_agent.sh`](../../deploy/gcp/test_render_agent.sh) tests the renderer.

## The crew bot pack

Crew bots are agents that run in a crew's own namespace (`crew-<slug>`) for that crew's work. The pack is in [`agents/bots/`](../../agents/bots/):

| File | What it is |
| --- | --- |
| [`agenttemplates.yaml`](../../agents/bots/agenttemplates.yaml) | One AgentTemplate per bot. All use `workbench-gemini` and `kagent-default`, with no skills |
| [`agents.yaml`](../../agents/bots/agents.yaml) | The Agents, one per template |
| [`prompts/`](../../agents/bots/prompts/) | One prompt per bot. `review-panel` and `review-panel-oss` share `review-panel.md` |
| [`kustomization.yaml`](../../agents/bots/kustomization.yaml) | Builds ConfigMap `workbench-bot-prompts` (`disableNameSuffixHash`) and the objects, in placeholder namespace `crew-pilot` |
| [`seeds/`](../../agents/bots/seeds/) | `*.bot.yaml` bot definitions that a person imports in the app (`BotService.ImportBot`). They arrive as drafts |

The pack has 15 bots: `ci-watcher`, `mr-reviewer`, `dependency-maintainer`, `oncall-investigator`, `triage`, `implementer`, `docs-writer`, `approval-reviewer`, `concierge`, `analyst`, `review-panel`, `review-panel-oss`, `designer`, `connector-builder` and `agent-builder`.

The server embeds copies: [`server/internal/bot/pack/`](../../server/internal/bot/pack/) is identical to the pack, and [`server/internal/bot/templates/`](../../server/internal/bot/templates/) is identical to `seeds/` (plus `templates.go`). Change both sides together. The tests in [`server/internal/bot/`](../../server/internal/bot/) (`seeds_test.go`, `templates_test.go`, `agents_test.go`) read these files.

### How bots get into a crew

There are two paths. Both end with Agents in the crew's namespace.

1. **`up.sh bots`** (`phase_bots`, `apply_bot_pack`). It reads the crews from `workbench.crew` in the database. If it can't, it falls back to namespaces labelled `workbench.dev/crew`.
   - `BOT_CREWS` limits the crews.
   - For each crew it renders the kustomization with the namespace rewritten. It applies each bot only where the RemoteMCPServers that bot needs exist, then waits up to `BOTS_WAIT` (default `2m`).
   - It skips Agents labelled `workbench.dev/managed-by=workbench-server`, because the server owns those (P1.29).
   - Objects it applies carry label `workbench.dev/bot`.
   - It also updates the Substrate credential policy for crews (`crew_credential_policy`, ConfigMap `k8s-credential-provider-namespace-policy` in `ate-system`).
2. **The server** applies a bot's Agent when someone creates, imports or changes it in the app ([`server/internal/bot/kagent.go`](../../server/internal/bot/kagent.go), [`agents.go`](../../server/internal/bot/agents.go)). Crew templates in [`agents/crews/defaults.yaml`](../../agents/crews/defaults.yaml) list the bots a new crew starts with. The server embeds a copy at [`server/internal/autocreate/defaults/`](../../server/internal/autocreate/defaults/).
   - The `platform` crew gets `triage`, `implementer` (draft), `mr-reviewer`, `ci-watcher`, `dependency-maintainer` (suggested), `docs-writer` (suggested) and `oncall-investigator`.
   - Templates `team`, `factory` and `maker` say what other crews start with. `maker` gets `concierge` and `analyst`.

### The prerequisites the server copies into each crew

A bot's template names its model, harness and tool servers by local name. So each crew namespace needs its own copies. The server's reconciler makes them ([`server/internal/crew/provision.go`](../../server/internal/crew/provision.go)):

| Object | Function | Detail |
| --- | --- | --- |
| Gateway key Secret `litellm-key` (key `key`) | `SyncGateway` | One LiteLLM virtual key per crew, issued if missing or unknown to the gateway, with the crew's monthly budget |
| ModelConfig `workbench-gemini` | `SyncGateway` | Provider OpenAI, model `crews.liteLLM.agentModel`, base URL the gateway, API key from `litellm-key`. Labels `app.kubernetes.io/managed-by: workbench`, `workbench.dev/metering: gateway` |
| ModelConfig per listed model | `SyncGateway`, `ModelConfigFor` | One per alias on the organisation's list (`crews.liteLLM.models`), for bots that pick a model (for example `review-panel` on `gemini-4-neon`) |
| Harness `kagent-default` and its Substrate WorkerPool | `SyncBots` | Copied from `botPrerequisites.from` (kagent's namespace). `BOT_WORKER_REPLICAS` sets `workerPoolReplicas` |
| RemoteMCPServers | `SyncBots` | Always `workbench-api`, `gitlab-mcp`, `build-mcp` (`DefaultBotServers`). If the platform has them: `cloudrun-mcp`, `jira-mcp`, `bigquery-mcp` (`DefaultOptionalBotServers`). Copies keep the platform spec, so they call the same in-cluster service |

`SyncBots` keeps objects that Workbench did not copy and never removes anything. If the platform namespace lacks a required object, it reports `ErrPlatformIncomplete` and provisioning goes on without it.

These come from the `crews` block that `platform_config` in [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh) writes into the server's config:

- `crews.liteLLM`: url, master key file, `agentModel`, `hiddenModels` and `models`;
- `crews.botPrerequisites.from`: `$NAMESPACE`;
- `crews.defaultMonthlyBudgetCents`: from `CREW_DEFAULT_BUDGET_USD`, default 20.

### Known problem in the pack

`oncall-investigator` binds a jira-mcp tool named `jira_search`. The real tool is `jira_search_issues` ([`tools/policy/table.json`](../../tools/policy/table.json)). The wrong name appears in:

- [`agents/bots/agenttemplates.yaml`](../../agents/bots/agenttemplates.yaml) (the line marked `# assumed (jira-mcp)`);
- `agents/bots/seeds/oncall-investigator.bot.yaml`;
- `agents/bots/prompts/oncall-investigator.md`;
- their copies under `server/internal/bot/`.

Until this is fixed, the bot can't search Jira.

## Skills

A skill is a folder with a `SKILL.md`: guidance an agent reads when it needs it. Skills grant no tools. Workbench has three kinds.

### 1. Repository skills for platform agents (the skills image)

The 13 skills in [`agents/skills/skills/`](../../agents/skills/skills/) are:

- `building-bots`, `building-internal-apps`, `building-mcp-servers`, `building-reports`;
- `deploying-previews`, `designing-app-screens`, `designing-screens`, `emitting-components`;
- `explaining-in-plain-words`, `requesting-production`, `shaping-a-goal`, `using-scaffolds`;
- `working-with-bigquery-data`.

They reach the platform agents in an OCI image, not through prompts:

- `skills_image` in [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh) builds [`agents/image/skills.Dockerfile`](../../agents/image/skills.Dockerfile) (`FROM scratch`) with [`deploy/gcp/skills-cloudbuild.yaml`](../../deploy/gcp/skills-cloudbuild.yaml). The result is `$REGISTRY/workbench-skills:<commit>`.
- The tag is the last commit that changed `agents/skills` (`skills_pin`). `skills_pin` refuses a shallow checkout, uncommitted skill changes, or a commit that isn't on the remote. That is why the Deploy workflow checks out full history.
- The image is built once per commit.
- The templates name it by digest (`source.oci: ${SKILLS_IMAGE}`, `path: skills/<name>`). Substrate mounts it before the agent starts, and the agent reads a skill with `load_skill`.
- Substrate's node agent (atelet) pulls it with registry credentials from [`deploy/gcp/atelet-values.yaml`](../../deploy/gcp/atelet-values.yaml) (`atelet_registry_access` in up.sh). `phase_builder` runs `atelet_registry_check` first.

The skills image came after Git skill sources. Loading skills from Git crashed the Analyst's golden build, because Substrate's golden build may reach only kagent (commit 9733a3b, then replaced by 69c2aea).

Which agent loads which skill is in the [platform agents table](#platform-agents). Skills on disk that no template names are still in the image. They reach no agent until a template lists them.

### 2. Library skills for crew bots (prompt sections)

A crew bot pins published Library skills in `spec.skills` by entry, version and the digest that was reviewed. The flow is in [`server/internal/bot/skills.go`](../../server/internal/bot/skills.go) (`resolveSkills`, `skillsSection`) and [`server/internal/library/skillpin.go`](../../server/internal/library/skillpin.go) (`PinnedSkill`):

1. The server resolves each pin when it is set, and again each time it applies the bot's Agent.
2. The Library rebuilds the version's artifact and checks its digest. The skill must be published and usable by the crew.
3. The text of `SKILL.md`, without front matter, goes into the bot's system prompt under a `## Skills` heading.

All skills on one bot may add at most 24 KiB (`MaxSkillText` in [`server/internal/bot/definition.go`](../../server/internal/bot/definition.go)). A digest must be `sha256:` plus 64 hex digits. ADR 0010's amendment covers this ([docs/adr/0010-bots.md](../adr/0010-bots.md)).

### 3. Skills drafted from lessons

When a lesson recurs often enough, the Library drafts a skill from it (`library.LessonSkills`, [`server/internal/library/lessons.go`](../../server/internal/library/lessons.go)). It goes through review like any other entry. See [Lessons](#lessons).

### Why bash is off

The default harness gives every agent `bash` and file tools in its sandbox. The gateway key never enters the sandbox, because Substrate's egress proxy injects it. But from `bash` an agent could call the gateway or a bound MCP server directly, and so step outside its tool list and its approval gates. So:

- [`deploy/helm/values-workbench.yaml`](../../deploy/helm/values-workbench.yaml) sets `disableBash` and `disableFileSearch` for every agent (#211).
- `bash_off_check` in `up.sh workbench` fails the deploy if they aren't set.
- Code that a skill needs to run is an MCP tool bound with `requireApproval`, which pauses for a person in Workbench chat.

## The Library

The Library (ADR 0012, [docs/adr/0012-library.md](../adr/0012-library.md); code in [`server/internal/library/`](../../server/internal/library/)) holds reviewed, versioned entries that crews share.

| Aspect | How it works |
| --- | --- |
| Kinds | The five in ADR 0012, plus `bot`, added in code (`KindBot` in [`manifest.go`](../../server/internal/library/manifest.go)) |
| Lifecycle | `draft` → `in_review` → `published` → `deprecated` → `retired` |
| Storage | OCI artifacts at `<repository>/<kind>/<entry id>:<semver>` ([`oci.go`](../../server/internal/library/oci.go)). The repository is `${REGION}-docker.pkg.dev/$PROJECT_ID/workbench-library` (`platform_config` in up.sh) |
| Review | Publishing needs approval from `reviewerGroups` (`workbench-platform`) |
| Install | An install is a merge request into the crew's GitOps project ([`gitops.go`](../../server/internal/library/gitops.go)). Settings: `gitops` provider GitLab, `pathTemplate: crews/{crew}`, `reconcileInterval: 30s` |
| Agent tools | `library_search` and `library_offers` ([`server/internal/mcptools/`](../../server/internal/mcptools/)) |
| Seeding | [`server/cmd/library-seed/`](../../server/cmd/library-seed/) and [`seed.go`](../../server/internal/library/seed.go) |

The bot library ([`server/internal/botlib/botlib.go`](../../server/internal/botlib/botlib.go), P1.26) lets a crew publish one of its bots as an entry of kind `bot`. Another crew then either:

- **uses** it: the bot follows each new version unless pinned, and keeps the using crew's autonomy, run cap and tool grants; or
- **copies** it in: the bot becomes crew-owned and stops following.

A library bot is never wider than the using crew's ceiling and grants. Export and import remain for moving bots between Workbench installs.

## Lessons

Lessons (ADR 0011, [docs/adr/0011-lessons.md](../adr/0011-lessons.md); code in [`server/internal/lesson/`](../../server/internal/lesson/)) are things agents learn and recall.

- **Tools.** `lesson_propose` records a lesson. `memory_recall` finds lessons by meaning. Both are bound on most platform agents.
- **Scopes.** Person, app, repository, crew and organisation.
- **Storage.** Embeddings live in Postgres with pgvector, using the `workbench-postgres` image.
- **Consolidation.** Runs hourly ([`consolidate.go`](../../server/internal/lesson/consolidate.go)). A summarizer model judges how two lessons relate. After three recurrences, the Library drafts a skill.
- **Models.** Lessons call the gateway with their own key:
  - key alias `workbench:lessons`, budget `LESSONS_BUDGET_USD` (default none);
  - embedding model `LESSONS_EMBEDDING_MODEL` (default `text-embedding-005`);
  - chat model `LESSONS_CHAT_MODEL` (default `gemini-3.5-flash-lite`).

  These go into config as `lessons.gateway` ([`gateway.go`](../../server/internal/lesson/gateway.go)).

## Models and the model gateway

Every model call goes through the model gateway, a LiteLLM proxy. No agent or service holds a provider key. ADR 0019 ([docs/adr/0019-model-choice.md](../adr/0019-model-choice.md)) records the decision and "Phase 0, as built".

### The gateway

| Item | Value | Source |
| --- | --- | --- |
| Where | Deployment and Service `model-gateway`, namespace `workbench-system`, port 4000. Agents use `http://model-gateway.workbench-system.svc.cluster.local:4000/v1` | [`agents/model-gateway/gateway.yaml`](../../agents/model-gateway/gateway.yaml), [`deploy/gateway/kustomization.yaml`](../../deploy/gateway/kustomization.yaml) |
| Image | `LITELLM_IMAGE`, default `ghcr.io/berriai/litellm-non_root:main-stable`. The workflow can pin it with variable `LITELLM_IMAGE` (set by hand; check live) | `up.sh` header |
| Size | Base file: 2 replicas, 4 workers. The deploy overlay patches it to 1 replica and 1 worker | `deploy/gateway/kustomization.yaml` |
| Database | Its own Postgres, StatefulSet `model-gateway-db`, holding virtual keys, budgets and spend | [`deploy/gateway/postgres.yaml`](../../deploy/gateway/postgres.yaml) |
| Vertex AI | The gateway pod's Workload Identity principal (`workbench-system/model-gateway`) gets `roles/aiplatform.user`. No key file | `phase_gateway` |
| Ingress | NetworkPolicy allows `ate-system` (agent egress), `workbench-system` and the controller in kagent's namespace | `gateway.yaml`, namespace patched by the overlay |
| Model aliases | [`agents/model-gateway/litellm-config.yaml`](../../agents/model-gateway/litellm-config.yaml). Settings: `request_timeout` 900, `num_retries` 2, `turn_off_message_logging` true | |
| Callbacks | `workbench_usage.usage_reporter` posts each call's usage, HMAC-signed, to the server's `/hooks/usage` (`WORKBENCH_USAGE_URL`). `workbench_images.image_guard` enforces the image cap | [`workbench_usage.py`](../../agents/model-gateway/workbench_usage.py), [`workbench_images.py`](../../agents/model-gateway/workbench_images.py) |

The key never enters an agent's microVM. The ModelConfig names a Secret, and Substrate's egress proxy injects the key on the way out.

### Secrets and keys

`phase_gateway` in [`deploy/gcp/up.sh`](../../deploy/gcp/up.sh) creates these Secrets and keys. Secret values are generated into `.state` and never printed.

| Name | What it is |
| --- | --- |
| Secret `model-gateway` (`master-key`, `database-url`, `usage-secret`) | The gateway's master key, DB URL and the HMAC key for usage reports |
| Secret `model-gateway-db` (`password`) | The gateway database password |
| Agents key, alias `workbench-agents`, Secret `workbench-gateway-key` (key `api-key`) in kagent's namespace | Used by all platform agents through `workbench-gemini`. Monthly budget `AGENTS_BUDGET_USD`, default 100 |
| Lessons key, alias `workbench:lessons` | See [Lessons](#lessons) |
| Per-crew keys, Secret `litellm-key` | Issued by the server (see [prerequisites](#the-prerequisites-the-server-copies-into-each-crew)). Budget per crew, default `CREW_DEFAULT_BUDGET_USD` (20) |
| Image key, alias `workbench:designer-images` | Held by the server only. See [Image generation](#image-generation-and-its-monthly-cap) |

Keys are issued by `GATEWAY_KEY_PY`, a script run inside the gateway pod with the master key. Keys go in on stdin, with `budget_duration` `1mo`.

- `ROTATE_GATEWAY_KEYS=1` issues fresh keys.
- `REVOKE_DIRECT_KEYS=1` (used by `phase_model`) revokes the old direct Vertex keys from before the gateway (`workbench-gemini`, `workbench-vertex-key`).

### Which model each agent uses

`up.sh model` (`phase_model`) works like this:

1. It picks `GEMINI_MODEL`: the first of `GEMINI_CANDIDATES` (default `gemini-3.8-flash gemini-3.5-flash-lite gemini-3-flash-preview`) that answers through the gateway (`gateway_answers`).
2. It writes ModelConfig `workbench-gemini` from [`deploy/model/gemini.yaml.tmpl`](../../deploy/model/gemini.yaml.tmpl): provider OpenAI, model `${GEMINI_MODEL}`, key Secret `${AGENTS_KEY_SECRET}`, label `workbench.dev/metering: gateway`. It also writes a check agent, `workbench-gemini-check`.
3. `render_model_list` writes a ModelConfig `workbench-model-<alias>` for each alias in [`deploy/model/models.yaml`](../../deploy/model/models.yaml) that answers, labelled `workbench.dev/model-list`.
4. It runs a real chat through the check agent.

Every platform agent and every pack bot names `workbench-gemini`. So they all run on the one model `phase_model` picked, unless a crew bot's definition picks a model from the list.

The organisation's model list is [`deploy/model/models.yaml`](../../deploy/model/models.yaml):

| Alias | Intended use (from the file) |
| --- | --- |
| `gemini-3.8-flash` | Default for bots and helpers |
| `gemini-3.5-flash-lite` | Cheap |
| `gemini-4-neon` | Builder and reviews; the `review-panel` seed uses it |
| `gpt-oss-120b` | A second model family for the review panel (`review-panel-oss`) |

The file also notes the models that are waiting:

- Claude Sonnet and Haiku wait on Vertex quota;
- Kimi K2 waits on Model Garden terms;
- the image model is never on the list.

`BOT_HIDDEN_MODELS` (default `claude-opus-5-5, gemini-2.5-flash`) hides aliases from the app's model picker (`crews.liteLLM.hiddenModels`).

### Checking the gateway

| Command | What it checks |
| --- | --- |
| `deploy/gcp/up.sh gateway-check` | Read only: the gateway's pods, events and last logs (`phase_gateway_check`). Secret env lines are filtered out |
| `deploy/gcp/up.sh gateway-models` | Calls every chat alias once, capped at one output token, and shows the cost LiteLLM put on it (`phase_gateway_models`, about a cent). A model priced at $0 is one no budget stops |
| `deploy/gcp/up.sh vertex-models` | Which Vertex models the project can call ([`deploy/model/vertex_models.py`](../../deploy/model/vertex_models.py)) |

## Image generation and its monthly cap

Only the server makes images, through the tool `design_make_image` ([`server/internal/mcptools/images.go`](../../server/internal/mcptools/images.go), [`server/internal/images/images.go`](../../server/internal/images/images.go)).

- It makes one image at a time with the image key.
- It stores the image in its own database. There is no public URL.
- The agents allowed to call it are listed in config `images.agents`: `$NAMESPACE/workbench-designer` and `$NAMESPACE/workbench-concierge` (`platform_config` in up.sh). Model `gemini-nano-banana-3`, `priceUsd` 0.034.

The cap is a LiteLLM team, `image-spend`, with `max_budget` `IMAGE_SPEND_USD` (default 20) and `budget_duration` `1mo`. The image key belongs to that team. [`agents/model-gateway/workbench_images.py`](../../agents/model-gateway/workbench_images.py) (`image_guard`) adds checks that LiteLLM alone doesn't make:

- It refuses the image alias to any key outside the team. A key with no `models` list could otherwise call every alias.
- It allows `/v1/images/generations` only with `n=1`.
- It refuses a call that would take the team past its budget. It counts calls in flight in memory, and it fails closed when the team has no budget.
- A refusal is HTTP 400 with `budget_exceeded` when the cap is the reason, and 403 otherwise.
- It hides image aliases from `/v1/models` for other keys.

| Phase | What it does | Cost |
| --- | --- | --- |
| `up.sh image-spend` | Creates or updates the team and key. Not part of `all`; run it by hand | none |
| `up.sh image-spend-check` | Proves a key outside the team gets 403 | none |
| `up.sh image-spend-proof` | Makes two images in team `image-spend-proof` | about $0.07 |

Whether `image-spend` has been run on the live cluster is not confirmed in the repo (set by hand; check live).

## Routing rules

Incoming work (GitLab pipelines, merge requests and issues; Jira; alerts; Teams messages) is routed to a bot in a crew by rules (ADR 0009, [docs/adr/0009-work-ingestion.md](../adr/0009-work-ingestion.md)).

**Central rules: [`deploy/routing/rules.yaml`](../../deploy/routing/rules.yaml).**

- **Loading.** `up.sh workbench` mounts the file from a ConfigMap (`--set-file routingRules=...`). The server reads it at start (`ingest.routingRulesFile`) and records its hash with every decision.
- **Changing.** Change it by merge request, with a platform engineer's review, then redeploy the `workbench` phase.
- **Matching.** Rules are tried in order and the first match wins. Match fields are `source`, `kind`, `state`, `label`, `component`, `pipeline`, `alertName` and `project`. Values are globs, and a list matches any of its values.
- **Actions.** `route` (needs `bot` and `crew`) or `ignore`.
- **The default.** `unrouted`: the item stays visible for someone to add a rule and replay.
- **Current rules.**
  - Quiet pipelines (success, canceled, skipped) are ignored.
  - Failed pipelines in `thehaymaker-workbench/apps/*` go to `ci-watcher`.
  - Merge requests go to `mr-reviewer`.
  - New Jira `OPS` tickets go to `triage`.
  - Open or firing alerts go to `oncall-investigator`.
  - Teams `@platform` mentions go to `triage`.
  - All of these go to the `platform` crew.

The file's header comment covers what comes before the rules:

- the integration's label filter;
- comments on a bot's own branch, which go to that bot as a review or fix round;
- merge request events with no new commits since the last review, which are ignored;
- threads that Triage has handed off, which stay with the bot holding them.

GitLab issues arrive only when opened or reopened. No central rule routes them, so they go to the integration's default bot, normally `triage`.

**Per-repository rules** are described in [docs/routing-in-repos.md](../routing-in-repos.md).

- A linked app's repository may keep `.workbench/routing.yaml` on its default branch.
- It has the same shape, but leaves out `crew`. It can route only to the owning crew's bots, and naming another crew makes the file invalid.
- A valid file replaces the central rules for that repository. The two are not merged.
- Workbench reads the file when the project is linked, then every five minutes, and when someone presses "Check again".
- An invalid file changes nothing: the last good rules stay in force.
- The file may be at most 64 KiB.

## The retired Claude Code builder pack

Workbench first had a Claude Code builder pack: Claude Code agents on a `workbench-claude` harness, with prompts under `agents/prompts/`. It was retired on 15 Dec 2026 in PR #158 (review finding A8; see [`agents/README.md`](../../agents/README.md)), for three reasons:

- there was no Claude quota on Vertex;
- its Agent name clashed with `workbench-builder`;
- its `bigquery-mcp` binding had no `requireApproval`.

To bring it back, start from commit `d7ddf2b` (the head of PR #151).

What replaced it:

- the Gemini builder family in [`deploy/agents/`](../../deploy/agents/) on `kagent-default`, deployed by `up.sh builder`;
- the bot pack in [`agents/bots/`](../../agents/bots/) for crews;
- the skills image for skills.

Only [`agents/prompts/verifier.md`](../../agents/prompts/verifier.md) remains under `agents/prompts/`.

## Debugging checklist

| Symptom | Where to look |
| --- | --- |
| Agent shows not ready after `up.sh builder` | `kubectl -n kagent describe agent <name>`. Then check the skills image pull (`atelet_registry_check`, atelet logs in `ate-system`) and that `SKILLS_IMAGE` is a digest |
| Agent answers "model not found" or 401 | `kubectl -n kagent get modelconfig workbench-gemini -o yaml`. Check the key Secret exists, then run `up.sh gateway-check` and `gateway-models` |
| Crew bot never starts | Crew namespace: `litellm-key`, ModelConfig `workbench-gemini`, Harness `kagent-default`, WorkerPool and the RemoteMCPServers the bot binds. The server log shows `ErrPlatformIncomplete` if the platform lacks one |
| Agent can't call a tool it is meant to have | The name in its template against [`tools/policy/table.json`](../../tools/policy/table.json). See the `jira_search` problem above |
| A crew's spend stops | The crew's budget in the app, and the gateway's key spend. A 400 `budget_exceeded` means the budget is reached |
| Images refused | 403: the key isn't in team `image-spend`. 400 `budget_exceeded`: the month's cap is reached |
| Work item stays unrouted | No rule matched. Add one in `deploy/routing/rules.yaml` or the repository's file, then replay |
