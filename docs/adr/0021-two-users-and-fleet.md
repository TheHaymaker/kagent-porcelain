# ADR 0021: Two users, one goal, one fleet

Status: accepted by Brett, 11 Dec 2026. All 18 decisions below are agreed.
Phases 0 to 6 of the build plan,
[docs/plan/two-users-build.md](../plan/two-users-build.md), were built and
deployed to the test project between 11 and 15 Dec 2026; what is built and
what is still open is in [docs/status.md](../status.md). That plan's own
status column has not been kept up and still reads "todo" for most of
what is built.

Workbench should have one spine, the goal, with two front doors: chat for
people who aren't engineers (makers), and the issue tracker, IDE and CLI
for engineers. One opinionated fleet of agents, bots and skills serves
both. Draft PR #9 (ADR 0020) becomes the plumbing for the engineer's front
door.

## At a glance

```mermaid
flowchart LR
  subgraph Doors["Two front doors"]
    M["Makers<br/>chat · Concierge goal card"]
    E["Engineers<br/>GitLab · /mcp · wb<br/>Triage"]
  end
  G["One goal<br/>deliverables · tasks<br/>independent checks · one board"]
  F["The fleet<br/>agents · bots · skills"]
  subgraph Results["What comes out"]
    A[App]
    R[Report]
    C["Connector<br/>(MCP server)"]
    CH["Change<br/>(draft MR)"]
  end
  P["People decide<br/>approve deploys · merge MRs<br/>promote to production"]
  M --> G
  E --> G
  G --> F
  F --> A & R & C & CH
  A & R & C & CH --> P
```

Whichever door a request comes through, it becomes a goal on one board,
the fleet builds it, an independent check finishes each task, and people
keep the final say.

## Context: where Workbench stands today

Each fact below was checked against the code on this branch (on top of
`948cb0e`). Where the first draft of this design said something the code
does not bear out, the row says what is actually true.

| Area | Works today | Missing for the two users |
| --- | --- | --- |
| Maker front door | Home asks "What do you want to build?" (`web/src/pages/HomePage.tsx:65`) and starts the deployment's default agent, the builder (`deploy/gcp/up.sh:847`). The builder plans with the requester, builds in phases with a tester and reviewer, deploys an approved preview, and requests production. | No intake step that decides what to make; the builder is the only agent a maker can talk to. |
| What a maker can get | Apps from three scaffolds (`scaffolds/*/scaffold.yaml`): `python-fastapi-cloudrun` (server-rendered forms), `node-react-cloudrun` (React + Express) and `streamlit-bigquery` (Streamlit over BigQuery). | No MCP server scaffold. No report answered in chat: the A2UI catalogue has Text, Column, Row, Card, Divider, Link, Button, ApprovalCard, Progress, DeployPreview, AppCard and CostSummary, and no table or chart (`catalogue/catalog.json:39`). No result by email, though one home page suggestion is "A weekly summary of overdue invoices, emailed to me" (`HomePage.tsx:18`). Email does exist for notices (`server/internal/notify/notify.go:151-177`), but a finished run's notice only says "Open the conversation to see the result" (`server/internal/approval/approval.go:322`). Scheduled runs exist too (`/schedules`, `server/internal/schedule`), so a scheduled report builds on them. |
| Goals and the board | `work_goal` and `work_task` (`server/migrations/000003_work_ledger.sql:10-66`) and the `/work` board. A task's own report never finishes it: it waits in `awaiting_verification` until an independent check passes (`server/internal/ledger/ledger.go:549-617`). A task created with check `none` is signed off by the person the goal is for (`ledger.go:657-670`). | The web never calls `CreateGoal` (only the generated client has it). `work_plan` has no crew field, and it names an app only by ID, never by name (`server/internal/mcptools/ledger.go:74-82, 128-138`; `mcptools.go:107-116`). |
| Engineer front door | GitLab and Jira integrations, GitLab issue import, routing rules in Git, work items, write-back (`server/internal/writeback`), public `/mcp` and the `wb` CLI (`docs/cli.md`). | Items wait with no honest reason, no Start or Assign, no triage handoff, and an existing repo can't be an app (all in PR #9). Also: public `/mcp` serves only kagent's tools (`list_agents`, `invoke_agent`, `list_sessions`, sandboxes). Workbench's own tools refuse a person's token (ADR 0005, amendment of 3 Dec 2026; `mcptools.go:99-104`). So "list items, start a bot, create a goal" from an editor needs new tools. `wb call` can already reach any `workbench.v1` method, `CreateGoal` included. |
| Bots | Five seed bots (`agents/bots/seeds/`): CI watcher, MR reviewer, dependency maintainer, ticket triager and on-call investigator. The ticket triager is suggest-only ("Suggest only; never assign or close", `ticket-triager.bot.yaml:8-11`) and works on Jira, not GitLab. | No bot writes a fix for an issue. The CI watcher can propose a fix branch for a red pipeline, and the dependency maintainer opens MRs, but nothing takes an issue to a change. Bots are pasted as YAML. On the live Workbench only one bot exists, still a draft (ADR 0020). The MR-review tools the seeds grant (`gitlab_list_merge_requests`, `gitlab_get_merge_request`, `gitlab_comment_merge_request`) are marked "assumed" and gitlab-mcp does not have them yet (`agents/bots/agenttemplates.yaml:12-14, 72-74`). |
| Shared parts | Library, lessons promoted to skills, crews with budgets, approvals, audit chain. | Usage reads $0. The deployed builder, its helpers and all five bot templates use the `workbench-gemini` ModelConfig, which calls Vertex AI directly (`deploy/agents/builder-gemini.yaml.tmpl:24-74`, `agents/bots/agenttemplates.yaml:27`), and only calls through the model gateway are metered (`up.sh:1100-1121`). No ModelConfig uses a crew's gateway key (`crew-<slug>/litellm-key`). Even when spend is metered, a crew budget only notifies its maintainers (`server/internal/usage/usage.go:74-125`); nothing stops a run. Crew budgets can't stop runaway bots until both are fixed. |

A few more facts that shape the design:

- **Skills reach only the Claude-harness pack.** The six skills
  (`agents/skills/skills/`) are bound in `agents/agenttemplates.yaml:104-113`.
  The builder that `up.sh` deploys runs on kagent's default harness and has
  no skills (`deploy/agents/builder-gemini.yaml.tmpl:4-9`).
- **The Verifier is defined, not deployed.** `agents/verifier.yaml`
  defines it, and `up.sh` deploys browser-mcp and the `wb-verifier`
  account but not the Verifier Agent. Its screenshots are referenced by
  `sha256:` and stored nowhere a browser can load them (`docs/status.md:193`).
- **The Concierge needs no new subagent level.** ADR 0006 held the
  Concierge back because the builder already uses the one level of Shared
  subagents (`0006-agent-roster.md:75`). The Concierge starts task sessions
  through the ledger over A2A instead (`docs/status.md:206-208`), so this
  limit does not apply.
- **The Data steward** is a row in ADR 0006's "rest of the roster"
  (`0006-agent-roster.md:77`): a reviewer variant with BigQuery schema
  tools, plus a policy for what "personal" means. Neither exists.
- **"Ask an engineer" is requirement 35** of the Kiro Crew addendum
  ("Hand an app to an engineering crew"). It is tracked in
  `docs/status.md:137, 192`, not in `docs/prd.md`, which lists 1–23.
- **Bots can never deploy at all.** `internal/bot` refuses any tool grant
  matching merge, approve, promote, deploy, IAM, grant, revoke or delete
  (`server/internal/bot/definition.go:314-327, 418-419`). That covers
  merging, approving and production deploys, and it also rules out a bot
  deploying a preview.
- **gitlab-mcp works inside one group** (`tools/internal/gitlab/gitlab.go:30-32,
  129-141`). A linked repo outside that group can't be changed by bots
  until the group setting or the token's reach changes.

## Decision

### Design principles

1. **One spine: the goal.** A sentence in chat, a GitLab issue, a
   scheduled ask and a button on the board all become a goal with
   deliverables, a plan of tasks and an independent check. Both users see
   the same board, in different words.
2. **Two front doors, one engine.** Makers come in through chat and never
   need to learn crews, bots or routing. Engineers come in through GitLab,
   their IDE (`/mcp`) and `wb`, and never need to open the chat.
3. **Name the thing they get.** Every goal ends in a deliverable of a known
   type: app, report, connector (an MCP server), or change (a merge request
   on an existing repo). Each type has a golden path, a builder, a check
   and a home page.
4. **Opinionated by default, adjustable later.** A new person or crew
   starts with a working fleet from a preset. Nobody writes YAML or picks
   models to get their first result.
5. **Autonomy is a dial, and the top stays human.** Bots move from suggest
   to draft to ready-for-review. No bot merges, approves or deploys to
   production.
6. **Every wait says why and offers the fix.** PR #9's honest reasons and
   readiness checks apply to makers too.

### The maker's journeys

**M0. Say what you want, get a goal back.** Home asks "What do you want to
get done?" with chips for app, report and connector. The Concierge asks at
most three questions, then shows a goal card: the outcome in their words,
the deliverables, who sees the result, the data it touches, and what needs
an approval. Start creates the goal (`work_plan`) and one task session per
deliverable, and the chat shows the goal's board inline. "How's it going?"
is answered from the board.

**M1. Goal to a finished app.** Today's builder flow: planner, phased
build, tester, reviewer, preview, then the Verifier walks the "You can
try" steps and a Try it card appears. Production needs an approver who
isn't the maker. The app lands on the Made page with its URL, owner, cost
and Change something.

**M2. Goal to a report.**
1. An answer now: the Analyst runs read-only BigQuery and replies with a
   table or chart card. This needs Table and Chart components.
2. The same answer every week: the saved query and card become a
   scheduled report (on kagent scheduled runs), delivered in Workbench and
   Teams, by email later.
3. A dashboard: handed to the App builder with the Streamlit scaffold.

Personal data gets a Data steward check before it is shared.

**M3. Goal to a connector (MCP server).** The Connector builder copies a
new MCP server scaffold, one tool per described action, read-only unless
asked. Credentials go in through a secure form that stores a crew secret,
never through chat. The tester calls each tool against a test copy and
shows real results. Deploying into the crew namespace (the in-app MCP
deploy plan, ADR 0018) needs an approver. The connector then appears in
the Library with a who-may-use choice: own chats, crew bots, or everyone
after platform review.

**M4. All of the above.** One goal, several deliverables in dependency
order, one board lane each, each ending in a Try it card.

**M5. After launch.** Change something reopens the goal chat. The
Maintainer bot updates dependencies. Ask an engineer hands the app, repo
and history to an engineering crew as a linked app with an inbox
(requirement 35).

### The engineer's journeys

**E1. Set up a factory in one sitting.** Link a GitLab project (a linked
app with an inbox, PR #9 step 9, which imports open issues). Pick the
"Software factory" preset: Triage as the integration's default bot, plus
Implementer, MR reviewer, CI watcher and Dependency maintainer, with tool
grants. Check the readiness checklist (PR #9 step 6). Start sends the
imported issues to Triage in batches, showing the count first.

**E2. Issue to merged change.** An issue arrives (webhook, import, or the
`workbench` label). Triage may ask one clarifying question. It then hands
the issue to the right bot with a one-line reason on the issue, or leaves
it for a person. The Implementer does small work as a task and big work as
a goal, on a branch, opening a draft MR that links the issue. Checks: the
tester via `build_run_checks`, the MR reviewer against crew lessons, and
the Verifier on previews (built apps only: bots can't deploy, and linked
apps don't deploy through Workbench, decision 10). The CI watcher fixes red
pipelines on that MR at most twice. A person merges. Review lessons flow
back into crew skills.

**E3. Editor and CLI.** `/mcp` from Claude Code or any MCP client (list
items, start a bot, create a goal, read the board) and `wb`, acting as the
engineer and audited with the surface. These person-facing tools are new
work (see Context).

**E4. Keep the lights on.** The CI watcher on the default branch, the
Dependency maintainer weekly, and the On-call investigator on alerts with
handovers. Each spends from the crew budget, and the crew page shows spend
per bot. `usage_record` already stores `bot_id`; nothing shows it yet.

**E5. Meet the maker.** Ask an engineer lands a maker's app in an
engineering crew with its goal history. Engineers publish connectors and
skills to the Library, and the Concierge offers them.

### The starting fleet

**Agents**

| Agent | State | Role |
| --- | --- | --- |
| Concierge | New | Default chat agent. Goal card, one task session per deliverable, answers from the board. |
| App builder | Exists as the builder, with planner, tester and reviewer helpers | Builds apps from scaffolds. |
| Analyst | New | Read-only bigquery-mcp; table and chart cards; scheduled reports; hands dashboards to the App builder. |
| Connector builder | New | Needs the MCP scaffold and in-app MCP deploy. |
| Verifier | Defined (`agents/verifier.yaml`), not deployed; evidence storage not built | Walks "You can try" on the preview. |
| Reviewer | Exists as a helper; also a standalone check task in the ledger | Reviews changes. |
| Data steward | Listed in ADR 0006's roster, not designed or built | Checks personal data before sharing. |

**Crew bots**

| Bot | State | Role |
| --- | --- | --- |
| Triage | New template (ADR 0020 section 8) | The integration's default bot, and the only bot allowed to hand off. |
| Implementer | New, the "fix" template in ADR 0020 | Draft MR linked to the issue; big work as a goal. |
| Docs writer | New, the "docs" template | Documentation changes. |
| MR reviewer | Exists (seed) | Reviews; never approves. Needs gitlab-mcp's MR tools. |
| CI watcher | Exists (seed) | Classifies and fixes red pipelines. |
| Dependency maintainer | Exists (seed), never run | Weekly dependency MRs. |
| On-call investigator | Exists (seed) | Read-only investigation and handovers. |

The old ticket-triager retires once Triage can hand off.

**Skills.** Existing: `building-internal-apps`, `using-scaffolds` (add the
MCP scaffold), `deploying-previews`, `requesting-production`,
`emitting-components` (add Table, Chart and the goal card) and
`working-with-bigquery-data`. New: `shaping-a-goal`, `building-reports`,
`building-mcp-servers`, `triaging-work`, `writing-merge-requests`,
`handing-off-to-engineers` and `explaining-in-plain-words`. Each crew also
grows its own conventions from lessons. Skills only reach agents that bind
them, so agents on the default harness need a way to receive them; the
plan covers this.

### Presets and the autonomy dial

**Maker workspace** (every signed-in person, automatic): Concierge, App
builder, Analyst, Connector builder, Verifier, Reviewer, Data steward and a
Maintainer schedule. Paid from a personal budget until shared with a crew.

**Software factory** (a crew, through guided setup): Triage (the
integration's default), Implementer, Docs writer, MR reviewer, CI watcher
and Dependency maintainer; On-call if an alert source is connected; tool
grants for GitLab, build checks and crew lessons.

**Autonomy dial** per code-changing bot, with a crew ceiling:

- **Suggest**: comment only. The default for the Docs writer on a new crew.
- **Draft**: its own branch and a draft MR. The default for the
  Implementer, CI watcher and Dependency maintainer.
- **Ready**: marks its MR ready once checks pass. Off until a crew turns
  it on for one bot.

Merging, approving and production deploys are not on the dial.
`internal/bot` already refuses those tools to every bot
(`definition.go:314-327`). The dial is enforced the same way, through tool
grants checked on the server: Suggest grants no commit or MR tools, Draft
grants MR creation that always opens drafts, and Ready adds a mark-ready
tool, which gitlab-mcp does not have yet.

### How PR #9 fits

| ADR 0020 section | Here |
| --- | --- |
| 1, 3: honest reasons and readiness | Also shown on a maker's goal card. |
| 2: Start, Assign, Ignore | No change (who may act: decision 7). |
| 4: bots from templates | Templates become the preset's bots. The Triggers box goes (decision 16). |
| 5: linked apps with an inbox | The Apps page becomes Made, listing apps, reports and connectors. |
| 6: chat tools for work items | On the Concierge too. |
| 7: plan as a goal | No change. |
| 8: triage handoff | One hop only (decision 12). |
| 9: people create goals | No change. |
| Step 13: guided setup | Becomes E1, with a preset picker. |

### Screens

The screen designs are in the canvas "Workbench screens for makers and
engineers". It covers six screens: New goal, Goal in chat (with the
Report card and Try it card), Made, Set up a software factory, Inbox, and
Bot detail for the Implementer. It also covers the nav renames. It uses
the existing `web/src/styles/tokens.css` and `AppShell` layout. The build
plan maps each screen to its phase and lists the components it needs.

### Decisions (all agreed by Brett, 11 Dec 2026)

1. The Concierge replaces the builder as the default chat agent; the
   builder becomes one of its workers.
2. Makers can build connectors: read-only by default, deploy needs an
   approver, an organisation-wide listing needs platform review.
3. Scheduled reports go to Workbench and Teams first, email later.
4. The maker owns what they build, paid from a small personal budget,
   until it is shared with a crew.
5. The Implementer defaults to draft MRs; a crew turns on Ready per bot.
6. The Apps page is renamed Made, with a type chip per row.
7. (ADR 0020 Q1) Any crew member may start a bot on one item;
   maintainers for bulk.
8. (Q2) The goal card is the confirmation for goals. A bot start from
   chat asks once per conversation. Bulk always asks.
9. (Q3) A linked app is owned by the crew, with one named contact.
10. (Q4) Linked apps don't deploy through Workbench yet: inbox and board
    only.
11. (Q5) Import triage starts automatically, 5 sessions at a time, with
    the count shown first.
12. (Q6) One handoff per item; only Triage hands off.
13. (Q7) Triage may mark items ignored in Workbench with a reason; it
    never closes GitLab issues.
14. (Q8) When Triage can't decide, the item waits for a person and the
    crew's maintainers are told.
15. (Q9) Triage posts one short comment per handoff on the GitLab issue,
    switchable per integration.
16. (Q10) Drop the bot Triggers box; show the computed "Takes work from"
    line.
17. (Q11) One "only issues with these labels" filter per integration, set
    by maintainers.
18. (Q12) Rename Work items and Work to Inbox and Board.

## Build order

0. **Spend is real.** Route every agent through the model gateway
   (ADR 0019, on `feature/in-app-agents` until merged), give bots their
   crew's key, and make budgets stop work instead of only notifying.
   *After:* Usage stops showing $0, and a runaway bot stops at its budget.
1. **Factory basics.** PR #9 steps 1, 2 and 4–8, the Implementer and Docs
   writer templates, the autonomy dial, and gitlab-mcp's MR tools.
   *After:* a workbench-sample issue is triaged, handed to the
   Implementer, and comes back as a draft MR with checks.
2. **Goal-first chat.** The Concierge as default agent, the goal card,
   New goal on the board (PR #9 step 3), `work_plan` with crew and app
   names and the other chat tools (step 10), the board inline in chat,
   Table and Chart components, the Verifier deployed with evidence
   storage, and the Made page. *After:* a maker says what they want,
   presses Start and follows the goal in chat.
3. **Reports.** The Analyst, saved queries as scheduled reports, delivery
   in Workbench and Teams, and the Data steward check. *After:* "every
   Monday, no-shows by office" arrives as a chart card every week.
4. **Connectors.** The MCP server scaffold, the Connector builder, and
   the in-app MCP register and deploy plans. *After:* a maker's request
   ends with a working connector in the Library, used by their chat.
5. **Bridges and setup.** Linked apps (PR #9 step 9), plan as a goal
   (step 11), Ask an engineer, the read-only Routing page (step 12), guided
   setup with presets (step 13), and person-facing work tools on `/mcp`
   and in `wb`. *After:* a maker's app moves to an engineering crew in one
   action, and a new crew becomes a factory in one sitting.

Phases 2 to 4 can run in parallel with phase 1 once phase 0 is in.

The first draft cited "PR #9 steps 1 to 8" for phase 1 and "steps 3 and
10" for phase 2, so step 3 (New goal on the board) sat in both. It now
sits in phase 2 with the other goal work. The `work_plan` change is step
10, not step 3. Steps 9 and 11–13 sit in phase 5. Step 11 had no phase in
the draft.

## Found while checking the code

These are gaps or conflicts between the design and the code. Each needs
Brett's call or an extra task, and the plan carries each one.

- **Budgets don't stop anything today.** Moving agents onto the gateway
  meters spend, but crew budgets and personal limits only send a notice.
  Phase 0 adds two stops: the gateway key's own budget (LiteLLM
  `max_budget`, which ends a running session), and a check before a run
  starts.
- **Who pays for a maker's conversation.** The gateway learns the person
  from the key, or from a session hint that the caller adds. A shared key
  for the builder names no person, and kagent's default harness may not
  send a session hint. If it doesn't, calls are refused for attribution
  (`server/internal/hooks/hooks.go:209-225`), or need per-person keys.
  Phase 0 starts with a spike to find out.
- **Per-bot limits.** The Bot detail screen shows "spend this month vs the
  bot's limit". Only person, team and crew limits exist. Either add a
  per-bot limit (`spend_limit` subject `bot`), or show the bot's share of
  the crew budget.
- **Person-facing `/mcp` tools** (E3) were not in the draft's build order.
  They are added to phase 5.
- **Bots can't deploy previews**, so a Verifier check on an Implementer's
  change only works for built apps, where the builder deploys the preview.
- **gitlab-mcp's single group** limits which linked repos bots can change.

## Consequences

- Makers and engineers share one data model (goals, tasks, checks) and
  one board. The UI speaks to each in their own words.
- The default chat agent changes. Existing conversations with the builder
  keep working, and new ones start with the Concierge.
- Every agent's spend is metered and bounded, so bots can be left running
  on a crew's issues without a surprise bill.
- New A2UI components (goal card, board card, Table, Chart, Try it card)
  join the catalogue. CI keeps the server's copy in step
  (`.github/workflows/ci.yaml:37-38`).
- Linked apps (crew-owned, decision 9) change the ownership checks that
  `work_board` and `CreateGoal` make today against `app.owner_id`.
- The ticket-triager seed retires, and the remaining seeds become
  templates in a preset.
