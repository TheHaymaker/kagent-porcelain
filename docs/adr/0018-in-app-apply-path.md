# ADR 0018: Agents and MCP servers defined in the app: drafts apply directly, promotion goes through GitOps

Status: accepted (Dec 2026). Applies to the in-app agents workstream
(`feature/in-app-agents`) and the MCP deploy workstream
(`feature/in-app-mcp-deploy`).

Copied unchanged from `feature/in-app-agents`, because ADRs 0019 to 0021
cite it. On this branch the decision is not built yet: connectors and
agents have no draft target, and the plan's test copy (P4.5 in
[docs/plan/two-users-build.md](../plan/two-users-build.md)) is still to do.

## Context

People will define agents and deploy MCP servers from Workbench. Each change
has to reach the cluster somehow. There were two options:

1. **Apply directly.** The server writes the kagent objects itself. It works
   today and shows the result in seconds, which suits tweaking prompts.
   But Workbench would need write access to every crew's namespace, so a
   compromise would reach every crew. The cluster would also drift from
   Git, and the only history would be Workbench's own audit log.
2. **A merge request into the crew's GitOps project** (`crews-gitops`), as
   Library installs already work (ADR 0012). Every change gets a review, a
   history, and an undo by reverting it. Workbench needs no write access.
   But nothing applies merged changes until a GitOps sync runs on the
   cluster (setup checklist step 7), and every prompt tweak becomes a merge
   request.

## Decision

Use both:

- **Drafts apply directly, to a test copy.** Saving a draft writes it at
  once to a draft target: a test copy of the agent, or of the MCP server,
  that is kept apart from the crew's real one (for example a
  `<name>-draft` object in a crew draft namespace). People can try an edit
  within seconds. Workbench's write access is limited to the draft targets.
- **Promotion goes through a merge request.** Promoting a draft opens a
  merge request in `crews-gitops` that changes the crew's real definition.
  It is reviewed and merged like any other change. Workbench has **no**
  write access to the real crew namespaces.
- Agents and MCP server deploys follow the same pattern.

## Consequences

- A promotion only takes effect once a GitOps sync (Flux, Argo CD or
  Config Sync) is running on the cluster: setup checklist step 7. Until
  then, merged changes are recorded in Git but not applied, and the UI must
  say so ("merged; waiting for sync").
- Draft targets need their own RBAC, quotas and egress (the crew's policy
  ceiling and tool grants still apply), and a clean-up of drafts nobody has
  used for a while.
- Drafts must not receive real work: routing and bots point only at
  promoted definitions.
- The UI shows, for each agent or MCP server, the live version, any draft,
  and any open promotion merge request.
