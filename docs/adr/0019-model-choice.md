# ADR 0019: Choosing models: an organisation list, crew defaults, per-agent overrides

Status: accepted as the plan (Dec 2026); not yet built. Part of the in-app
agents workstream (`feature/in-app-agents`).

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
