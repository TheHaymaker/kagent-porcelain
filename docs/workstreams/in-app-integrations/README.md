# Workstream: in-app integrations (bring your own Jira or GitLab)

Branch `feature/in-app-integrations`. Design: `docs/adr/0017-integrations.md`.

**Goal.** A crew maintainer pastes the URL of a Jira project or an existing
GitLab project into Workbench, picks the crew (and bot) its work goes to,
optionally gives a token, and it works: Workbench checks access and adds
the webhook itself where it can, or shows exactly what to paste where.
Cloud Monitoring and Grafana get the same page with the address and secret
to paste. Teams shows its setup steps (Azure cannot be automated).

**In scope**

- `IntegrationService` (`proto/workbench/v1/integrations.proto`): parse a
  URL, create, list, get, update, rotate the webhook secret, show the setup
  again (audited), test, delete.
- Per-integration webhook addresses `/hooks/ingest/<source>/<id>.<gen>`
  with secrets derived from one integration key, so the database-less edge
  receivers can authenticate them; the server drops deliveries for deleted,
  disabled or rotated integrations and routes unclaimed work to the
  integration's default bot.
- Credentials encrypted (AES-256-GCM, server-only key), write-only.
- One guarded HTTP client for addresses people typed (no private or
  metadata addresses, optional host allowlist).
- GitLab hooks and Jira webhooks added, updated and removed automatically;
  a per-integration Jira poll for missed events.
- Web: `/integrations`, the three-step add flow, detail page with
  manager actions (done: see `web/docs/screenshots/*integration*`).
- `up.sh`: generate the two keys, set `integrations.publicUrl`.

**Status.** API, design and web UI are on this branch (web: lint,
typecheck, 149 tests, build pass). The server side is being built.

**Not in scope.** Routing rules beyond a default bot (stay in Git);
per-integration credentials for `jira-mcp`; Cloud Armor ranges; the Azure
Bot; a GitOps agent for Library installs.
