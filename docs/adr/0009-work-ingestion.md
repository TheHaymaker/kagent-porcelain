# ADR 0009: Work ingestion, routing rules and write-back

Status: proposed (Dec 2026). Requirements 25 (work ingestion) and 28
(write-back) of the Kiro Crew addendum.

## Context

A crew picks up work on its own: a failed pipeline, a merge request, a Jira
ticket, an alert, a Teams message that mentions the crew. Today the only
inbound path is the hooks listener (`server/internal/hooks`), which takes
kagent's signed push notifications and the gateway's signed usage reports.

Three facts shape the design:

- **Sources retry differently.** GitLab and Jira retry a failed delivery a
  few times; Cloud Monitoring and Grafana less predictably. Every source
  may also deliver the same event twice.
- **The workload pool sleeps.** The waker (`tools/internal/waker`) pauses
  the workload node pool after an idle hour. Bot sessions run there, so
  work that arrives at night must start the pool and wait for it.
- **Routing is policy.** Which bot acts on which repository's pipelines is
  as consequential as who approves a deploy, so it is reviewed the same way.

## Decision

### One normalised WorkItem

Every source becomes one `ingest.WorkItem`: source, kind, the source's own
state, external ID, title, body, links, reporter, labels, component,
project, pipeline, alert name, and two keys:

- **dedupe key**: the same for every delivery of the same event, whichever
  path it took. GitLab: project, pipeline and status (or merge request,
  action, last commit and update time; or issue and action, plus the update
  time for a reopen: an issue opens once, ADR 0017).
  Jira: issue key and `updated`, so
  the webhook and the JQL poll agree. Cloud Monitoring: incident and state.
  Grafana: fingerprint, status and start. Teams: conversation and message.
- **thread key**: the same for every event about the same thing (one merge
  request, issue or incident). A later event resumes the session that
  handled an earlier one.

`reply_to` records where write-back goes, in the source's own terms
(project and merge request IID, issue key, Teams conversation and thread).
The raw payload is kept in `work_item_payload`, shown only to platform
engineers.

`work_item.dedupe_key` is unique, so dedupe is a database guarantee, not a
cache: a redelivery finds the existing row and stops.

### Receivers on the hooks listener, authenticated per source

| Path | Source | Authentication |
|---|---|---|
| `/hooks/ingest/gitlab` | Pipeline, merge request and issue hooks | `X-Gitlab-Token`, constant-time compare |
| `/hooks/ingest/jira` | Issue webhooks | HMAC-SHA256 of the body (`X-Hub-Signature: sha256=…`) |
| `/hooks/ingest/cloudmonitoring` | Alert incidents | `auth_token` query (token auth) or basic auth |
| `/hooks/ingest/grafana` | Alert batches (one item per alert) | HMAC-SHA256 (with timestamp, ±5 min) or bearer token |
| (in-process) `Receivers.Teams` | Teams mentions | The messaging layer's Bot Framework transport |

A source without a secret is not mounted. Receivers only authenticate,
normalise and publish; they answer 202 once published, 200 for authentic
deliveries that are not work (a running pipeline, a deleted issue), and 503
when the queue is down, so the source retries.

**Amended (GitLab issues).** GitLab issue events (`object_kind: issue`)
become `kind: issue` items when an issue is opened or reopened (state
`open` or `reopen`); updates and closes are answered 200 and dropped, as a
bot acts on an issue when it opens and comments are not issue events. The
thread key is the project and issue IID, so a reopen resumes the session
that handled the opening, and `reply_to` names the project and issue for an
issue note.

The Jira poll backstop (`ingest.JiraPoller`) searches `(<pollJql>) AND
updated >= -Nm` every five minutes, with a two-minute overlap. A relative
JQL date is evaluated in Jira's clock and time zone, so ours never has to
agree with the account's. It publishes onto the same queue; the dedupe key
absorbs the overlap with webhooks.

### A queue between receiving and acting

Receivers publish to a `Publisher`; the consumer reads a `Subscriber`. In
production that is **Pub/Sub** (a small REST client: publish, pull,
acknowledge, and `modifyAckDeadline` to delay a retry by 30 s). For
development there is an in-memory queue, which loses work on restart and
says so in the log.

The consumer, for each message:

1. records the item (or finds it by dedupe key and stops, unless an
   earlier delivery routed it but failed to start the bot);
2. routes it and records the **routing decision**, including "nothing
   matched";
3. calls the **Waker** (the waker sidecar's `/activity`, as a web request
   would), then the **BotStarter** with the bot, crew, and the session of
   the same thread if there is one;
4. on a failed start, asks the queue to deliver again later. Pub/Sub holds
   the message while the pool starts (3 to 5 minutes). After
   `maxAttempts` (10) the item is marked failed and acknowledged; replay is
   the way back.

`BotStarter` is an interface: the bots component implements it against
kagent. Until then `LogStarter` leaves routed items routed, ready to replay.

**Amended (integration).** When bots run (`bots.run`), `bot.Service` is the
`BotStarter` (`StartWork`): the item's thread key is the reference a bot
resumes its own conversation by, falling back to the thread's session the
consumer found. Routing rules name crews by slug; the consumer's
`CrewResolver` (the crews service) records the crew's ID on the item, which
is what bots, membership and the ledger use. A Teams message that mentions a
crew (`@payments`, or a tag "Payments Crew") reaches `Receivers.Teams`
through `teams.WorkSink`, labelled `@<slug>`, with the thread's root as the
thread key. A bot replies with `workbench_reply_to_work_item`: the session
decides which item (the latest one started or resumed in it, which must be
routed to that bot in its crew), never the arguments; the `Writer` posts
with the attribution line and audits `writeback.posted`. Teams replies go
through the messaging transport (`Transport.Reply`), into the thread for a
channel message.

### Routing rules in Git

`deploy/routing/rules.yaml`, mounted from a ConfigMap and changed by merge
request with a platform engineer's review. Each rule matches on source,
kind, state, label, component, pipeline, alert name and project (globs; a
list is any-of; all given fields must match) and routes to a bot and crew,
or ignores. **The first match wins.** `default` says what happens to the
rest: `unrouted` (the default: visible in the work list, for someone to
add a rule and replay), `ignore`, or `route` to a catch-all bot. Loading
fails on unknown fields, duplicate names, routes without a bot or crew,
empty matches and bad globs, so a broken file stops the server rather than
silently routing nothing. Every decision records the file's hash.

### Write-back with the audit trail's attribution

`server/internal/writeback` has one `Adapter` interface and three adapters:
GitLab (merge request note, issue note, or commit comment for a pipeline
outside a merge request; REST v4 with `PRIVATE-TOKEN`, as gitlab-mcp does),
Jira (REST v3 comment in Atlassian Document Format, basic auth), and Teams
(through the messaging layer's `TeamsReplier`). The `Writer` appends an
attribution line built from `Attribution` (bot, crew, directing person, or
the triggering event when no person directed it) and records
`writeback.posted` or `writeback.failed` with `actor = bot:<name>`,
`on_behalf_of = <person>` and the same line in the detail. What a reader
sees in GitLab and what an auditor sees in Workbench are the same sentence.

This is the server-side path, with the server's own credentials, for
results the consumer or a bot's lifecycle posts. Agents writing on their
own go through gitlab-mcp and the jira-mcp tool server, which carry the
same policy as any other tool.

### API

`WorkItemService`: `ListWorkItems`, `GetWorkItem` (with its decisions;
the raw payload for platform engineers only), `ListRoutingDecisions`, and
`ReplayWorkItem` (platform engineers; routes again under the current rules
and starts the bot). Platform engineers and auditors see every crew's
work; others see their crews' work (`crew.Service.CrewsOf`).

### Audit

`work_item.received`, `work_item.routed` (with outcome, rule and rules
version), `work_item.started` (actor `bot:<name>`, on behalf of the
directing person, with the session), `work_item.failed`,
`work_item.replayed` (actor: the platform engineer), `writeback.posted`,
`writeback.failed`.

## Consequences

- **The hooks listener is now reachable from outside**, but only on
  `/hooks/ingest/*`. The Ingress for it should route only that prefix and
  sit behind the same Cloud Armor policy as `/api/` (an allowlist of the
  sources' egress ranges where they publish them). Not built here.
- **While the pool is paused the server is too**, since it runs on the
  workload pool. A webhook that arrives then fails, and the source retries
  for a while. To lose nothing, either run receivers on the always-on pool
  (they need no database, only the Pub/Sub publisher), or point sources at
  Pub/Sub directly (Cloud Monitoring can; GitLab and Jira cannot). The
  waker must also be reachable from the server: today it listens on
  127.0.0.1 inside the web pod; `wakerUrl` assumes a Service in front of
  it. Both are deployment changes, not made here.
- Routing rules are read at start; a change needs a restart (a ConfigMap
  rollout). Hot reload can come later (`Consumer.SetRules` exists).
- Labels from alerts appear as `key=value`, so rules match them like any
  label. Teams mentions carry the crew as `@<crew>`.
- Pub/Sub's own dead-letter topic and retry policy belong on the
  subscription (deploy/gcp); the consumer's attempt count is a second stop.

## Amendment: deployment (Dec 2026)

The receivers run on the always-on pool as well, as their own process
(`server/cmd/workbench-ingest`: the same `Receivers`, a Pub/Sub publisher,
no database). After publishing it calls the waker, now reachable as Service
`workbench-waker`, so work posted at night starts the pool and waits in
Pub/Sub. Relaying sources to Pub/Sub directly was not chosen: GitLab and
Jira cannot publish to it, and nothing would then wake the pool. The
Ingress routes only `/hooks/ingest/` to that process, behind its own Cloud
Armor policy (`workbench-ingest`, the sources' ranges); the hooks listener
stays internal. `deploy/gcp/up.sh platform` makes the topic, subscription
(retry 10 s to 10 min, 20 deliveries) and dead-letter topic. See
deploy/gcp/README.md.
