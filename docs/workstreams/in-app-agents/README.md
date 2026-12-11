# Workstream: defining agents in the app

Branch `feature/in-app-agents`.

**Goal.** A crew maintainer creates or changes an agent from Workbench
instead of writing kagent YAML and merging it: what it is for, its model,
its system prompt, its tools and which of them need approval, and the crew
it belongs to.

**In scope**

- An agent editor in the web app: template (from the Library or blank),
  model (the crew's allowed models through the model gateway), system
  prompt, skills, tools picked from MCP servers the crew is granted, per-tool
  `requireApproval`, and the harness.
- Server: an `AgentService` that validates against the crew's policy
  ceiling and tool grants (the same checks bots use, ADR 0010), renders
  kagent `AgentTemplate`/`Agent` objects into the crew's namespace, and
  shows their status.
- Changes to an agent are reviewed like bot changes: a change that widens
  tools or approvals needs someone else's approval (`bot_change`-style
  separation of duties), and every change is audited.
- Versioning: an agent's definition can be exported to the Library and
  installed elsewhere.

**Decided: how changes reach the cluster** (ADR 0018). Drafts save
directly to a test copy (a draft target kept apart from the crew's real
one), so edits can be tried in seconds. Promoting a draft opens a merge
request in `crews-gitops`; Workbench has no write access to the real crew
namespaces. Promotion only takes effect once a GitOps sync (setup checklist
step 7) is running on the cluster.

**Planned: choosing models** (ADR 0019).

- Platform engineers keep the organisation's list of allowed models: the
  aliases the model gateway serves.
- Platform engineers also set each crew's allowed models, which can only
  narrow that list.
- The crew's maintainers pick a default model from it.
- An agent can override the default within the crew's list.
- The existing bot `model` field becomes a real override in the run path.
- Enforcement is at the gateway: the crew's key is limited to its allowed
  models.
- Provider keys live only in the gateway, never per crew or per agent.
- Budgets are unchanged.

**Open questions**

- Whether requesters (not only maintainers) may define personal agents.

**Not in scope.** Defining or deploying MCP servers (their own
workstreams); routing incoming work to agents (bots already do).
