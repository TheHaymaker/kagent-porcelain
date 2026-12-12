# Build plan: two users, one goal, one fleet

This plan breaks [ADR 0021](../adr/0021-two-users-and-fleet.md) into phases
and PR-sized tasks. ADR 0020 (draft PR #9) supplies 13 build steps, each
placed in the phase it serves. Task IDs are stable: refer to them in PR
titles ("P1.3: Start, Assign, Ignore on one item").

## Rules for running the work

- Each phase ships as PRs into `ccr-e02e5fe5-8sc5bp`, each with CI green
  (`.github/workflows/ci.yaml`: API contract, catalogue copy, server, tool
  servers, model gateway, web app, scaffolds).
- Merging and deploying wait for Brett's go-ahead. A "live" done check
  means: once Brett has said go, deploy through the Deploy workflow and
  check on the live Workbench.
- Standing limits:
  - no restore over, or deletion of, kagent's data;
  - no Debian pgvector image;
  - leave PR #1 alone.
- Screens: Brett's design set (12 Dec 2026) is the source of truth: 20
  screens and `workbench_design_system.md`, in the design artifact under
  `project/design/` (its README maps each file). Where it differs from the
  earlier canvas screens M0–E5, his files win. A UI task names its screen
  file and the parts it needs. Names, offices and figures in the screens
  are sample data: they set no live budget, cap or name. Where no screen
  exists for a task, the task says "needs design". See "Design set" below
  for the map and the decisions the screens raise. The current version is
  v2.1 (artifact version 1797047397-9589): the same 20 screens with the
  review fixes in `project/design/CHANGES.md`. The State bar at the top of
  each screen is for design review only (it flips loading, empty and error
  states) and is not product UI.

### What the UI can reuse, and what is new

| Part | Today | Work |
| --- | --- | --- |
| Chips | `web/src/ui/Badge.tsx`, soft tones in `tokens.css` | Type chips (App accent, Report info, Connector amber) |
| Stat cards | `.stat-grid` / `.card.stat` (`web/src/pages/UsagePage.tsx:39-48`) | Reuse |
| Spend bar | `web/src/ui/Meter.tsx` | Reuse |
| Stepper | `.wizard-steps` (`web/src/pages/integrations/AddIntegrationDialog.tsx:153`) | Reuse for the factory setup |
| Board | `web/src/work/Board.tsx` | Board card reuses its lane logic (`web/src/work/logic.ts`) |
| A2UI | `web/src/a2ui/Renderer.tsx`; catalogue `catalogue/catalog.json` (12 components; no table, chart or goal card) | New: Goal card, Board card, Table, Chart, Try it card |
| Bulk bar, dial tiles, filter pills with counts | None | New in `web/src/ui/` |
| Nav | `web/src/layout/AppShell.tsx:20-33`, "New request" link at `:56` | Renames in P2.13 |

## Phase 0: spend is real

**Goal.** Every agent reaches models through the LiteLLM gateway
(ADR 0019 decision 1, on `feature/in-app-agents` until merged). Bots spend
from their crew's key. Budgets stop work instead of only notifying.
**Afterwards:** Usage shows real spend per person, crew, app and bot, and a
runaway bot stops at its crew budget, with the reason on its item.
**Depends on:** nothing. **Needs screen designs:** none.

Today: the builder, its helpers and the five bot templates use the
`workbench-gemini` ModelConfig (`deploy/model/gemini.yaml.tmpl`), which
calls Vertex AI directly. `up.sh features-check` reports it as "NOT
metered" (`deploy/gcp/up.sh:1100-1121`). Crew keys are minted
(`server/internal/crew/provision.go:122-136`) but no ModelConfig uses
them. Budgets only notify (`server/internal/usage/usage.go:74-125`).

| ID | Task | Main files | Done when | Status |
| --- | --- | --- | --- | --- |
| P0.1 | Spike: a default-harness (ADK) agent through the gateway. Add a gateway alias for the model the bots and builder use, and a ModelConfig that points kagent's default harness at the gateway (try the provider and `baseUrl` combinations that harness accepts). Move the real-model check agent onto it. | `agents/model-gateway/litellm-config.yaml`, `deploy/model/`, `deploy/gcp/up.sh` (`phase_model`) | CI "Model gateway" job green (it checks the gateway serves every alias the configuration names). Live: the real-model check passes, and features-check lists the check's ModelConfig as "through the gateway, metered". | todo |
| P0.2 | Spike: who pays for a conversation. Check whether the default harness sends anything the reporter reads as the session (`session:<id>` tag or `workbench_session_id`, `agents/model-gateway/workbench_usage.py:139`). If not, pick an attribution path and take it to Brett: per-person keys, or a per-agent key that the session lookup in `server/internal/hooks/hooks.go:209-225` can resolve. | `agents/model-gateway/workbench_usage.py`, `server/internal/hooks/hooks.go` | A written result in the PR. Live: a builder chat makes `usage_record` rows with a person, and features-check shows no "usage report skipped" lines. | todo |
| P0.3 | Builder and helpers through the gateway. Switch `deploy/agents/builder-gemini.yaml.tmpl` to the gateway ModelConfig, mint the builders' key in `phase_gateway`, and make `phase_builder` require it instead of `workbench-gemini` (`up.sh:1996`). | `deploy/agents/builder-gemini.yaml.tmpl`, `deploy/gcp/up.sh` | Live: after one build chat, `/usage` shows non-zero spend for the requester and the app. | todo |
| P0.4 | Bots spend from their crew's key. Crew provisioning writes a gateway ModelConfig into the crew namespace that reads `litellm-key`. The bot templates name it instead of `workbench-gemini`. | `server/internal/crew/provision.go`, `server/internal/crew/clients.go`, `agents/bots/agenttemplates.yaml`, `agents/bots/kustomization.yaml` | `go test ./internal/crew/... ./internal/bot/...` (seed and template tests) pass. Live: a bot run records usage with `crew_id` and `bot_id`. | todo |
| P0.5 | Crew budget is a hard stop at the gateway. `SetCrewBudget` also sets the crew key's LiteLLM `max_budget` and monthly `budget_duration` (`/key/update`). | `server/internal/crew/clients.go`, `server/internal/crew/crew.go`, `server/internal/api/crews.go:247` | Unit test against a fake LiteLLM. Live: a test crew with a $0.50 budget sees its bot's model calls refused once spent. | todo |
| P0.6 | Refuse to start when over budget. Bot starts and ledger task starts check `Meter.CheckCrew`, and the person's `Meter.Check` for personal goals (decision 4). A refused start leaves the item or task waiting, with the reason "crew budget spent". | `server/internal/bot/runs.go`, `server/internal/ingest/consumer.go`, `server/internal/ledger/ledger.go`, `server/internal/usage/usage.go` | Tests for both refusals. Live: with the test crew over budget, the next item waits and says why. | todo |
| P0.7 | Spend per bot. `usage_record.bot_id` is stored but not shown. Add a per-bot total to the crew API and the crew page. | `server/internal/store/usage.go`, `server/internal/api/crews.go`, `proto/workbench/v1/crews.proto`, `web/src/pages/crews/CrewDetailPage.tsx` | API and web tests. Live: the crew page lists the test bot's spend. | todo |
| P0.8 | features-check fails loudly when any ModelConfig still calls a provider directly, and the Usage page's hint (`web/src/pages/UsagePage.tsx:65`) names the fix. | `deploy/gcp/up.sh` (`phase_features_check`), `web/src/pages/UsagePage.tsx` | Live: features-check shows every ModelConfig as metered, or prints which ones are not. | todo |
| P0.9 | What this project can call on Vertex AI. `up.sh vertex-models` (PR #20) runs from the gateway's pod with its identity: Model Garden entry, one request capped at one output token, LiteLLM's price. A Google One / Google AI subscription plays no part: it covers the Gemini app and AI Studio, not server-side API calls. Result (2026-12-12), USD per 1M tokens in / out: **answer today**: Gemini 4 Hydrogen 1.50/7.50, Neon 3.00/15.00, Carbon and Argon 4.00/20.00; Gemini 3.5 Flash 1.50/9.00, 3.5 Flash Lite 0.30/2.50, 3.7 and 3.8 Flash 0.75/3.75, 3.1 Flash Lite, 3.1 Pro (preview) and 3 Flash (preview, today's agents' model); gpt-oss-120b 0.09/0.36. **Listed, not called** (each call makes an image): Nano Banana 3 and 2.1 $0.034 per image, Gemini 3.1 Flash Image $0.067, Gemini 3 Pro Image $0.134. **Need Brett**: Claude Opus, Sonnet and Haiku 5.5 (4.00/20.00, 2.00/10.00, 0.10/0.50) are refused for quota (zero requests per base model); Claude Fable 5.2 (8.00/40.00) needs data sharing with Anthropic turned on; Kimi K2 Thinking (0.60/2.50), DeepSeek, Qwen, Llama, GLM, MiniMax and Mistral answer "not found or no access" until enabled in Model Garden. **Not callable**: Gemini 2.5 on the global endpoint (the gateway's `gemini-2.5-flash` uses the regional one) and the gateway's `gemini-3-flash` alias (no such model; remove it). | `deploy/model/vertex_models.py`, `deploy/gcp/up.sh` (`phase_vertex_models`) | Done when PR #20 merges; rerun after each of Brett's steps below. | done, pending merge |
| P0.10 | A short list of models through the gateway, each priced so budgets stop it, with a gateway ModelConfig per entry in kagent's and every crew's namespace. Gemini: `gemini-3.8-flash` (bots' and helpers' default, replacing the preview `gemini-3-flash-preview`), `gemini-3.5-flash-lite` (Triage, lessons merging, cheap passes), `gemini-4-neon` (builder and reviews). Open: `gpt-oss-120b-maas` (cheap third family for the Review panel, works now). Image: Nano Banana 3 (`gemini-nano-banana-3`) for the Designer, behind a per-image price. After Brett's steps: `claude-sonnet-5-5` (reviews and the Implementer), `claude-haiku-5-5` (cheap Claude passes), and Kimi K2 Thinking (`kimi-k2-thinking-maas`, second open family). Each alias is added only once `vertex-models` shows it answering. | `agents/model-gateway/litellm-config.yaml`, `deploy/model/`, `server/internal/crew/provision.go`, `deploy/gcp/up.sh` | CI "Model gateway" green (every alias served). Live: features-check lists a metered ModelConfig per entry, and one call to each answers through a crew key. | todo |
| P0.11 | Pick a bot's model family. The bot form and Bot detail offer the crew's allowed ModelConfigs (ADR 0019 decisions 3–4); the server refuses one the crew does not allow. Bot detail shows the model beside spend. | `server/internal/bot/definition.go`, `server/internal/crew/ceiling.go`, `web/src/pages/BotDetailPage.tsx`, `web/src/pages/BotsPage.tsx` | Definition test refuses a disallowed model; web test. Live: the MR reviewer runs on a non-default family. | todo |
| P0.12 | Screen "Usage" (`usage_crew_budgets.html`): crew budget card, the person's maker budget card, per-bot spend bars (with caps, P0.13), and gateway sessions with their surface (web, chat, `/mcp`, `wb`). Usage rows gain `surface`. The maker budget is a crew setting (Brett, 12 Dec 2026): each crew sets its own per-person monthly amount for its makers; no amount is set from the screens. v2.1 state: when the crew budget is used up, the screen lists the paused bots and goals; maintainers get Raise budget (with confirm, P2.23), makers get Ask a maintainer. | `server/internal/usage/`, `server/internal/store/usage.go`, `proto/workbench/v1/usage.proto`, `web/src/pages/UsagePage.tsx` | API and web tests. Live: a builder chat and a bot run show with their surfaces. | todo |
| P0.13 | Per-bot monthly caps that stop the bot (Brett, 12 Dec 2026): a `bot` limit subject beside person, team and crew; a bot over its cap starts nothing more, its item waits with the reason "bot cap reached", and maintainers are notified. Crew maintainers set each bot's cap. | `server/internal/usage/usage.go`, `server/internal/store/usage.go`, `server/internal/bot/runs.go`, `server/internal/ingest/consumer.go`, `proto/workbench/v1/usage.proto`, `web/src/pages/BotDetailPage.tsx` | Tests: a bot at its cap is refused with the reason, others in the crew still start. Live: a test bot with a $0.50 cap stops. | todo |

## Phase 1: factory basics

**Goal.** An imported issue is triaged, handed to the Implementer, and
comes back as a draft MR with checks. This covers PR #9 steps 1, 2 and 4–8,
the Implementer and Docs writer templates, the autonomy dial, and the
GitLab MR tools the seed bots already assume.
**Afterwards:** a workbench-sample issue, once imported, gets a handoff
from Triage to the Implementer and comes back as a draft MR. The MR has a
`build_run_checks` result and an MR reviewer comment. Waiting items say
why, and anyone in the crew can start them.
**Depends on:** phase 0 (bots must be metered and bounded before they run
on 20 issues). **Needs screen designs:** P1.15 Inbox and P1.16 Bot detail
(both in the canvas).

| ID | Task | Main files | Done when | Status |
| --- | --- | --- | --- | --- |
| P1.1 | PR #9 step 1, honest reasons. The integration fallback gives its own reason, `WorkItem` gains `integration_id` and a list filter, the item page gets "Why it is waiting", and import warns when there is no default bot. | `server/internal/ingest/consumer.go`, `proto/workbench/v1/ingest.proto`, `web/src/pages/WorkItemDetailPage.tsx`, `web/src/pages/integrations/parts.tsx` | Consumer and web tests. Live: each unrouted workbench-sample item says "integration has no default bot". | todo |
| P1.2 | PR #9 step 2, safer default-bot picker: status shown, inactive refused, inline Activate. | `web/src/pages/integrations/AddIntegrationDialog.tsx`, `server/internal/integration/service.go` | Service test refuses a draft default bot; web test. | todo |
| P1.3 | PR #9 step 4: Start, Assign and Ignore on one item through `Consumer.Direct`. Any crew member may act (decision 7). Audit events. Per-crew setting (Brett, 12 Dec 2026): by default any member starts one item; a crew can tighten it (P5.13). | `server/internal/ingest/consumer.go`, `server/internal/api/ingest.go`, `proto/workbench/v1/ingest.proto` | Tests for member, non-member and platform paths. Live: a crew member starts one item. | todo |
| P1.4 | PR #9 step 5: bulk actions for maintainers, with the count shown and a confirmation, at most 5 sessions at a time per integration (decisions 7, 8, 11). Per-crew setting (Brett, 12 Dec 2026): by default maintainers only; a crew can tighten it (P5.13). | `server/internal/ingest/consumer.go`, `server/internal/api/ingest.go` | Test that a sixth start waits for a free slot. Live: 20 items start in one action, 5 at a time. | todo |
| P1.5 | PR #9 step 6: `GetReadiness` and checklist panels on the integration, crew and bot pages, including `crew.budget_spent` from P0.6. | `server/internal/api/`, `proto/workbench/v1/`, `web/src/pages/integrations/IntegrationDetailPage.tsx`, `web/src/pages/crews/CrewDetailPage.tsx`, `web/src/pages/BotDetailPage.tsx` | One test per check code. Live: the E2E crew's checklist shows what blocks it. | done, pending deploy |
| P1.6 | PR #9 step 7: New bot from a template over `CreateBot`, a Tools picker from crew grants, and the computed "Takes work from" line replacing Triggers (decision 16). | `server/internal/bot/`, `agents/bots/seeds/`, `web/src/pages/BotsPage.tsx`, `web/src/pages/BotDetailPage.tsx` | Web and bot tests. Live: a bot is made from a form, not YAML. | done, pending deploy |
| P1.7 | gitlab-mcp MR tools the seeds assume: `gitlab_list_merge_requests`, `gitlab_get_merge_request` and `gitlab_comment_merge_request` (`agents/bots/agenttemplates.yaml:72-74`). | `tools/internal/gitlab/tools.go`, `tools/internal/gitlab/gitlab.go` | Tool tests; `go test ./...` in `tools/`. | todo |
| P1.8 | Triage, Implementer ("fix") and Docs writer templates: seed, AgentTemplate, Agent and prompt each, on the crew's gateway ModelConfig. Triage has `spec.handoff: true`. The Implementer opens draft MRs linked to the issue. | `agents/bots/seeds/`, `agents/bots/agenttemplates.yaml`, `agents/bots/agents.yaml`, `agents/bots/prompts/`, `agents/bots/kustomization.yaml` | `server/internal/bot/seeds_test.go` checks the grants match the templates and hold no forbidden tool. | todo |
| P1.9 | Autonomy dial. A bot's `spec.autonomy` is `suggest`, `draft` or `ready`, capped by the crew policy ceiling. It is enforced through grants: Suggest grants no commit or MR tools, Draft always opens drafts, and Ready adds a mark-ready tool to gitlab-mcp. Defaults: Implementer, CI watcher and Dependency maintainer on Draft; Docs writer on Suggest (decision 5). | `server/internal/bot/definition.go`, `server/internal/crew/ceiling.go`, `tools/internal/gitlab/tools.go` | Definition tests refuse a Ready bot under a Draft ceiling, and refuse merge/approve/deploy tools at every level. | todo |
| P1.10 | PR #9 step 8: Triage hands off. `work_item_handoff`, `Direct(handoff)` with same-crew, active-only, `spec.handoff` and one-hop checks (decision 12), ignore with a reason (decision 13), wait for a person and notify maintainers (decision 14), and thread stickiness. | `server/internal/mcptools/workitems.go`, `server/internal/mcptools/mcptools.go`, `server/internal/ingest/consumer.go`, `server/internal/audit/audit.go` | Tests: a second hop is refused, a non-Triage bot is refused, ignore keeps the GitLab issue open. Live: a workbench-sample issue imported gets a handoff from Triage to the Implementer. | done, pending deploy |
| P1.11 | One GitLab comment per handoff, with a per-integration switch (decision 15). | `server/internal/writeback/`, `server/internal/integration/service.go`, `server/migrations/` (new migration) | Write-back test with the switch on and off. Live: the issue shows Triage's one-line reason. | done, pending deploy |
| P1.12 | Label filter per integration, set by maintainers (decision 17). Unmatched items are stored but not routed. | `server/internal/ingest/consumer.go`, `server/internal/integration/service.go`, `server/migrations/` | Consumer test. Live: an issue without the label stays unrouted, with the reason "filtered by label". | done, pending deploy |
| P1.13 | CI watcher: at most two fix attempts per MR, counted on the server. The ticket-triager seed retires. | `agents/bots/prompts/ci-watcher.md`, `server/internal/bot/runs.go`, `agents/bots/seeds/ticket-triager.bot.yaml` | Test that a third attempt is refused. | todo |
| P1.14 | Factory run on workbench-sample, end to end: Triage as default bot on the E2E crew, the Implementer and MR reviewer active, then import. | No code; setup on the live Workbench | Live: an imported issue → Triage handoff → Implementer draft MR → checks and an MR review comment. | todo |
| P1.15 | Screen "Inbox" (`shared_board_inbox.html` refines it: MR link and CI fix count per item, "Start with bot"; follow-up in P1.21) on `/work-items` (its nav label and route rename land in P2.13). Parts: four stat cards (With a bot, Waiting for a person, Draft MRs to review, Ignored), filter pills, the bulk bar ("Send to Triage", "Ignore"), rows with the reason line, a status chip, and progress text or Start/Assign/Ignore, Undo on ignored rows, and the Triage comment preview. | `web/src/pages/WorkItemsPage.tsx`, `web/src/ui/` (bulk bar, filter pills) | Web tests for selection and bulk. Live: matches the canvas. | done, pending deploy |
| P1.16 | Screen "Bot detail (Implementer)" (`implementer_bot.html`: Pause bot, spend against a cap). Parts: dial tiles (radio group with the crew ceiling), the "Takes work from" card, Recent work, and a side column with spend (Meter), skills chips and granted tools. | `web/src/pages/BotDetailPage.tsx`, `web/src/ui/` (dial tiles) | Web tests. Per-bot caps that stop the bot come in P0.13 (Brett, 12 Dec 2026). | done, pending deploy |
| P1.17 | Deploy the bot pack to crew namespaces. A `bots` phase in `up.sh` (also run by `builder`, and in the Deploy workflow) applies `agents/bots` to every active crew's `crew-<slug>` namespace, leaving out a bot whose ModelConfig, Harness or RemoteMCPServers the namespace lacks, and says why; features-check lists each crew's bot AgentTemplates and Agents and whether they are Ready. The seeds' `agent:` stays `crew-pilot/<name>`; ImportBot places it in the crew (P1.18). The Harness and RemoteMCPServers come from P1.18. | `deploy/gcp/up.sh` (`phase_bots`, `phase_features_check`), `.github/workflows/deploy.yaml`, `agents/bots/kustomization.yaml`, `deploy/gcp/README.md` | `bash -n deploy/gcp/up.sh`; the pack renders into another namespace with every object there. Live: `up.sh bots` lists the E2E Test Crew's Triage, Implementer and Docs writer Agents as Ready, or names what the namespace lacks. | done, pending deploy |
| P1.18 | Crew namespaces can run the bot pack. The crew provisioner and its reconciler (`crews.botPrerequisites`) copy from kagent's namespace into every active crew's: the Harness `kagent-default`, the Substrate WorkerPool it runs on (a Harness's pool must be in its own namespace), and the RemoteMCPServers `workbench-api`, `gitlab-mcp`, `build-mcp` and, where kagent's namespace has them, `cloudrun-mcp` and `jira-mcp`. Copies keep the platform spec (same services, same Actor JWT audiences); hand-made objects are kept; nothing is deleted. No NetworkPolicy or EgressPolicy is needed: actor traffic leaves through Substrate's egress gateway, and bound servers' origins are inferred. ImportBot and CreateBot place a `crew-pilot/<name>` or bare agent in the bot's crew's namespace and refuse any other namespace. The chart's crews role covers the new kinds. Fix (after the first deploy left every crew Agent `ActorTemplatePending`): kagent compiles each Agent's ActorTemplate with a worker selector `kagent.dev/worker-pool-name=<pool>, kagent.dev/worker-pool-namespace=<Agent's namespace>`, and Substrate gives workers their WorkerPool's metadata labels. kagent's chart sets those labels on its own pool; the copy carried none, so no worker matched and no golden snapshot was built. The copy now carries both labels, naming the crew's namespace, and the reconciler relabels existing copies. A shared platform pool is not possible: `harnessRef` is a local reference, the Harness's `workerPoolRef` resolves in its own namespace, and the selector pins the Agent's namespace, so each crew runs its own pool (one warm worker each with `BOT_WORKER_REPLICAS=1`). features-check's bot pack section now shows, per crew, each WorkerPool's readiness and selector labels, the pods, the ActorTemplates kagent recorded and its golden-build failures, and the last 10 Warning events. | `server/internal/crew/provision.go`, `server/internal/crew/clients.go`, `server/internal/crew/crew.go`, `server/internal/bot/bot.go`, `server/internal/config/config.go`, `deploy/helm/workbench/templates/crews-rbac.yaml`, `deploy/gcp/up.sh` | Crew tests copy, skip optional servers, keep hand-made ones, report a platform without a required one and catch up when it appears; bot tests place and refuse agents. Live: after `workbench`, `smoke` and `tools`, `up.sh bots` finds every prerequisite in the E2E Test Crew's namespace and its Agents are Ready. | done, pending deploy |
| P1.19 | Adversarial MR review: a "Review panel" bot template. It runs only when a crew member asks on a merge request (Brett, 12 Dec 2026): "Ask the Review panel" on the item or MR in Workbench, or a `/review-panel` comment on the MR from someone in the crew; never on every MR and never by size. No routing rule sends work to it, and a request from someone outside the crew is ignored with a reason. Two reviewers on different model families (default Gemini 4 Neon and gpt-oss-120b, Claude or Kimi once enabled; P0.10) review the same MR independently; a third pass, on a family that did neither review, checks each finding against the diff and drops what it can't confirm. One MR comment lists the confirmed findings, each marked with which reviewers raised it, and the disagreements. It never approves or merges (decision 5). Spend counts against the crew; the request button states the rough cost of three passes. | `agents/bots/seeds/`, `agents/bots/agenttemplates.yaml`, `agents/bots/prompts/review-panel.md`, `server/internal/bot/templates/`, `server/internal/ingest/` (on-request trigger), `server/internal/ledger/` (fan-out of sub-tasks), `web/src/pages/WorkItemDetailPage.tsx` | Seed and template tests; ingest tests that an MR opening or update does not start it, a crew member's request does, and a non-member's is ignored; a ledger test that the comment waits for both reviews. Live: asking on a workbench-sample draft MR gets one panel comment naming both reviewers. Depends on P0.10, P0.11. | todo |
| P1.20 | Screen "MR diff preview" (`mr_diff_preview.html`): a draft MR's diff by file, the MR reviewer's comments inline, and its checks. A gitlab-mcp diff read tool and a server read of the diff. "Mark ready and merge" by a person from Workbench (Brett, 12 Dec 2026): done as the signed-in person through their own GitLab access, audited, and refused unless checks pass; bots never merge and get no merge tool. No per-MR previews. v2.1: files collapse with a Viewed count; while checks are still running, merge is disabled and says why; merge asks to confirm (P2.23). | `tools/internal/gitlab/tools.go`, `server/internal/api/`, `web/src/pages/` (new) | Tool and web tests. Live: the factory run's draft MR shows its diff and review in Workbench. | todo |
| P1.21 | Inbox and bot data the refined screens need: a work item's MR link and draft state, the CI watcher's fix count ("Fix 1 of 2"), and the bot's model beside spend. | `proto/workbench/v1/ingest.proto`, `server/internal/ingest/`, `web/src/pages/WorkItemsPage.tsx`, `web/src/pages/BotDetailPage.tsx` | API and web tests. | todo |
| P1.22 | Dependency maintainer reports only on makers' apps (Brett, 12 Dec 2026): on an app a maker owns it writes a report (outdated and vulnerable packages, suggested upgrades) to the app's goal or the maker's notifications and opens no branch or merge request; on crew repos it keeps Draft. Enforced on the server, not only in the prompt. | `agents/bots/seeds/dependency-maintainer.bot.yaml`, `agents/bots/prompts/`, `server/internal/bot/`, `tools/internal/gitlab/` | Test: branch, commit and MR tools are refused for a maker-owned app. | todo |
| P1.23 | Handoff card in sessions (Brett, 12 Dec 2026). Today a bot's session ends with its step list ("Ran work item handoff") and "Try again from here", with no way to reach the session that took over. **In the handing-off session,** after the work item handoff step, a card: "Handed to Implementer" with that bot's name, the note the bot passed, the time, the new session's live state (starting, running, succeeded, failed, could not start) and "Open Implementer session". If the next session hasn't started or couldn't start, the card says so and links to the item in the Inbox. A handoff to nobody shows "Left for a person" with the Inbox link. **In the receiving session,** the reverse: "Handed over by Triage" with a link back. **In the item's Inbox timeline,** the same chain of sessions, oldest first. The server keeps the chain: `work_item.session_id` holds only the current session, so each run's session is kept per item (from the bot run records, with the handoff note and who handed it on). A session lookup returns the item and its previous and next links, and the card reads them, refreshing the live state while the next session runs. Built with the bots work; depends on P1.21's bot data. | `server/internal/ingest/handoff.go`, `server/internal/bot/runs.go`, `server/internal/store/ingest.go`, `server/migrations/` (new: session chain per item), `proto/workbench/v1/ingest.proto`, `server/internal/api/ingest.go`, `web/src/pages/conversation/ConversationPage.tsx`, `web/src/conversation/` (handoff card), `web/src/pages/WorkItemDetailPage.tsx` | Store and API tests: a Triage→Implementer handoff gives both links; could-not-start and left-for-a-person each give the Inbox link; the chain survives a Replay. Web tests for the card's five states and the reverse card. Live: #21's Triage session shows "Handed to Implementer" and opens the Implementer's session, which links back. | todo |
| P1.24 | Missing crews and bots are created first (Brett, 12 Dec 2026). When a routing rule, a handoff or an integration names a crew or bot that does not exist (today `deploy/routing/rules.yaml` sends MRs and failed pipelines to crew `platform`, which does not exist, so six items ended "could not start"), Workbench creates it from the standard templates (P1.25's lists, `agents/bots/seeds/`) once someone confirms, instead of failing. Workbench asks first: a "Create" prompt on the readiness check and on the stuck item, never silently (decided below). A created crew is owned by the person who presses Create (Platform admins own the Platform crew) on a small default budget an admin can raise; a created bot starts at its template's lowest autonomy and the crew's ceiling. Each creation is audited and announced to the crew's maintainers. `GetReadiness` (P1.5) flags the gap on the rules file, integration and crew pages before any item arrives ("rule failed-pipelines names crew platform, which does not exist: it will be created on first use"). Also: an MR or pipeline on a bot's own branch (`bot/<bot>/<iid>-…`) joins the issue's thread, so the crew whose Implementer opened it reviews and fixes it, before any group-wide rule. | `server/internal/ingest/consumer.go`, `server/internal/ingest/handoff.go`, `server/internal/ingest/routing.go`, `server/internal/crew/`, `server/internal/bot/`, `server/internal/api/` (readiness) | Ingest tests: a rule naming a missing crew leaves the item with a Create prompt; pressing Create creates the crew and starts its bot; a missing bot in an existing crew is added from its template; an unknown template still fails with a reason; an MR on `bot/implementer/21-…` routes to that crew's MR reviewer. Readiness test for the flag. Live: a new MR on workbench-sample is reviewed by the E2E crew's MR reviewer. | todo |
| P1.25 | Default crews and bots per kind of user (Brett, 12 Dec 2026), seeded at deploy and on first sign-in, editable afterwards. **Engineers:** a shared Platform crew (Triage as default bot, Implementer at Draft, MR reviewer, CI watcher with two fix attempts, Dependency maintainer report-only, Docs writer at Suggest, On-call investigator), and a "Team crew" template (Triage, Implementer, MR reviewer, CI watcher, Docs writer) that a platform engineer turns into a team's crew in one step. **Makers:** a personal "My work" crew per maker (one per maker, decided; sharing is P1.26) (Concierge, Designer at Suggest, App builder, Analyst for reports; Data steward checks through the platform's approval reviewer, P3.10), created on first sign-in. Seeds live in a versioned `agents/crews/defaults.yaml`; re-running the seed adds what is missing and never overwrites a crew's edits. No budget is taken from the screens. | `agents/crews/defaults.yaml` (new), `server/internal/crew/`, `server/internal/bot/`, `server/internal/api/` (first sign-in), `deploy/gcp/up.sh` (seed at deploy, then `crew-credentials`) | Tests: seeding twice changes nothing; an edited bot is kept; a new maker gets their crew on first sign-in. Live: a fresh sign-in sees "My work"; the Platform crew exists with its seven bots. | todo |
| P1.26 | Bot library: share bots between crews without export and import (Brett, 12 Dec 2026). A crew publishes a bot to the library with a version; another crew either uses it (follows new versions, with the using crew's own autonomy, cap and tool grants, never wider than its ceiling) or copies it in (a crew-owned copy that no longer follows). Versions show what changed; a used bot can be pinned to a version. Export and import stay for moving between Workbench installs. Reuses the Library's versioning (P4.7). | `server/internal/library/`, `server/internal/bot/`, `server/migrations/` (new: bot library entries and uses), `proto/workbench/v1/bots.proto`, `web/src/pages/BotDetailPage.tsx`, `web/src/library/` | Tests: use, copy, new version reaches users and not copies, pin, a ceiling lower than the bot's autonomy clamps it. | todo |
| P1.27 | Duplicate crew (Brett, 12 Dec 2026): copies bots, routing rules and handoff settings, autonomy ceiling and bot autonomy, budget and caps, label filters and members (optional). Leaves out secrets, tokens, gateway keys, integrations' credentials and all history (work items, sessions, runs, audit). The copy is provisioned like a new crew (namespace, key, `crew-credentials`). | `server/internal/crew/`, `server/internal/bot/`, `proto/workbench/v1/crews.proto`, `web/src/pages/` (crew page) | Test that the copy has every listed setting and no secret, key, credential or history. Live: duplicating the E2E crew gives a crew whose bots start on a test item. | todo |
| P1.28 | Review comments wake the bot that owns the branch (Brett, 12 Dec 2026). On MR !1 the MR reviewer requested changes and nothing happened: Workbench took in no GitLab comments, the MR reviewer could not hand back, and the Implementer only runs when given an item. **(1)** GitLab note events on merge requests are taken in. A person's comment on a bot's own MR (branch `bot/<bot>/<issue>-…`) wakes that bot in the crew holding the issue, continuing its session on the issue. Comments Workbench or its bots posted (they carry Workbench's footer) wake no one, so bots never loop on each other. **(2)** The MR reviewer hands back: when its review requests changes on a bot's MR it sends the MR to the branch's bot (`work_item_handoff`, MR reviewer `spec.handoff: true`). This hand-back does not make that bot the holder of the MR thread, so the MR's next update still goes to the MR reviewer for re-review. **Limit:** at most two review/fix rounds per MR, counted on the server like the CI watcher's two attempts (P1.13). After that the MR is left for a person with the reason "review/fix limit reached". | `server/internal/ingest/sources.go`, `server/internal/ingest/consumer.go`, `server/internal/ingest/handoff.go`, `server/internal/store/ingest.go`, `agents/bots/seeds/mr-reviewer.bot.yaml`, `agents/bots/prompts/mr-reviewer.md`, `agents/bots/prompts/implementer.md`, `deploy/routing/rules.yaml` | Ingest tests: a person's MR comment on a bot branch starts the branch's bot in the issue's crew, resuming its issue session; a Workbench-posted comment starts nothing; the reviewer's hand-back starts the Implementer, and the next MR update goes back to the reviewer; a third round is left for a person. Live: on MR !1, the reviewer's changes-requested review gets the Implementer fixing the branch without a person pressing Start. | todo |
| P1.29 | The server sets up a crew's bots itself (Brett, 12 Dec 2026). Today only `up.sh bots` (`apply_bot_pack`) applies a bot's kagent Agent (and its AgentTemplate and prerequisites), so a crew made with Create (P1.24), or any crew or bot created at runtime, has bot records but no Agents until the next deploy, and its first item says "could not start". The server applies the Agent when a bot is created, edited (model, prompt, tool grants, autonomy), paused or deleted, in the crew's namespace, from the same templates and in the same shape `apply_bot_pack` renders, labelled as Workbench-managed so it never touches agents it did not make; `up.sh bots` stays for the platform's own agents and as a repair step, and the two produce identical objects. Also: Create makes the Dependency maintainer report-only, as P1.25 says (lowest autonomy, GitLab read tools only, no branch, MR or comment; it reports through a milestone note on Workbench). | `server/internal/bot/`, `server/internal/crew/` (kube client), `server/internal/autocreate/`, `deploy/helm/workbench/` (RBAC for Agents in crew namespaces, if not already granted), `agents/bots/` | Tests: creating a bot applies an Agent equal to what `apply_bot_pack` renders for it (golden test against the rendered pack); editing updates it; pausing or deleting removes or scales it as up.sh does; agents not labelled as Workbench's are untouched; Create's dependency maintainer has no write tools. Live: Create a crew from a stuck item, and its bot starts without a deploy. | todo |
| P1.30 | Fixes from the MR !1 review/fix test (Brett, 12 Dec 2026). (1) Workbench checks the pipeline itself: a bot's MR or issue reply that claims checks passed ("All checks passed") is only posted when the latest pipeline on the branch's head commit succeeded; otherwise Workbench rewrites the claim to the pipeline's real state (running, failed with its failed jobs, none) and the bot's prompt gets the pipeline state instead of being trusted to read it. (2) The CI watcher fixes on the branch whose pipeline failed (the Implementer's `bot/implementer/<issue>-…`), or, when it must branch, names its branch `bot/ci-watcher/<issue>-…`, so its MRs and pipelines join the issue's crew (bot-branch routing, P1.24); Workbench refuses a bot branch name outside `bot/<bot>/<issue>-…` with a reason. (3) The MR reviewer skips a re-review when the MR's head commit is the one it last reviewed: the event is recorded as ignored ("no new commits since the last review") and no run starts. (4) Comments posted through gitlab-mcp name who the bot works for (the crew, and the person when there is one) instead of "Posted via Workbench for unknown". | `server/internal/ingest/`, `server/internal/bot/`, `server/internal/writeback/`, `tools/internal/gitlab/`, `agents/bots/prompts/`, `agents/bots/seeds/` | Tests per part: a "checks passed" reply with a failed pipeline is corrected; the CI watcher's branch name and routing; a same-SHA MR update starts no review; the footer names the crew and person. Live: on MR !1, the Implementer's next reply states the real pipeline state, a no-change MR update starts no review, and new notes end with the crew's name. | todo |

## Phase 2: goal-first chat

**Goal.** Chat starts with the Concierge. A request becomes a goal card,
Start makes the goal, and the chat follows its board. This covers PR #9
step 3 and the chat tools of step 10.
**Afterwards:** a maker says what they want, presses Start and follows the
goal in chat. Each app ends in a Try it card with the Verifier's
screenshots. The Apps page is Made.
**Depends on:** phase 0. It can run beside phase 1, except P2.11, which
needs P1.3. **Needs screen designs:** P2.12–P2.15 (New goal, Goal in chat,
Made and the nav renames, all in the canvas).

| ID | Task | Main files | Done when | Status |
| --- | --- | --- | --- | --- |
| P2.1 | PR #9 step 10, goal part: `work_plan` gains `crewId` and accepts app names, plus `workbench_list_apps`, and `work_board` by name with an error that lists the requester's apps. | `server/internal/mcptools/ledger.go`, `server/internal/mcptools/mcptools.go` | mcptools tests for names, crews and permission checks. | todo |
| P2.2 | PR #9 step 3: New goal on the Board, a form over `CreateGoal` (builder phases, one bot task, or empty). | `web/src/pages/WorkPage.tsx`, `web/src/work/` | Web test. Live: a goal is created from the Board with no chat. | todo |
| P2.3 | Deliverables on goals. A task can carry a deliverable type (app, report, connector, change), and the board shows one lane per deliverable. | `server/migrations/` (new), `server/internal/ledger/ledger.go`, `proto/workbench/v1/work.proto`, `web/src/work/Board.tsx` | Ledger and board tests. | todo |
| P2.4 | Concierge agent with the `shaping-a-goal` and `explaining-in-plain-words` skills, on the gateway ModelConfig. It becomes the default agent (decision 1), and the builder runs as a goal's task sessions (`ledger.BuilderPlan`). Default-harness agents get skills here, or as prompt sections until they can bind them. | `deploy/agents/`, `agents/prompts/`, `agents/skills/skills/`, `deploy/gcp/up.sh:847` | Live: a new chat on the home page talks to the Concierge. | todo |
| P2.5 | Goal card A2UI component, showing readiness reasons from P1.5. Start is the confirmation (decision 8). | `catalogue/catalog.json`, `server/internal/components/catalog.json`, `web/src/a2ui/Renderer.tsx` | CI "Catalogue copy is current"; renderer tests. | todo |
| P2.6 | Board card A2UI component: the goal's lanes inline in chat, read from the server like AppCard. | same as P2.5, plus `web/src/work/logic.ts` | Renderer tests. | todo |
| P2.7 | Table and Chart A2UI components, and `emitting-components` updated. | same as P2.5, plus `agents/skills/skills/emitting-components/` | Renderer tests, including an empty table and a long chart. | todo |
| P2.8 | Deploy the Verifier Agent (`agents/verifier.yaml`) from `up.sh` on the gateway ModelConfig. | `deploy/gcp/up.sh`, `agents/verifier.yaml` | Live: a phase gets a Verifier verdict. | todo |
| P2.9 | Verifier evidence storage: screenshots stored where the board can load them (`docs/status.md:193`). | `server/internal/ledger/`, `tools/internal/browser/`, `server/internal/api/work.go` | Test that a `sha256:` reference resolves to an image for the goal's people only. | todo |
| P2.10 | Try it card A2UI component: the "You can try" steps, Open the preview, Ask for a change, and the checks-passed chip. | same as P2.5 | Renderer tests. | todo |
| P2.11 | PR #9 step 10, action part: `work_item_start` and `work_item_ignore` as the requester, asking once per conversation; bulk always asks (decision 8). Also on the Concierge. Depends on P1.3. | `server/internal/mcptools/workitems.go` | Tests that chat and UI permissions match. | todo |
| P2.12 | Screen "Made" (decision 6, `made_library.html`, with the Linked repos pill from the start and an Ask an engineer card): title, filter pills with counts (All, Apps, Reports, Connectors; Linked repos added in P5.2), and a table with type chip, name and users, status and reason, and Change something. Apps only at first. A line under the title says what Made holds (what this crew built) and links to the Library for the shared catalogue of connectors and skills (v2.1). | `web/src/pages/AppsPage.tsx`, `server/internal/api/apps.go` | Web tests; narrow screens scroll in a box. | todo |
| P2.13 | Shell and nav per the design set: the rail holds the wordmark and New goal, then three groups with dividers and no nav icons: Approvals (with a count), Made, Board, Inbox; Bots, Integrations, Crews, Library, Lessons, Schedules; Activity, Usage, Settings. Renames Apps→Made, Work→Board, Work items→Inbox, "New request"→"New goal" (decisions 6, 18), with redirects from the old routes. No Flows item: workflows live under Crews › crew › Routing and control flow (phase 6). Items stay hidden from people their role doesn't cover (today Inbox, Integrations, Crews and Library are crew-only). Notifications and account/sign-out sit at the bottom of the rail; there is no top bar (Brett, 12 Dec 2026). v2.1: every rail link goes to its real screen, and the crew switcher and Maker/Engineer mode sit in the rail and are kept across screens (P2.22). | `web/src/layout/AppShell.tsx`, `web/src/App.tsx` | Web test: order and groups, old URLs redirect, crew-only items hidden. | todo |
| P2.18 | Design system: adopt `workbench_design_system.md` in `tokens.css` and `app.css`: Inter and Spline Sans Mono (self-hosted font files), the px type scale (body 14px), the error colours, `#3b4250` nav labels and `#f9fafb` low surface, radius xl 18px, 224px rail, 32px page padding, content max 1080px, hairline borders instead of shadows, motion 120ms ease-out for state and 200ms `cubic-bezier(0.2,0,0,1)` for surfaces.  Type chips one neutral colour; colour only on state chips (Brett, 12 Dec 2026). Light by default with dark kept as a setting, and Material Symbols icons replacing lucide (Brett, 12 Dec 2026). | `web/src/styles/tokens.css`, `web/src/styles/app.css`, `web/public/fonts/`, `web/index.html` | Web build and visual check of three screens against the files. | todo |
| P2.19 | Phone layouts: New goal (`maker_concierge_mobile.html`, budget pill in the header) and Approvals (`approvals_mobile.html`). | `web/src/pages/HomePage.tsx`, `web/src/pages/ApprovalsPage.tsx`, `web/src/styles/app.css` | Screenshots at 390px match the files. | todo |
| P2.20 | Chat widgets (`chat_widgets_artifacts.html`): an inline approval card (Approve/Reject in chat, same rules as the Approvals page), a preview thumbnail card, a chart/table toggle on the Analyst card, and a notifications rail. | `catalogue/catalog.json`, `server/internal/components/catalog.json`, `web/src/a2ui/Renderer.tsx`, `web/src/pages/conversation/` | Renderer tests; an approval from chat writes the same audit event as from the page. | todo |
| P2.14 | Screen "New goal" (`maker_home_concierge.html`; the goal card shows In your words, deliverables in order, who sees it, data it touches, whether an approval is needed and the estimated cost): "What do you want to get done?", the app/report/connector chips, the Concierge chip with personal budget left (decision 4), button choices for questions, then the Goal card. The goal card shows a cost range estimated from the plan (Brett, 12 Dec 2026): per deliverable, from the phase agents' models and past runs of the same kind, labelled as an estimate. v2.1: the Concierge streams its reply with a Stop button and a screen-reader announcement once it is done (not per token), and ends in the goal plan card with the cost range. Maker Home's header is a greeting with no New goal button (the rail has it). States: streaming; couldn't reach the model (with Try again); the crew's maker budget used up (makers see who to ask, P0.12). The mobile menu drawer opens and closes (P2.19). | `web/src/pages/HomePage.tsx`, `web/src/pages/conversation/` | Web tests for Stop, the done announcement and the three states. Live: Start creates the goal and one task session per deliverable. | todo |
| P2.15 | Screen "Goal in chat" (`goal_in_chat_with_board.html`: lane cards with state, check counts and a steward wait; the Analyst chart inline): header with title, progress chip and "Open on the Board", the Board card, and Try it cards. | `web/src/pages/conversation/`, `web/src/conversation/` | Live: "How's it going?" is answered from the board. | todo |
| P2.16 | Designer agent and the `designing-screens` skill: turns a request into two or three layout options shown in chat as clickable previews built from Workbench's components and design tokens, in plain words for makers and with component names and spacing for engineers. The chosen option is written into the goal as the app's design brief, and the builder follows it. The Concierge hands off to it when a goal has an app and the person asks about looks. Optional mock images through a Nano Banana model if P0.9 finds one. | `deploy/agents/`, `agents/prompts/designer.md`, `agents/skills/skills/designing-screens/`, `server/internal/mcptools/ledger.go` | Live: "make it look like our intranet" returns options; picking one changes the built app. | todo |
| P2.17 | Designer bot for crews: a bot template that takes work items labelled `design` (or handed off by Triage) and answers with layout options on the issue, and reviews a draft MR's screens against the brief with the Verifier's screenshots. Suggest autonomy only: it comments, never commits. | `agents/bots/seeds/designer.bot.yaml`, `agents/bots/agenttemplates.yaml`, `agents/bots/prompts/`, `server/internal/bot/templates/` | Seed and template tests. Live: a `design` issue on workbench-sample gets the Designer's options as a comment. | todo |
| P2.21 | Global search and command bar (v2.1): a Search button in the rail and Ctrl/Cmd+K open one box over pages, goals, bots and connectors, with keyboard navigation and a no-results state. It searches the current crew and says so; in Maker mode engineer pages (Bots, Integrations, Routing, Activity detail) are left out. A server search endpoint over goals, bots and Library items, filtered by what the person may see. | `server/internal/api/` (new search handler), `proto/workbench/v1/` (new `Search` RPC), `web/src/layout/CommandBar.tsx` (new), `web/src/layout/AppShell.tsx` | API test that results respect crew and role; web tests for the shortcut, arrow keys, Esc and no results. | todo |
| P2.22 | Crew switcher and Maker/Engineer mode kept across screens (v2.1): the chosen crew and mode live in the URL-independent session state and a per-person preference, so moving between screens keeps them. Mode changes what the rail and search show; it never grants access (roles still decide). | `web/src/layout/AppShell.tsx`, `server/internal/api/` (preference read/write), `server/migrations/` (person preference) | Web test: switch crew and mode, move across three screens, both stay. Test that Maker mode hides but does not block a page the role allows. | todo |
| P2.23 | Shared confirm and Undo (v2.1): one confirm dialog (with a reason field where the action needs one) and an Undo toast. Used by Ignore and bulk Ignore (Undo for 10 seconds, then reopen from Ignored), Pause bot, autonomy change, delete lesson or schedule, Settings changes, merge, Redeliver, Replay, bulk Start and raise budget, and reconnect secret. Start goal from the goal card stays one click (decision 8). A reason is required on Pause bot, autonomy change, Redeliver, Replay, raise budget and merge, and goes into the audit event (Brett, 12 Dec 2026). Save and Cancel bars show the number of changes; filter chips are single-select; tabs and expandable rows share one component. | `web/src/ui/ConfirmDialog.tsx` (new), `web/src/ui/UndoToast.tsx` (new), `web/src/ui/` (save bar, chips, tabs), the pages that use them | Web tests per action list; audit test that a reason is stored. | todo |
| P2.24 | Loading, empty and error states on every desktop screen (v2.1), from one set of state components, plus the screen-specific ones: Concierge (P2.14), connector secret expired (P4.7), budget used up (P0.12), MR checks still running (P1.20). | `web/src/ui/` (Skeleton, EmptyState, ErrorState), each page in `web/src/pages/` | Web test per page for the three states. | todo |
| P2.25 | Breadcrumbs and board naming (v2.1): Board › goal › Dependencies and Library › Connectors › connector; the crew Board lists every goal; the goal screen titles its board "This goal's board". | `web/src/ui/Breadcrumbs.tsx` (new), `web/src/pages/WorkPage.tsx`, `web/src/work/`, `web/src/library/` | Web tests for the trails and the full goal list. | todo |

## Phase 3: reports

**Goal.** Makers get answers from BigQuery as table and chart cards, now
or every week.
**Afterwards:** "every Monday, no-shows by office" arrives as a chart card
in Workbench and Teams each week.
**Depends on:** phase 2 (P2.5–P2.7, P2.12). **Needs screen designs:** P3.6
Report card (in the canvas). The Data steward's review view needs design.

| ID | Task | Main files | Done when | Status |
| --- | --- | --- | --- | --- |
| P3.1 | Analyst agent: read-only bigquery-mcp, Table and Chart cards, and the `building-reports` skill. | `deploy/agents/`, `agents/prompts/`, `agents/skills/skills/`, `tools/internal/bigquery/` | Live: a question returns a chart card with a "read-only query" caption. | todo |
| P3.2 | Saved query and card as a scheduled report, on kagent scheduled runs. | `server/internal/schedule/schedule.go`, `server/internal/api/schedules.go`, `proto/workbench/v1/schedules.proto` | Schedule tests. Live: "Send every Monday" makes a schedule. | todo |
| P3.3 | Delivery in Workbench and Teams (decision 3): a scheduled report's card goes to the requester's notifications and Teams chat. | `server/internal/notify/notify.go`, `server/internal/messaging/notify.go`, `server/internal/messaging/teams/` | Delivery tests against the Teams fake. | todo |
| P3.4 | Data steward check: a reviewer variant with BigQuery schema tools, a written policy for what "personal" means, and a check task before a report with personal data is shared. The steward bot checks each sharing request and records its verdict; then the approval reviewer (P3.10) approves routine sharing and sends risky sharing (a new data source, cost, or people outside the crew) to a crew maintainer who isn't the requester, who approves or keeps it private (P3.8). | `agents/prompts/`, `deploy/agents/`, `server/internal/ledger/phases.go` | Ledger test: sharing waits for the steward's verdict. | todo |
| P3.5 | "Make it a dashboard": the Analyst hands off to the App builder with the `streamlit-bigquery` scaffold, as a new deliverable on the same goal. | `agents/prompts/`, `server/internal/mcptools/ledger.go` | Live: the goal gains an app lane. | todo |
| P3.6 | Screen "Report card": title, query caption, bar chart, and the actions Show as a table, Send every Monday, Make it a dashboard. Made lists reports. | `web/src/a2ui/Renderer.tsx`, `web/src/pages/AppsPage.tsx` | Renderer and web tests. | todo |
| P3.7 | Report design: the Designer (P2.16) proposes chart type, layout and wording for a report card or dashboard before the Analyst builds it, and checks the result reads plainly. | `agents/prompts/designer.md`, `agents/skills/skills/building-reports/` | Live: "make this report easier to read" returns options and the chosen one changes the card. | todo |
| P3.8 | Screen "Approvals" (`approvals.html`): one queue with Waiting/Decided, kind chips (production deploy, shared connector, personal-data report), "Needs an approver who isn't <requester>", details and evidence. A report-sharing approval kind where the data steward chooses Keep private or Approve sharing, with the query and sample rows to inspect.  Steward (Brett, 12 Dec 2026): the steward bot's verdict is shown on the card; the approval reviewer (P3.10) decides routine sharing, and risky sharing goes to a crew maintainer. The card shows who decided, bot or person, and why. | `server/internal/policy/policy.go`, `server/internal/approval/`, `proto/workbench/v1/approvals.proto`, `web/src/pages/ApprovalsPage.tsx` | Approval tests: a requester can't approve their own production deploy (already enforced) or their own sharing. | todo |
| P3.9 | Screen "Schedules and on-call" (`schedules_on_call.html`): recurring reports and bot runs with their state (including "Waiting for Data steward"), and On-call investigator shift handovers. | `server/internal/schedule/`, `web/src/pages/SchedulesPage.tsx`, `agents/bots/seeds/oncall-investigator.bot.yaml` | Web tests. Live: a scheduled report shows its last and next run. | todo |
| P3.10 | Approval reviewer bot (Brett, 12 Dec 2026: maintainer-only approval was too restrictive). A bot that knows the crew's workflows, routing, grants and budgets reviews each request of three kinds first: data sharing (P3.8), connector deploys (P4.6) and maker workflow publishing (P6.2). It approves routine requests itself and sends risky ones to a crew maintainer who isn't the requester. Risky means any of: a new data source, something that costs money, or something that reaches people outside the crew. Each decision records the bot's reasons and which rule made it routine or risky, in the audit log and on the approval card; a maintainer can reverse an approval the bot gave. It never decides production deploys, IAM changes, data deletion, merges or bot changes, which stay with people. | `server/internal/approval/`, `server/internal/policy/policy.go`, `agents/bots/seeds/approval-reviewer.bot.yaml`, `agents/bots/prompts/approval-reviewer.md`, `server/internal/mcptools/` (an approve/escalate tool for this bot only) | Approval tests: a routine request is approved by the bot with reasons; each of the three risky conditions escalates; an escalated request can't be approved by its requester; the bot's tool refuses every other approval kind. Live: a maker's workflow on an existing dataset is approved by the bot; one adding a new source waits for a maintainer. | todo |

## Phase 4: connectors

**Goal.** A maker can ask for a connector to a system and get a working,
approved MCP server in the Library.
**Afterwards:** a maker's request ends with a working connector in the
Library, used by their own chat.
**Depends on:** phase 2; the in-app MCP workstreams
(`feature/in-app-mcp-servers`, `feature/in-app-mcp-deploy`, ADR 0018).
**Needs screen designs:** the credential form and the Library's
who-may-use choice (P4.4, P4.7) are not in the canvas: needs design.

| ID | Task | Main files | Done when | Status |
| --- | --- | --- | --- | --- |
| P4.1 | MCP server scaffold, read-only tools by default, with a `scaffold.yaml` like the others. | `scaffolds/` (new folder), `.github/workflows/ci.yaml` (scaffold matrix) | CI "Scaffold" job green for it. | todo |
| P4.2 | Skills: `using-scaffolds` learns the MCP scaffold; new `building-mcp-servers`. | `agents/skills/skills/` | Skill files reviewed; plugin build in CI. | todo |
| P4.3 | Connector builder agent, one tool per described action. | `deploy/agents/`, `agents/prompts/` | Live: a request produces a scaffolded repo with tests. | todo |
| P4.4 | Credentials through a secure form that stores a crew secret, never through chat. Needs design. | `server/internal/crew/`, `web/src/a2ui/`, `catalogue/catalog.json` | Test that a secret never appears in a transcript or the audit log. | todo |
| P4.5 | Test copy: the tester calls each tool against the draft target (ADR 0018) and shows real results. | in-app MCP deploy code, `agents/prompts/` | Live: each tool's result appears in chat before deploy. | todo |
| P4.6 | Register and deploy into the crew namespace, with an approver (decision 2). The approval reviewer (P3.10) approves routine deploys; risky ones (a new data source, cost, or people outside the crew) go to a crew maintainer who isn't the requester (Brett, 12 Dec 2026). | in-app MCP register and deploy code, `server/internal/policy/` | Test: deploy waits for an approval from someone other than the maker. | todo |
| P4.7 | Library listing (`library_connector.html`: Connectors/Skills, scope chips, tester results per tool, the secret kept as a crew secret with Update secret) with a who-may-use choice: own chats, crew bots, or everyone after platform review (decision 2). Made lists connectors. v2.1 state: an expired secret shows Reconnect, which goes to the crew secret store; the secret is never shown again. The who-may-use choice still needs design. | `server/internal/library/`, `web/src/library/`, `web/src/pages/AppsPage.tsx` | Library tests for each scope; tester results stored per tool. | todo |

## Phase 5: bridges and setup

**Goal.** Makers and engineers meet, and a crew becomes a factory in one
sitting. This covers PR #9 steps 9 and 11–13, plus person-facing tools on
`/mcp` and in `wb`.
**Afterwards:** a maker's app moves to an engineering crew in one action,
and a new crew is a factory in one sitting.
**Depends on:** phase 1 (presets need the templates and dial) and phase 2
(Made, goals). **Needs screen designs:** P5.7 Set up a software factory
(in the canvas); the Ask an engineer card is on the Made screen. The
Routing page (P5.5) needs design.

| ID | Task | Main files | Done when | Status |
| --- | --- | --- | --- | --- |
| P5.1 | PR #9 step 9: link a project as an app. The migration (`app.origin`, `integration.app_id`, `work_item.app_id` + backfill), `registry.Link`, crew ownership with one named contact (decision 9), no deploys (decision 10), and ownership checks updated in `work_board` and `CreateGoal`. | `server/migrations/`, `server/internal/registry/registry.go`, `server/internal/mcptools/mcptools.go`, `server/internal/api/work.go` | Migration and permission tests. Live: workbench-sample appears in Made with its issues. | todo |
| P5.2 | App Inbox tab, and the "Linked repos" filter on Made. Read tools by app name (rest of step 10). | `web/src/pages/AppDetailPage.tsx`, `web/src/pages/AppsPage.tsx`, `server/internal/mcptools/workitems.go` | Web and mcptools tests. | todo |
| P5.3 | PR #9 step 11: Plan as a goal from an item, a `ListGoals` filter by source item, and Inbox ↔ Board links. | `web/src/pages/WorkItemDetailPage.tsx`, `server/internal/api/work.go`, `proto/workbench/v1/work.proto` | Live: an item shows its goal's progress. | todo |
| P5.4 | Ask an engineer (requirement 35, `docs/status.md:137`): hand the app, repo and goal history to an engineering crew's Inbox. This is the card at the bottom of Made. | `server/internal/crew/`, `server/internal/api/apps.go`, `web/src/pages/AppsPage.tsx` | Live: a maker's app lands in the crew's Inbox in one action. | todo |
| P5.5 | PR #9 step 12 (`integrations_routing.html`: label chips, the Triage comment switch, read-only rules, Replay, a `wb` hint; rules from each repo's `.workbench/routing.yaml`, P5.16): read-only Routing page with a dry run for one item, showing handoffs. Needs design. | `server/internal/ingest/routing.go`, `proto/workbench/v1/ingest.proto`, `web/src/pages/` | Dry-run tests. | todo |
| P5.16 | Routing rules in each repo (Brett, 12 Dec 2026): Workbench reads `.workbench/routing.yaml` from each linked repo (default branch), validates it, and routes that repo's items by it; Workbench shows it read-only, with the file's commit. Changes go by merge request in the repo. The central `deploy/routing/rules.yaml` stays as the fallback for sources with no repo (Jira, alerts) until moved. | `server/internal/ingest/routing.go`, `server/internal/integration/`, `server/internal/registry/` | Routing tests: a repo file overrides the fallback; an invalid file keeps the last good rules and says why. Live: workbench-sample's file routes its issues. | todo |
| P5.6 | Presets on the server: "Software factory" (bots, grants, dial defaults) and "Maker workspace" (automatic for every signed-in person). | `server/internal/bot/`, `server/internal/crew/` | Test: applying a preset twice changes nothing. | todo |
| P5.7 | PR #9 step 13, screen "Set up a software factory" under Crews (`engineer_factory_setup.html`: six preset bots, a write-back token readiness check with Add a token, the label filter, Start the factory or Start without importing): a four-step stepper (Link a project, Pick a preset, Check readiness, Start), the preset's bots with "takes work from" lines and dial chips, the Readiness card, and Start with its batch note (decision 11). | `web/src/pages/crews/CrewDetailPage.tsx`, `web/src/pages/crews/` | Live: a new crew becomes a factory in one sitting. | todo |
| P5.8 | Person-facing work tools on `/mcp` (list items, start a bot, create a goal, read the board), authorized as the person and audited with surface `mcp`, plus `wb` commands for the same. Today Workbench's tools refuse a person's token (`server/internal/mcptools/mcptools.go:99-104`). | `server/internal/mcptools/`, `server/cmd/wb/`, `docs/cli.md` | Tests for both the runtime and person paths. Live: Claude Code lists the Inbox through `/mcp`. | todo |
| P5.9 | The Concierge offers Library connectors and skills that engineers publish (E5). | `agents/prompts/`, `server/internal/library/` | Live: a published connector is offered in a new chat. | todo |
| P5.10 | Fleet graph API, read-only: `GetFleetGraph` returns nodes (integrations as ingestion sources, routing rules, bots with autonomy and model, MCP servers and connectors with their grants, BigQuery datasets, outputs: MRs, comments, apps, reports) and edges (routes, handoffs, tool grants, goal task `DependsOn`, write-back), computed from existing records, with live counts on edges (items routed, waiting, failed in the last 7 days). Visible scope follows crew membership. | `server/internal/api/`, `proto/workbench/v1/` (new `graph.proto`), `server/internal/ingest/routing.go`, `server/internal/ledger/ledger.go` | API test: a crew member sees only their crews' nodes; counts match the Inbox. | todo |
| P5.11 | Read-only control flow under Crews › crew › Routing and control flow: the graph from P5.10 drawn with the same canvas component as the phase 6 editor (`workflow_graph_builder.html`), laid out left to right, click a node for its page, live counts on edges. The dry run of P5.5 highlights one item's path. Uses React Flow (xyflow, MIT) with automatic layout. No separate Fleet map page and no Flows nav item. | `web/src/pages/crews/`, `web/src/ui/graph/`, `web/package.json` | Web tests for an empty, one-crew and many-crew graph. Live: workbench-sample's issue → Triage → Implementer → draft MR path shows with counts. | todo |
| P5.12 | Screen "Activity" (`activity_audit.html`): surface pills and column. Record the surface of every act as one of web, webhook, `/mcp`, `wb` (today: agent, mcp, system, workbench, approval), with a mapping for old rows. Surfaces (Brett, 12 Dec 2026): a person's act shows web, mobile, `/mcp` or `wb`; a bot's or the system's shows what set it off: webhook, schedule or handoff. | `server/internal/audit/`, `proto/workbench/v1/audit.proto`, `web/src/pages/AuditPage.tsx` | Audit tests for each surface. | todo |
| P5.13 | Screen "Settings" (`settings_permissions.html`): crew autonomy ceiling tiles (`GetCrewPolicyCeiling` exists), who may start bots, the locked human-only merge and deploy rule, and gateway enforcement status. "Who may start bots" is editable per crew (Brett, 12 Dec 2026): default any member for one item and maintainers for bulk; a crew may only tighten it. The autonomy ceiling: each bot is set at or below it (Brett, 12 Dec 2026). | `server/internal/crew/`, `proto/workbench/v1/crews.proto`, `web/src/pages/SettingsPage.tsx` | Tests: the locked rule can't be changed by any role. | todo |
| P5.14 | Screen "CLI and /mcp" (`cli_mcp_access.html`): endpoint with copy, client tabs, the person-facing tools from P5.8 (names per the screen: `list_work_items`, `start_bot`, `create_goal`, `read_board`), `wb auth login --crew`, a table of personal tokens and CI keys with scopes and Revoke, recent calls.  Keys (Brett, 12 Dec 2026): each scoped to one crew, created by that crew's maintainers, 90-day lifetime, and either read-only or able to run bots. | `server/internal/identity/`, `server/cmd/wb/`, `proto/workbench/v1/` (tokens), `web/src/pages/` (new) | Tests: a revoked key is refused at once; a key's scope limits its tools. | todo |
| P5.15 | Screen "Lessons" (`lessons_conventions.html`): promote review and Verifier notes into the crew's conventions skill (`promoted_from_lesson_id` exists), and "Applied in N MRs". | `server/internal/lesson/`, `server/internal/library/`, `web/src/pages/LessonsPage.tsx` | Lesson tests: promoting twice changes nothing. | todo |

## Phase 6: workflow canvas

**Goal.** Makers first (Brett, 12 Dec 2026), then engineers: people build
graph workflows by dragging bots, connectors, ingestion sources, data
sources and human approval gates onto the canvas under Crews › crew ›
Routing and control flow (`workflow_graph_builder.html`), and the canvas
shows how work flows. A workflow compiles to what already runs (routing
rules, bot records and grants, goals with dependent tasks, scheduled runs),
so there is no second workflow engine.
**Afterwards:** an engineer draws "GitLab issues labelled `bug` → Triage →
Implementer → draft MR, Review panel on request", a maker draws "every Monday →
Analyst on the bookings dataset → report card to Teams", each is published
after an approval, and the canvas shows each run moving through its nodes.
**Depends on:** P5.10–P5.11 (graph API and canvas), phase 4 (connectors as
nodes), P5.5 (dry run). **Needs screen designs:** none left: `workflow_graph_builder.html` and
`goal_dependency_graph.html`.

What exists to build on: kagent has no workflow or graph resource; an
AgentTemplate can call another as a tool (`SubAgentToolBinding`) and runs
can be scheduled (`scheduledrun`). Workbench has the Library's `workflow`
kind (`server/internal/library/manifest.go:132`: trigger, steps,
verification, write-back, routing; installed as a bot record and routing
rules), routing rules in Git (`deploy/routing/rules.yaml`), goal tasks with
`DependsOn` and verification (`server/internal/ledger/ledger.go:119`),
Triage handoffs (P1.10), and the `workflow_change` approval kind
(`server/internal/policy/policy.go:32`).

| ID | Task | Main files | Done when | Status |
| --- | --- | --- | --- | --- |
| P6.1 | Workflow graph definition: the Library `workflow` manifest gains `nodes` (source, bot, connector tool, data query, condition, person approval, output) and `edges`, with the current linear `steps` read as a chain. Server validation: one entry node, no cycles except a bounded retry edge, every bot active in the crew, every tool granted, autonomy within the crew ceiling, a budget estimate per run. | `server/internal/library/manifest.go`, `server/internal/library/library.go`, `proto/workbench/v1/library.proto` | Manifest tests: old linear manifests still install; each refusal has a reason a person can read. | todo |
| P6.2 | Compile and publish: a workflow compiles to routing rules (as a merge request to the repo's `.workbench/routing.yaml`, P5.16), bot records and grants, and a goal template whose tasks follow the edges (`DependsOn`). Publishing is a `workflow_change` approval; unpublishing removes what it added and nothing else. A maker's save keeps a draft; before it runs, the approval reviewer (P3.10) approves a routine workflow and sends a risky one to a crew maintainer (Brett, 12 Dec 2026). | `server/internal/library/`, `server/internal/ingest/routing.go`, `server/internal/ledger/`, `server/internal/policy/` | Tests: publish then unpublish leaves the fleet as it was; publishing twice changes nothing. Live: the bug workflow above runs on workbench-sample. | todo |
| P6.3 | Canvas editor (`workflow_graph_builder.html`: palette groups ingestion, bots, connectors and data, human approval; ports; inspector with the dial; a validation badge; Auto-layout, Reset, Save workflow). Makers' report and app flows first, engineers' factory flows next. A palette of the crew's bots, connectors, integrations and datasets, drag onto the canvas, connect, set a node's options in a side panel, inline checks from P6.1 on each node, Save draft, Dry run (P5.5 with a sample item), Publish. Makers see plain labels; engineers can open the manifest YAML. | `web/src/pages/` (workflow editor), `web/src/ui/graph/` | Web tests for drag, connect, a refused edge with its reason, and keyboard-only editing. Live: matches the design session's screen. | todo |
| P6.4 | Runs on the canvas: a running workflow's goal drawn on its graph, each node's state, spend so far and the item it is on, with Stop and Retry on a failed node (through the existing ledger actions). | `web/src/pages/`, `server/internal/api/work.go` | Live: a run's nodes change state as tasks finish. | todo |
| P6.5 | Words to graph: the Concierge drafts a workflow from a sentence and opens it on the canvas as a draft for the person to check; it never publishes. | `agents/prompts/`, `server/internal/mcptools/library.go` | Live: "when a GitLab bug comes in, fix it and have it reviewed" opens a draft with Triage, Implementer and MR reviewer, and the Review panel as an on-request step (P1.19). | todo |
| P6.6 | Screen "Goal dependency graph" (`goal_dependency_graph.html`): per goal, sources and packages → connector → deliverables → human gates, with the Dependency maintainer's weekly run. Needs edges between deliverables (P2.3) and package nodes. The Dependency maintainer's weekly run is a report on makers' apps (P1.22). v2.1 drawing: directed edges with arrowheads, hover and keyboard focus highlight a node's upstream and downstream, a legend, blocked edges in the warning colour and optional edges dashed. | `server/internal/ledger/`, `web/src/work/`, `web/src/ui/graph/` | Web test. Live: a goal with two deliverables and a gate draws its graph. | todo |

## Task count

| Phase | Tasks | UI tasks needing the canvas |
| --- | --- | --- |
| 0 Spend is real | 13 | P0.12 |
| 1 Factory basics | 28 | P1.15, P1.16, P1.20 (P1.23's handoff card has no screen file: needs design, or follows Brett's description in the task) |
| 2 Goal-first chat | 25 | P2.12–P2.15, P2.18–P2.25 (P2.16 previews need design) |
| 3 Reports | 10 | P3.6, P3.8, P3.9 |
| 4 Connectors | 7 | P4.7 (the credential form, P4.4, still needs design) |
| 5 Bridges and setup | 16 | P5.5, P5.7, P5.11–P5.15 |
| 6 Workflow canvas | 6 | P6.3, P6.6 |

## Design set (Brett, 12 Dec 2026)

Each screen file and its tasks: `maker_home_concierge` P2.14, P2.5;
`maker_concierge_mobile` P2.19; `goal_in_chat_with_board` P2.15, P2.6,
P2.10; `made_library` P2.12, P5.2, P5.4; `engineer_factory_setup` P5.7;
`shared_board_inbox` P1.15, P1.21; `implementer_bot` P1.16, P1.21, P0.11;
`workflow_graph_builder` P6.3, P5.11; `approvals` P3.8;
`approvals_mobile` P2.19; `library_connector` P4.7; `mr_diff_preview`
P1.20; `integrations_routing` P5.5; `activity_audit` P5.12;
`usage_crew_budgets` P0.12; `goal_dependency_graph` P6.6;
`lessons_conventions` P5.15; `schedules_on_call` P3.9;
`settings_permissions` P5.13; `chat_widgets_artifacts` P2.20;
`cli_mcp_access` P5.14, P5.8; `workbench_design_system.md` P2.18, P2.13. v2.1 fixes across all
screens (`CHANGES.md`): P2.21–P2.25.

## Open points for Brett

- **Attribution (P0.2).** If kagent's default harness sends no session
  hint, a maker's spend can't be tied to them through a shared key.
  Choose per-person keys or another path once the spike reports.
- **Per-bot limit (P1.16), answered:** caps that stop the bot (P0.13).
- **PR #9 step 3** moved from phase 1 to phase 2, so it sits only once.
- **Bots can't deploy previews** (`server/internal/bot/definition.go:314-327`),
  so Verifier checks on an Implementer's change only work for built apps.
- **gitlab-mcp works inside one group**
  (`tools/internal/gitlab/gitlab.go:30-32`). Linked repos outside it can't
  be changed by bots without a config change.
- **Gemini models and Google One (P0.9).** A Google One / Google AI
  subscription is for the Gemini app and AI Studio, not server-side API
  calls; Workbench calls Gemini through Vertex AI, billed to the Cloud
  project. Gemini 4 Hydrogen and Neon are on Vertex AI's global endpoint;
  Nano Banana is the Gemini image family. P0.9 checks which this project
  can call. Which of the models Brett named matter beyond these?
- **Review panel (P1.19), answered 12 Dec 2026.** It runs only when someone
  on the crew asks for it on a merge request: not on every MR, not by size.
- **Designer output (P2.16, P2.17).** Clickable previews from Workbench's
  components are planned; should it also produce images (Nano Banana) or
  Figma files?
- **Vertex AI steps for Brett (P0.9, P0.10).** Nothing that costs money or
  accepts terms has been done; each step is his choice:
  1. Claude: request Vertex AI quota for the base models
     `anthropic-claude-sonnet`, `anthropic-claude-haiku` (and
     `anthropic-claude-opus` for the Claude builder, whose gateway alias is
     refused today) under "global online prediction requests per base
     model". Usage is billed per token once granted.
  2. Kimi K2 Thinking: enable it in Model Garden, accepting its terms.
     Optional: DeepSeek, Qwen or Mistral the same way.
  3. Claude Fable 5.2 needs data sharing with Anthropic turned on for the
     project. Not recommended unless he wants that model specifically.
  4. Image models bill per image; say yes before the Designer uses one.
- **Workflow canvas, answered 12 Dec 2026:** makers first; a maker's save
  keeps a draft; the approval reviewer approves routine ones and a crew
  maintainer the risky ones before it runs (P6.2, P3.10).
- **Design set decisions, answered by Brett, 12 Dec 2026** (figures in the
  screens stay sample data; nothing live is set from them):
  1. Per-bot caps stop the bot at its cap (P0.13).
  2. Maker budget: each crew sets its own (P0.12).
  3. The goal card shows a cost range from the plan (P2.14).
  4. Who starts bots is a per-crew setting: default any member for one
     item, maintainers for bulk; crews may tighten it (P1.3, P1.4, P5.13).
  5. Data steward: the steward bot checks, then approval as in the next
     point (P3.4, P3.8).
  6. Connector deploy: approval as in the next point (P4.6).
     Approvals for data sharing, connector deploys and maker workflows
     (revised by Brett the same day, as maintainer-only felt too
     restrictive): the approval reviewer bot approves routine requests
     and sends risky ones (a new data source, cost, or people outside the
     crew) to a crew maintainer who isn't the requester (P3.10).
  7. CI keys: one crew, made by maintainers, 90 days, read-only or run
     bots (P5.14).
  8. A person can Mark ready and merge from Workbench; no per-MR previews;
     bots never merge (P1.20).
  9. Routing: `.workbench/routing.yaml` in each repo, read-only in
     Workbench (P5.16).
  10. Dependency maintainer: report only on makers' apps (P1.22).
  11. Autonomy: a crew ceiling, each bot at or below it (P5.13, P1.9).
  12. Type chips one neutral colour; colour for state chips (P2.18).
  13. No top bar: notifications and account at the bottom of the rail;
      light by default, dark as a setting; Material Symbols (P2.13, P2.18).
  14. Activity: bot and system acts show what set them off (webhook,
      schedule, handoff); people's acts show web, mobile, `/mcp` or `wb`
      (P5.12).
  15. See the workflow canvas point above.
- **Crews and bots created by Workbench (P1.24, P1.25), decided by Brett,
  12 Dec 2026:**
  1. Owner and budget: the person whose work set off the creation (who
     presses Create) owns the new crew, on a small default monthly budget
     that an admin can raise. Platform admins own the Platform crew. The
     default amount is a server setting, proposed in the build's report;
     nothing is taken from the screens' sample figures.
  2. Makers: one personal crew per maker. Sharing bots between crews is the
     bot library's job (P1.26), not a shared Makers crew.
  3. Creation is never silent: Workbench asks first, with a "Create" prompt
     on the readiness check and on the stuck item. Until someone presses
     it, the item stays where it is with the reason.
- **Design v2.1 decisions, answered by Brett, 12 Dec 2026** (from
  `CHANGES.md`):
  1. Start goal stays one click from the goal card (decision 8); a confirm
     step only for bulk starts (P2.5, P2.23).
  2. Maker/Engineer mode is a per-person choice; roles still decide access
     (P2.22).
  3. Search covers the current crew, labelled as such (P2.21).
  4. Undo on Ignore and bulk Ignore lasts 10 seconds; after that the item
     is reopened from Ignored (P2.23).
  5. A reason is required on Pause bot, autonomy change, Redeliver, Replay,
     raise budget and merge; not on deleting a lesson or schedule (P2.23).
  6. When the crew budget is used up, makers see what is paused and get Ask
     a maintainer (P0.12).
