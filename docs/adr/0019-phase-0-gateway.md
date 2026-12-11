# ADR 0019, phase 0: every agent through the gateway, budgets that bite

Status: implemented (Dec 2026) on branch `phase0-gateway`. The first slice of
[ADR 0019](0019-model-choice.md), which is copied here unchanged from
`feature/in-app-agents` so this note has its context; that ADR still
describes the whole plan, and its later parts are not built.

## Context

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

## Decision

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

## Not in phase 0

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

## Consequences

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
