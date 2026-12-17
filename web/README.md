# Workbench web

The requester-facing web app for Workbench: sign in with your company account, ask for an app in plain words,
watch the builder agent work, approve the steps that matter, and get a running app.

Vite + React 19 + TypeScript (strict) + react-router 7. Server calls are gRPC-Web through
`@connectrpc/connect-web` and `@bufbuild/protobuf` v2. Styling is a small design system of our own
(`src/styles/tokens.css`, `src/styles/app.css`, `src/ui/*`): CSS variables, light and dark, no component kit.

![Conversation](docs/screenshots/desktop-conversation.png)

## Run

Node 22.12+ and npm.

```sh
npm install          # .npmrc sets legacy-peer-deps (npm 10's peer resolver trips on vitest 4 + vite 8)
npm run dev          # http://localhost:5173 — public/config.json has mock: true, so no backend is needed
npm run typecheck
npm test             # vitest
npm run lint
npm run build        # dist/
npm run gen          # regenerate src/gen/workbench/v1 from ../proto (needs ~/go/bin/buf)
```

Screenshots: `npm run build && npx vite preview --port 4173 &` then
`node scripts/screenshots.cjs http://localhost:4173 docs/screenshots` (uses the machine's Playwright; drives the whole
scripted conversation at desktop and phone widths, the work board, bots, work items and audit verify as a platform
engineer, then Crews, Lessons, the Library and the preview panel; `--ops-only` or `--crew-work` shoot only those).

![Preview panel with the Verifier's run](docs/screenshots/desktop-conversation-preview.png)

## Configuration

Loaded at runtime from `/config.json` before the app mounts, so one build serves every environment.
The Workbench server (or the ingress in front of it) should serve its own `/config.json`;
`public/config.json` is the development default.

| Key            | Meaning                                                                       |
| -------------- | ----------------------------------------------------------------------------- |
| `oidcIssuer`   | OIDC issuer URL. Authorization code + PKCE via `oidc-client-ts`.              |
| `oidcClientId` | Public client ID. Redirect URI is `<origin>/auth/callback`.                   |
| `apiBaseUrl`   | Root of the gRPC-Web services, normally `/api`.                               |
| `defaultAgent` | `namespace/name` of the builder agent new conversations and schedules use.    |
| `mock`         | `true` serves everything from in-process fixtures; no sign-in, no network.    |
| `oidcScope`    | Optional; defaults to `openid profile email offline_access`.                  |
| `previewOrigin` | Optional. The preview proxy's own origin, where the preview panel frames an app's test version. `{app}` becomes the app's name (`https://{app}.preview.example.com`, one host per app); without it every app shares the one host. Refused if it is Workbench's own origin, not HTTPS (http only on localhost), or carries credentials. Unset: the panel offers "open in a new tab". Helm sets it from `preview.host`. |

The bearer token sent in `authorization` metadata is the OIDC access token (the ID token if the issuer issues no
access token). Tokens renew silently (`automaticSilentRenew`); session storage only.

## Mock mode

`mock: true` installs `src/mock/transport.ts` — a `createRouterTransport` implementing every service the app calls
(A2A, Session, Checkpoint, ScheduledRun, the Workbench services, and Work, Bot, WorkItem and Crew) — **underneath** the app's own transport
(`setApiTransport`). Everything above the wire is the live code path: the generated clients, the interceptors, the A2A
chat client, HITL parsing, the A2UI store and renderer.

`src/mock/runtime.ts` is a tiny A2A gateway (tasks, frames, `SubscribeToTask`) and `src/mock/script.ts` the builder.
The first message in a new conversation runs the full script:

1. streamed reply, then an **`ask_user` question** (answered in chat, A2A `ask_user_response`);
2. tool calls (scaffold, read, write, tests) in the Activity panel;
3. a **Progress + DeployPreview** surface via the `workbench_show` tool result, updated by A2UI DataParts
   (`updateDataModel` percent, `updateComponents` step states);
4. an **ordinary approval** (storage bucket) the requester *can* decide, with remember-scope choices;
5. after approval the client re-attaches with `SubscribeToTask`; the preview deploys; an AppCard + CostSummary surface;
6. a **production-deploy approval** the requester *cannot* decide, shown through an ApprovalCard surface
   ("Waiting on Platform approvers … someone other than you approves this").

Later messages get a short follow-up turn. Seed data: two finished conversations (with checkpoints for
"Try again from here"), three apps, a New-spend approval from a colleague in *To decide*, audit history, notifications,
usage, limits, a schedule, a linked Teams identity and remembered answers. Mock state lives in memory: a full page
reload starts it over.

Crews, Lessons and the Library (`src/mock/crews.ts`, `lessons.ts`, `library.ts`) follow the server's rules: who may
change what, that a ceiling may only narrow the organisation's policy, the Library's lifecycle and its manifest
validation messages. The mock person maintains *Finance Systems* (`crew_finance`), is a member of *Data Platform*
(through a group) and is not in *Payments*; the work ledger, bots and work items (`src/mock/ops.ts`) read the same crews.
`src/mock/workflows.ts` keeps a crew's workflow drafts with the server's rules (the name, the version check on save, what
can be deleted): publishing runs the same check as `CheckLibraryWorkflow` and opens an approval, and the workflow is
published once that is approved on the Approvals page. *Finance Systems* has one draft, `issue-to-change`, to open in
the canvas editor at `/crews/crew_finance/workflows`. Runs are not mocked.
`src/mock/work.ts` adds Verifier runs to the ledger: on *invoice-reminders* one reveals a step (with a screenshot) every
2.5 s while a board is read, and ends in a failed check. Without `previewOrigin` the preview panel frames a script-less
stand-in page (`src/mock/previewDemo.ts`); with it, mock mode returns a link nothing serves.

Add `?as=platform` (platform engineer: create crews, budgets, tool grants, organisation lessons, every bot) or
`?as=auditor` to the address to try the other roles; it lasts for the tab, and `?as=requester` goes back
(`src/mock/persona.ts`).

## Architecture

```
src/
  main.tsx, App.tsx          boot (config → transport → render), routes
  config.ts                  /config.json
  auth/                      oidc-client-ts (oidc.ts), AuthContext (token source, GetMe), SignIn + callback
  api/
    transport.ts             gRPC-Web transport; interceptors wrap whichever transport is in force (live or mock)
    clients.ts               one typed client per service
    useRpc.ts, errors.ts     read hook with polling; plain-language errors
    chat/                    A2A chat client (adapted from kagent), HITL extension, chat types
  a2ui/                      our A2UI v0.9.1 renderer for the Workbench catalogue
    store.ts                 surfaces by surfaceId; message-level dedupe across routes
    extract.ts               the three routes in: DataPart, workbench_show result, ListSurfaces
    pointer.ts               JSON Pointer read / immutable write (data-model bindings)
    Renderer.tsx, markdown.tsx
  approvals/                 logic.ts (what to draw from an Approval), ApprovalPanel (fetch, poll, Decide)
  conversation/              state.ts (pure timeline reducer), useConversation.ts (load, stream, follow)
  pages/                     Home, conversation/*, Approvals, Apps, AppDetail, Schedules, Audit, Usage, Settings
  layout/                    AppShell (nav, mobile drawer), NotificationsBell
  ui/                        design-system primitives (Button, Badge, Tabs, Dialog, Field, Meter, Toast…)
  mock/                      fixture world, A2A runtime, scripted agent, router transport
  gen/                       generated TS: workbench/v1 (buf), kagent/api/v1 + a2a + deps (copied from kagent)
```

Files lifted from kagent-dev/kagent `ui/` carry an Apache-2.0 NOTICE line at the top: `api/transport.ts`,
`api/chat/{a2aChatClient,hitl,a2aMetadata,types}.ts`, and the generated files under `src/gen` other than
`src/gen/workbench`.

## Where each requirement lives

| Requirement | Where |
| --- | --- |
| Sign-in, OIDC code + PKCE, runtime config | `auth/oidc.ts`, `auth/AuthContext.tsx`, `auth/SignIn.tsx`, `config.ts` |
| Home: prompt box, recent conversations, my apps | `pages/HomePage.tsx` (SessionService.CreateSession / ListSessions, AppService.ListApps) |
| Streaming chat over A2A, HITL extension activated | `api/chat/a2aChatClient.ts` (`A2A-Extensions` header on every call; `tenant` = `namespace/name`) |
| Approvals never answered with a raw `tool_approval_response` | `conversation/useConversation.ts` → `ApprovalService.ListSessionApprovals`; `approvals/ApprovalPanel.tsx` → `Decide` |
| Buttons only when `caller_may_decide`; else who it waits on; remember scope only for ORDINARY | `approvals/logic.ts`, `approvals/ApprovalPanel.tsx` |
| Poll until decided, then resume watching the agent | `ApprovalPanel` (4 s poll) → `onSettled` → `useConversation.follow` (`SubscribeToTask`) |
| `ask_user` answered in chat | `pages/conversation/QuestionCard.tsx`, `useConversation.answer` (`askUserAnswer`) |
| A2UI renderer, exactly the catalogue, bindings, fallback, no HTML injection | `a2ui/Renderer.tsx`, `a2ui/markdown.tsx`, `a2ui/pointer.ts` |
| createSurface / updateComponents / updateDataModel / deleteSurface | `a2ui/store.ts` |
| Three A2UI routes, de-duplicated by surfaceId | `a2ui/extract.ts`, `a2ui/store.ts`, `conversation/state.ts` (one timeline entry per surface) |
| ApprovalCard from live approval; AppCard from GetApp; Button → SendAction | `a2ui/Renderer.tsx` |
| Activity panel (collapsible; drawer on mobile), read/saved, args/results | `pages/conversation/ActivityPanel.tsx`, `lib/tools.ts` |
| Try again from here | `pages/conversation/tryAgain.ts` (ListCheckpoints → CreateCheckpoint if needed → ForkSession) |
| Share (create, copy, list, revoke) | `pages/conversation/ShareDialog.tsx` |
| Approvals inbox, three tabs, detail with calls/args/kind/reason | `pages/ApprovalsPage.tsx` |
| Apps registry, deployments, Request production → pending approval | `pages/AppsPage.tsx`, `pages/AppDetailPage.tsx` |
| Schedules list / create / pause / run now / delete | `pages/SchedulesPage.tsx` |
| Audit with filters | `pages/AuditPage.tsx` |
| Usage summary + limits | `pages/UsagePage.tsx` |
| Notifications bell | `layout/NotificationsBell.tsx` |
| Settings: linked identities, remembered answers, notification preferences | `pages/SettingsPage.tsx` |
| Crews (req 24): list, detail, members by group/person and role, tool grants, budget with month-to-date spend, create (platform), provision/archive | `pages/crews/CrewsPage.tsx`, `pages/crews/CrewDetailPage.tsx`, `crews/labels.ts` (CrewService) |
| Crew policy ceiling viewer/editor that only narrows the org policy; server refusals shown | `pages/crews/CrewPolicy.tsx` (Get/SetCrewPolicyCeiling, ApprovalService.GetPolicy) |
| Crew shared conversations (open, steer, unshare); share a conversation with a crew | `pages/crews/CrewSessions.tsx`, `pages/conversation/ShareDialog.tsx` (ShareSessionToCrew, SteerCrewSession) |
| Lessons (req 37): filter by scope/status, edit, activate/retire by who may, export to a crew, skill candidates with Library draft link | `pages/LessonsPage.tsx`, `lessons/logic.ts` (LessonService) |
| Library (req 29): browse/search by kind and scope, versions and lifecycle, new entry/version with server validation, submit (shows approval), install (shows MR), deprecate/retire | `pages/library/*`, `library/logic.ts` (LibraryService) |
| Preview panel (req 32): sandboxed frame from the preview origin, resizable, new tab, reload, device widths, drawer on phones | `preview/PreviewPanel.tsx`, `preview/previewUrl.ts`, `pages/conversation/ConversationPage.tsx` |
| Verifier live view: steps and screenshots from the work ledger as timeline and overlay | `preview/verifier.ts`, `preview/PreviewPanel.tsx` (WorkService.GetBoard, polled every 2.5 s while running) |
| Work board per goal / app / crew, columns by status, assignee, attempts, check kind and result with evidence, session link | `pages/WorkPage.tsx`, `work/Board.tsx` |
| Start / Cancel / Retry / Record check (or Sign off) by role | `work/logic.ts` (`taskActions`), `work/Board.tsx` (`TaskActionBar`) |
| Live board over `WatchBoard`, reconnecting | `work/useBoard.ts` |
| Board in the conversation (replaces the `workbench_show` progress card) and on the app page | `pages/conversation/ConversationPage.tsx`, `a2ui/Renderer.tsx` (`progress` slot), `pages/AppDetailPage.tsx` |
| Bots list (status, crew, last run) and import as a draft | `pages/BotsPage.tsx` |
| Bot detail: goal, triggers, schedules, heartbeat, tool grants, milestones, runs with cost; pause/resume/retire/edit/export; pending bot changes | `pages/BotDetailPage.tsx` |
| Work items with filters; detail with routing decisions and session; Replay for platform engineers | `pages/WorkItemsPage.tsx`, `pages/WorkItemDetailPage.tsx` |
| Audit chain "Verify integrity" (auditors, platform engineers) | `pages/VerifyChain.tsx`, `pages/AuditPage.tsx` |
| Nav by role: Crews, Library and Work items for platform engineers, auditors and crew members; everything else, Lessons included, for everyone | `layout/AppShell.tsx`, `auth/roles.ts` |
| Mock mode on the same code path | `mock/*`, `main.tsx` |
| Accessibility | skip link, landmarks, labelled controls, WAI-ARIA tabs, native `<dialog>`, `aria-live` timeline, focus rings, reduced motion, AA tokens |

## Protocol assumptions the server must honour

* gRPC-Web at `<apiBaseUrl>/<package>.<Service>/<Method>`; bearer token in `authorization` metadata.
  A2A is `lf.a2a.v1.A2AService` (kagent's `a2a.proto`), with `A2A-Version: 1.0`.
* Every A2A call carries `A2A-Extensions: https://kagent.dev/extensions/hitl/v1`. A HITL pause is an
  `INPUT_REQUIRED` status whose message lists the URI in `extensions` and carries
  `metadata["https://kagent.dev/extensions/hitl/v1"] = {type: "tool_approval_request" | "ask_user_request", …}`.
* After `ApprovalService.Decide`, the server resumes the **same** A2A task. The client then follows it with
  `SubscribeToTask(tenant, id = Approval.task_id)`, which must open with a `task` snapshot and stream until the next stop.
  `Approval.task_id` must therefore be the A2A task id, and `Approval.session_id` the session/context id.
* `ListSessionApprovals(session_id)` returns the pending approval for a pause promptly (the client calls it when the
  `INPUT_REQUIRED` frame arrives). Approvals with `state = SUPERSEDED` do not resume anything.
* A2UI DataParts: `Part.data` is a JSON **array** of A2UI messages, marked by `Part.media_type` *or*
  `Part.metadata.mimeType` = `application/a2ui+json` (either is accepted).
* `workbench_show` results arrive as `function_response` DataParts (`metadata["kagent.dev/a2a/part-type"]`), data
  `{id, name, response}` where `response` is the MCP CallToolResult; `{"a2ui": {surfaceId, messages}}` is read from
  `response.structuredContent`, else `response`, `response.result`, or JSON in a text content item. The tool name is
  `workbench_show`, optionally with a server prefix (`…_workbench_show`, `…__workbench_show`).
* `ComponentService.ListSurfaces` returns each surface's full ordered message history (`Surface.messages`), and
  `Surface.task_id` is the A2A task that produced it (used to place it in the timeline).
* `ComponentService.SendAction.context` is the action's `event.context` with bindings resolved against the surface's data model.
* "Try again from here" uses `Checkpoint.head_task_id` to find the checkpoint after a turn; for the latest turn
  without one it calls `CreateCheckpoint(expected_head_task_id)` and polls `GetCheckpoint` while `CREATING`.
* Share links are `<origin>/c/<session>?share=<token>`; the token is stored per conversation in session storage and sent
  as `X-Share-Token` on A2A calls (kagent's header). The server must accept it for read access.
The crew-era services (Work, Bot, WorkItem, Crew) live in `src/mock/ops.ts` (data) and `src/mock/opsTransport.ts`
(handlers, including a streaming `WatchBoard`). Seed: a work ledger goal on *Invoice reminder emails* with a task in
every column (Verifier evidence, a failed check, a sign-off), a crew goal driven by the CI bot, six bots in every status
with run history and costs, a pending bot change approval, and seven work items from GitLab, Teams and Jira with routing
decisions. The scripted build also plans and checks a goal, so its conversation shows the board in place of the
progress card. The mock keeps the server's permission rules, so role gating is real.

Pick who you are with `?as=`: `requester` (default; a crew maintainer), `platform` (platform engineer, also an auditor)
or `auditor`. It is kept for the tab in `sessionStorage`.

* `RequestPromotion` sets `App.pending_approval_id`, which the app page renders as a live ApprovalPanel.
* Notification `link` values are in-app paths (`/c/…`, `/approvals/…`, `/apps/…`).
* The Verifier's report is the JSON object ADR 0016 describes, on `WorkTask.report` (or the VERIFIER check's
  `evidence` once finished): `{verdict, url, steps: [{step, expected, result, observed, evidence: [ref]}], evidence:
  [{ref, kind, caption, url, image?}], summary}`. While the task runs, `steps` holds the steps done so far, the last
  with `result: "running"`. Screenshots are shown only from `data:image/…;base64` or `https:` URLs.

## Preview proxy

Test versions sit behind IAP on Cloud Run, which cannot be framed from Workbench (sign-in redirects,
`X-Frame-Options`). The server's preview proxy (`server/internal/preview`) serves them on an origin of its own, and the
preview panel and the chat preview card frame that.

The Made page and an app's own page draw a small live thumbnail the same way (`src/preview/AppThumbnail.tsx`). With one
shared preview host a browser shows one app at a time, so Made shows one thumbnail at a time (a "Show preview" button on
each row); with a host per app every row's thumbnail is live.

* **The link**: the web app calls `AppService.GetPreviewLink`, which checks the person may use the app (owner, a linked
  app's crew, platform engineers) and returns `https://<preview origin>/_workbench/preview/open?t=<ticket>`. The ticket
  works once, for a minute. The web app frames the link only if it is on `previewOrigin` and at that path
  (`framableLink`). Workbench's bearer token never goes to the preview origin.
* **The session**: opening the link sets `__Host-wb-preview` (`HttpOnly; Secure; SameSite=None; Partitioned`, 8 hours)
  and redirects to `/`. Every later request on the preview origin is served from the app that cookie names. Reload in
  the toolbar asks for a new link; so does a new deploy.
* **Upstream**: the proxy fetches only the app's own test version: the Cloud Run service `wb-preview-<app name>`
  (`preview.servicePrefix`), over HTTPS, at either of the two addresses Cloud Run gives it. It checks on every request,
  and with the proxy on `workbench_record_deployment` refuses any other address, so a builder cannot record another
  service as an app's preview. It sends a JWT signed as the server's service account for that one test version; the account holds
  `roles/iap.httpsResourceAccessor` on each test version and no project-wide IAP role: cloudrun-mcp grants it on every
  deploy (`CLOUDRUN_PREVIEW_PROXY_SERVICE_ACCOUNT`). So inside the frame the app sees the server's account as the signed-in user, not
  the person; "Open in a new tab" goes to the test version itself, as the person.
* **Framing**: `X-Frame-Options` and any `frame-ancestors` are replaced by `frame-ancestors <Workbench's origin>`; the
  app's cookies lose `Domain` and gain `Secure; SameSite=None; Partitioned`.
* **Origins**: `previewOrigin` must never be Workbench's: the frame runs the app's scripts with `allow-same-origin`, so
  on Workbench's origin it could read the person's token. With `{app}` (`https://{app}.preview.example.com`, wildcard
  DNS and certificate) each app has its own host, cookies and storage. Without it every app shares one host: a browser
  shows one app's preview at a time (opening another switches every open frame on its next request), and apps can read
  each other's storage on that host.
* **Deploying it**: server `preview.origin` (and the listener, `:8092`), Helm `preview.enabled` and `preview.host`
  (which sets `previewOrigin` in `/config.json`, routes the host through the web app's nginx and, on GKE, adds a
  Google-managed certificate for a single host). `deploy/gcp/up.sh workbench` does all of it for an exposed cluster
  with the platform phase done, on `preview.<Workbench's sslip.io host>`.

## Gaps

* **Linking identities**: Settings lists and unlinks; linking needs an ID token from the other issuer (Teams/mobile),
  which this web app does not obtain — the copy tells people to sign in from that app.
* **Reassign** (`ApprovalService.Reassign`) is not surfaced in the UI; **GetPolicy** is read only by the crew ceiling editor.
* **APIs Crews/Lessons/Library would want**: `CrewSession` has no conversation title (the page calls `GetSession` per
  row); no "which crews is this conversation shared with" lookup (the Share dialog asks each crew); `Lesson` has no
  `caller_may_edit` (the client mirrors the server's rule); nothing triggers skill drafting for a candidate; the work ledger has no evidence fetch by
  `sha256:` ref, so screenshots must be inline in the report; `ListApps` has no `session_id` filter (the conversation
  finds its app by listing).
* No file attachments in the composer; no conversation rename/delete.
* Schedules are created from the Schedules page with the default agent; there is no "schedule this" from a conversation,
  and execution history (`ListScheduledRunExecutions`) is not shown.
* Usage shows the caller's own data (`mine: true`); `SetLimit` for platform engineers is not exposed.
* Audit loads one page (100 events); no "load more".
* The A2A client keeps kagent's core streaming rules but not its re-attach/resend-on-refusal retry machinery.
* Mock state resets on full reload.
* **Work board**: the conversation finds its app by listing apps (no lookup of a session's goal or app). Verifier
  screenshots are shown as content refs; there is no image URL to open them. Crew boards are not checked against crew
  membership on screen; the server decides.
* **Bots**: bot change approvals are recognised by their call (`bot_request_change` with `botId`), since `ActionKind`
  has no bot change kind. Edit covers name, goal, model, triggers, memory and tool grants; schedules, heartbeat and
  milestones are shown but not edited. Export downloads the YAML document `ExportBot` returns.
* **Work items**: one page (100); no "load more".
