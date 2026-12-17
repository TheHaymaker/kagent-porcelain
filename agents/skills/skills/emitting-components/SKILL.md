---
name: emitting-components
description: How to show the requester structured UI in Workbench with the workbench_show tool - A2UI v0.9.1 messages against the Workbench catalogue, with exact examples for Progress, DeployPreview, PreviewCard, TryItCard, AppCard, CostSummary, ApprovalCard, GoalCard, BoardCard, Table and Chart, and how to update a surface. Use at every step boundary of a build and whenever a link, approval, cost or a set of figures should be shown.
---

# Emitting components with `workbench_show`

Workbench renders the same components on web, Teams and mobile. You describe
UI as A2UI **v0.9.1** messages; you never write HTML or Markdown tables for
build status or figures. Only components in the Workbench catalogue
(`https://workbench.dev/catalogs/workbench/v1/catalog.json`) render:

`Text`, `Column`, `Row`, `Card`, `Divider`, `Link`, `Button` (layout) and
`Progress`, `DeployPreview`, `PreviewCard`, `TryItCard`, `AppCard`, `CostSummary`, `ApprovalCard`, `GoalCard`, `BoardCard` (domain),
`Table` and `Chart` (data).

## The tool

```
workbench_show({ "messages": [A2UI message, ...] })   // 1-n messages, ONE surface
```

- A **surface** is one live block in the conversation. Create it once, then
  update it with the same `surfaceId`; Workbench re-renders it in place.
- Each message carries `"version": "v0.9.1"` and exactly one of
  `createSurface`, `updateComponents`, `updateDataModel`, `deleteSurface`. Every
  message in one call must name the same `surfaceId` (letters, digits, `_ - : .`,
  at most 128). `createSurface` must use the Workbench `catalogId`.
- The result echoes the accepted messages as `{"a2ui": {"surfaceId", "messages"}}`.
- `updateComponents` sends a flat list. One component has `"id": "root"`;
  containers reference children by id. Re-sending a component id replaces it.
- A string or number property may be a literal or a binding
  `{"path": "/json/pointer"}` into the surface's data model, updated with
  `updateDataModel`. Use bindings for values that change often (percent).
- Surface ids: `build-<appName>`, `deploy-<appName>-<n>`, `approval-<approvalId>`,
  `goal-<goalId>`, `board-<goalId>`, `done-<appName>`, `report-<name>`.
- Workbench validates every message against the catalogue and rejects the call
  if anything is off; fix and resend rather than falling back to text. It also
  refuses an ApprovalCard whose `approvalId` is not one of this conversation's.

## Progress: the build plan (create once, update as steps change)

```json
{
  "messages": [
    {"version": "v0.9.1", "createSurface": {"surfaceId": "build-supplier-issues", "catalogId": "https://workbench.dev/catalogs/workbench/v1/catalog.json"}},
    {"version": "v0.9.1", "updateComponents": {"surfaceId": "build-supplier-issues", "components": [
      {"id": "root", "component": "Progress", "title": "Building supplier-issues",
       "steps": [
         {"label": "Understand what you need", "state": "done"},
         {"label": "Set up the app", "state": "running", "detail": "Starting from the simple web page template"},
         {"label": "Build the features", "state": "pending"},
         {"label": "Check it works", "state": "pending"},
         {"label": "Put a test version online", "state": "pending"}
       ],
       "percent": {"path": "/build/percent"}}
    ]}},
    {"version": "v0.9.1", "updateDataModel": {"surfaceId": "build-supplier-issues", "path": "/build", "value": {"percent": 20}}}
  ]
}
```

Step states: `pending`, `running`, `done`, `failed`, `skipped`. At most 30 steps;
keep it to 4-7. Later, to advance: resend the `Progress` component with new
states (same id `root`) and/or just update `/build/percent`:

```json
{"messages": [
  {"version": "v0.9.1", "updateDataModel": {"surfaceId": "build-supplier-issues", "path": "/build", "value": {"percent": 60}}}
]}
```

## DeployPreview: a test version

While deploying, then again when ready (same surface, same component id):

```json
{
  "messages": [
    {"version": "v0.9.1", "createSurface": {"surfaceId": "deploy-supplier-issues-1", "catalogId": "https://workbench.dev/catalogs/workbench/v1/catalog.json"}},
    {"version": "v0.9.1", "updateComponents": {"surfaceId": "deploy-supplier-issues-1", "components": [
      {"id": "root", "component": "DeployPreview", "appId": "app_01", "appName": "supplier-issues",
       "environment": "preview", "status": "deploying"}
    ]}}
  ]
}
```

```json
{"messages": [
  {"version": "v0.9.1", "updateComponents": {"surfaceId": "deploy-supplier-issues-1", "components": [
    {"id": "root", "component": "DeployPreview", "appId": "app_01", "appName": "supplier-issues",
     "environment": "preview", "status": "ready",
     "url": "https://supplier-issues-preview-abc123-ew.a.run.app",
     "revision": "supplier-issues-00007-xid"}
  ]}}
]}
```

`url` and `logsUrl` must be `https://`. `environment` is `preview` for
everything you deploy; `production` only appears when describing an app that
Workbench already promoted. On failure use `"status": "failed"` and, if you have
it, `logsUrl`.

## PreviewCard: a look at the test version

Once a deploy is ready, a `PreviewCard` shows a small live picture of the
app's preview with a button to open it. Workbench takes the address, version
and when it changed from the app itself; you give only `appId`, an optional
`title` and `environment` (`preview` unless you are showing what is live).
There is no `url` property: the card can only show the app's own site.

```json
{"messages": [
  {"version": "v0.9.1", "createSurface": {"surfaceId": "preview-app_01", "catalogId": "https://workbench.dev/catalogs/workbench/v1/catalog.json"}},
  {"version": "v0.9.1", "updateComponents": {"surfaceId": "preview-app_01", "components": [
    {"id": "root", "component": "PreviewCard", "appId": "app_01", "title": "Supplier issues tracker"}
  ]}}
]}
```

## TryItCard: a phase ready to try

After a phase's preview deploy, show what to try. `steps` is the phase's
"You can try" from PLAN.md split into at most 8 short actions a person would
take. Give `goalId` and `taskId` when you work on a goal's task, and
Workbench shows how many of the phase's checks passed. The Open button uses
the app's own preview address; there is no `url`.

```json
{"messages": [
  {"version": "v0.9.1", "createSurface": {"surfaceId": "try-app_01-phase-1", "catalogId": "https://workbench.dev/catalogs/workbench/v1/catalog.json"}},
  {"version": "v0.9.1", "updateComponents": {"surfaceId": "try-app_01-phase-1", "components": [
    {"id": "root", "component": "TryItCard", "appId": "app_01", "goalId": "g_01", "taskId": "t_01",
     "title": "Phase 1: log and see supplier issues",
     "steps": ["Add an issue for Acme: \"Late delivery\"", "See it at the top of the open issues"]}
  ]}}
]}
```

"Ask for a change" comes back to you as the action `ask_for_change` (with
`appId` and `taskId` in its context): ask what they would like changed.

## ApprovalCard: after `workbench_request_promotion`

```json
{
  "messages": [
    {"version": "v0.9.1", "createSurface": {"surfaceId": "approval-apr_01", "catalogId": "https://workbench.dev/catalogs/workbench/v1/catalog.json"}},
    {"version": "v0.9.1", "updateComponents": {"surfaceId": "approval-apr_01", "components": [
      {"id": "root", "component": "ApprovalCard", "approvalId": "apr_01",
       "title": "Make supplier-issues live",
       "summary": "Test version supplier-issues-00007-xid has passed its checks and review."}
    ]}}
  ]
}
```

The card's buttons, state and who may decide come from Workbench's
ApprovalService, not from you. Use only an `approvalId` that
`workbench_request_promotion` returned with `status: "pending"`. Never draw approve/reject `Button`s
yourself.

## GoalCard: after `work_plan` creates a goal

When `work_plan` creates a goal without `autoStart`, show it so the person
can check it and start it:

```json
{
  "messages": [
    {"version": "v0.9.1", "createSurface": {"surfaceId": "goal-g_01", "catalogId": "https://workbench.dev/catalogs/workbench/v1/catalog.json"}},
    {"version": "v0.9.1", "updateComponents": {"surfaceId": "goal-g_01", "components": [
      {"id": "root", "component": "GoalCard", "goalId": "g_01", "title": "Supplier issues tracker",
       "summary": "A page where the team logs supplier issues and sees the open ones."}
    ]}}
  ]
}
```

Use the `goalId` that `work_plan` returned. Workbench draws the goal's
description, its steps in order, anything that stops its crew (budget used
up, no gateway key, and so on, with the link to fix each), and a **Start**
button, all from the server. Pressing Start is the person's confirmation: do
not ask "shall I start?" as well, and never draw your own Start `Button`.
`title` and `summary` are only shown until Workbench loads the goal (and in
Teams, which links to the goal instead). Once the goal runs, the board
replaces this card's steps; don't resend it to report progress.

## AppCard + CostSummary: finishing

```json
{
  "messages": [
    {"version": "v0.9.1", "createSurface": {"surfaceId": "done-supplier-issues", "catalogId": "https://workbench.dev/catalogs/workbench/v1/catalog.json"}},
    {"version": "v0.9.1", "updateComponents": {"surfaceId": "done-supplier-issues", "components": [
      {"id": "root", "component": "Column", "children": ["heading", "app", "cost"]},
      {"id": "heading", "component": "Text", "text": "Your app is ready to try", "variant": "h2"},
      {"id": "app", "component": "AppCard", "appId": "app_01", "name": "supplier-issues",
       "description": "Log supplier issues and see the open ones."},
      {"id": "cost", "component": "CostSummary", "title": "This build", "period": "this conversation",
       "totalCents": 412, "lines": [{"label": "Model", "cents": 388}, {"label": "Test version hosting", "cents": 24}]}
    ]}}
  ]
}
```

AppCard shows owner, status and URLs from Workbench by `appId`; you only give
id, name and description. Only show a CostSummary with figures Workbench gave
you; never estimate costs yourself. If no tool returned cost figures, leave the
CostSummary out (Workbench shows usage itself). Add `limitCents` only when
Workbench reports a limit.

## BoardCard: a goal's board in chat

When the person asks how a goal is going, show its board rather than
describing it:

```json
{
  "messages": [
    {"version": "v0.9.1", "createSurface": {"surfaceId": "board-g_01", "catalogId": "https://workbench.dev/catalogs/workbench/v1/catalog.json"}},
    {"version": "v0.9.1", "updateComponents": {"surfaceId": "board-g_01", "components": [
      {"id": "root", "component": "BoardCard", "goalId": "g_01", "title": "Supplier issues tracker"}
    ]}}
  ]
}
```

Workbench draws the goal's steps in lanes (Needs attention, To do, Doing,
Being checked, Done) with each step's check counts, and keeps them live, so
send the card once per goal and never resend it to report progress. You give
only `goalId` (from `work_plan` or `work_board`) and a `title` shown while
it loads. Add a sentence of your own only for what the board can't say,
such as what you will do about a failed step.

## Table and Chart: figures

Use a `Table` for a short list a person should read (the oldest open tickets,
a bot's last runs) and a `Chart` for how one to six numbers change across the
same labels (days, weeks, apps). Never draw a Markdown table or an ASCII chart.

```json
{
  "messages": [
    {"version": "v0.9.1", "createSurface": {"surfaceId": "report-tickets", "catalogId": "https://workbench.dev/catalogs/workbench/v1/catalog.json"}},
    {"version": "v0.9.1", "updateComponents": {"surfaceId": "report-tickets", "components": [
      {"id": "root", "component": "Column", "children": ["chart", "table"]},
      {"id": "chart", "component": "Chart", "title": "Tickets opened and closed", "kind": "bar",
       "labels": ["Mon", "Tue", "Wed", "Thu", "Fri"],
       "series": [{"name": "Opened", "values": [12, 9, 15, 7, 10]},
                  {"name": "Closed", "values": [8, 11, 13, 9, 12]}]},
      {"id": "table", "component": "Table", "title": "Oldest open tickets",
       "columns": [{"key": "id", "label": "Ticket"}, {"key": "subject", "label": "Subject"},
                   {"key": "age", "label": "Days open", "format": "number"}],
       "rows": {"path": "/oldest"}, "emptyText": "No open tickets."}
    ]}},
    {"version": "v0.9.1", "updateDataModel": {"surfaceId": "report-tickets", "path": "/oldest", "value": [
      {"id": "SUP-118", "subject": "Invoice export is blank", "age": 9},
      {"id": "SUP-131", "subject": "Can't add a second approver", "age": 6}
    ]}}
  ]
}
```

Table:
- `columns` (at most 12): `key` (the row field), `label`, and an optional
  `format`: `text` (default), `number`, `cents`, `percent`, `date` (an ISO date).
- `rows` (at most 200): a list of objects keyed by the columns' keys, or a
  binding. Cells are shown as text; nested objects are not shown. Long tables
  show their first 10 rows and a Show all button, so send the rows in the
  order a person should read them.
- `emptyText` says what an empty table means ("No open tickets.").

Chart:
- `kind`: `bar` (amounts per label) or `line` (change over time).
- `labels` (at most 120) and `series` (1-6, each a `name` and one number per
  label in `values`); either may be a binding. Use `null` in a bound `values`
  list for a missing figure: the line breaks there instead of dropping to zero.
- One axis that starts at zero, so only chart figures of the same unit
  together; two units are two charts. `format` is `number` (default), `cents`
  or `percent` and applies to the whole chart.
- More than six series won't validate: keep the top five and add an "Other".
- Every chart has a "Show as table" button, and Teams shows charts as a table,
  so give each series a name a person understands.
- Only chart figures a tool returned; never estimate or invent them.

## ReportCard: a report from data

Only the Analyst uses it, for a report it charted from a read-only query
it ran. It takes everything a `Chart` takes, plus:
- `title` (required here) and `source` (required): the `dataset.table` the
  figures were read from. The card says "Read-only query of <source>".
- `question`: what the person asked, in their words.

```json
{"id": "report", "component": "ReportCard", "title": "Overdue invoices by customer",
 "source": "finance.invoices", "question": "Who owes us the most?", "kind": "bar", "format": "cents",
 "labels": ["Acme", "Globex"], "series": [{"name": "Overdue", "values": [120000, 45000]}]}
```

The client draws two buttons, Send every Monday and Make it a dashboard.
Pressing one sends the action `send_every_monday` or `make_dashboard` with
the card's `title` and `source`; act on it with `report_schedule` or
`report_make_dashboard`. Never add those buttons yourself, and never use
the card for figures you did not query.

## Layout helpers

- `Column` / `Row` with `children` (ids), `Card` with one `child`, `Divider`.
- `Text` variants: `h1`, `h2`, `h3`, `body` (Markdown allowed), `caption`.
- `Link` (`label`, https `url`) for documentation or the repository.
- `Button` sends an action event back to you: `{"label": "Try again",
  "action": {"event": {"name": "retry_deploy", "context": {"appId": "app_01"}}}}`.
  Use sparingly; questions belong in the ask-user tool.
