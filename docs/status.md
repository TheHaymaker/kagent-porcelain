# Status against the PRD

As of 15 Dec 2026, built against kagent v1.0.1 (558e3d7). The tables for
the PRD (1–23) and the Kiro Crew addendum (24–41) describe what was built
by 3 Dec, with later changes marked; the two-users build (ADR 0020, 0021),
done between 11 and 15 Dec, has its own section after them. The addendum
was first deployed to the test cluster on 11 Dec, and everything merged
into `ccr-e02e5fe5-8sc5bp` up to PR #150 was deployed there by 15 Dec
(commit 1c9f41f). "Tested" means automated tests in this repository pass.

## On a real cluster

`deploy/gcp/up.sh all` (run from the `deploy` workflow) brings up a GKE
Standard cluster, Substrate 1.0.0, stock kagent 1.0.1 and then Workbench in
place of kagent's controller, and runs `workbench-smoke` against it. On
14 Nov 2026 (commit 62d8435) all eight checks passed:

1. Alice and Bob sign in with company tokens and get their roles.
2. Alice's conversation with a scripted agent pauses on kagent's HITL
   extension when the agent asks to promote an app to production.
3. That pause is an approval Alice may not decide.
4. The server refuses Alice's own approval.
5. Bob finds it in his inbox and approves it.
6. The decision reaches the task, which resumes and completes.
7. The audit trail records the request, Bob's decision for Alice, and delivery.
8. kagent's signed push notification arrives and Alice is told the task finished.

That run uses a scripted model (`workbench-mockllm`) and the log deployer.

A real model works too: `up.sh model` (15 Nov 2026) gives agents Gemini
(`gemini-3-flash-preview`) on Vertex AI, and `workbench-smoke chat` got
the expected reply from it through kagent and Substrate. How it is wired,
and why:

- Substrate actors cannot reach the GKE metadata server, and kagent rejects
  a ModelConfig that needs a mounted key file under Substrate, so kagent's
  `GeminiVertexAI` provider has no usable credential there.
- Instead the `Gemini` provider points at Vertex AI's endpoint with an API
  key bound to the `workbench-vertex` service account (Vertex AI User
  only). Substrate's egress proxy adds the key as `x-goog-api-key`, so it
  never enters the actor, and usage bills through Cloud Billing.
- The plain Gemini API (AI Studio) is not used: it bills from prepaid
  credits, which this project has used up.
- Since phase 0 of ADR 0019 (`docs/adr/0019-model-choice.md`, Dec 2026)
  the agents no longer hold that key: `workbench-gemini` calls the model
  gateway (LiteLLM) with Workbench's `workbench-agents` key, the gateway
  reaches Vertex AI with its own Workload Identity, and `up.sh model`
  revokes the bound API key. Every call is metered on the Usage page, and
  each key's monthly budget is enforced by the gateway.

### A real app, end to end (16 Nov 2026)

A requester signed in at the public address and asked the Gemini builder
for "a cat themed todo app". The builder created
`thehaymaker-workbench/apps/cat-todo-app` from the FastAPI template, edited
it through the GitLab tools, built its image with Cloud Build (build-mcp),
and, after the requester approved the deploy card in Workbench, deployed
`wb-preview-cat-todo-app` to Cloud Run. With IAP on, the requester opened
the test version's link on a phone, signed in with Google and used the app.

What it took, in order:

- **Public Workbench** (ADR 0005): Ingress, managed certificate, Cloud Armor
  allowlist; sign-in with Google Identity Services ("Sign in with Google").
  The Identity Platform popup and redirect flows failed on mobile browsers
  (cross-site handler storage) and were replaced.
- **GitLab**: a private group with `apps` and `templates`, the three
  scaffolds published as templates (`up.sh gitlab-setup`), and gitlab-mcp
  with read tools so a builder without a shell can read before it writes.
- **Builds**: build-mcp turns a project's commit into a digest-pinned image
  in the builds repository with Cloud Build (in place of GitLab CI).
- **Previews**: cloudrun-mcp deploys with IAP on and grants the requester
  (from `workbench_get_requester`) access; `cloudrun_share_preview` adds
  others behind an approval. IAP uses the web app's OAuth client, since the
  project has no Workspace organization.
- **Conversation**: approvals now appear in the chat even when a resumed
  task's stream does not report the pause, sit where they happened, and are
  titled in plain words; read-only Cloud Run calls need no approval.

Known rough edges: the builder's progress card (`workbench_show`) is often
rejected (now left out of the prompts), and Gemini's prose sometimes needs
the tightened failure rules in `deploy/agents/builder-gemini.md`.

### Planning, testing and review (ADR 0006)

The builder now has three helpers, Shared subagents in its runtime: a
planner that agrees a phased plan with the requester, a tester that writes
tests for each phase's checks and runs them (`build_run_checks` in
build-mcp), and a read-only reviewer. The builder commits the plan as
`PLAN.md` and builds one phase at a time, each ending in a test version.

## Requirements

| # | Requirement | Where | State |
|---|---|---|---|
| 1 | Ask in plain language, watch it stream | web: conversation screen, A2A over gRPC-Web | Built; tested in a browser in mock mode |
| 2 | Company sign-in on every surface | `server/internal/identity`, `IdentityService` | Built, tested (multi-issuer JWKS, linking, tamper/expiry) |
| 3 | Roles decide agent and conversation access | `server/internal/authz` (kagent `CollectionAuthorizer`) | Built, tested |
| 4 | Approve or refuse on a card, with a reason | `ApprovalService.Decide`; web ApprovalCard | Built, tested |
| 5 | Always-ask kinds; no self-approved production deploy | `server/internal/policy`, DB constraint, `registry.Promote` | Built, tested; gap in ADR 0002 |
| 6 | Route approvals to someone else, on any surface | approval service: inbox, routing, reassign, delegated delivery | Built, tested |
| 7 | Readable audit trail | append-only `audit_event`, `AuditService`, BigQuery exporter | Built, tested (exporter against a fake BigQuery) |
| 8 | Activity list | web activity panel from the A2A stream | Built; tested in mock mode |
| 9 | Isolated computer per conversation | kagent + Substrate | kagent's; not exercised here |
| 10 | Credentials out of transcript and sandbox | tool servers read secrets from files; production creds only in the server; egress injection in the agent pack | Built; untested on a cluster |
| 11 | Native components on every surface | `catalogue/`, `server/internal/components`, `workbench_show`, web renderer | Built, tested; DataPart pass-through spike pending |
| 12 | Reusable skills | `agents/skills`, in the skills image pinned by digest (`agents/image/skills.Dockerfile`, `deploy/agents/*.yaml.tmpl`, up.sh `skills_image`) | The Gemini platform agents load their skills on demand from the skills image (P2.26, options A and D, 15 Dec 2026; image first, 16 Dec 2026, after loading from Git crashed the Analyst's golden build); the first deploy could not pull the image, because Substrate's node agent had no registry sign-in; `deploy/gcp/atelet-values.yaml` and up.sh `atelet_registry_access` add it (Brett, 16 Dec 2026). Library skills to crew bots: merged |
| 13 | Run on a schedule | kagent ScheduledRunService; web schedules screen; bot schedules recorded as `bot_run` | Built; run history for bot schedules (tested against a fake kagent), not for personal schedules |
| 14 | Share a conversation | kagent session shares (`X-Share-Token`, which kagent reads natively); web share dialog | Built; tested in mock mode |
| 15 | Spend limits | `server/internal/usage`, `UsageService`, gateway usage hook; LiteLLM budgets; crews as budget holders | Built, tested; gateway reporter `agents/model-gateway/workbench_usage.py` built, not run against a live LiteLLM |
| 16 | Notifications | `server/internal/notify`: in-app, email, Teams (via the Teams bot, `messaging.Notifier`), FCM; `notify.Webhook` receiver at `/hooks/teams/notify` | Built, tested |
| 17 | Governed MCP | `tools/`: GitLab, Cloud Run (preview), Artifact Registry, BigQuery | Built, tested against fakes |
| 18 | Bring your own agent | kagent | Not started (by design) |
| 19 | App catalogue | `AppService`, registry, `workbench_register_app` | Built, tested |
| 20 | Preview, then approved promotion | `workbench_record_deployment`, `RequestPromotion`, Cloud Run deployer | Built, tested (deployer against a fake API) |
| 21 | Try again from an earlier point | kagent checkpoints/forks; web control | Built; tested in mock mode |
| 22 | Teams | replaced by 39 | See 39 |
| 23 | Mobile | server is ready (`RegisterDevice`, FCM) | Apps not started (phase 6) |

## Kiro Crew addendum (requirements 24–41)

Built on 3 Dec 2026 against the PRD addendum "bringing Kiro Crew capabilities
in". Ten workstreams were built in parallel, then wired to each other. Every
external system (GitLab, Jira, Pub/Sub, Teams/Bot Framework, LiteLLM,
Artifact Registry, GCP IAM, kagent's A2A) is tested against fakes. On
11 Dec 2026 it was deployed to the test cluster (below). Decisions taken on the addendum's open questions:
each crew gets its own namespace (`crew-<slug>`); our own `jira-mcp`;
Cloud Monitoring alerts first, then Grafana; ingestion wakes the paused
pool, with receivers on the always-on pool publishing to Pub/Sub; the
registry is called the Library; organisation-scope Library entries are
reviewed by the platform group; the directory stays a configured OIDC issuer.

| # | Requirement | Where | State |
|---|---|---|---|
| 24 | Crews: members, service identity, budget, tool grants, shared sessions | `internal/crew`, `CrewService`, migration 000002, ADR 0007; web `/crews` | Built, tested. Membership never grants approval rights (tested end to end). Provisioning (namespace, GSA with Workload Identity, LiteLLM key) tested against fakes |
| 25 | Work ingestion from tickets, CI and alerts | `internal/ingest` (GitLab, Jira + JQL poll, Cloud Monitoring, Grafana, Teams mentions), routing rules `deploy/routing/rules.yaml`, Pub/Sub, `cmd/workbench-ingest` on the always-on pool, `WorkItemService`, migration 000004, ADR 0009; web `/work-items` | Built, tested against fakes; routed items start bots |
| 26 | Bots that own a responsibility | `internal/bot` (+ `heartbeat`), `BotService`, migration 000005, ADR 0010, `agents/bots/` (CI watcher, MR reviewer, dependency maintainer, on-call investigator; since 11 Dec also Triage, which replaced the ticket triager, and the bots in "Two users and one fleet" below); web `/bots` | Built, tested. A bot's change to itself needs someone else's approval (`bot_change`); export never carries memory, transcripts or credentials; heartbeats call the model only on change; grants are refused outside the crew's; no bot may merge, approve or deploy |
| 27 | Conductor and work ledger | `internal/ledger`, `WorkService`, `work_plan`/`work_report`/`work_board` tools, migration 000003, ADR 0008; web `/work` board (replaces progress cards) | Built, tested. A task is done only when an independent check passes. Not run against a real kagent |
| 28 | Results written back with attribution | `internal/writeback` (GitLab, Jira, Teams), `workbench_reply_to_work_item`; `tools/cmd/jira-mcp` | Built, tested against fakes |
| 29 | Library: agents, skills, MCP servers, workflows, app views | `internal/library`, `LibraryService`, `library_search`, `library_publish` approvals, install by merge request, `cmd/library-seed`, migration 000007, ADR 0012; web `/library` | Built, tested against fakes (OCI push, GitLab) |
| 30 | App views SDK | `library/manifest.go` (`AppViewManifest`) | Manifest and validation only; renderers and the postMessage bridge not started |
| 31 | Verifier uses the running preview | `tools/cmd/browser-mcp` (chromedp, one origin per session, IAP ID token), `deploy/agents/verifier-gemini.yaml.tmpl`, cloudrun-mcp grants `wb-verifier` IAP access, ADR 0016 | Built; browser tests run against a real Chromium. Deployed on the test cluster (7 tools). Phone and tablet screen sizes and an axe-core accessibility check added (lane U1, U10); the Verifier and Designer use them |
| 32 | Live preview panel | web preview panel with the Verifier's live view; `server/internal/preview` (the preview proxy), `AppService.GetPreviewLink` | Built and tested, including a real browser framing it cross-site. Deployed 14 Dec (PRs #139, #149: IAP with a signed JWT). One shared preview host on the test cluster (see `web/README.md`) |
| 33 | Builder phases through the ledger | `ledger.BuilderPlan`: planner, builder, tester, reviewer, Verifier as separate task sessions | Built, tested; ADR 0006 helpers not yet redeployed as standalone agents |
| 34 | Builder lessons across apps | lessons (37) plus builder prompts | Built; organisation lessons wait for platform activation |
| 35 | Hand an app to an engineering crew | crews' session sharing and steering | Built: "Ask an engineer" hands an app to a crew's Inbox (P5.4, PR #101) |
| 36 | Maintenance of live apps | dependency maintainer bot | Defined; not run |
| 37 | Lessons and skill promotion | `internal/lesson` (pgvector, scope-aware recall, consolidation, skill drafts into the Library), `lesson_propose`/`memory_recall`, migration 000006, ADR 0011; web `/lessons` | Built, tested |
| 38 | `wb` CLI | `server/cmd/wb`, device-code sign-in, `wb call` for any method, ADR 0014, `docs/cli.md` | Built, tested against a fake issuer and server |
| 39 | Full chat in Teams through a messaging layer | `internal/messaging` (+ `teams`), migration 000009, ADR 0015, `deploy/teams/` | Built, tested against fakes; not run against a real Azure Bot |
| 40 | Engineers' own coding agents reach the crew | public `/mcp` (nginx, `web.publicMCP`), ADR 0005 amendment | Built; server auth pinned by tests |
| 41 | Tamper-evident audit; per-crew policy ceiling | hash-chained `audit_event` (migration 000008, ADR 0013, `VerifyChain`, web "Verify integrity"); crew ceiling enforced when calls pause | Built, tested |

Deployment of all of the above is in `deploy/gcp/up.sh` (`platform` and
`gateway` phases) and the chart's `ingest`, `crews` and messaging parts.

**On the test cluster (11 Dec 2026, images `01d2633`).** `backup` (a
`pg_dumpall` to `gs://<project>-workbench-backups`), `gitlab-setup` (the
`crews-gitops` project), `tools`, `platform`, `gateway`, `workbench`,
`smoke` (all eight checks) and `expose` all ran from the `deploy` workflow.
`features-check` shows Workbench's migrations 1–9 applied, pgvector 0.8.7
in `extensions`, every addendum table present, the server on `01d2633`
with no restarts, the model gateway and its embeddings (`text-embedding-005`,
768 dimensions) and the ingest receivers up. What it took:

- The model gateway was OOM-killed (4 LiteLLM workers in 1 GiB) and killed
  by its liveness probe before it listened: it now has a startup probe and
  memory for its workers, and one worker on the test cluster.
- kagent's database could not move to the Debian `pgvector/pgvector` image:
  it runs postgres as uid 999, not alpine's 70, so it could not read its TLS
  certificate (and glibc sorts text unlike musl, which would leave text
  indexes wrong). `db-rollback` brought it back unharmed; `images` now
  builds `workbench-postgres` FROM kagent's exact alpine image with pgvector
  compiled in (`deploy/database/Dockerfile`), and the switch replaces the
  pod rather than rolling it (its volume attaches to one node).
- In the workflow, a configuration change never restarted the server (the
  hash it compared lived in runner state), and `unexpose` never stuck (the
  state sync does not delete). Both fixed; the hash lives on the pod
  template.
- The waker pauses the workload pool after an idle hour and a resize by
  hand is not traffic, so phases that need it running take a deploy hold
  first (no pause while it lasts; the run waits for the pool's nodes).
- Read-only checks for next time: `gateway-check`, `db-check`,
  `controller-check`, `features-check`.

`kagent-api` and `workbench-api` show `DiscoveryFailed: Unauthorized` in
kagent: their bearer token is a placeholder Substrate replaces only in an
Actor, so kagent's controller-side tool discovery is refused by design;
agents' calls work (the smoke test's agent uses them).

Known gaps in the addendum's work, most important first:

1. **Set up by hand:** webhook sources, the Azure Bot and the crews' GitOps
   access (`deploy/gcp/README.md`); with none of them, ingestion, Teams and
   Library installs are deployed but idle. `jira-mcp` is not deployed until
   the `JIRA_*` settings are given.
2. **The preview proxy** (32) is built but shares one host between apps on
   the test cluster (Google-managed certificates cannot be wildcards): a
   host per app needs a domain with wildcard DNS and certificate. Inside
   the frame an app sees the server's account, not the person.
3. **jira-mcp needs `requireApproval: true`** (kagent pauses per server);
   with it, transitions and reassignments always ask and reads are ordinary.
4. **Crew membership uses the groups from a person's last sign-in**, not the
   current token, outside the ledger API.
5. App views (30): renderers and the micro-frontend bridge.
6. Web: bot schedule/heartbeat/milestone editors; work item paging; a few
   lookups the UI works around (session → app/goal, crews a session is
   shared with, `caller_may_edit` on lessons).

## Two users and one fleet (ADR 0020, 0021), 11–15 Dec 2026

Built from [docs/plan/two-users-build.md](plan/two-users-build.md), in
parallel lanes ([docs/plan/parallel-lanes.md](plan/parallel-lanes.md)).
Everything below is merged and was deployed to the test project by
15 Dec. The plan's own status column was not kept up; this list goes by
the merged pull requests.

- **Phase 0, spend is real:** every agent through the model gateway with
  budgets that stop runs (PR #11), what this project can call on Vertex AI
  (P0.9), refusing starts over budget, per-bot caps and spend, the Usage
  screen, a short priced model list and each crew's allowed models
  (P0.1 to P0.13).
- **Phase 1, factory basics:** Triage, Implementer and Docs writer bots,
  MR tools and the autonomy dial; Inbox actions (Start, Assign, Ignore);
  hand-off once with one GitLab comment; readiness checklists and bots from
  templates; the bot pack in crew namespaces, set up by the server itself;
  default, team and "My work" crews; the bot library; the Review panel on
  Gemini and gpt-oss; two dependency maintainers; review comments that wake
  a branch's bot (all of P1.1 to P1.30 but P1.14 and P1.20, below).
- **Phase 2, goal-first chat:** the Concierge (default chat agent), goals
  with deliverables and a New goal screen, Goal, Board, Table, Chart and
  Try it cards, the Verifier on the gateway with stored evidence, starting
  and ignoring work items from chat, the Made screen, the Designer agent
  and bot, and the design set in the web app (tokens, rail, search, states,
  phone layouts) (P2.1 to P2.25). P2.26 was decided and deferred: skills
  stay prompt sections.
- **Phase 3, reports:** the Analyst (read-only BigQuery), reports designed
  by the Designer, scheduled reports, ReportCard, Make it a dashboard, the
  Schedules and on-call screen, and the approval reviewer bot (P3.1, P3.2,
  P3.5 to P3.7, P3.9, P3.10).
- **Phase 4, connectors:** the MCP server scaffold, the building-mcp-servers
  skill, the connector builder, crew secrets and connector listings in the
  Library (P4.1 to P4.4, P4.7).
- **Phase 5, bridges and setup:** linking a project as an app, its Inbox,
  plan as a goal, Ask an engineer, the Routing page with a dry run, routing
  rules in each repository, presets and the software factory set-up screen,
  person tools on `/mcp` with `wb` commands, personal tokens and CI keys,
  the fleet and crew flow graphs, Activity surfaces, the Settings screen and
  crew conventions on Lessons (P5.1 to P5.16).
- **Phase 6, workflow canvas:** a crew's workflow graph, compile and
  publish, the canvas editor, runs on the canvas, the Concierge drafting a
  workflow from a sentence, and the goal dependency graph (P6.1 to P6.6).
- **Review fixes, 14–15 Dec:** the first eight fixes from the review fix
  plan (PRs #141 to #148): approvals decided only by someone who didn't
  cause them, one role check for every RPC, goals kept to their own crew,
  deliveries bound to their integration, one always-ask table, crew
  membership to create a bot, state guarded against a failed download,
  and agent text kept off the approval card heading.

Not built, or not yet run:

1. **P1.14**, the factory's live run on `workbench-sample`, waits until the
   merge queue is empty.
2. **Deferred by Brett:** P1.20 (MR diff preview screen) and P3.4 (data
   steward check).
3. **Not in a merged pull request yet:** P3.3 (report delivery in Workbench
   and Teams), P3.8 (the Approvals screen from the design set), P4.5 (the
   connector test copy, in its own drafts namespace) and P4.6 (deploying
   a connector into the crew namespace with an approver).
4. **Claude models** have no quota on this project. The Claude builder pack
   was retired on 15 Dec (`agents/README.md` says how to bring it back), so
   the Gemini agents in `deploy/agents/` are the only stack.
5. **The review fix plan's other findings** are still being fixed in lanes
   R1 to R10, U1 and U2.

## Not yet done (PRD 1–23), in order of importance

1. **The agent roster** (ADR 0006): built. The Verifier (31), the
   Concierge (the default chat agent since 13 Dec), the Analyst, the
   Designer and the connector builder are described under "Two users and
   one fleet" below.
2. **Preview proxy**: built and deployed (32 above); a host per app needs a
   real domain.
3. **Progress cards**: replaced by the work board (27).
4. **The A2UI DataPart spike.** Does kagent pass an agent's DataParts through
   intact? The tool-result carrier works either way.
5. **Approval proof for preview-level always-ask tools** (ADR 0002 known gap).
6. **Run the Teams bot against a real Azure Bot**, and the Cloud Armor rule
   for `/bot/teams/messages` (scripted in `up.sh expose`, not run).
7. **Open PRD questions** still decide configuration: the directory (Entra or
   Workspace), who approves production (the approver group), and the first
   three apps (which shape the scaffolds).

## Web app

CI runs typecheck, lint, the unit tests and the build on every pull request. Every screen was
run in a browser in mock mode at desktop and phone widths; screenshots are in
`web/docs/screenshots/`. Addendum screens: work board (`/work`, also in the
conversation and on the app page), bots (`/bots`), work items
(`/work-items`), crews (`/crews`, plus sharing a conversation with a crew),
lessons (`/lessons`), Library (`/library`), the preview panel with the
Verifier's live view, and "Verify integrity" on the audit page. In mock mode
`?as=platform` or `?as=auditor` adds that role. Mock mode replaces only the transport, so it runs
the same code as live above the wire, including the real A2A client.

Not built in the web app yet:

- linking a Teams identity from Settings (listing and unlinking work);
- reassigning an approval, and a page that shows the approval policy;
- setting spend limits for people and teams (crew budgets can be set);
- attachments, renaming or deleting a conversation, and run history for
  personal schedules;
- kagent's resend-and-reattach retry for interrupted chat streams.

The container image (`web/Dockerfile`, nginx) is built by Cloud Build in
`up.sh images` and runs on the test cluster as `workbench-web`. The web app
has changed a great deal since this section was written (the design set,
P2.13 to P2.25, below); `docs/ux-audit.md` is the latest review of it.

## How to check

```
# server (needs PostgreSQL with pgvector for the database tests, e.g.
# pgvector/pgvector:pg16)
cd server && WORKBENCH_TEST_DATABASE_URL=postgres://... go test -race ./...
cd tools && go test -race ./...
cd agents/model-gateway && python3 -m unittest
cd web && npm ci && npm run lint && npm run typecheck && npm test && npm run build
cd scaffolds/<name> && make lint test
```

CI (`.github/workflows/ci.yaml`) runs all of these.
