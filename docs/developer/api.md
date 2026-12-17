# The Workbench API

This reference is for engineers who call, change or review Workbench's gRPC API. It lists every service in [`proto/workbench/v1`](../../proto/workbench/v1) with its RPCs, grouped by purpose, one line each on what the RPC does and the rule that decides who may call it. It also covers how the guard in front of every method works, how clients reach the API (gRPC-Web, native gRPC, bearer tokens, A2A, `/mcp`) and the `buf` workflow for linting and generating code. The server side (handlers, packages, workers) is in [server.md](server.md).

The rules below were read from the handlers in [`server/internal/api`](../../server/internal/api) and the domain services they call. Where a rule lives in a domain package, the error message there ("only the crew's maintainers ...") is the authority. When this page and the code disagree, the code wins.

## Contents

1. [Conventions](#1-conventions)
2. [The guard in front of every method](#2-the-guard-in-front-of-every-method)
3. [How clients call the API](#3-how-clients-call-the-api)
4. [Services and RPCs](#4-services-and-rpcs)
5. [Generating code with buf](#5-generating-code-with-buf)
6. [Changing the API](#6-changing-the-api)

## 1. Conventions

- **Package.** All services are in proto package `workbench.v1`, Go package `github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1` (`workbenchv1`). Shared messages are in [`common.proto`](../../proto/workbench/v1/common.proto).
- **Roles.** Every signed-in person has zero or more roles from their directory groups ([`server/internal/authz/authz.go`](../../server/internal/authz/authz.go)):

  | Role | Comes from | Notes |
  |---|---|---|
  | requester | `authorization.requesterGroups` | Empty list means every signed-in person is a requester. |
  | approver | the groups the approval policy names (`approvals` or `defaultApproverGroup`) | Deciding still depends on each approval's routing. |
  | platform | `authorization.platformGroups` | Platform engineers are also auditors. |
  | auditor | `authorization.auditorGroups` | Read-only access to everything audit and fleet related. |

- **Crew roles.** Many rules depend on crew membership, not directory groups: a crew **member** or **maintainer** (`crew` package). "Platform" in a crew rule means a platform engineer may act on any crew.
- **Errors.** Handlers map domain errors with `toStatus` (and per-package mappers such as `crewStatus` and `botErr`): `store.ErrNotFound` to `NotFound`, `store.ErrConflict` to `AlreadyExists` or `FailedPrecondition`, permission errors to `PermissionDenied`, bad input to `InvalidArgument` ([`api.go`](../../server/internal/api/api.go)). Several read rules answer `NotFound` rather than `PermissionDenied` so that a caller cannot learn what exists (for example `GetCrew`).
- **Paging.** List RPCs that page use `page_size` and `page_token`; the default page is 50 and the maximum 200 (`page` in `api.go`).
- **Optional parts.** A service whose backing part is not configured answers `Unimplemented`, `Unavailable` or `FailedPrecondition` (comments on each field of `api.Server`).

## 2. The guard in front of every method

Two layers protect every Workbench method.

### kagent's method policy

`api.MethodPolicies()` gives kagent an access mode for every method, derived from the name's verb prefix (`accessFor` in [`api.go`](../../server/internal/api/api.go)):

| Prefix | Access mode |
|---|---|
| `Get`, `List`, `Verify`, `Watch`, `Export`, `Parse`, `Check` | read |
| `Create`, `Request`, `Register`, `Link`, `Import` | create |
| `Delete`, `Unlink`, `Forget`, `Archive` | delete |
| anything else | update |

kagent's interceptor closes any method without a policy, so a new service that is not added to `MethodPolicies` is unreachable, not open.

### `authorizeRPC`

`Register` adds every service through `guardedRegistrar`, which wraps each handler with `authorizeRPC` ([`guard.go`](../../server/internal/api/guard.go)). Before the handler runs it refuses:

| Caller | Answer | Why |
|---|---|---|
| no caller | `Unauthenticated` | |
| a personal token (`wbp_`) or crew CI key (`wbk_`) | `PermissionDenied`, "personal tokens and CI keys work on /mcp only" | Tokens are for `wb` work commands and other MCP clients. |
| an agent runtime | `PermissionDenied`, "agents use Workbench through its MCP tools" | Agents act through `/mcp`, where the runtime binding names the requester. |
| a person with no role | `PermissionDenied` | |

The one exception is `IdentityService/GetMe` (the `roleFree` set), so the app can tell a person with no role why they see nothing. Everything after this point is the handler's own rule, listed per RPC below.

### kagent's own services

kagent's services (sessions, agents, A2A tasks, scheduled runs, model configs, memory) share the port. Their access is decided by `authz.Authorizer.Check` and `Scope`: requesters may read agents, model configs and memory, and create and manage their own sessions, shares, checkpoints and scheduled runs, limited to `authorization.agentNamespaces`; auditors may list every creator's sessions; access tokens are refused on kagent resources; kagent's own in-process control plane is allowed ([`authz.go`](../../server/internal/authz/authz.go)).

## 3. How clients call the API

### Endpoint and transport

The API is served by kagent's server on `server.bindAddress` (`:8083`, service `kagent-controller`). It speaks native gRPC (HTTP/2) and gRPC-Web on the same port. Method paths are `/<package>.<Service>/<Method>`, for example `/workbench.v1.ApprovalService/Decide`.

From outside the cluster, the web tier's nginx forwards `/api/` to that service (`location /api/` in [`web/nginx/templates/default.conf.template`](../../web/nginx/templates/default.conf.template); `API_UPSTREAM` in [`deploy/helm/workbench/templates/web.yaml`](../../deploy/helm/workbench/templates/web.yaml)). The public path is HTTP/1.1 from the load balancer to nginx, so public clients use gRPC-Web ([`server/cmd/wb/grpcweb.go`](../../server/cmd/wb/grpcweb.go), package comment). How kagent's server handles the `/api` prefix is kagent's (not confirmed in the repo).

| Client | Transport | Where |
|---|---|---|
| Web app | Connect-ES `createGrpcWebTransport`, base URL `/api` | [`web/src/api/transport.ts`](../../web/src/api/transport.ts) |
| `wb` CLI | gRPC-Web against `<server>/api` by default; `--transport grpc` for native HTTP/2 (port-forward or in-cluster) | [`server/cmd/wb/grpcweb.go`](../../server/cmd/wb/grpcweb.go), [`main.go`](../../server/cmd/wb/main.go) |
| `library-seed` | native gRPC to `--api host:port`, `--plaintext` for a port-forward | [`server/cmd/library-seed/main.go`](../../server/cmd/library-seed/main.go) |
| `workbench-smoke` | native gRPC to `-api` (default `http://localhost:8083`) | [`server/cmd/workbench-smoke/main.go`](../../server/cmd/workbench-smoke/main.go) |
| In-process code | `kagent.Loopback`, delegation tokens | [`server/internal/kagent/kagent.go`](../../server/internal/kagent/kagent.go) |

The web app's interceptor chain (`INTERCEPTORS` in `transport.ts`) adds the bearer token to every call, sets `A2A-Version: 1.0` on `A2AService` calls, and notices the "Workbench is starting" answer of a paused cluster. Requests time out after 30 seconds unless streaming.

### Bearer tokens

Every call carries exactly one `authorization: Bearer <token>` header ([`server/internal/identity/identity.go`](../../server/internal/identity/identity.go)). The authenticator accepts:

| Token | Issued by | Works on | Notes |
|---|---|---|---|
| Company OIDC ID token | an issuer in `identity.issuers` of kind `company` | the API and kagent's services | Groups come from the token's groups claim, plus `emailGroups` for verified emails. |
| Linked-issuer token (for example Microsoft for Teams) | an issuer of kind `linked` | the API, once linked with `IdentityService/LinkIdentity` | Matched on the issuer's subject claim (Microsoft `oid`). |
| Personal token (`wbp_` prefix) | `AccessService/CreateAccessToken` | `/mcp` only | Acts as its person, within its scope (`read` or `run`). |
| Crew CI key (`wbk_` prefix) | `AccessService/CreateAccessToken` by a crew maintainer | `/mcp` only | Acts within the crew. |
| Internal delegation token | the server itself (`Authenticator.Mint`, HMAC with `identity.internalKeyFile`) | loopback calls into kagent | Never handed to clients. |

The `X-Workbench-Surface` header (or a `surface` claim) tells audit which surface a call came from (`SurfaceHeader` in `identity.go`).

`wb login` gets a company token with the OAuth device grant and refreshes it; `wb` stores it in `$WB_CONFIG_DIR` or `<user config dir>/workbench` with mode 0600. See [docs/cli.md](../cli.md).

### Conversations: kagent sessions and A2A

Workbench has no chat RPC of its own. A client creates a session with kagent's `SessionService.CreateSession` and talks to the agent with A2A `SendStreamingMessage` (the generated A2A client in [`web/src/gen/a2a_pb.ts`](../../web/src/gen/a2a_pb.ts), or `wb chat`). Clients declare kagent's human-in-the-loop extension (`https://kagent.dev/extensions/hitl/v1`) in the `a2a-extensions` header so pauses come back as approvals ([`server/internal/hitl/hitl.go`](../../server/internal/hitl/hitl.go)). Approvals for a conversation are then read and decided through `ApprovalService`.

### `/mcp`

Agents, `wb` work commands and other MCP clients reach Workbench's tools on kagent's `/mcp` endpoint, which nginx passes through only with a bearer header (`location = /mcp`). Tools and token rules are listed in [server.md, section 6](server.md#the-mcp-tools).

## 4. Services and RPCs

184 RPCs in 26 services. "Any role" means any signed-in person with at least one role (the guard already requires that). "Own" means the caller's own records only. "Visible goal" means `visibleGoal` in `work.go`: the person the goal is for, its creator, a member of its crew, an auditor or a platform engineer. "Work scope" means `workScope`: platform engineers and auditors see everything, everyone else their own crews.

### IdentityService ([`identity.proto`](../../proto/workbench/v1/identity.proto), [`identity.go`](../../server/internal/api/identity.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `GetMe` | The caller's person, roles and groups | Anyone signed in, even with no role |
| `LinkIdentity` | Link a Microsoft (or other linked-issuer) identity to the caller | The caller, signed in with company sign-in |
| `ListLinkedIdentities` | The caller's linked identities | Own |
| `UnlinkIdentity` | Remove a link | Own |

### ApprovalService ([`approvals.proto`](../../proto/workbench/v1/approvals.proto), [`approvals.go`](../../server/internal/api/approvals.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `ListInbox` | Approvals to decide, the caller's own requests, or those the caller decided | Any role; each view shows only the caller's |
| `GetApproval` | One approval | Who can view it: auditor, its requester, decider, reverser, or anyone who may decide it |
| `Decide` | Approve or refuse | Anyone the approval's routing allows (`Routing().MayDecide`), never the requester or a steerer; not while the reviewer bot has it; only the requester may remember an answer, and never for an always-ask kind; refusing an always-ask kind needs a reason |
| `Reverse` | Take back an approval the reviewer bot gave | A crew maintainer who is not the requester |
| `Reassign` | Hand a pending approval to a named person | The requester or anyone who may decide it; not while the reviewer bot has it |
| `ListSessionApprovals` | A conversation's approvals; syncs paused tasks from kagent first | The session's owner; auditors read without syncing |
| `ListRememberedAnswers`, `ForgetRememberedAnswer` | The caller's remembered answers | Own |
| `GetPolicy` | The approval policy in force | Any role |

The flow behind these is in [server.md, section 9](server.md#9-how-an-approval-flows-end-to-end).

### AppService ([`apps.proto`](../../proto/workbench/v1/apps.proto), [`apps.go`](../../server/internal/api/apps.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `ListApps`, `GetApp`, `ListDeployments` | The app catalogue, one app, its deployments | Any role |
| `UpdateApp`, `ArchiveApp` | Change or archive an app | `ownedApp`: a built app's owner, a linked app's crew maintainers or contact, or platform |
| `RequestPromotion` | Ask to promote an app to production (a `production_deploy` approval) | `ownedApp`; not for linked apps |
| `LinkApp` | Register an app that runs elsewhere | Crew maintainers and platform; the contact must be a crew member |
| `GetAppRouting` | An app's routing to crews and bots | Crew members, auditors, platform |
| `SyncAppRouting` | Refresh it | Crew members and platform |
| `ListAppWorkItems` | Work items for an app | Work scope |
| `ListEngineerCrews` | Crews an app owner can ask for engineering help | Any role |
| `RequestEngineerHelp` | Ask such a crew for help | The app's owner |
| `GetPreviewLink` | A ticket link to the app's test version in the preview proxy | `usesApp`: the owner, the linked crew, platform |

### AuditService ([`audit.proto`](../../proto/workbench/v1/audit.proto), [`audit.go`](../../server/internal/api/audit.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `ListAuditEvents` | Read the audit trail with filters | Auditors (platform engineers are auditors) |
| `VerifyChain` | Check the hash chain ([ADR 0013](../adr/0013-audit-hash-chain.md)) | Auditors |

### NotificationService ([`notifications.proto`](../../proto/workbench/v1/notifications.proto), [`notifications.go`](../../server/internal/api/notifications.go))

`ListNotifications`, `MarkRead`, `GetPreferences`, `SetPreferences` and `RegisterDevice` (a phone for push) all act on the caller's own notices, channel settings and devices.

### UsageService ([`usage.proto`](../../proto/workbench/v1/usage.proto), [`usage.go`](../../server/internal/api/usage.go), [`budget.go`](../../server/internal/api/budget.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `GetUsageSummary` | Spend by person, crew, model | Platform sees everyone unless asking for "mine"; others their own |
| `ListLimits` | Spend limits | Platform all; others their own, their crews' and their crews' bots' |
| `SetLimit` | Set a limit | Platform |
| `ListBotSpend`, `GetCrewBudget` | A crew's bot spend and budget | Crew members and platform |
| `ChangeCrewBudget` | Change a crew's monthly budget | Crew maintainers and platform |
| `UndoCrewBudgetChange` | Undo a change | The person who made it |
| `ListUsageSessions` | Sessions behind the spend | A crew's (via its budget rule) or the caller's own |

### ComponentService ([`components.proto`](../../proto/workbench/v1/components.proto), [`components.go`](../../server/internal/api/components.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `ListSurfaces` | A2UI surfaces an agent showed in a session | The session's requester, auditors |
| `GetCatalog` | The component catalogue | Any role |
| `SendAction` | A press on a surface, sent back to the agent | The session's requester |

### CrewService ([`crews.proto`](../../proto/workbench/v1/crews.proto), [`crews.go`](../../server/internal/api/crews.go), `crewtemplates.go`, `duplicate.go`, `autocreate.go`)

| RPC | Purpose | Who may call |
|---|---|---|
| `CreateCrew`, `ProvisionCrew`, `ArchiveCrew` | Make, (re)provision, archive a crew | Platform |
| `SetCrewToolGrants`, `SetCrewBudget` | Widen or change tool grants, set the budget | Platform |
| `ListCrewTemplates` | Crew templates | Any role |
| `ApplyCrewTemplate`, `DuplicateCrew` | Make a crew from a template or another crew | Platform |
| `ListCrews` | Crews | Own crews; platform and auditors see all |
| `GetCrew`, `GetCrewPolicyCeiling`, `ListCrewSessions` | One crew, its ceiling, its shared sessions | Members, platform, auditors; others get `NotFound` |
| `UpdateCrew`, `AddCrewMember`, `RemoveCrewMember` | Change a crew and its members | Maintainers and platform; the last maintainer cannot be removed |
| `SetCrewPolicyCeiling` | Make the crew's approval policy stricter | Maintainers and platform; a ceiling only narrows |
| `ShareSessionToCrew` | Share a conversation with a crew | A member who created the session |
| `UnshareSessionFromCrew` | Stop sharing | The session's creator, a maintainer, platform |
| `SteerCrewSession` | Add a message to a shared conversation | Members (a steerer can no longer decide that session's approvals) |
| `CreateMissing` | Create crews and bots that routing names but Workbench lacks | Adding bots needs a maintainer or platform; tools outside the crew's grants need platform; new crews need platform (`autocreate.Plan`) |

### WorkService ([`work.proto`](../../proto/workbench/v1/work.proto), [`work.go`](../../server/internal/api/work.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `CreateGoal` | Start a goal on the work ledger | Crew members or platform; app goals need `usesApp` |
| `GetGoal` | One goal and its tasks | Visible goal |
| `AddTasks` | Add tasks to a goal | The person it is for, its creator, or platform |
| `ListGoals` | Goals | Auditors, or crew members for their crews |
| `GetBoard`, `WatchBoard` | The board, once or streamed | Board scope (as work scope) |
| `StartTask`, `CancelTask`, `RetryTask` | Run, stop or retry a task | The person the goal is for, or platform |
| `RecordVerification` | Record a check's result | Platform; or the requester signs off a task that has no check |

### WorkItemService ([`ingest.proto`](../../proto/workbench/v1/ingest.proto), [`ingest.go`](../../server/internal/api/ingest.go), `reviewpanel.go`, `routing.go`)

| RPC | Purpose | Who may call |
|---|---|---|
| `ListWorkItems`, `ListRoutingDecisions` | Ingested items and how each was routed | Work scope |
| `GetWorkItem` | One item | Who can see it; the raw payload only for platform |
| `GetReviewPanel`, `AskReviewPanel` | The multi-model Review panel on an item | Crew members who can see the item |
| `ReplayWorkItem`, `ReplayIntegrationItems` | Re-run routing | Platform |
| `StartWorkItem`, `AssignWorkItem`, `IgnoreWorkItem`, `UndoIgnoreWorkItem` | Act on one item | Per the crew's start policy (`mayStart` in the consumer) |
| `BulkWorkItems`, `StartWaitingWorkItems` | Act on many; the first call counts, a second confirms | Crew maintainers |
| `GetSessionHandoffs`, `DryRunRouting` | Handoffs of a session; what routing would do with an item | Who can see the item |
| `GetRoutingRules` | The routing rules in force | Any role |

### AccessService ([`access.proto`](../../proto/workbench/v1/access.proto), [`access.go`](../../server/internal/api/access.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `GetAccess` | What the caller can do with tokens | Any role |
| `ListAccessTokens` | Tokens | Own, plus CI keys of crews the caller maintains |
| `CreateAccessToken` | A personal token, or a crew CI key | Own; CI keys need a crew maintainer |
| `RevokeAccessToken` | Revoke | The owner, the CI key's crew maintainers, platform |
| `ListRecentCalls` | Recent `/mcp` calls made with the caller's tokens | Own |

### LibraryService ([`library.proto`](../../proto/workbench/v1/library.proto), [`library.go`](../../server/internal/api/library.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `CreateLibraryEntry` | Start an entry | Personal: own; crew: members or platform; organisation: anyone may draft |
| `CreateLibraryVersion`, `ChangeLibraryEntryScope`, `RecordLibraryToolChecks` | Add a version, move scope, record tool checks | The entry's owner |
| `SubmitLibraryVersion` | Submit for review (opens a `library_publish` approval) | The owner or the version's author |
| `DeprecateLibraryVersion`, `RetireLibraryVersion` | Mark old versions | The owner or platform |
| `InstallLibraryVersion`, `ListLibraryInstalls` | Install a published version into a crew (a GitOps merge request) | Crew members; published versions only |
| `GetLibraryEntry`, `ListLibraryEntries` | Browse | Scope visibility: personal to its owner, crew to members, organisation to everyone |
| `CheckLibraryWorkflow` | Validate a workflow entry | Any role |

### LessonService ([`lessons.proto`](../../proto/workbench/v1/lessons.proto), [`lessons.go`](../../server/internal/api/lessons.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `ListLessons`, `GetLesson` | Browse what agents learned | Scope visibility |
| `ProposeLesson`, `UpdateLesson`, `ActivateLesson`, `RetireLesson` | Propose and curate | `canEdit`: platform, the personal owner, the app owner, the repository's corrector or owner, or a crew member; organisation lessons are platform only; activating a shared lesson needs a person, not an agent |
| `ExportLessonToCrew` | Copy a lesson into a crew | Its owner; personal, app and repository scopes only |
| `ListCrewConventions` | A crew's conventions | Crew members |
| `PromoteLessonToConventions` | Make a crew lesson a convention | Crew lessons only, by those who may edit them |
| `ListPromotionCandidates` | Lessons that have earned promotion | Restricted to those who may promote |

### BotService ([`bots.proto`](../../proto/workbench/v1/bots.proto), [`bots.go`](../../server/internal/api/bots.go), [`botlibrary.go`](../../server/internal/api/botlibrary.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `CreateBot` | Make a bot | A requester who is a crew member, or platform |
| `GetBot`, `ListBots`, `ListBotRuns`, `ExportBot` | Read bots and runs | Any role (the handler does not limit these to the caller's crews) |
| `UpdateBot`, `PauseBot`, `ResumeBot`, `RetireBot` | Change a bot | The owner or platform; forbidden tools are refused |
| `ImportBot` | Import an exported bot as a draft | The caller, who owns the draft |
| `ListBotTemplates`, `ListBotModels` | Templates and allowed models | Any role |
| `PublishBot`, `UseLibraryBot`, `PinLibraryBot` | Share through the Library, use one, pin a version | Crew maintainers or platform (`botlib.mayManage`) |
| `GetBotLibraryOrigin`, `ListLibraryBotVersions` | Where a bot came from, versions available | Any role |

### IntegrationService ([`integrations.proto`](../../proto/workbench/v1/integrations.proto), [`integrations.go`](../../server/internal/api/integrations.go), `integration_setups.go`, `integration_setup_browser.go`)

| RPC | Purpose | Who may call |
|---|---|---|
| `ParseIntegrationURL` | Recognise a pasted Jira, GitLab or alert URL | Any role |
| `CreateIntegration` | Connect a source to a crew | Maintainers of the target crew (`manages`) |
| `GetIntegration`, `ListIntegrations` | Read | Crew members; platform sees all |
| `UpdateIntegration`, `RotateWebhookSecret`, `GetWebhookSetup`, `TestIntegration`, `SendSampleWorkItem`, `ImportOpenIssues`, `DeleteIntegration` | Manage | Crew maintainers and platform |
| `GetIntegrationSetup` | A setup run | Members of the run's crew and platform |
| `StartIntegrationSetup` | Start a setup run | A crew maintainer |
| `CancelIntegrationSetup` | Cancel | Whoever started it, and maintainers |
| `CompleteIntegrationSetup` | Finish a step (for example after GitLab Connect) | Only the person who pressed Start; each state once |
| `WatchSetupBrowser`, `SendSetupBrowserInput`, `SetSetupBrowserControl` | The guided setup browser stream and input | Only the person who started the run |

### ScheduleService ([`schedules.proto`](../../proto/workbench/v1/schedules.proto), [`schedules.go`](../../server/internal/api/schedules.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `CreateSchedule`, `UpdateSchedule`, `DeleteSchedule` | Change scheduled runs | The caller, through kagent's `ScheduledRunService` as that person, so kagent's checks apply; schedules a bot owns are refused |
| `ListReportSchedules` | The caller's schedules | Own |

### ReadinessService ([`readiness.proto`](../../proto/workbench/v1/readiness.proto), [`readiness.go`](../../server/internal/api/readiness.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `GetReadiness` | What an integration, crew, bot or the routing rules still need | The caller must be able to see the thing asked about; routing rules are readable by any role |

### PreferenceService ([`preferences.proto`](../../proto/workbench/v1/preferences.proto), [`preferences.go`](../../server/internal/api/preferences.go))

`GetWorkspacePreference` and `UpdateWorkspacePreference` read and set the caller's own workspace preference.

### SearchService ([`search.proto`](../../proto/workbench/v1/search.proto), [`search.go`](../../server/internal/api/search.go))

`Search` runs the other services' List handlers, so each result kind is scoped exactly as its own List RPC.

### FleetGraphService ([`graph.proto`](../../proto/workbench/v1/graph.proto), [`graph.go`](../../server/internal/api/graph.go), [`goalgraph.go`](../../server/internal/api/goalgraph.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `GetFleetGraph` | Crews, bots, integrations and their links | Work scope; a named crew must be one of the caller's |
| `GetGoalGraph` | A goal's task dependency graph | Visible goal |

### CrewSecretService ([`secrets.proto`](../../proto/workbench/v1/secrets.proto), [`secrets.go`](../../server/internal/api/secrets.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `ListCrewSecrets` | Names and metadata of a crew's secrets, never values | Crew members |
| `PutCrewSecret`, `ForgetCrewSecret` | Store or remove one (sealed with the integrations credential key) | The person who entered it, or a crew maintainer |

### SettingsService ([`settings.proto`](../../proto/workbench/v1/settings.proto), [`settings.go`](../../server/internal/api/settings.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `GetCrewSettings` | Start policy, autonomy ceiling, allowed models | Crew members, platform |
| `SetCrewStartPolicy`, `SetCrewAutonomyCeiling`, `SetCrewAllowedModels` | Change them | Maintainers and platform; ceilings only tighten |

### EvidenceService ([`evidence.proto`](../../proto/workbench/v1/evidence.proto), [`evidence.go`](../../server/internal/api/evidence.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `GetEvidence` | A screenshot a check cited, from the evidence bucket | Visible goal |

### WorkflowService ([`workflows.proto`](../../proto/workbench/v1/workflows.proto), [`workflows.go`](../../server/internal/api/workflows.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `ListWorkflows`, `GetWorkflow`, `SaveWorkflow`, `DeleteWorkflow`, `RunWorkflow`, `ListWorkflowRuns`, `GetWorkflowRun` | Read, draft, delete and run a crew's workflow graphs | Crew members (`member`; platform counts as a maintainer) |
| `PublishWorkflow` | Publish (a `workflow_publish` approval) | Crew members; the approval decides |
| `UnpublishWorkflow` | Take a published workflow down | Its publisher or a crew maintainer |
| `StopWorkflowStep`, `RetryWorkflowStep` | Stop or retry one step of a run (the ledger's cancel and retry) | The person the run is for, and maintainers (`control` in [`run.go`](../../server/internal/workflow/run.go)) |
| `SignOffWorkflowStep` | Approve or refuse a sign-off step | The person the run is for |

### EstimateService ([`estimates.proto`](../../proto/workbench/v1/estimates.proto), [`estimates.go`](../../server/internal/api/estimates.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `GetGoalEstimate` | Cost and time estimate for a goal | Visible goal |

### ImageService ([`images.proto`](../../proto/workbench/v1/images.proto), [`images.go`](../../server/internal/api/images.go))

| RPC | Purpose | Who may call |
|---|---|---|
| `GetImage` | An image the Designer made in a conversation | The conversation's requester only |

## 5. Generating code with buf

### The files

| File | What it sets |
|---|---|
| [`buf.yaml`](../../buf.yaml) | Version 2; one module at `proto`; lint `STANDARD`; breaking-change rules `FILE` |
| [`buf.gen.yaml`](../../buf.gen.yaml) | Three local plugins: `protoc-gen-go` and `protoc-gen-go-grpc` into `server/gen` (`paths=source_relative`), and `web/node_modules/.bin/protoc-gen-es` into `web/src/gen` (`target=ts`) |
| [`server/gen/workbench/v1`](../../server/gen/workbench/v1) | Generated Go: `<file>.pb.go` and `<file>_grpc.pb.go`. Checked in; never edit by hand. |
| [`web/src/gen/workbench`](../../web/src/gen/workbench) | Generated TypeScript (Connect-ES / protobuf-es). Checked in. |
| `web/src/gen/kagent`, `web/src/gen/a2a_pb.ts` | kagent's and A2A's generated TypeScript, copied from kagent's UI with Apache-2.0 notices. Not produced by this repo's `buf generate`. |

### Commands

From the repository root, with `buf`, `protoc-gen-go` and `protoc-gen-go-grpc` on your `PATH` and the web dependencies installed (`npm ci` in `web/` provides `protoc-gen-es`):

```sh
buf lint
buf generate
```

`npm run gen` in `web/` regenerates only the TypeScript: it runs `~/go/bin/buf generate` with an inline template that has just the `protoc-gen-es` plugin ([`web/package.json`](../../web/package.json)). Use the root command when Go code must change too.

### What CI checks

The `api` job in [`.github/workflows/ci.yaml`](../../.github/workflows/ci.yaml) runs `buf lint` and, on pull requests whose base branch already has `proto/workbench/v1`, `buf breaking` against the base. It also checks that `catalogue/catalog.json` and `server/internal/components/catalog.json` are identical. The `server` job's `go vet` and tests fail if generated Go is out of step with handlers.

## 6. Changing the API

1. **Edit the proto.** Pick the service's file in `proto/workbench/v1`. Name new RPCs with a verb prefix that gives the right access mode (section 2). Keep field numbers; `buf breaking` (`FILE` rules) refuses removed or renumbered fields and changed types against the base branch.
2. **Generate.** `buf lint && buf generate`, then commit the generated Go and TypeScript with the proto change.
3. **Implement.** Add the method on `*api.Server` in the service's handler file; take the caller from `s.caller(ctx)`; keep the permission rule in the domain package and map its errors with `toStatus`.
4. **Register.** For a new service: embed its `Unimplemented<Name>Server` in `api.Server`, call `Register<Name>Server` in `Register`, and add its `ServiceDesc` to `MethodPolicies` in [`api.go`](../../server/internal/api/api.go). If the service has a method every person must reach before they have a role, add it to `roleFree` in [`guard.go`](../../server/internal/api/guard.go) (today only `GetMe`).
5. **Test.** Handler tests in `server/internal/api/*_test.go` use `testdb` and a fake caller (see [server.md, section 10](server.md#10-testing)).
6. **Update this page** with the RPC's purpose and rule.
