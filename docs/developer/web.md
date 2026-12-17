# The web app (`web/`)

This page is for engineers who change the Workbench web app: the React app people use to ask for work, watch agents, decide approvals and manage crews, bots and integrations. It covers the stack, the folder layout, routes and screens, how the app talks to the server, sign-in, state, the A2UI renderer and component catalogue, mock mode, styling, tests, and how the app is built and served in production. For running it on your machine, see [local-development.md](local-development.md). For the contributor workflow, see [contributing.md](contributing.md).

## Contents

- [Stack](#stack)
- [Folder layout](#folder-layout)
- [Routes and screens](#routes-and-screens)
- [How the app boots](#how-the-app-boots)
- [Runtime configuration (`/config.json`)](#runtime-configuration-configjson)
- [Talking to the server](#talking-to-the-server)
- [Sign-in in the browser](#sign-in-in-the-browser)
- [State](#state)
- [A2UI: agent components in the chat](#a2ui-agent-components-in-the-chat)
- [The component catalogue (`catalogue/`)](#the-component-catalogue-catalogue)
- [Mock mode](#mock-mode)
- [Styling and the design system](#styling-and-the-design-system)
- [Copy and naming](#copy-and-naming)
- [Tests](#tests)
- [Build and production serving](#build-and-production-serving)
- [Known gaps](#known-gaps)

## Stack

From [`web/package.json`](../../web/package.json):

| Concern | What | Version range in `package.json` |
| --- | --- | --- |
| Runtime for tooling | Node | `engines.node >=22.12.0` |
| Language | TypeScript, strict ([`tsconfig.json`](../../web/tsconfig.json): `strict`, `noUncheckedIndexedAccess`, `noUnusedLocals`, `noUnusedParameters`) | `typescript ^6.0.3` |
| UI | React, React DOM | `^19.3.1` |
| Routing | React Router (`BrowserRouter`) | `react-router ^7.18.5` |
| Build and dev server | Vite with `@vitejs/plugin-react` | `vite ^8.3.8` |
| API clients | Connect-ES over gRPC-Web | `@connectrpc/connect ^2.3.0`, `@connectrpc/connect-web ^2.3.0`, `@bufbuild/protobuf ^2.17.0` |
| Code generation | `protoc-gen-es` (run through buf) | `@bufbuild/protoc-gen-es ^2.17.0` |
| Sign-in | `oidc-client-ts` (OIDC code + PKCE), Google Identity Services (script loaded at runtime), Firebase Auth SDK for Identity Platform (loaded on demand) | `oidc-client-ts ^3.5.0`, `firebase ^13.3.0` |
| Graphs | React Flow and dagre (crew control flow, workflow canvas, goal dependencies) | `@xyflow/react ^12.12.1`, `@dagrejs/dagre ^1.1.8` |
| Icons | lucide-react | `^1.73.0` |
| Unit tests | Vitest, jsdom, Testing Library | `vitest ^4.1.12`, `jsdom ^30.1.3` |
| Browser tests | Playwright, axe-core | `@playwright/test ^1.66.0`, `@axe-core/playwright ^4.14.1` |
| Lint | ESLint flat config with typescript-eslint, react-hooks, jsx-a11y | `eslint ^10.15.0` |

[`web/.npmrc`](../../web/.npmrc) sets `legacy-peer-deps=true`; `npm ci` relies on it.

There is no component kit and no CSS framework. The design system is the app's own (see [Styling](#styling-and-the-design-system)).

## Folder layout

All paths are under [`web/src/`](../../web/src).

| Folder | What lives there |
| --- | --- |
| `main.tsx`, `App.tsx` | Boot (config, transport, render) and the route table |
| `config.ts` | Loads and normalises `/config.json` |
| `auth/` | `AuthContext.tsx` (token source, `GetMe`), `SignIn.tsx` and the callback, `oidc.ts`, `googleSignIn.ts`, `identityPlatform.ts`, `roles.ts` (what a role lets the UI offer) |
| `api/` | `transport.ts` (gRPC-Web transport and interceptors), `clients.ts` (one typed client per service), `useRpc.ts` (read hook with polling), `errors.ts` (plain-language errors), `starting.ts` (the "Workbench is starting" state), `chat/` (the A2A chat client and HITL extension) |
| `a2ui/` | The A2UI v0.9.1 renderer for the Workbench catalogue: `store.ts`, `extract.ts`, `pointer.ts`, `Renderer.tsx`, `markdown.tsx`, and one file per domain card (`GoalCard`, `BoardCard`, `SetupCard`, `ReportCard`, `TryItCard`, `PreviewCard`, `DataViews` for Table and Chart) |
| `conversation/` | The pure timeline reducer (`state.ts`), `useConversation.ts` (load, stream, follow), composer helpers, goal and hand-off logic |
| `pages/` | One component per screen, with subfolders `conversation/`, `crews/`, `integrations/`, `library/`, `workflows/` |
| `layout/` | `AppShell.tsx` (rail, mobile drawer, top bar), `CommandBar.tsx` (search), `NotificationsBell.tsx`, `Workspace.tsx` (crew and Maker/Engineer mode), `StartingBanner.tsx`, `Renamed.tsx` (old-route redirects) |
| `ui/` | Design-system primitives (Button, Badge, Card, Dialog, Field, Tabs, Toast, Tooltip, Meter, States, SaveBar, ConfirmDialog, ErrorBoundary and others) and `ui/graph/` (React Flow canvases) |
| `approvals/`, `apps/`, `audit/`, `bots/`, `crews/`, `integrations/`, `lessons/`, `library/`, `readiness/`, `schedules/`, `settings/`, `usage/`, `work/`, `workflow/` | Logic and components for one domain, kept apart from the page that shows them, so they can be tested without rendering a page |
| `preview/` | The preview panel, app thumbnails, the preview link and the Verifier's live view |
| `lib/` | Formatting, theme, the "how it works" choice, tool names, and `words.ts` (the copy word list) |
| `styles/` | `tokens.css`, `app.css`, `fonts.css` |
| `mock/` | The fixture world, the in-process A2A runtime, the scripted agent, and the router transport (mock mode) |
| `gen/` | Generated TypeScript: `workbench/v1` from this repo's protos, and `kagent/api/v1`, `a2a_pb.ts`, `buf/`, `google/` copied from kagent (see [Regenerating API code](local-development.md#regenerate-api-code-after-a-proto-change)) |
| `test/` | Test helpers: `setup.ts` (jsdom shims), `render.tsx` (mock world and router wrappers), fixtures |

The `@/` import alias points at `web/src` ([`vite.config.ts`](../../web/vite.config.ts) and `tsconfig.json` `paths`).

Files adapted from kagent's own UI carry an Apache-2.0 NOTICE line at the top, for example [`api/transport.ts`](../../web/src/api/transport.ts) and the files in `api/chat/`. Keep that line when you edit them.

## Routes and screens

The route table is in [`web/src/App.tsx`](../../web/src/App.tsx). Everything except `/auth/callback` sits inside `Protected`, which shows a loading state while signing in, the sign-in screen when signed out, and otherwise `AppShell` around the routes.

| Path | Page component | What it is |
| --- | --- | --- |
| `/` | `pages/HomePage.tsx` | Home: the prompt box ("New goal"), starters, recent conversations, what you made |
| `/c/:sessionId` | `pages/conversation/ConversationPage.tsx` | A conversation: streamed replies, activity panel, approvals and questions in chat, A2UI cards, preview panel |
| `/approvals`, `/approvals/:approvalId` | `pages/ApprovalsPage.tsx` | Approvals inbox and one approval's detail |
| `/made`, `/made/:appId` | `pages/AppsPage.tsx`, `pages/AppDetailPage.tsx` | What you made (apps registry) and one app |
| `/board`, `/board/goals/:goalId/dependencies` | `pages/WorkPage.tsx`, `pages/GoalDependenciesPage.tsx` | The work board, and one goal's dependency graph |
| `/bots`, `/bots/:botId` | `pages/BotsPage.tsx`, `pages/BotDetailPage.tsx` | Bots and one bot |
| `/inbox`, `/inbox/:itemId` | `pages/WorkItemsPage.tsx`, `pages/WorkItemDetailPage.tsx` | Work items that came in for your crews |
| `/integrations`, `/integrations/:integrationId` | `pages/integrations/IntegrationsPage.tsx`, `IntegrationDetailPage.tsx` | Integrations (GitLab, Jira and others) |
| `/integrations/setup/:setupId`, `/integrations/setup/gitlab/callback` | `IntegrationSetupPage.tsx`, `IntegrationSetupCallbackPage.tsx` | An integration setup run, and the GitLab Connect button's OAuth callback (ADR 0022) |
| `/schedules` | `pages/SchedulesPage.tsx` | Scheduled runs |
| `/audit` | `pages/AuditPage.tsx` | Activity (the audit trail), with "Verify integrity" (`pages/VerifyChain.tsx`) |
| `/usage` | `pages/UsagePage.tsx` | Spend and limits |
| `/settings` | `pages/SettingsPage.tsx` | Linked identities, remembered answers, notification preferences, theme |
| `/access` | `pages/AccessPage.tsx` | "Editor and terminal": `/mcp` tools, personal tokens and CI keys |
| `/crews`, `/crews/:crewId` | `pages/crews/CrewsPage.tsx`, `CrewDetailPage.tsx` | Crews and one crew |
| `/crews/:crewId/secrets`, `/crews/:crewId/factory` | `CrewSecretsPage.tsx`, `FactorySetupPage.tsx` | A crew's secrets, and its crew template setup |
| `/crews/:crewId/workflows`, `.../:workflowId`, `.../:workflowId/runs`, `.../runs/:goalId` | `pages/workflows/*` | A crew's workflows: list, canvas editor, runs |
| `/lessons` | `pages/LessonsPage.tsx` | Lessons |
| `/library`, `/library/:entryId` | `pages/library/LibraryPage.tsx`, `LibraryEntryPage.tsx` | The Library |
| `/auth/callback` | `auth/SignIn.tsx` `AuthCallback` | OIDC redirect target |
| `/home` | redirect to `/` | |
| `/apps/*`, `/work/*`, `/work-items/*` | `layout/Renamed.tsx` | Old addresses, redirected to `/made`, `/board`, `/inbox` |
| `*` | `pages/NotFoundPage.tsx` | Not found, with a way home |

### The rail and who sees what

The left rail is `NAV_GROUPS` in [`layout/AppShell.tsx`](../../web/src/layout/AppShell.tsx), in three groups. Two flags decide what shows:

- `audience: "crews"` (Inbox, Integrations, Crews, Library) shows only to crew members, platform engineers and auditors.
- `engineer: true` hides the entry in **Maker** mode. The page is still reachable by link.

Roles come from `IdentityService.GetMe`; [`auth/roles.ts`](../../web/src/auth/roles.ts) turns them into `abilities()` (`platform`, `auditor`). Hiding is for clarity only: the server checks every call again.

Under the wordmark, `WorkspaceControls` holds the crew switcher and the Maker/Engineer toggle ([`layout/Workspace.tsx`](../../web/src/layout/Workspace.tsx)). The top bar holds search (`CommandBar.tsx`, opened with Cmd/Ctrl+K, `isSearchShortcut`), the notifications bell, the theme switch and sign-out. Below 760 px wide the rail becomes a drawer.

## How the app boots

[`web/src/main.tsx`](../../web/src/main.tsx) `boot()`:

1. Applies the saved theme (`lib/theme.ts`).
2. Fetches `/config.json` (`loadConfig`, `cache: "no-store"`), so one build serves every environment.
3. Sets the API base URL on the transport.
4. If `mock` is true, dynamically imports the mock transport and world, applies the `?as=` persona, and installs the mock transport with `setApiTransport` (see [Mock mode](#mock-mode)).
5. Renders `<App/>`. If config fails to load, it renders "Workbench couldn't start" with the error.

`App` wraps everything in `ErrorBoundary`, `ToastProvider`, `ConfirmProvider`, `StartingBanner` and `AuthProvider`.

## Runtime configuration (`/config.json`)

The type is `WorkbenchConfig` in [`web/src/config.ts`](../../web/src/config.ts); `normaliseConfig` fills defaults.

| Key | Meaning | Default |
| --- | --- | --- |
| `authProvider` | `oidc`, `google` or `identity-platform` | `oidc` |
| `googleClientId` | OAuth client ID for `authProvider: google` | none |
| `identityPlatform` | `{apiKey, authDomain, projectId, tenantId?}` for `authProvider: identity-platform`. The browser API key is public by design | none |
| `oidcIssuer`, `oidcClientId`, `oidcScope` | Generic OIDC (code + PKCE). Redirect URI is `<origin>/auth/callback` | `""`, `""`, see `auth/oidc.ts` |
| `apiBaseUrl` | Root of the gRPC-Web services, same origin | `/api` |
| `defaultAgent` | `namespace/name` of the agent new conversations go to | `""` |
| `mock` | Serve every call from in-process fixtures | `false` |
| `previewOrigin` | The preview proxy's own origin. `{app}` becomes the app's name. Never Workbench's own origin | unset: the preview panel offers "open in a new tab" |

The `wb` CLI reads an extra `cli` key from the same file (`server/cmd/wb/session.go`, `fetchWebConfig`); the web app ignores it.

Where the file comes from:

- Development: [`web/public/config.json`](../../web/public/config.json), which has `mock: true`.
- Production: the Helm chart renders `web.runtimeConfig` into ConfigMap `workbench-web-config` and mounts it over `/usr/share/nginx/html/config.json` ([`deploy/helm/workbench/templates/web.yaml`](../../deploy/helm/workbench/templates/web.yaml)). The chart adds `previewOrigin` from `preview.host` when the preview proxy is on. On GCP, `deploy/gcp/up.sh` writes the values in `web_values()`: `authProvider: google` with `googleClientId` when `WORKBENCH_GOOGLE_CLIENT_ID` is set, otherwise `identity-platform`, plus a `cli` block when `WORKBENCH_CLI_CLIENT_ID` is set.

## Talking to the server

### gRPC-Web for everything

Every service, kagent's and Workbench's, is gRPC-Web at `<apiBaseUrl>/<package>.<Service>/<Method>` ([`api/transport.ts`](../../web/src/api/transport.ts)). nginx proxies `/api/` to the server (see [Build and production serving](#build-and-production-serving)), so the app is always same-origin.

[`api/clients.ts`](../../web/src/api/clients.ts) exports `api`, one lazily built client per service: kagent's `A2AService`, `SessionService`, `CheckpointService`, `ScheduledRunService`, `AgentService`, and Workbench's Identity, Approval, App, Audit, Notification, Usage, Component, Crew, Lesson, Library, Work, WorkItem, Bot, Integration, Schedule, Readiness, Search, Preference, FleetGraph, Estimate, Settings, CrewSecret, Workflow, Access and Image services. Screens call the server only through `api`.

The interceptors in `transport.ts` wrap whichever inner transport is in force (live or mock), in this order:

| Interceptor | What it does |
| --- | --- |
| `startingInterceptor` | Notices a `503` with `x-workbench-starting: 1` (the waker starting paused nodes) and flips the app into the "starting" state ([`api/starting.ts`](../../web/src/api/starting.ts)), which `StartingBanner` shows |
| `authInterceptor` | Sets `authorization: Bearer <token>` from the registered token source |
| `a2aVersionInterceptor` | Sets `A2A-Version: 1.0` on A2A calls |

Unary calls time out after 30 s (`REQUEST_TIMEOUT_MS`). Streams do not.

[`api/errors.ts`](../../web/src/api/errors.ts) `friendlyError` turns a `ConnectError` into one plain sentence (network, server-side, feature switched off, builder not set up, and so on). Show that text, never the raw error.

### Chat: A2A streaming

[`api/chat/a2aChatClient.ts`](../../web/src/api/chat/a2aChatClient.ts) `A2AChatClient` sends a turn with `A2AService.SendStreamingMessage` and re-attaches to a running task with `SubscribeToTask`. `tenant` is the agent as `namespace/name`. Every A2A call carries `A2A-Extensions: https://kagent.dev/extensions/hitl/v1` ([`api/chat/hitl.ts`](../../web/src/api/chat/hitl.ts)), and a share token, when the page was opened from a share link, as `X-Share-Token`.

A HITL pause arrives as an `INPUT_REQUIRED` status whose metadata carries `tool_approval_request` or `ask_user_request`. The app never answers a tool approval with a raw `tool_approval_response`. Instead:

1. `conversation/useConversation.ts` calls `ApprovalService.ListSessionApprovals` when the pause arrives.
2. `approvals/ApprovalPanel.tsx` shows the approval. Buttons appear only when `caller_may_decide`; otherwise it says who it waits on. It decides with `ApprovalService.Decide`, then polls every 4 s until the approval settles.
3. On settle, the conversation follows the same task again with `SubscribeToTask(tenant, Approval.task_id)`.

An `ask_user` question is answered in chat (`pages/conversation/QuestionCard.tsx`, `useConversation.answer`).

The full set of protocol assumptions the server must honour (task ids on approvals, how `workbench_show` results are shaped, share links, checkpoints for "Try again from here") is listed in [`web/README.md`](../../web/README.md) under "Protocol assumptions the server must honour". Keep that list current when you change the wire contract.

### Other live updates

Most screens read with `useRpc` and poll where freshness matters (for example the approvals badge every 30 s in `AppShell`). The work board streams with `WorkService.WatchBoard` and reconnects ([`work/useBoard.ts`](../../web/src/work/useBoard.ts)). The Verifier's live view polls `WorkService.GetBoard` every 2.5 s while a check runs ([`preview/verifier.ts`](../../web/src/preview/verifier.ts)).

### The preview panel

Test versions of apps are framed from the preview proxy's own origin, never from Workbench's. The app calls `AppService.GetPreviewLink` and frames the link only if it is on `previewOrigin` at the expected path (`preview/previewUrl.ts`). The bearer token never goes to the preview origin. How the proxy, cookies and IAP work is described in [`web/README.md`](../../web/README.md) under "Preview proxy" and in `server/internal/preview`.

## Sign-in in the browser

[`auth/AuthContext.tsx`](../../web/src/auth/AuthContext.tsx) `AuthProvider` picks one of four paths from config and registers a token source with the transport:

| `authProvider` | How it works | Where the token lives |
| --- | --- | --- |
| `mock: true` (any provider) | Signed in at once with a fixed token; no network | memory |
| `google` | Google Identity Services renders its own "Sign in with Google" button (`auth/googleSignIn.ts`). Google hands the page an ID token (issuer `https://accounts.google.com`, audience the client ID), which is the bearer token. GIS renews it silently when it can | `sessionStorage` key `workbench.googleIdToken` |
| `identity-platform` | Firebase Auth SDK signs in with Google by full-page redirect (`auth/identityPlatform.ts`). The auth domain is Workbench's own host; nginx proxies the handler at `/__/`. The SDK is loaded only on this path | Firebase session persistence (ends with the tab) |
| `oidc` | `oidc-client-ts` authorization code + PKCE redirect (`auth/oidc.ts`), callback at `/auth/callback`, `automaticSilentRenew`. Bearer is the access token, or the ID token when the issuer issues none | `sessionStorage` |

After sign-in, `AuthProvider` calls `IdentityService.GetMe` and exposes `me` (the person and their roles). The server, not the app, decides which issuers and audiences it accepts (`identity.issuers` in the server's Workbench configuration). Which provider the test project uses is set by `up.sh` as described above (set by hand; check live which client IDs are configured).

For screen tests there is `StaticAuthProvider`, a fixed signed-in person.

## State

There is no global state library. State lives in four places:

| Kind | Where |
| --- | --- |
| Server data for a screen | `useRpc(load, deps, {pollMs, enabled})` in [`api/useRpc.ts`](../../web/src/api/useRpc.ts): loading, error, data, `reload`, `setData`; aborts on unmount; skips re-renders when a poll returns the same value (`sameValue.ts`) |
| A conversation's timeline | A pure reducer in [`conversation/state.ts`](../../web/src/conversation/state.ts), driven by `useConversation.ts` |
| A conversation's A2UI surfaces | `SurfaceStore` in [`a2ui/store.ts`](../../web/src/a2ui/store.ts), read with `useSyncExternalStore` |
| Cross-screen context | React contexts: `AuthContext`, `WorkspaceProvider` (crew and mode), `ToastProvider`, `ConfirmProvider` |

Browser storage, by key:

| Storage | Key | What |
| --- | --- | --- |
| `localStorage` | `workbench.workspace` | Chosen crew and Maker/Engineer mode. The server keeps a copy through `PreferenceService`, so the choice follows the person across devices |
| `localStorage` | theme, how-it-works choice, preview width | See `lib/theme.ts`, `lib/howItWorks.ts`, `preview/PreviewPanel.tsx` |
| `sessionStorage` | `workbench.share.<sessionId>` | A share link's token, sent as `X-Share-Token` |
| `sessionStorage` | first message of a new conversation | `pages/conversation/firstMessage.ts` |
| `sessionStorage` | sign-in tokens | See the sign-in table |

Use `useConfirm` ([`ui/useConfirm.tsx`](../../web/src/ui/useConfirm.tsx)) for confirmations, not `window.confirm`, and the components in `ui/States.tsx` for loading, empty and error states.

## A2UI: agent components in the chat

Agents describe results as A2UI v0.9.1 messages against the Workbench catalogue ([ADR 0003](../adr/0003-components.md)). The web renderer is ours, in [`web/src/a2ui/`](../../web/src/a2ui).

**Three routes in, one store.** A surface can reach a conversation as:

1. an A2A DataPart whose `media_type` or `metadata.mimeType` is `application/a2ui+json` and whose data is an array of A2UI messages;
2. the result of the `workbench_show` MCP tool (a `function_response` DataPart), read from `structuredContent`, `response`, `response.result` or JSON text;
3. `ComponentService.ListSurfaces`, which returns each surface's full ordered history.

[`extract.ts`](../../web/src/a2ui/extract.ts) reads all three. [`store.ts`](../../web/src/a2ui/store.ts) keys surfaces by `surfaceId` and remembers every applied message, so a message that arrives twice is a no-op. It applies `createSurface`, `updateComponents`, `updateDataModel` and `deleteSurface`, and caps a surface at 500 components. `conversation/state.ts` keeps one timeline entry per surface.

**The renderer.** [`Renderer.tsx`](../../web/src/a2ui/Renderer.tsx) draws exactly the catalogue's components, listed in `CATALOG_COMPONENTS`; anything else becomes a quiet fallback. Rules it enforces:

- Every string is rendered as text. Markdown (`markdown.tsx`) is our own small renderer and never parses HTML.
- Links must be https (`safeHttpsUrl`).
- Depth is capped at 24 and a Column or Row at 50 children (`MAX_DEPTH`, `MAX_CHILDREN`).
- Data bindings `{"path": "/json/pointer"}` resolve against the surface's data model (`pointer.ts`).
- Domain cards read their truth from the server, not the agent: `ApprovalCard` renders a live `ApprovalPanel` for its `approvalId`; `AppCard` and `PreviewCard` read the app with `AppService`; `GoalCard` and `BoardCard` read `WorkService` and `ReadinessService`; `SetupCard` reads the integration setup run.
- A `Button` sends `ComponentService.SendAction` with the event context resolved against the data model.

Per-card files: `GoalCard.tsx`, `BoardCard.tsx`, `SetupCard.tsx` (and `SetupBrowserPanel.tsx`, the streamed setup browser), `ReportCard.tsx`, `TryItCard.tsx`, `PreviewCard.tsx`, `DataViews.tsx` (Table and Chart). Their styles are the CSS files beside them.

## The component catalogue (`catalogue/`)

[`catalogue/catalog.json`](../../catalogue/catalog.json) is a JSON Schema document (`catalogId` `https://workbench.dev/catalogs/workbench/v1/catalog.json`, `a2uiVersion` `v0.9.1`) describing the components every surface (web, Teams, phones) must render. It has 20 components:

| Group | Components |
| --- | --- |
| Layout (A2UI basic catalogue) | Text, Column, Row, Card, Divider, Link, Button |
| Workbench domain | ApprovalCard, Progress, DeployPreview, AppCard, PreviewCard, TryItCard, GoalCard, BoardCard, SetupCard, CostSummary, ReportCard |
| Data | Table, Chart |

[`catalogue/examples/`](../../catalogue/examples) holds one JSONL file per example surface (`approval`, `app-card-and-cost`, `board-card`, `deploy-preview`, `goal-card`, `preview-card`, `table-and-chart`, `try-it-card`).

Who reads it:

| Reader | How | Enforced by |
| --- | --- | --- |
| Server validator | A byte-for-byte copy embedded at [`server/internal/components/catalog.json`](../../server/internal/components/catalog.json) (`go:embed`). `components.Validator` refuses unknown components, a wrong `catalogId` and oversized surfaces (`MaxMessages` 20, `MaxComponents` 120, `MaxBytes` 64 KiB) | CI `API contract` job: `cmp catalogue/catalog.json server/internal/components/catalog.json`; `TestEmbeddedCatalogMatchesRepository`; `TestExamplesValidate` validates every example |
| Teams Adaptive Cards | `server/internal/messaging/teams` maps each component | `TestEveryCatalogueComponentIsMapped`; `TestCatalogueExamplesGolden` compares each example to a golden file in `testdata/` |
| Web renderer | `CATALOG_COMPONENTS` in `Renderer.tsx`; the mock transport and tests import the JSON directly (the Docker build copies `catalogue/` in for this) | `Renderer.test.tsx` checks `CATALOG_COMPONENTS` equals the catalogue's keys |
| Agents | The `emitting-components` skill in [`agents/skills/skills`](../../agents/skills/skills) | Server validation at `workbench_show` |

### Adding or changing a component

1. Edit `catalogue/catalog.json`, then copy it: `cp catalogue/catalog.json server/internal/components/catalog.json`.
2. Add the component to `CATALOG_COMPONENTS` and draw it in `web/src/a2ui/` (a new card file if it is a domain card). If it shows server-owned state, read that state from the server by id.
3. Map it in `server/internal/messaging/teams`, add an example in `catalogue/examples/`, and refresh the golden cards: `cd server && go test ./internal/messaging/teams -update`, then review the diff.
4. Update the `emitting-components` skill so agents know when to use it.
5. The catalogue and `web/src/a2ui/Renderer.tsx` are shared files with one owner lane at a time ([contributing.md](contributing.md#shared-files-and-their-owners)).

## Mock mode

`mock: true` in `/config.json` (the default in `web/public/config.json`) installs [`src/mock/transport.ts`](../../web/src/mock/transport.ts), a Connect `createRouterTransport` that implements every service the app calls, **underneath** the app's own transport chain. Everything above the wire is the live code: generated clients, interceptors, the A2A chat client, HITL parsing, the A2UI store and renderer. A change that works in mock mode exercises the same client code as production.

| File | What it fakes |
| --- | --- |
| `mock/world.ts` | The fixture world and its seed data; `resetMockWorld` for tests |
| `mock/runtime.ts` | A small A2A gateway: tasks, frames, `SubscribeToTask` |
| `mock/script.ts` | The scripted builder: streamed reply, `ask_user`, tool calls, a progress surface, an ordinary approval, a production approval the requester cannot decide |
| `mock/ops.ts`, `mock/opsTransport.ts` | Work ledger, bots, work items, crews, with a streaming `WatchBoard` |
| `mock/crews.ts`, `lessons.ts`, `library.ts`, `workflows.ts`, `integrations.ts`, `secrets.ts`, `settings.ts`, `access.ts`, `budget.ts`, `images.ts`, `readiness.ts`, `search.ts`, `estimates.ts`, `graph.ts`, `preferences.ts`, `botLibrary.ts`, `botTemplates.ts` | One service each, following the server's permission rules so role gating is real |
| `mock/work.ts` | Verifier runs that reveal a step every 2.5 s |
| `mock/previewDemo.ts` | A script-less stand-in page for the preview panel when `previewOrigin` is unset |
| `mock/persona.ts` | `?as=requester` (default, a crew maintainer), `?as=platform` (platform engineer and auditor), `?as=auditor`; kept for the tab in `sessionStorage` |

Mock state lives in memory: a full page reload starts it over. In browser tests, navigate in-app (the `nav` helper in `e2e/helpers.ts`) rather than with `page.goto`, or state resets.

Write new mock handlers with the same rules as the server (who may change what, validation messages), so screens can be built and tested without a backend. [`web/README.md`](../../web/README.md) "Mock mode" describes the seed data in detail.

## Styling and the design system

- **Tokens.** [`styles/tokens.css`](../../web/src/styles/tokens.css) holds CSS variables from the design set's `workbench_design_system.md` (v2.1): fonts, a 4/8 px spacing scale, radii, a px type scale, colours. Light is the default; dark is a setting that sets `<html data-theme="dark">` ([`lib/theme.ts`](../../web/src/lib/theme.ts)).
- **Fonts.** Inter and Spline Sans Mono, self-hosted from [`web/public/fonts`](../../web/public/fonts) (SIL OFL), declared in `styles/fonts.css`; `index.html` preloads the Latin Inter file.
- **Global styles.** [`styles/app.css`](../../web/src/styles/app.css) (layout, shell, shared classes). Feature styles sit beside their components (`a2ui/*.css`, `pages/home.css`, `ui/graph/*.css`, `pages/conversation/*.css`). `main.tsx` imports fonts, tokens and app CSS first, so a page's stylesheet can refine them.
- **Primitives.** Use the components in `web/src/ui/` before writing new markup.
- **Icons.** lucide-react. The rail has no icons by design (`NAV_GROUPS` comment).
- **Phones.** The phone breakpoint is `max-width: 760px` (`AppShell.tsx`). Text fields are at least 16 px and top-bar buttons big enough to tap; `e2e/phone.spec.ts` checks both.
- **Accessibility.** Skip link, landmarks, labelled controls, WAI-ARIA tabs, native `<dialog>`, focus moved to the top of a new page, reduced motion, AA-contrast tokens. `eslint-plugin-jsx-a11y` runs with lint ([`eslint.config.js`](../../web/eslint.config.js)), and axe runs on every page in the browser tests.

The scaffolds' starter stylesheet, `scaffolds/_shared/workbench-app.css`, is built on these same tokens; see [scaffolds.md](scaffolds.md).

## Copy and naming

[`web/src/lib/words.ts`](../../web/src/lib/words.ts) is the agreed word list: one name for each thing a person meets, and the names to avoid (for example "test version", not "preview"; "conversation", not "session"; "connector", not "MCP server"; "Activity", not "audit trail"). `BOTS_NEVER` is the one sentence for what bots may never do. Use these in new copy.

[`lib/words.test.ts`](../../web/src/lib/words.test.ts) fails if any non-comment source line outside `gen/`, `mock/`, `test/` and test files contains an em dash, an en dash or an arrow character. See [contributing.md](contributing.md#copy-and-naming) for the rest of the conventions.

## Tests

### Unit and component tests (Vitest)

```sh
cd web
npm test            # vitest run
npm run test:watch
```

Configured in [`vite.config.ts`](../../web/vite.config.ts) `test`: jsdom, globals, `src/test/setup.ts`, CSS off, `e2e/` excluded. `setup.ts` adds jest-dom matchers and shims for React Flow under jsdom (`ResizeObserver`, `SVGElement.getBBox`).

Tests sit next to the code (`*.test.ts`, `*.test.tsx`). Helpers in [`src/test/render.tsx`](../../web/src/test/render.tsx):

- `useMockWorld(cfg)` gives a fresh mock world with no delays, served as the API.
- `useServices(routes)` serves only the handlers a test defines.
- `renderWithRouter(ui)` wraps in a `MemoryRouter`.

### Browser tests (Playwright, axe)

```sh
cd web
npm run build
npx playwright install chromium   # once
npm run test:e2e
```

[`playwright.config.ts`](../../web/playwright.config.ts) starts `vite preview --port 4173` itself (reusing a running one outside CI), and runs two projects: `desktop` (Desktop Chrome, 1440x900) and `phone` (Pixel 7). On CI it retries once and fails on `test.only`.

| Spec | Checks |
| --- | --- |
| `e2e/pages.spec.ts` | Every page in the rail, in Maker and Engineer mode: it draws, has a tab title, passes axe and fits the screen; focus moves to the top on navigation; not-found page; old addresses redirect |
| `e2e/journey.spec.ts` | A goal typed on Home opens a conversation and the Concierge answers; starter chips; keyboard search; keyboard-only navigation from the skip link |
| `e2e/phone.spec.ts` | Phone menu focus trap and Escape; 16 px text fields; tap-sized top-bar buttons |
| `e2e/bell.spec.ts` | The notification count's position in light and dark |

`e2e/helpers.ts` `expectAccessible` runs axe with tags `wcag2a`, `wcag2aa`, `wcag21aa`, `wcag22aa` and fails on serious or critical violations.

### Screenshots

`web/scripts/screenshots.cjs` drives the built app in mock mode and writes `web/docs/screenshots/`. See [`web/README.md`](../../web/README.md) "Run" for the flags.

## Build and production serving

### Build

```sh
cd web
npm run build       # tsc --noEmit, then vite build into dist/ (source maps on)
```

### Container image

[`web/Dockerfile`](../../web/Dockerfile), built from the repository root because the app imports `catalogue/catalog.json`:

```sh
docker build -f web/Dockerfile -t workbench-web .
```

- Stage 1: `node:22-alpine`, `npm ci`, copy `catalogue/` and `web/`, `npm run build`.
- Stage 2: `nginxinc/nginx-unprivileged:1.27-alpine`, listening on 8080 as uid 101. At start it renders `nginx/templates/*.template` with envsubst into `/etc/nginx/conf.d`.

On GCP the image is built by Cloud Build in `up.sh images` (see [../platform/deploy-pipeline.md](../platform/deploy-pipeline.md)).

### nginx

[`web/nginx/templates/default.conf.template`](../../web/nginx/templates/default.conf.template) has two `server` blocks.

The main host:

| Location | What |
| --- | --- |
| `= /healthz` | `200 ok` (readiness probe) |
| `= /config.json` | The mounted runtime config, `Cache-Control: no-store` |
| `/api/` | `proxy_pass ${API_UPSTREAM}`; no buffering, 1 h read and send timeouts (chat turns stream), 20 MB bodies; mirrored to the waker as activity; on 502 or 504, `@starting` |
| `= /mcp` | Refuses requests without `Authorization: Bearer` with 401, then `${MCP_ROUTE}` (a proxy to the server when `web.publicMCP` is on, else 404) |
| `= /bot/teams/messages` | `${TEAMS_BOT}` (proxy to the messaging listener when Teams is on, else 404) |
| `/__/` | Identity Platform's sign-in handler, proxied to `${AUTH_HANDLER_UPSTREAM}`, framable by this site only |
| `/assets/` | Hashed build assets, cached for a year, immutable |
| `/` | The single-page app: `try_files $uri /index.html`, `Cache-Control: no-cache` |

Every response gets `X-Content-Type-Options: nosniff`, `Referrer-Policy: strict-origin-when-cross-origin` and `X-Frame-Options: DENY` (except `/__/`, which allows `SAMEORIGIN`). The template sets no Content-Security-Policy header.

The second block serves the preview proxy's own host (`server_name ${PREVIEW_SERVER_NAME}`) and proxies everything, WebSockets included, to `${PREVIEW_UPSTREAM}`, the server's preview listener.

Environment variables and their image defaults:

| Variable | Image default | Set by the chart to |
| --- | --- | --- |
| `API_UPSTREAM` | none (must be set) | `http://<kagent fullname>-controller.<namespace>.svc:8083` |
| `WAKER_ACTIVITY`, `WAKER_STARTING` | `return 204;`, `return 502;` | proxies to the waker sidecar on `127.0.0.1:8081` when `web.waker.enabled` |
| `MCP_ROUTE` | `return 404;` | a proxy to the controller when `web.publicMCP` |
| `TEAMS_BOT` | `return 404;` | a proxy to `workbench-messaging` when `messaging.enabled` |
| `PREVIEW_SERVER_NAME`, `PREVIEW_UPSTREAM` | `preview.invalid`, `http://127.0.0.1:9` | `preview.host` and `workbench-preview` when `preview.enabled` |
| `AUTH_HANDLER_UPSTREAM` | `https://firebaseapp.com` | `web.authHandlerUpstream` (on GCP, `https://<project>.firebaseapp.com`) |

### Kubernetes

[`deploy/helm/workbench/templates/web.yaml`](../../deploy/helm/workbench/templates/web.yaml) renders: the `workbench-web-config` ConfigMap; the `workbench-web` Deployment (`web.replicas`, forced to 1 with the waker on; read-only root filesystem with `emptyDir` for `/etc/nginx/conf.d` and `/tmp`; requests 50m CPU and 64Mi, limit 128Mi; optional waker sidecar); the Service; and, when `web.ingress.enabled`, the Ingress, with GKE extras under `web.gke` (static IP, managed certificate, BackendConfig with timeout and Cloud Armor policy). The chart refuses `preview.host` equal to `web.host`, because a framed app on Workbench's origin could read the person's sign-in. Values and defaults are in [`deploy/helm/workbench/values.yaml`](../../deploy/helm/workbench/values.yaml) under `web:`. Platform details are in [../platform/](../platform/).

## Known gaps

[`web/README.md`](../../web/README.md) "Gaps" lists what the web app does not do yet (for example linking a Teams identity from Settings, reassigning approvals, "load more" on Activity and the Inbox, conversation rename and delete, kagent's resend-and-reattach retry for interrupted streams). Read it before you assume a feature exists.
