# ADR 0005: Public exposure behind sign-in

Status: accepted (Nov 2026) for test clusters. The issuer changes when the
directory question (Entra or Google Workspace) is settled; nothing else here
does.

## Decision

- **One public surface.** Only the web service is exposed. Its nginx serves
  the app and proxies `/api/` to the Workbench server (gRPC-Web and kagent's
  A2A). The controller's other ports, `/mcp`, the hooks listener and
  Postgres stay cluster-internal.
- **Edge.** GKE's Ingress (the external Application Load Balancer) with a
  reserved static IP, a `ManagedCertificate`, and a `BackendConfig` that
  sets a one-hour backend timeout (chat turns stream) and attaches Cloud
  Armor. The Gateway API would do the same with more moving parts
  (Certificate Manager, policy attachments); nothing here depends on the
  choice. The hostname is
  `<ip-with-dashes>.sslip.io` until a real domain exists, which lets Google
  issue the certificate with no DNS setup. While only the team is testing, a
  Cloud Armor policy allows listed source IP ranges and denies the rest, so
  an auth bug is not internet-facing.
- **Identity in the application, not at the edge.** The web app signs in
  with Google Identity Platform through its JavaScript SDK (Google sign-in
  by redirect) and sends the resulting ID token as the bearer token, as
  every surface does (ADR 0004). The server trusts it as one more company
  issuer: issuer `https://securetoken.google.com/<project>`, audience
  `<project>`, keys from
  `https://www.googleapis.com/service_accounts/v1/jwk/securetoken@system.gserviceaccount.com`.
  Identity Platform holds the Google OAuth client secret, so the browser
  never needs one. The web app keeps its generic OIDC (code + PKCE) path for
  a company directory that speaks standard OIDC.
- **Roles by verified email.** Identity Platform tokens carry no groups. An
  issuer may list `emailGroups`: groups granted to a token whose email is in
  the list and whose `email_verified` claim is true. Token groups, when an
  issuer sends them, are kept; the mapped groups are added.
  *Amendment (Dec 2026):* a key may be a whole domain, `@example.com`,
  matching every verified address at exactly that domain. `up.sh` builds the
  map from `WORKBENCH_ADMINS` (every role) and `WORKBENCH_USERS` (requesters),
  and lets both lists through IAP to deployed apps (`docs/access.md`).
- **No test issuer in public.** With `publicExposure: true` the server
  refuses to start if any issuer reads its keys from a file (`jwksFile`),
  which is how the smoke test's issuer works. Anyone holding that signing key
  could otherwise mint tokens.
- **Previews are not public.** Cloud Run previews the builder deploys
  require authentication (no `allUsers` invoker), so exposing Workbench does
  not expose every preview.

## Considered

- **Identity-Aware Proxy.** Gates traffic before it reaches the app with no
  login code. Rejected as the identity mechanism: the identity arrives in a
  header only the web path sees, so Teams and mobile would need a second
  mechanism, and on a project without a Workspace organization IAP still
  needs a console-created OAuth client. It remains a good extra perimeter
  for production.
- **Plain Google OAuth from the browser.** Google's token endpoint wants a
  client secret even with PKCE, which a single-page app cannot keep.
- **Custom claims for roles** (set through the Identity Platform admin API).
  Kept as an option; an email list in reviewed configuration is simpler to
  audit while there are few users.

## Manual steps (once per project)

Enable Identity Platform, add the Google provider (this creates its OAuth
client), and add the public hostname to its authorized domains. Everything
else is `deploy/gcp/up.sh expose`.

## Amendment (16 Nov 2026): Google Identity Services, and IAP for previews

- **Sign-in uses Google Identity Services**, not the Identity Platform SDK.
  The SDK's popup flow lost its result on mobile browsers (the handler's
  storage is partitioned as a third-party site), and its redirect flow never
  completed on Edge for Android even with the handler proxied on
  Workbench's own host. Google's "Sign in with Google" button gives the page
  a Google ID token directly; the server trusts `https://accounts.google.com`
  for the web app's OAuth client ID, with roles by verified email as before.
  The Identity Platform path remains in the code for when it is wanted.
- **Previews are not public; they sit behind IAP.** Cloud Run services are
  deployed with IAP on. The requester is granted
  `roles/iap.httpsResourceAccessor` at deploy; others only through the
  approval-gated `cloudrun_share_preview`. Without a Workspace organization,
  IAP uses the web app's OAuth client (its secret is a deploy secret), whose
  redirect URIs include IAP's `…/clientIds/<id>:handleRedirect`.

## Amendment (3 Dec 2026): `/mcp` is public, behind the same checks as `/api/`

Requirement 40 of the Kiro Crew addendum: engineers' own coding agents
(Claude Code and other MCP clients) reach the crew through Workbench's MCP
endpoint. This reverses "`/mcp` stays cluster-internal" above, and nothing
else.

- **Same edge.** nginx proxies `location = /mcp` to the server beside
  `/api/`. It is the same host, Ingress, backend service and `BackendConfig`,
  so the same Cloud Armor policy applies with no new rule. The route is the
  Helm value `web.publicMCP` (default on); the image's default
  (`MCP_ROUTE="return 404;"`) keeps it closed for any other deployment.
  Streamed answers get the `/api/` treatment: no buffering, one-hour
  timeouts, waker activity.
- **Same identity, enforced by the server.** kagent mounts `/mcp` behind
  `auth.AuthnMiddleware` with the very authenticator the gRPC API uses
  (Workbench's, wrapped by kagent's runtime and service-account providers),
  so a request without a token Workbench trusts gets 401 before any tool
  runs, and every tool authorizes as the caller. nginx also answers 401 to a
  request with no bearer header at all; that only saves the server work.
  `server/internal/identity/mcp_route_test.go` pins this. Internal
  delegation tokens never leave the process, so they cannot arrive here.
- **What a person can do there.** kagent's MCP tools (`list_agents`,
  `invoke_agent`, `list_sessions`, sandboxes), each authorized as the person
  exactly as through `/api/`. Workbench's own tools (`workbench_*`) serve
  agent runtimes only and refuse a person's token.
- **Tokens.** A person gets one from `wb login` and `wb token` (ADR 0014,
  [docs/cli.md](../cli.md)). It is the same short-lived ID token the CLI
  uses, sent with `X-Workbench-Surface: mcp`, so audit shows where calls
  came from.

Considered: a separate host or path prefix for MCP (no benefit while the
policy and identity are identical); OAuth discovery for MCP clients
(`/.well-known/oauth-protected-resource`), which would let a client sign in
by itself but needs an authorization server that issues tokens for
Workbench's audience. Revisit when the directory is chosen.

## Amendment (3 Dec 2026): the Teams bot endpoint

- The Bot Framework must reach the Teams bot from the internet, so one more
  path is public: `/bot/teams/messages` on the web app's host. nginx proxies
  that path, and only that path, to a separate Workbench listener
  (`messaging.bindAddress`) that serves nothing but channel endpoints. The
  hooks listener, `/mcp` and Postgres stay internal.
- The request is authenticated in the application, as every surface is: the
  server checks the Bot Framework's signed token (issuer, audience, key
  endorsement, service URL) and the tenant. A Cloud Armor allowlist must
  allow this path from Microsoft's Bot Framework addresses or from anywhere.
- Details in ADR 0015.
