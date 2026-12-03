# ADR 0015: A channel-neutral messaging layer, and Teams on it

Status: accepted (Dec 2026). Replaces PRD requirement 22 ("Teams") with
requirement 39 ("Full chat in Teams through a channel-neutral messaging
layer").

## Context

The web app already holds the whole conversation: A2A streaming, HITL
pauses, approval cards, A2UI surfaces. A Teams bot written beside it would
copy that logic, and a second channel (Slack, a CLI chat) would copy it
again. Kiro's messaging split avoids that: per-channel code only at the
edges, one shared middle.

## Decision

`server/internal/messaging` has three layers.

- **Transport, per channel**: receives the channel's events, authenticates
  them, normalises them into `InboundMessage` (who, where, text, mentions,
  card action), and posts or replaces the channel's own payloads. Teams'
  transport (`messaging/teams`) is a Bot Framework endpoint.
- **Driver, shared**: the only place a channel message becomes agent work.
  - *Deny by default.* The sender is an external identity (for Teams, the
    Entra object id in its tenant). It reaches a Workbench person only
    through an identity link (ADR 0004). No link, no turn: the person gets a
    prompt to link, and the attempt is audited.
  - *Sessions.* A channel conversation (a personal chat, or one thread of a
    Teams channel) and a person map to one kagent session
    (`messaging_conversation`), created on first use **as that person** with
    a delegation token. kagent sessions have one owner, so two people in one
    thread drive two sessions.
  - *Streaming.* The turn goes over A2A as the person, so kagent's
    authentication, authorization and ownership checks apply exactly as for
    the web app. The stream is read with the web app's rules (status text
    shown once, artifact appends, HITL prose hidden, thoughts hidden) and
    A2UI arrives by either route (DataPart or `workbench_show` result).
  - *Redaction.* Every string sent to a channel, text and card alike, passes
    a credential redactor (token shapes such as AWS, GitHub, GitLab, Slack,
    Google, OpenAI/Anthropic, Stripe keys, JWTs, PEM private keys, bearer
    tokens, URL credentials, `password=`-style assignments). Mid-stream
    redraws stop at the last whitespace so a half-arrived token is never
    shown. Channels copy messages to phones and archives Workbench cannot
    reach; this is a net under requirement 10, not a replacement for it.
  - *Approvals.* A pause is handed to `ApprovalService.SyncSession`, which
    creates and routes approvals as for the web. Cards are drawn from the
    service's view of the approval for that viewer; Approve and Refuse
    appear only when the viewer may decide. A pressed button carries only
    the approval id and the verdict (plus the typed reason); the driver
    fetches the approval and calls `ApprovalService.Decide` as the presser,
    so separation of duties, always-ask reasons and the database constraint
    all hold (ADR 0002, ADR 0003's trust rule). After a decision every card
    for the approval is redrawn and the requester's conversation follows
    the resumed task.
  - *Audit.* Each turn records `messaging.turn` (actor: the person; surface:
    the channel; detail: kind, final state, redaction count, cards posted,
    and the bot). Refused decisions record `messaging.decision_refused`;
    unlinked senders `messaging.denied`. Decisions themselves are audited by
    the approval service with the channel as surface.
- **Renderer, per channel**: turns channel-neutral `OutboundUpdate`s (text,
  a surface, an approval view, a notice) into the channel's payload. Teams'
  renderer maps each of the catalogue's twelve components to Adaptive Card
  elements (schema 1.5); any other component falls back to its text, so
  nothing is silently dropped. Golden files cover `catalogue/examples`.

Crew mentions: a message that mentions someone other than the bot is also
offered to ingestion through `messaging.WorkSink`, without blocking the
turn. **Amended (integration):** with ingestion on, `teams.WorkSink` is the
sink: the first mention that names a live crew by slug makes the message
that crew's work item (ADR 0009); mentions of people are not work. The
transport is also write-back's `TeamsReplier` (`Transport.Reply`): a bot's
reply is redacted like any other message and posted into the channel
thread it answers, or into the chat.

Notifications: with Teams on, `messaging.Notifier` is the `teams`
notification deliverer. It posts to the personal chat a person last used
with the bot; an `approval_needed` notice arrives as a decidable card. The
`notify.Webhook` receiver the status page listed as missing exists too
(`/hooks/teams/notify`, HMAC-checked, internal listener only) for a
deployment that keeps notification fan-out elsewhere.

## Teams specifics

- **Inbound authentication** follows the Bot Framework's rules: RS256 only,
  keys from the Bot Framework's OpenID metadata (refreshed), issuer
  `https://api.botframework.com`, audience the bot's app id, the signing
  key's endorsements must include the activity's channel, and the token's
  `serviceurl` claim must equal the activity's service URL. Activities from
  tenants not in `messaging.teams.tenants` are dropped.
- **Outbound** uses the Bot Connector REST API with an app token from the
  OAuth 2.0 client-credentials grant. Replies go only to `https` service
  URLs on the Bot Connector's hosts, so a stored or forged service URL
  cannot take the bot's token elsewhere.
- The endpoint answers at once and runs the turn in the background; the Bot
  Framework allows a bot's endpoint only seconds. Turns in one conversation
  are serialised.

## Exposure (amends ADR 0005)

The Bot Framework must reach the bot over the internet. The endpoint is a
separate listener (`messaging.bindAddress`, default `:8091`) serving only
channel endpoints. The web app's nginx proxies the single path
`/bot/teams/messages` to it; there is no Ingress of its own, the hooks
listener and `/mcp` stay internal, and the controller's API is unchanged.
Where Cloud Armor allowlists source addresses, that path is allowed from the
Bot Framework (or from anywhere: an unsigned request is refused by the
server).

## Considered

- **Mounting the bot on kagent's HTTP server.** kagent's `app.Options` has
  no HTTP extension point, and its authenticator expects Workbench bearer
  tokens, not Bot Framework ones.
- **Mounting on the hooks listener.** Proxying the hooks port publicly would
  expose `/hooks/a2a` and `/hooks/usage` too.
- **Teams SSO (the bot obtaining a user token).** Would avoid the one-time
  link, but needs an OAuth connection on the Azure Bot and still needs the
  Entra-or-Workspace directory decision. The link already exists and works
  for both answers.
- **Action.Execute (Universal Actions).** Lets a card refresh itself per
  viewer, but needs invoke responses within the webhook's time budget. The
  driver redraws cards itself after a decision instead.

## Consequences

- A second channel needs a transport and a renderer; the driver, redaction,
  approval handling and audit are shared.
- Conversations started in Teams are ordinary kagent sessions owned by the
  person: they appear in the web app's history and can continue there.
- The web app still lacks the page to link a Microsoft account; until it
  exists, links are made through `IdentityService.LinkIdentity` directly.
