# ADR 0019: Choosing models: an organisation list, crew defaults, per-agent overrides

Status: accepted (Dec 2026). Phase 0 (every agent through the gateway) is
built and deployed; it is described under "Phase 0, as built" at the end.
Part of the in-app agents workstream (`feature/in-app-agents`).

Built so far (plan P0.10, P0.11): the organisation list
(`deploy/model/models.yaml`, `crews.liteLLM.models`), a crew's allowed
models (decision 3, narrowed by its maintainers on the Settings screen and
kept in its policy ceiling), the check on a bot's model (decision 4, for
bots) and the crew key's models list (decision 5). Not built: a crew
default other than the server's, display names and cost tiers, an agent
editor, and the `model_change` approval (decision 8).

## Context

Today an agent's model is fixed by a kagent `ModelConfig` written in YAML by
a platform engineer. The deployment ships Gemini Flash on Vertex AI as the
default, and the builder uses Claude Opus through the model gateway
(LiteLLM, `agents/model-gateway`). Requesters can only read `ModelConfig`s.
A bot's `model` field is stored, versioned and approved, but runs ignore it.
Each crew has its own gateway key and monthly budget, but the key may call
every model the gateway serves.

People want to pick the model for a crew, or for one agent, in the app.

## Decision

1. **Every agent reaches models through the gateway.** An agent's
   `ModelConfig` always points at the model gateway with its crew's key, as
   the builder already does. The app chooses a gateway **model alias**
   (such as `gemini-2.5-flash` or `claude-opus-5-5`), never a provider, an
   endpoint or a key.
2. **An organisation list.** Platform engineers keep the list of allowed
   models: the aliases the gateway serves, each with a display name and
   optional notes (cost tier, context size). Adding a provider or model is
   a platform change to the gateway configuration (alias → provider model →
   key), reviewed like any other.
3. **Crew settings.** Platform engineers set a crew's **allowed models**, a
   subset of the organisation list; a crew can only narrow it. The crew's
   maintainers choose its **default model** from that subset.
4. **Per-agent override.** An agent may name a model in the agent editor.
   It must be in its crew's allowed list. With none, it uses the crew
   default. A bot's existing `model` field becomes a real override of its
   agent's model for that bot's runs, with the same check.
5. **Enforced at the gateway.** The crew's gateway key is limited to its
   allowed models (LiteLLM's per-key `models` list). The server updates the
   key whenever the list changes, so a hand-written `ModelConfig` cannot
   reach a model the crew isn't allowed.
6. **Provider keys only in the gateway.** Provider keys (where a provider
   needs one; Vertex AI models use Workload Identity and need none) live as
   Secrets in `workbench-system`, synced from Secret Manager. They are never
   set per crew or per agent in the app, and never reach an agent. A crew
   therefore cannot bring a key that skips budgets, usage tracking or audit.
7. **Budgets unchanged.** Crew budgets and per-requester spend limits stay
   at the gateway and apply whatever model is chosen.
8. **Approval.** Changing a crew's allowed list is a platform engineer's
   action. Changing a crew default or an agent's model is audited. Models
   marked as costly in the organisation list may require approval
   (a `model_change` policy kind) under the organisation's approval policy.

## How changes apply

Under ADR 0018: an agent draft with a new model applies straight away to the
agent's test copy; promotion goes through the crew's GitOps merge request.
The crew's gateway key limits are server-side (gateway API) and apply at
once.

## Consequences

- One migration: the organisation model list, crew allowed models and crew
  default, and the agent's model.
- API: crew fields (allowed, default) and an agent field; a list of models
  a caller may pick from.
- Web: a model picker on the crew page and in the agent editor; the bot page
  shows the effective model, not "Agent default".
- The run path resolves bot override → agent model → crew default, and
  renders the agent's `ModelConfig` against the gateway.
- Existing YAML-defined agents that call providers directly (the Gemini
  check agent) keep working; moving them behind the gateway is a follow-up.

## Phase 0, as built

Built and deployed in Dec 2026 (PR #11, branch `phase0-gateway`). This
section was a separate note, `0019-phase-0-gateway.md`; it moved here so
that one ADR carries the number 0019.

### Context

`up.sh features-check` on the test deploy showed the Usage page at $0 and
spend limits that never stop anything:

- The agents' ModelConfig `workbench-gemini` called Vertex AI directly with
  an API key, so no agent call passed the model gateway, where usage is
  reported.
- The gateway reported one call a day and Workbench refused it with HTTP
  400: Workbench's own lessons key named no person and no crew (its metadata
  was only `workbench: lessons`), and a usage report must name one.
- Crew budgets and person limits were only compared with spend after the
  fact, to notify. Nothing refused a call.

So a runaway bot had no stop. ADR 0019's first rule ("every agent reaches
models through the gateway") and its seventh ("budgets at the gateway")
are what makes spend real; the model choice itself (an organisation list,
crew defaults, per-agent overrides) can wait.

### Decision

1. **Agents call the gateway's OpenAI-compatible API.** Every ModelConfig
   Workbench or the deploy writes for an agent is provider `OpenAI` with
   `openAI.baseUrl` the gateway's `/v1`, `model` a gateway alias, and a
   gateway key in `apiKeySecret`. Substrate's egress proxy injects the key,
   so it never enters an agent. kagent's Gemini and Vertex providers are no
   longer used by agents; the gateway reaches Vertex AI with its own
   Workload Identity.
2. **One key per payer, attributed by the key's metadata.**
   - The platform agents (builder, planner, tester, reviewer, the check
     agent): key `workbench-agents` with `person_id: workbench-system`
     (Workbench itself), in `NAMESPACE/workbench-gateway-key`. kagent sends
     the gateway no session ID, so these calls cannot yet be billed to the
     requester behind a build; they are Workbench's.
   - Lessons: key `workbench:lessons`, now also `person_id:
     workbench-system`. This ends the HTTP 400.
   - A crew: its existing key `crew-<slug>` (`crew_id` in its metadata), and
     a ModelConfig `workbench-gemini` in `crew-<slug>` that the server
     writes, replacing one of that name that called a provider directly
     (the bot templates in `agents/bots` name it).
3. **A budget is the key's LiteLLM budget**: `max_budget` in dollars with
   `budget_duration: 1mo`, which resets on the first of the calendar month,
   the month Workbench's budgets count. The gateway refuses a call before
   it reaches the provider once the key's spend reaches it (HTTP 422,
   `Budget has been exceeded! Key=crew-payments ... Current cost: ..., Max
   budget: ...`), and the agent's run fails with that message.
   - A crew's key carries the crew's budget, else
     `crews.defaultMonthlyBudgetCents` (up.sh: `CREW_DEFAULT_BUDGET_USD`,
     default $20), else none. An archived crew's key may spend $0.
   - The server sets it on provisioning, at once when the budget changes
     (crew page or `UsageService.SetLimit`) or the crew is archived, and a
     reconciler brings every crew in line every 10 minutes
     (`crews.syncInterval`). It issues a key again when the gateway no
     longer knows the crew's key (404 from `/key/update`).
   - up.sh sets Workbench's keys: `AGENTS_BUDGET_USD` (default $100) and
     `LESSONS_BUDGET_USD` (default none). The keys also get a models list:
     the Gemini candidates for the agents' key, the embedding and chat
     models for lessons.
4. **Provider keys only in the gateway.** Agents no longer use the Vertex
   AI API key (`workbench-vertex-key`). It is kept until
   `REVOKE_DIRECT_KEYS=1 up.sh model` revokes it and deletes its Secret, so
   the first rollout can still be rolled back.
5. **Idempotent keys.** The deploy keeps a key and updates its metadata,
   models and budget; it issues a new one only when there is none, the
   gateway lost it, or `ROTATE_GATEWAY_KEYS=1`. Keys are issued inside the
   gateway's pod with its master key, never on a command line, and masked
   in Actions logs.

### Not in phase 0

- ADR 0019's organisation model list, crew allowed and default models,
  per-agent and per-bot model overrides, the `model_change` approval, and
  the migration they need. Crews' keys are not limited to a models list
  yet; every crew uses one alias (`crews.liteLLM.agentModel`, which up.sh
  sets to the platform agents' model).
- Person and team limits are still Workbench-side warnings: builds run on
  Workbench's key, so a person's calls cannot yet be refused per person.
  That needs per-requester keys or the session in the gateway's request.
- kagent's install default `default-model-config` (Ollama, no model) is
  left as kagent's chart makes it; no agent uses it.

### Consequences

- One spend source: the gateway's `response_cost` is both what the Usage
  page records and what the key's budget counts. A model the gateway has
  no price for costs $0 and no budget stops it; features-check lists such
  calls.
- A key issued mid-month starts at $0 at the gateway while the Usage page
  keeps the month's earlier spend, so after a rotation a crew can spend up
  to its budget again that month. A key that had no budget before phase 0
  keeps its spend since it was issued until the first monthly reset, so
  its first month may stop early (crews' keys were barely used: their bots
  called Vertex AI directly).
- The gateway is now on every agent's path: when it is down, agents cannot
  call a model. `up.sh gateway-check` says why.
- No schema change: budgets live where they did (`spend_limit`), and the
  key's budget is derived from them.
