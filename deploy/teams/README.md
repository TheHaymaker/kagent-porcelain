# Workbench in Microsoft Teams

Full chat with Workbench's agents in Teams, through the messaging layer
(`server/internal/messaging`, ADR 0015). People talk to the bot in a personal
chat, or mention it in a channel (each thread is its own conversation); the
agent's reply streams back, its cards arrive as Adaptive Cards, and approvals
can be decided on the card. The approval service decides who may decide, as
on the web: a requester still cannot approve their own production deploy.

## What you need

1. **An Azure Bot** (Azure portal, "Azure Bot"), with a Microsoft App ID and
   a client secret. A single-tenant app registration is simplest.
   - Messaging endpoint: `https://<public host>/bot/teams/messages`
   - Channels: add **Microsoft Teams**.
2. **The linked Microsoft issuer** in `identity.issuers`, one per tenant that
   will use the bot (this is how a Teams user becomes a Workbench person;
   ADR 0004):
   ```yaml
   - kind: linked
     url: https://login.microsoftonline.com/<tenant id>/v2.0
     audiences: ["<the app id people link with>"]
     subjectClaim: oid
     surface: teams
   ```
   People link once, from a company sign-in, by presenting a Microsoft ID
   token (`IdentityService.LinkIdentity`). Until they do, the bot answers
   every message with a link to Workbench's Settings and runs nothing.
3. **Workbench configuration** (`deploy/workbench.example.yaml` has the full
   block):
   ```yaml
   messaging:
     bindAddress: ":8091"            # must differ from hooks.bindAddress
     defaultAgent: workbench-builders/workbench-builder
     streamInterval: 3s              # 0: post each reply when the agent stops
     teams:
       appId: <bot app id>
       appPasswordFile: /var/run/secrets/workbench/teams-app-password
       appTenant: <tenant id>        # omit for a multi-tenant registration
       tenants: ["<tenant id>"]      # only these tenants' people are served
       # notifySecretFile: ...       # also accept notify.Webhook posts on
       #                             # the hooks listener at /hooks/teams/notify
   ```
   With `messaging.teams` set, Teams notifications go through this bot, to
   the personal chat each person last used; remove `notifications.teams`.
4. **Exposure.** Set `messaging.enabled: true` in the Workbench Helm chart.
   The web app's nginx then proxies `/bot/teams/messages` (and nothing else)
   to the messaging listener. If Cloud Armor restricts source addresses
   (ADR 0005), allow that path from Microsoft's Bot Framework addresses (the
   `AzureBotService` service tag) or from anywhere; the endpoint refuses any
   request without a valid Bot Framework signature.
5. **The Teams app package**:
   ```
   TEAMS_APP_ID=$(uuidgen) BOT_APP_ID=<bot app id> PUBLIC_HOST=<public host> \
   ORGANISATION="<your org>" deploy/teams/package.sh out/workbench-teams.zip
   ```
   Upload it in the Teams admin centre (or Teams, "Upload a custom app").
   `icons.py` writes placeholder icons; replace them when there is artwork.

## How a message is handled

1. The Bot Framework posts an activity; the endpoint checks its JWT (Bot
   Framework OpenID keys, issuer `https://api.botframework.com`, audience
   the app id, the key's channel endorsement, and the `serviceurl` claim)
   and the tenant, answers 200 at once and works in the background.
2. The sender's `aadObjectId` and tenant are looked up as an identity link.
   No link: a sign-in prompt, and an audit event (`messaging.denied`).
3. The conversation (personal chat or channel thread, per person) maps to a
   kagent session, created on first use as that person. The turn is sent
   over A2A as the person, so kagent's own checks apply.
4. The reply streams back with credentials redacted; A2UI surfaces become
   Adaptive Cards; a pause for approval becomes a card from the approval
   service; a question (`ask_user`) is answered by the next message.
5. Every turn is audited (`messaging.turn`), with the channel, the person and
   how it ended.

## Not done yet

- Linking a Microsoft account from the web app's Settings page (the API
  exists; the page lists and unlinks only).
- Ingestion of channel messages that mention a crew: the driver offers them
  to a `messaging.WorkSink`, which is a no-op until ingestion is wired.
- Teams' native streaming API; replies are redrawn in place instead.
