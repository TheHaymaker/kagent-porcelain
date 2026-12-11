# Workstream: deploying MCP servers directly

Branch `feature/in-app-mcp-deploy`.

**Goal.** Run an MCP server for a crew from Workbench: pick an image (or a
known package, e.g. an npm or PyPI MCP server), give its settings and
secrets, and Workbench deploys it into the crew's namespace and registers
it, so its tools are ready to grant.

**In scope**

- What to deploy: a container image (from the crew's Artifact Registry or
  an allowed registry) or a package run by a standard launcher image;
  arguments, environment, secrets (encrypted, mounted as files), resources.
- What gets made in `crew-<slug>`: Deployment, Service, NetworkPolicy, the
  `RemoteMCPServer` pointing at it, its Kubernetes service account with
  Workload Identity scoped to what the server needs, and an
  `EgressPolicy` for the hosts it calls.
- Approval: deploying or changing one is a production-like change and
  needs someone else's approval; audited; can be paused, updated and
  removed.
- Health and logs in the app; tools discovered once it is up.

**Open choice (undecided).** How it reaches the cluster: a merge request
into the crew's GitOps project (as Library installs do, ADR 0012, needs a
GitOps agent on the cluster), or applied straight to the cluster by the
server with its `crew-*` RBAC. To be decided before building the apply
step.

**Not in scope.** Registering servers that already run elsewhere (see
"defining MCP servers"); building images from source.
