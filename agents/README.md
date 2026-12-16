# Workbench agents: skills, bots, crews and the model gateway

What lives here now:

| Path | What it is |
| --- | --- |
| `skills/plugin.json` + `skills/skills/*/SKILL.md` | The twelve skills (below), as one [Agent Plugins](https://agent-plugins.org) package. |
| `image/skills.Dockerfile` | `FROM scratch` OCI artifact holding `skills/`, in the layout `server/internal/library/oci.go` also builds. Not used: the platform agents load skills from Git (P2.26, below). |
| `prompts/verifier.md` | The Verifier's prompt. `deploy/gcp/up.sh builder` puts it in the `workbench-builder-prompt` ConfigMap for `deploy/agents/verifier-gemini.yaml.tmpl`. |
| `bots/` | The crew bot pack (ADR 0010, 0021), applied to every crew's namespace by `up.sh bots`. |
| `crews/` | The default crews (P1.25). |
| `model-gateway/` | The LiteLLM model gateway every agent calls through (below). |

The agents themselves are in `deploy/agents/`: the builder with its planner,
tester and reviewer, the Concierge, the Analyst, the Designer, the connector
builder and the Verifier, all on kagent's default harness and the
`workbench-gemini` ModelConfig, deployed by `deploy/gcp/up.sh`.

## Retired: the Claude builder pack

This directory used to hold a second builder stack for kagent's Claude
harness: the `workbench-builders` namespace, Harness and ModelConfig
`workbench-claude`, AgentTemplates and Agents `workbench-builder`,
`workbench-reviewer` and `workbench-verifier`, two SandboxTemplates, its
RemoteMCPServers and EgressPolicies, the builder and toolchain images
(`image/Dockerfile`), and `prompts/builder.md` and `prompts/reviewer.md`.
It was applied by hand with `kubectl apply -k agents/` and never deployed by
`up.sh`.

Brett retired it on 15 Dec 2026 (review fix plan, finding A8) because this
project has no Claude quota on Vertex AI, and because the pack had fallen
behind: it defined `workbench-builder` like the Gemini builder does, so
whichever was applied last won, and it bound `bigquery-mcp` without
`requireApproval`, so deletion and spend calls never paused. To bring it back
once there is Claude quota, start from the files at commit `d7ddf2b`
(`git show d7ddf2b:agents/agenttemplates.yaml` and so on, PR #151's head,
which has the latest prompts), give its agents names of their own, and gate
`bigquery-mcp` before applying it.

## Skills

Skills reach agents two ways (P2.26 in `docs/plan/two-users-build.md`; Brett
picked options A and D on 15 Dec 2026):

- **The twelve skills here reach the platform agents in the skills image
  (option D, Brett 15 Dec 2026; image first, 16 Dec 2026).** `up.sh`
  (`skills_pin`, `skills_image`) builds `image/skills.Dockerfile` from this
  folder in Cloud Build as `$REGISTRY/workbench-skills`, tagged with the last
  commit that changed `agents/skills`, once per such commit, and refuses
  when the working tree differs from that commit or the remote does not
  have it yet. Each platform agent's AgentTemplate (`deploy/agents/*.yaml.tmpl`)
  lists its skills by folder (`skills/<name>`) in that image, pinned by
  digest. kagent's Substrate mounts the image before the agent starts, so
  the agent downloads nothing. Substrate's node agent (atelet) pulls it
  itself, signed in through GKE's registry helper as `ate-system/atelet`,
  which may read only the workbench repository
  (`deploy/gcp/atelet-values.yaml`, up.sh `atelet_registry_access`). The agent sees each skill's name and
  description and reads the whole skill only when it calls `load_skill`.
  So a skill changes on a live agent only through a reviewed pull request
  and a deploy, and a deploy that changes no skill restarts no agent.
  Skills are not loaded from Git: kagent fetches a Git source during the
  agent's golden build, which may reach only kagent itself, so the agent
  crashed there (16 Dec 2026).
- **Skills made in the Library reach crew bots as prompt sections (option
  A).** Being built: a bot pins a published version, and the server checks
  its digest when it writes the bot's prompt.

**No agent has bash (Brett, 15 Dec 2026).** kagent's default (ADK) harness
gives every agent `bash`, `list_files` and `grep_file`, with skills or
without, and `bash` runs with no approval. The gateway key itself never enters the sandbox (Substrate adds it
on the way out), but from bash an agent could call the model gateway or any
MCP server it is bound to directly and step around its tool list. So
`deploy/helm/values-workbench.yaml` sets
`config.runtimeDefaults.builtinTools.disableBash` and `disableFileSearch`
(#211), and up.sh's workbench phase (`bash_off_check`) fails if the
controller's configuration does not turn bash off. `read_file`, `write_file`
and `edit_file` have no switch and stay; they work only in the agent's own
workspace. **When a skill needs to run code,
give the agent an MCP tool for that job, bound with `requireApproval`**, so it
pauses for a person in Workbench chat like any other approval. Never turn
bash back on for a skill.

Which agent loads which skill: `building-reports` the Analyst,
`designing-screens` and `explaining-in-plain-words` the Designer,
`shaping-a-goal` and `explaining-in-plain-words` the Concierge,
`building-mcp-servers` the connector builder, and `building-bots` and
`explaining-in-plain-words` the agent builder. Their prompts tell them to
load these with `load_skill`. `server/internal/library` (`TestRepoSkillsLoad`)
checks that every skill here loads with the ADK skill reader kagent uses and
that each template names a skill that exists. To give a platform agent a
skill, add it to the agent's `skills:` list the same way; do not paste it
into the prompt. The builder's prompt (`deploy/agents/builder-gemini.md`)
carries its own version of the rest, so the skills below that only the retired
pack selected reach no agent as written; keep the two in step when you change
either.

| Skill | Used for |
| --- | --- |
| `building-internal-apps` | Talking to non-engineers: which questions, how to ask (ask-user), keeping them informed, handing over |
| `explaining-in-plain-words` | Writing for people who are not engineers: short, their words, what happened and what next. Loaded by the Gemini Concierge and Designer |
| `using-scaffolds` | Choosing a scaffold from `scaffold.yaml` (apps, and the connector scaffold), copying/renaming (incl. lockfile refresh), repo/branch rules |
| `designing-app-screens` | Building the app's screens: start from the person's task, one primary action, the five states of a data view, forms, tables, phones and keyboards, accessibility, plain wording, the shared stylesheet (`../scaffolds/_shared/workbench-app.css`), and a self-check before every preview |
| `deploying-previews` | MR → CI → image digest → `cloudrun_deploy_preview` → verify → `workbench_record_deployment` → DeployPreview |
| `requesting-production` | Readiness checklist, `workbench_request_promotion`, ApprovalCard, after the decision |
| `emitting-components` | `workbench_show` with exact A2UI v0.9.1 messages for Progress, DeployPreview, PreviewCard, TryItCard, ApprovalCard, AppCard, CostSummary, GoalCard, BoardCard, Table, Chart (validated against `../catalogue/catalog.json`) |
| `working-with-bigquery-data` | Schemas, dry-runs, parameterised read-only queries, maximum bytes billed, access requests |
| `building-reports` | Answering a question from data as a Table or Chart card: one safe read-only query, cost checked first, a caption saying where the figures came from. Loaded by the Gemini Analyst |
| `shaping-a-goal` | The Concierge's: turning a request into a goal. It tells its reader to plan and never build |
| `designing-screens` | The Designer's: reviewing a test version's screens against the standard `designing-app-screens` builds to, and suggesting changes |
| `building-mcp-servers` | The connector builder's: connectors from the `python-mcp-server` scaffold, one tool per described action, read-only unless a write was asked for, the credential never in chat |
| `building-bots` | The agent builder's: pinning down one bot's job, fitting it to the crew's own tools, models and autonomy ceiling, a template or a bot of its own, a goal written as instructions, `bot_draft` with `checkOnly` before saving a draft the person activates themselves |

## Model gateway

**Choice: LiteLLM proxy** (`model-gateway/`), not a stub and not a custom service.

This section was written for the retired Claude pack. Since ADR 0019's
phase 0 every agent calls the gateway, in the OpenAI format, for Gemini and
the other Vertex AI models in `model-gateway/litellm-config.yaml`; `up.sh
gateway` deploys it. What it says about keys, budgets and usage reporting
still holds.

- The Claude harness only speaks to models through Claude Code, which supports
  the Anthropic Messages API (via `ANTHROPIC_BASE_URL`), Bedrock or Vertex. The
  kagent Claude compiler accepts `provider: Anthropic` with `anthropic.baseUrl`
  and an injected key, which is exactly a gateway that speaks Anthropic's API.
- `provider: AnthropicVertexAI` would require a Google service-account JSON key
  in a Secret, materialised inside every builder Actor - an Actor that runs
  arbitrary code. With the gateway, Vertex credentials exist only as the
  gateway pod's Workload Identity (`roles/aiplatform.user`), and the Actor only
  ever sees the placeholder `kagent-credential-injected`.
- LiteLLM already implements `/v1/messages` (and `/v1/messages/count_tokens`)
  routed to `vertex_ai/` models, virtual keys with model allowlists, budgets
  and spend tracking (Postgres), and per-key rate limits. That covers the PRD's
  per-team spend controls without writing a gateway.
- Prompt/response logging is off (`turn_off_message_logging`), because builder
  conversations contain requesters' data.
- **Usage reporting.** `workbench_usage.py` is a LiteLLM success callback
  that posts each call's tokens and cost to Workbench's `POST /hooks/usage`,
  HMAC-signed with the shared `usage-secret`, in batches from a background
  thread with retry and backoff. Who pays comes only from the virtual key:
  mint a crew's key with `"metadata": {"crew_id": "...", "bot_id": "..."}`
  (or a person's with `person_id`), or alias it `crew:<id>`. Request tags
  `session:<id>` and `app:<id>` only add hints. Tests (no network, no
  LiteLLM): `cd agents/model-gateway && python3 -m unittest`. The signature
  test vector in `testdata/` is also checked by the Go hook handler's tests.

Not verified here: the proxy was not run against Vertex in this environment.
Pin a LiteLLM release you have tested with Claude Code's request shapes
(streaming, tool use, `count_tokens`), and check `VERTEX_LOCATION=global`
support in that release (use a region otherwise).
