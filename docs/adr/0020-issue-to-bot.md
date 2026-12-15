# ADR 0020: From an imported issue to a working bot

Status: accepted (Dec 2026) through ADR 0021. Brett answered its open
questions on 11 Dec 2026, as decisions 7–18 of
[ADR 0021](0021-two-users-and-fleet.md), which places this work in a wider
build order, and phase 1 of that plan built it (Triage, the Implementer
and Docs writer bots, Inbox actions, hand-off, readiness checklists; see
[docs/status.md](../status.md)). Each open question below links to its
decision. Numbered 0020 because 0018 (in-app apply path) and 0019 (model
choice) were taken on other branches when it was written; both are in
this directory now.

## Context

A GitLab integration (ADR 0017) imported the 20 open issues of
`thehaymaker-workbench/apps/workbench-sample`. All 20 sit on Work items as
"Unrouted · no rule matched": no bot, no session. The integration has a crew
(E2E Test Crew) and no default bot; the crew's only bot, `e2e-triage-bot`,
is a draft with no tools. From the owner's side:

- the sample app is not in the Apps list, so there is nothing to point at;
- the chat cannot see the work items, and its `work_board` call failed;
- nothing picked the issues up, and a work item has no way to start one.

After reading a first draft, Brett added two requirements: "A triage bot
should assess tickets and assign to proper bot. A user should also be able
to create Goals directly" (sections 8 and 9).

This note traces these problems and requirements through the code, corrects an earlier
review where the code disagrees with it, and proposes changes in PR-sized
steps. **Current** marks what the code does today; **Proposed** marks
changes.

## Current behaviour, from the code

### Why `work_board` fails for workbench-sample

`work_board` is a work-ledger tool (`server/internal/mcptools/ledger.go:39-42`).
It takes `goalId` or `appId` and reads goals and tasks (`work_goal`,
`work_task`). It never reads `work_item`. The handler
(`ledger.go:276-299`) has three paths, and each fails or returns nothing
for this case:

1. **No arguments** (the natural call from a home-page chat): it looks for
   the ledger task this conversation runs (`TaskBySession`), finds none
   and returns *"this conversation is not running a task; give goalId or
   appId"* (`ledger.go:294-296`).
2. **`appId: "workbench-sample"`**: `ownedApp` looks the value up as an
   app **ID** (`mcptools.go:107-110`). There is no app row for the project
   at all, and a name is not an ID, so it returns *"no app
   workbench-sample"*.
3. **A real app ID** of another app Brett owns: it succeeds with that app's
   goals, which have nothing to do with the issues.

The chat also has no tool that lists apps, work items or integrations.
`workbench_get_app` needs an ID too (`mcptools.go:325-344`), and the only
work-item tool, `workbench_reply_to_work_item`, works only inside a bot
session started for one item (`mcptools/workitems.go:15-28, 53-56`). So
the chat has no read path to the issues, whatever arguments it guesses.

The cause is not just "no app". `work_board` shows the wrong kind of
record for this question, and the chat has no tool that shows the right
one.

### How routing decides today

- **Where rules live.** In Git, in `deploy/routing/rules.yaml`, read once
  at server start (`server/cmd/workbench/ingest.go:54-59`;
  `ingest/routing.go:26-28`). They are not in the database and have no RPC
  to edit them. The only read RPC is `ListRoutingDecisions`
  (`proto/workbench/v1/ingest.proto:16`), which returns past decisions.
  Changing a rule means a merge request and a server restart, on purpose
  (ADR 0009: routing is policy).
- **Order of decision** (`ingest/consumer.go:218-258`):
  1. Rules, first match wins (`routing.go:212-226`). No rule matches a
     GitLab *issue*. The file says so (`rules.yaml:19-22`), and the
     fallback is `default: action: unrouted` (`rules.yaml:85-86`).
  2. If nothing matched and the item came through an integration that has
     **both** a crew and a default bot, it goes to that bot
     (`consumer.go:159-177`).
  3. Otherwise it is unrouted, and the item takes the integration's crew so
     that crew's members can see it (`consumer.go:179-194`).
- **Why "no rule matched".** The integration has a crew but no default bot,
  so step 2 does nothing (`consumer.go:172-174`) and does not add a reason.
  The decision keeps the rules' reason, "no rule matched"
  (`routing.go:234`), which hides that one missing setting would have
  routed all 20 items.
- **The bot's "Triggers" field is not used by routing.** The column is
  described as "routing targets (by name) whose work items this bot takes"
  (`migrations/000005_bots.sql:17-18`). Nothing reads it except validation
  (`bot/definition.go:360-363`), export and change requests. It is free text
  on the bot page (`web/src/pages/BotDetailPage.tsx:444-446`). Filling it in
  has no effect.

### Why a bot cannot run

- `startRun` refuses any bot that is not `active`
  (`bot/runs.go:167-170`). Bots are created and imported as `draft`
  (`bot/bot.go:127-130, 153-155`).
- Activation checks only the definition's syntax (`bot/bot.go:270-275`).
  It does not check that the kagent Agent named in `spec.agent` exists, so
  an active bot with a mistyped Agent fails only when a session starts
  (`runs.go:178-182`).
- **"No tools" means less than it looks.** A bot's tool grants are a record
  and are checked against the crew's grants (`bot/bot.go:103-120`). The
  tools a session actually gets are the ones bound in its kagent Agent
  template, which a test keeps in step with the seed records (ADR 0010,
  "Tools are explicit"). Editing the Tools box (`BotDetailPage.tsx:447`)
  does not give a bot tools if its Agent does not bind them.
- The integration's default-bot picker lists draft and paused bots
  (`web/src/pages/integrations/AddIntegrationDialog.tsx:40-46`), and the
  server refuses only retired ones (`integration/service.go:195-205`). A
  draft default bot routes every item and then fails at start. The queue
  retries up to 10 times before the item is marked failed
  (`consumer.go:278-301`).
- Other blockers outside the bot: the crew is not provisioned
  (`web/src/pages/crews/CrewDetailPage.tsx:87-95`), the crew's budget is
  spent, or the server has no bot starter. With `LogStarter`, items stay
  routed with no session (`ingest/starter.go:43-55`).

### What a work item can do today

- One action, **Replay** (`WorkItemDetailPage.tsx:35-47, 68-72`). It routes
  the item again under the current rules and starts the bot
  (`consumer.go:206-216`). Only **platform engineers** can replay. The
  button is hidden for others and the RPC refuses them
  (`api/ingest.go:141-143`). A crew maintainer who connected the
  integration cannot use it.
- Replay works on one item at a time. Running the import again does not
  help: issues that already have a work item are skipped
  (`integration/import.go:139-142`). After fixing the setup, the way to
  start the 20 items today is 20 replays by a platform engineer.
- When there is no default bot, the import does not warn that the items
  will wait unrouted. It asks for confirmation only when a default bot is
  set (`integrations/parts.tsx:213-217`).
- The item's API shape has no `integration_id`, even though the row has one
  (`store/ingest.go:65-66` vs `proto/workbench/v1/ingest.proto`). The page
  therefore cannot link to the integration or say what is missing there.
  `ListWorkItems` filters by source, status, crew and bot only
  (`ingest.proto:72-78`).
- How a bot session starts: `Consumer.start` (`consumer.go:260-323`) wakes
  the pool and calls `bot.Service.StartWork` (`bot/runs.go:95-109`), which
  finds the bot by crew and name (`runs.go:70-77`), records a `bot_run` and
  starts a kagent session with the item in the prompt (`runs.go:197-211`).
  Then `work_item.session_id` is set. `workbench_reply_to_work_item` uses
  that column to find its item (`store/ingest.go:213-219`).

### Apps, and why the project is not one

- `app` (`migrations/000001_initial.sql:35-49`) has an owner, a status of
  `building|preview|live|failed|archived`, a scaffold, a `repository_url`
  and the builder session. `app_environment` (`:51-59`) holds preview and
  production URLs.
- Apps are created **only** by a builder agent calling
  `workbench_register_app` (`mcptools.go:74-76, 212-227` →
  `registry/registry.go:58-78`). `AppService` has no create RPC
  (`proto/workbench/v1/apps.proto:13-21`). The Apps page empty state says
  "Start a conversation on the home page to build one."
- Nothing links a work item, or an integration, to an app. There is no
  `app_id` on `work_item` or `integration`, and ingest never looks at apps.
  An existing GitLab project can be an integration but never an app.

### Goals, tasks and the two "work" pages

- **Work** (`/work`) is the ledger board. It can be scoped to an app, a
  crew or a goal (`WorkPage.tsx:14-17, 50`), not only to an app as the
  earlier review said. **Work items** (`/work-items`) is the inbox of
  incoming items. The two pages do not link to each other.
- Part of the link already exists. `work_goal.source_work_item_id`
  (`migrations/000003_work_ledger.sql:21-22`) is accepted by `CreateGoal`
  (`api/work.go:160-162`), and the board links a goal back to its item
  (`web/src/work/Board.tsx:165-166`). But the web never calls `CreateGoal`,
  `work_plan` does not set the field (`mcptools/ledger.go:148-149`), and
  ingest never creates goals. The board's empty state says tasks appear
  "when ... a bot picks up a ticket" (`WorkPage.tsx:99`), which does not
  happen.
- A crew goal can give a task to a bot. The ledger resolves the bot's Agent
  and requires it to be active (`ledger/ledger.go:393-399`,
  `bot/runs.go:114-133`). A ledger task session is not written to
  `work_item.session_id`, so a bot on a ledger task cannot use
  `workbench_reply_to_work_item`.

### Other things that make the path unintuitive

- Replies on GitLab issues use a server-wide GitLab token from deploy
  configuration (`writeback/config.go:13-20`), not the integration's
  stored credential. If the token is missing, a bot can triage but not
  reply (`ErrNoTarget`, `mcptools/workitems.go:76-77`).
- Bots page offers only **Import a bot** (`BotsPage.tsx:38-40`), although
  `CreateBot` exists (`proto/workbench/v1/bots.proto:20`). Starting a bot
  means pasting YAML and knowing a valid `namespace/name` Agent. The seeds
  use `crew-pilot/...` Agents (`agents/bots/seeds/`), which exist only for
  the pilot crew.
- The import result links to `/work-items?source=gitlab`, which shows every
  GitLab item, not this integration's items.

### Handing work between bots, today

- A bot has no way to pass an item to another bot. Its Workbench tools are
  `bot_request_change`, `bot_milestone` (`mcptools/bots.go:24-37`) and
  `workbench_reply_to_work_item` (`mcptools/workitems.go:18-28`). The reply
  tool already shows the pattern a handoff tool would follow: the session,
  not the arguments, picks the item, and the item must belong to the calling
  bot in its crew (`workitems.go:53-62`). `Tools` has no handle on the
  ingest consumer (`mcptools.go:42-61`), so a handoff tool needs one added.
- `Consumer.Direct` does not exist yet. It is this note's proposal
  (section 2). Today the only ways an item gets a bot are routing
  (`consumer.go:218-258`) and Replay.
- Each route writes a `routing_decision` row (`rule`, `outcome`, `bot`,
  `crew_id`, `reason`, `replay`; `migrations/000004_ingestion.sql:55-66`)
  and a `work_item.routed` audit event. A started bot also writes
  `work_item.started` (`consumer.go:19-29, 252-253, 318-320`). Nothing
  records which bot made a decision, because only rules make them today.
- The ticket-triager seed is written to *not* hand off: "Suggest only;
  never assign or close" (`agents/bots/seeds/ticket-triager.bot.yaml:8-11`).
  Its `triggers: [tickets]` has no effect, as described above.
- A later event on the same issue (reopened, say) is routed from scratch.
  It would go to the default bot again, and `Consumer.start` passes the
  thread's latest session as the one to resume (`consumer.go:261`,
  `store/ingest.go:177-183`). `startWorkItem` uses that session when the
  chosen bot has no run of its own for the thread (`bot/runs.go:78-89`).
  After a handoff, a triage bot could therefore be asked to resume the
  target bot's conversation.
- Bot sessions are meant to spend from the crew's model gateway key, which
  counts against the crew's budget (`crew/clients.go:184-186`). Today they
  don't: every bot template uses the `workbench-gemini` ModelConfig, which
  calls Vertex AI directly and is not metered
  (`agents/bots/agenttemplates.yaml:27`), and a crew budget only notifies
  its maintainers (`usage/usage.go:74-125`). ADR 0021's phase 0 fixes both.
  Each bot can have its own `model` (`bot` table, `000005_bots.sql:16`),
  which runs ignore today (ADR 0019).

### Creating goals, today

- **The `CreateGoal` RPC exists** (`api/work.go:129-167`) and takes a
  title, description, app or crew, source work item, auto-start, builder
  phases and tasks. Who may call it:
  - for an app, only the app's owner (`api/work.go:138-141`);
  - for a crew, its members or a platform engineer
    (`api/work.go:143-158`);
  - with neither, anyone, and the goal is theirs.
- **The web never calls it.** The Work page has a scope picker and a board,
  but no "New goal" button (`WorkPage.tsx`). Goals appear only when a
  builder chat plans one.
- **The chat can already create a goal.** `work_plan` without `goalId`
  creates one for the requester, optionally for an app the requester owns
  (`mcptools/ledger.go:128-153`). It has no `crewId` field
  (`ledger.go:74-82`), so a chat cannot set a crew's goal, and like
  `work_board` it needs an app ID, not a name.

### Corrections to the earlier review

| Claim | Verdict |
|---|---|
| `work_board` fails because the project has no app or board | Partly. With no args it fails because the chat is not running a task; with the name it fails because the tool needs an ID. Even with an app it would show no issues, because it does not read work items. |
| The wiring needs integration → crew → **routing rule** → active bot | Wrong. No rule is needed: the integration's **default bot** is the fallback (`consumer.go:159-177`), set in the integration's Edit dialog. What is missing is a default bot and an active bot. |
| Routing rules have no screen | True. They are a reviewed Git file by design, so an editable screen would reverse ADR 0009. |
| The bot's Triggers and Tools are free-text boxes | True. Also, Triggers has no effect, and Tools does not change what the Agent binds. |
| The only button on a work item is Replay | True, and only for platform engineers. |
| Work is a board of goals per app | Partly. It can be scoped to an app, a crew or a goal, and a goal already links to its source item. |
| Bots page offers only "Import a bot" | True. The create RPC exists but nothing in the UI calls it. |

## Decision (proposed)

Five changes. Each is useful on its own. The build order below puts them
in sequence.

### 1. Every unrouted item says why and links to the fix

- **Proposed.** `integrationRoute` returns its own reason when it does not
  route, such as "no rule matched, and integration *X* has no default bot".
  The reason also covers a default bot that is not active.
- `WorkItem` in the API gets `integration_id`, and `ListWorkItems` gets an
  `integration_id` filter. The item page shows a "Why it is waiting" box
  with one fix button (choose a default bot, activate the bot, open the
  integration). The import result links to the integration's own items.
- Import warns when the integration has no default bot: "These N issues
  will wait on Work items until you choose a default bot or start them by
  hand."

### 2. Actions on every work item: Start, Assign, Ignore, in bulk

**Proposed** RPCs on `WorkItemService`, all through one new consumer
method, `Consumer.Direct(ctx, by, id, action, crew, bot)`:

- **Start with bot**: pick an active bot from the item's crew, or use the
  default. This writes a `routing_decision` with `rule = "manual"`, reason
  "started by <person>" and `replay = false`, and sets `crew_id`, `bot` and
  `directed_by` (the column already exists, and write-back already shows
  "directed by" in replies). Then it calls the existing `Consumer.start`.
  The bot session, `bot_run` and reply tool all work as they do for routed
  items, because the session is recorded on `work_item.session_id`.
- **Assign**: the same, without starting yet. The status becomes `routed`
  with no session, which `Consumer.Handle` already treats as "start
  pending" (`consumer.go:106-112`). A **Start** button follows.
- **Ignore**: the status becomes `ignored`, with a manual decision and a
  reason. This uses an existing status, so no migration is needed.
- **Bulk**: the same calls for a selection, plus "start every unrouted item
  from this integration". This is what replaces 20 replays. Bulk always
  shows the count and asks first, and starts at most 5 sessions at a time
  per integration (ADR 0021 decisions 8 and 11).
- **Who may act** (decided, ADR 0021 decision 7). Any member of the
  item's crew may start, assign or ignore one item. Bulk actions are for
  the crew's maintainers. Platform engineers may do both. Replay stays
  platform-only, because it re-applies the policy file and the new actions
  do not. Every action is audited (`work_item.*` events).
- The picker lists only active bots. Draft bots are shown disabled, with
  "Activate first".

### 3. A readiness check, shown where the fix is

**Proposed** `GetReadiness(kind, id)` returns a list of `{code, severity,
message, fix}` for an integration, a crew, a bot or a work item. Pages show
it as a checklist, and the item page and chat reuse it. Checks, each from
code that exists today:

| Code | Where it comes from | Fix shown |
|---|---|---|
| `integration.off` | `integration.enabled` false; items refused (`consumer.go:131`) | Turn on |
| `integration.no_crew` | `crew_id` null; only rules route | Choose a crew |
| `integration.no_default_bot` | crew set, `default_bot` empty, and no rule matches this kind | Choose a default bot |
| `integration.default_bot_inactive` | default bot draft, paused or missing | Activate the bot or pick another |
| `integration.waiting` | no delivery yet (`status = waiting`) | Webhook setup |
| `crew.not_provisioned` | `provision_state` pending or failed | Ask a platform engineer to retry |
| `crew.budget_spent` | budget used up | Raise the budget |
| `crew.no_tool_grants` | no `crew_tool_grant` rows; bots can be granted nothing | Grant tools |
| `bot.draft` / `bot.paused` | `startRun` refuses it (`runs.go:168`) | Activate or Resume |
| `bot.agent_missing` | `spec.agent` not found in kagent (new lookup) | Pick an Agent or template |
| `bot.no_tools` | no grants, or the Agent binds none (warning) | Add tools |
| `server.no_bot_starter` | `LogStarter` in use | None; a deployment issue |
| `writeback.not_configured` | no GitLab write-back token for the source | None; a deployment issue (bot can't reply) |

The integration and crew pages show the checklist at the top until
everything is green.

### 4. Bots that are easy to make, and fields that mean something

- **Proposed: New bot from a template.** Templates are the seed shapes
  (triage, CI watcher, MR reviewer, dependency maintainer, on-call), each
  with an Agent the crew has (or gets on provisioning), its goal and its
  grants. This uses the existing `CreateBot`. The flow ends with "Make
  this the integration's default bot" and "Activate".
- **Tools** becomes a picker of the crew's granted tools instead of a text
  box, and it shows which of them the Agent actually binds.
- **Triggers**: remove it from the form, and show a read-only line
  instead: "Takes work from: rule `new-tickets`; default bot of
  integration *X*". This is computed from the rules and integrations
  (decided, ADR 0021 decision 16). The column stays for export
  compatibility.

### 5. An existing project can be an app, with an inbox

**Proposed** data model (one migration):

- `app.origin TEXT NOT NULL DEFAULT 'built' CHECK (origin IN ('built',
  'linked'))`. A linked app has no scaffold or builder session, and its
  status stays `live` or `archived`, or a new `linked` status if we want
  the Apps page to read differently. Linked apps don't deploy through
  Workbench yet (ADR 0021 decision 10), so they never enter `building` or
  `preview`; the status choice is left to the build.
- `integration.app_id TEXT` (nullable, no foreign key, like the ledger).
  One app can have several integrations (GitLab issues and Jira, say).
- `work_item.app_id TEXT NOT NULL DEFAULT ''`, stamped by the consumer from
  the integration on receive, and backfilled for existing items through
  `integration_id`. With this, an app's inbox is a cheap indexed query and
  stays correct if the integration is deleted.
- **Created by:** "Link a project" on the Apps page (paste the GitLab URL,
  which reuses `ParseIntegrationURL` and creates or reuses the integration),
  or "Make this an app" on an integration page. Both go through a new
  `registry.Link` that writes `app` with `origin = linked`,
  `repository_url` set to the project URL, and the person as owner.
- **App page** gets an **Inbox** tab (work items with this `app_id`) next
  to its board.

### 6. Chat can see and act on work items

- **Proposed tools** on the builder's `workbench-api` server:
  `workbench_list_apps` (the requester's apps, by name and ID),
  `work_items_list` (by app name or ID, integration, status; scoped like
  `ListWorkItems`), and `work_item_start` / `work_item_ignore`. The last
  two run as the requester and are refused unless the requester could do
  the same in the UI.
- `work_board` accepts an app **name** as well as an ID. When it is called
  without either, its error lists the requester's apps instead of only
  saying "give goalId or appId".
- Starting a bot from chat spends crew budget, so it asks for
  confirmation once per conversation. Bulk always asks, and for goals the
  goal card is the confirmation (decided, ADR 0021 decision 8).

### 7. Starting work and the Work board

- **Start with bot** (section 2) does **not** create a goal. It is the same
  bot session routing would have started, so replies and resume-by-thread
  work unchanged.
- **Proposed "Plan as a goal"** on an item, for work that needs building:
  calls the existing `CreateGoal` with `source_work_item_id`, the item's
  `app_id` (once section 5 exists) and its crew, using builder phases or a
  single bot task. The board already links back. The item page lists goals
  whose `source_work_item_id` is this item, which needs a `ListGoals`
  filter.
- The pages are renamed: **Work items** becomes **Inbox**, and **Work**
  becomes **Board** (decided, ADR 0021 decision 18). Each links to the
  other for the same app or crew.

### 8. A triage bot that hands each item to the right bot

Brett: "A triage bot should assess tickets and assign to proper bot."

- **Where it sits.** Rules still come first. An item a rule claims goes
  straight to that rule's bot. The triage bot is the integration's
  **default bot**, so it gets everything no rule claims
  (`consumer.go:159-177`, unchanged). A person can also choose it with
  **Start with bot** (section 2). Triage is an ordinary bot with one more
  tool, not a new kind of routing.
- **The tool.** `work_item_handoff` in `mcptools/workitems.go`, registered
  next to the reply tool. Input: `to` (a bot name, or empty for "a person
  should decide"), `reason` (required, shown to people), and optionally
  `ignore: true`, which marks the item ignored in Workbench with the
  reason; Triage never closes the GitLab issue (decided, ADR 0021 decision
  13). Like the reply tool, the session picks the item
  (`WorkItemForSession`). The tool calls `Consumer.Direct(action =
  handoff)`, which means `Tools` gains an `Ingest` field.
- **What it may do.** Each rule below is checked on the server, not left
  to the prompt:
  - Only the item currently held by the calling bot
    (`item.Bot == caller && item.CrewID == caller.CrewID`, as the reply
    tool checks).
  - Only to a bot in the **same crew** that is **active**. Draft, paused,
    retired or unknown targets are refused, and the error names them.
  - Only bots whose definition allows handoff: a new `spec.handoff: true`
    flag, set by the triage template. A plain bot cannot pass work along.
  - **Hop limit: one.** An item can be handed off once (decided, ADR 0021
    decision 12). The server refuses a handoff when the item already has a
    `routing_decision` whose rule starts `handoff:`, and refuses one from a
    bot without `spec.handoff`, so only Triage hands off and the bot it
    hands to cannot hand on. A bot cannot hand to itself. This rules out
    ping-pong without a new column. A worker that is stuck leaves the item
    waiting for a person, as below.
  - Handing off ends the triage bot's hold. Its later calls to
    `work_item_handoff` or `workbench_reply_to_work_item` on the item are
    refused.
- **How it shows on the item.** `Direct` writes a `routing_decision` with
  `rule = "handoff:<triage bot>"`, `bot = <target>`, and the triage bot's
  `reason`. The item page already lists decisions and reasons
  (`WorkItemDetailPage.tsx:164-195`), so this shows as "Routed to
  fix-bot: looks like a regression in the export job (rule
  handoff:triage)". The audit trail gets a new `work_item.handed_off`
  event, with actor `bot:<triage id>` and on-behalf-of the bot owner or
  `directed_by`, followed by the usual `work_item.started` for the target.
  The target starts a **new** session of its own and is not given the
  triage session.
- **On the GitLab issue.** Triage posts one short comment per handoff
  ("handed to Implementer, because ..."), through write-back. Each
  integration has a switch to turn these comments off (decided, ADR 0021
  decision 15).
- **Label filter.** An integration may keep one "only issues with these
  labels" filter, set by the crew's maintainers and stored in the database.
  Items without a matching label are stored but not routed. Routing rules
  stay in Git (decided, ADR 0021 decision 17).
- **When it can't decide.** Calling it with `to` empty (or ending the
  session without calling it) leaves the item **waiting for a person**.
  The status goes back to `unrouted`, the crew is kept, the bot is
  cleared, and the decision reason is the triage bot's own ("can't tell
  whether this is docs or code; needs a person"). The item's "Why it is
  waiting" box (section 1) shows that reason, with Start/Assign. A
  triage run that finishes without a handoff is noticed when its
  `bot_run` finishes. The crew's maintainers are told, through the usual
  notifications. There is no fallback bot (decided, ADR 0021 decision 14).
  Waiting for a person spends nothing.
- **Later events in the thread** go to the bot that holds the item, not
  back to triage. Before routing a new item, the consumer checks whether
  the thread's latest item was handed off. If it was, it routes to that
  bot with `rule = "thread:<item id>"` and resumes only that bot's own
  session. This also fixes the cross-bot resume described above.
- **Budget.** Triage spends from the crew's budget like any bot. The
  template sets a smaller model and a short prompt ("read, decide, hand
  off, reply at most once"). The readiness check (section 3) adds
  `crew.budget_spent` for triage as well. One import of 20 issues means 20
  short triage sessions plus whatever the targets do, and the import
  confirmation says so.
- **The template** (step 7): "Triage", with `spec.handoff: true`, the
  `work_item_handoff`, `workbench_reply_to_work_item` and `memory_recall`
  grants, and a goal saying how it describes the crew's other bots. The
  prompt includes each active bot's name and goal, generated when the
  session starts so it is never stale. This is a new template. The
  existing ticket-triager seed is suggest-only, and changing that is a
  decision, not a fix.

### 9. People create goals directly

Brett: "A user should also be able to create Goals directly."

- **"New goal" on the Work board.** It takes a title, a description, and
  the board's current scope (app or crew) prefilled. Options: "Plan it
  with the builder" (builder phases), or one task for a chosen active bot
  in the crew, or start empty and add tasks later. Auto-start is off by
  default. This calls the existing `CreateGoal`, so no server change is
  needed for the first version.
- **Who may create.** The same rules `CreateGoal` already applies: an
  app's goals by its owner, a crew's goals by its members (and platform
  engineers), and personal goals by anyone. A linked app (section 5) is
  owned by its crew, with one named contact (decided, ADR 0021 decision 9),
  so its goals follow the crew rule.
- **From chat.** Extend `work_plan` instead of adding a second create
  tool. Add `crewId`, accept an app name as well as an ID, and say in the
  tool description that it is how a person's request becomes a goal. The
  same checks apply as in `CreateGoal` (crew membership is checked against
  the requester, `c.CreatorID`).
- **Plan as a goal** (section 7, step 11) becomes the same form, opened
  from a work item, with `source_work_item_id`, the item's crew and app
  prefilled. The board then links back to the item.

### What stays the same

- Routing rules stay in Git and reviewed (ADR 0009). The in-app controls
  are the integration's default bot and the per-item actions. A read-only
  **Routing** page (rules, version, and "which rule would take this item")
  is in the build order. Editing rules in the app is not.
- Bots stay drafts until a person activates them (ADR 0010).

## Build order

Each step is about one PR. ADR 0021 folds these steps into its phases:
steps 1, 2 and 4–8 in phase 1, steps 3 and 10 in phase 2, and steps 9 and
11–13 in phase 5 (read tools by app name wait for step 9). "After" says what a person can do once it lands.

1. **Honest reasons.** Add the integration fallback's reason, expose
   `integration_id` on `WorkItem`, add the item page "Why it is waiting"
   box, link the import result to the integration's items, and warn on
   import when there is no default bot. *After:* Brett sees "integration
   has no default bot" on each of the 20 items and can reach the fix in one
   click. No dependencies.
2. **Safer default-bot picker.** Show each bot's status in the picker,
   reject an inactive default bot with "activate it first", and offer
   "Activate" inline when the person owns the bot. *After:* a default bot
   that cannot run can no longer be chosen without warning. No
   dependencies.
3. **New goal on the Work board.** A form over the existing `CreateGoal`,
   scoped to the board's app or crew, with builder phases, one bot task,
   or an empty goal. Permissions are the ones `CreateGoal` already checks.
   *After:* Brett creates a goal for an app or a crew from the board
   without starting a chat. No dependencies (web only).
4. **Start / Assign / Ignore on one item.** `Consumer.Direct`, three RPCs,
   buttons for crew members, and audit events. *After:* a crew member
   starts any waiting item with an active bot from the item page. Depends
   on 2 for the active-only picker (or ships its own filter).
5. **Bulk actions.** Multi-select on Work items for maintainers, plus
   "Start all waiting items from this integration", 5 sessions at a time. *After:* the 20 imported issues start in
   one action. Depends on 4.
6. **Readiness checklist.** The `GetReadiness` RPC and panels on the
   integration, crew and bot pages. The item page reuses it from step 1.
   The `bot.agent_missing` check needs a kagent Agent lookup. *After:*
   every page says what is blocking and how to fix it. Depends on 1.
7. **New bot from a template.** Template picker over `CreateBot`, a Tools
   picker from crew grants, and the Triggers text box replaced by the
   computed "Takes work from" line. Templates: triage (with
   `spec.handoff: true`, though it can't hand off until step 8), fix,
   docs, CI watcher, MR reviewer, dependency maintainer, on-call.
   *After:* a working bot is a form, not a YAML paste. No hard dependency.
   Best after 6, so the checklist can link to it.
8. **Triage hands off.** The `work_item_handoff` tool, `Direct(handoff)`
   with the same-crew, active-only, `spec.handoff` and one-hop checks,
   the `work_item.handed_off` audit event, the "waiting for a person" path
   (maintainers told), ignore with a reason, the per-handoff GitLab comment
   and its switch, and thread stickiness (later events go to the bot that holds the item).
   Triage gets the crew's active bots in its prompt. *After:* Brett sets
   the triage bot as the integration's default. Each new or imported
   issue is assessed and passed to the right bot, or left waiting with
   the triage bot's reason. Depends on 4 (`Direct`) and 7 (template).
9. **Link a project as an app.** The migration (`app.origin`,
   `integration.app_id`, `work_item.app_id` + backfill), `registry.Link`,
   "Link a project" and "Make this an app", and the app Inbox tab.
   *After:* workbench-sample appears in Apps with its 20 issues as its
   inbox. Depends on 1 for the `integration_id` plumbing.
10. **Chat tools.** `workbench_list_apps`, `work_items_list`, `work_board`
    by name with a better error, `work_plan` with `crewId` and app names,
    then `work_item_start` and `work_item_ignore`. *After:* "what's open
    on workbench-sample?", "start the triage bot on #12" and "make a goal
    for the E2E crew to fix flaky tests" all work in chat. Read tools
    depend on 9. Action tools depend on 4. `work_plan` changes have no
    dependency.
11. **Plan as a goal.** The step 3 form opened from a work item with
    `source_work_item_id` prefilled, a `ListGoals` filter by source item,
    and cross-links between Inbox and Board. *After:* a ticket that needs
    building becomes a tracked goal on the app's board, and the item shows
    its progress. Depends on 3, and on 9 for `app_id`.
12. **Read-only Routing page** with a dry run for one item. It shows
    handoffs as well as rules. *After:* people can see which rule, default
    or triage bot would take an item, without reading YAML. Depends on 8
    only for showing handoffs.
13. **One guided setup.** Connect project → crew → triage bot and worker
    bots from templates → triage as default → import, with the checklist
    as its last screen. This combines 2, 6, 7, 8 and 9. *After:* the setup
    takes one sitting from one entry point.

### What Brett can do today, with no code

Open the integration → **Edit** → choose a default bot. First make
`e2e-triage-bot` work: set a real kagent Agent in its definition, check
that the crew has tool grants and is provisioned, then **Activate** it. A
platform engineer then replays each of the 20 items. Running the import
again will not route them, because they already exist. Today the bot can
only comment on the issues. It cannot pass them to another bot until step
8 lands.

## Open questions for Brett

All twelve were answered on 11 Dec 2026, as decisions 7–18 of ADR 0021.

1. **Who may start bots on a crew's items:** maintainers only, or any crew
   member? Every start spends the crew's budget.
   *Decided (ADR 0021 decision 7):* any crew member for one item,
   maintainers for bulk.
2. **Should starting from chat** ask for a confirmation card each time,
   once per conversation, or never?
   *Decided (ADR 0021 decision 8):* the goal card confirms goals; a bot
   start from chat asks once per conversation; bulk always asks.
3. **Linked apps' owner:** one person (as today), or the crew? `work_board`
   and `CreateGoal` check `app.owner_id` (`mcptools.go:112`,
   `api/work.go:138-141`), so crew-owned apps would change those checks.
   That also decides who may create goals for a linked app.
   *Decided (ADR 0021 decision 9):* the crew owns it, with one named
   contact.
4. **Should a linked app be able to deploy** through Workbench (preview,
   promotion) later, or stay an inbox and a board only?
   *Decided (ADR 0021 decision 10):* not yet: inbox and board only.
5. **Import with triage as default:** triage every imported issue at once,
   or in batches (for example, five sessions at a time)? Your request means
   imports should start triage automatically. The open part is how fast.
   *Decided (ADR 0021 decision 11):* automatically, 5 sessions at a time,
   count shown first.
6. **Hop limit:** is two handoffs per item right, or should triage → worker
   be the only hop allowed (workers may not hand on)?
   *Decided (ADR 0021 decision 12):* one handoff per item; only Triage
   hands off.
7. **May triage ignore or close items**, or only assign them and leave
   them waiting? Ignoring is cheaper. Closing changes GitLab, and the
   ticket-triager seed currently forbids it.
   *Decided (ADR 0021 decision 13):* Triage may mark items ignored in
   Workbench with a reason, and never closes GitLab issues.
8. **When triage can't decide:** always wait for a person (as proposed),
   or go to a named fallback bot set on the integration?
   *Decided (ADR 0021 decision 14):* wait for a person, and tell the crew's
   maintainers.
9. **Triage's reply on the issue:** should it post a public "handed to X
   because ..." comment in GitLab, or record the reason only in
   Workbench?
   *Decided (ADR 0021 decision 15):* one short comment per handoff,
   switchable per integration.
10. **Triggers:** drop the field from the bot definition, or give it a
    meaning (for example, the integrations it is default for, or the
    bots a triage bot may hand to)?
    *Decided (ADR 0021 decision 16):* drop the Triggers box and show the
    computed "Takes work from" line.
11. **Per-integration filters** (for example, "only issues labelled
    `bot`") kept in the database and set by crew maintainers: acceptable
    next to Git-reviewed rules, or does triage make them unnecessary?
    *Decided (ADR 0021 decision 17):* one label filter per integration, set
    by maintainers.
12. **Naming:** do "Inbox" and "Board" read better than "Work items" and
    "Work"?
    *Decided (ADR 0021 decision 18):* yes: Inbox and Board.

## Consequences

- Most of the friction goes away without loosening a control. Rules stay
  reviewed, bots stay drafts until activated, and the new actions are
  audited and limited to the item's crew (bulk to its maintainers).
- `work_item` gets one column and `app` gets one. Apps are no longer always
  built by Workbench, so code that assumes a scaffold or builder session
  has to check `origin`.
- Bots can now move work between themselves. That is limited to the same
  crew, active bots, bots marked for handoff (Triage), and one hop, and the
  hop is a routing decision that people can read.
- The chat gets its first tools that act on work items as the requester.
  They need the same permission checks as the UI, tested on both paths.
