# ADR 0022: Integration setup from chat

Status: accepted by Brett, 16 Dec 2026 (the plan "Integration setup agent",
his five decisions). This ADR covers phase 1. The guided browser (phase 2)
gets its own section here when it is built.

Someone asks the Concierge to connect a GitLab project. Today the
Concierge can only point them to the Integrations page, where a maintainer
makes a token at GitLab by hand, pastes it and adds the webhook. Phase 1
lets the Concierge offer a **setup run** in chat, shown as a Setup card,
that a crew maintainer starts with one press.

## Decisions

1. **Two ways in.** The Connect button signs the maintainer in to GitLab
   (OAuth) and Workbench makes the token over GitLab's API. A guided
   browser comes later, for providers or settings the API can't reach.
   While Workbench has no OAuth application for a host, a run is **by
   hand**: the card links to the Add integration page and finishes when
   the project shows up there.
2. **The person presses Start every time.** The Concierge only offers.
   Any crew member may ask for a run; only the crew's maintainers and
   platform engineers start one, because it makes a credential for the
   crew.
3. **The default token** is a GitLab project access token named
   `workbench-<crew>`, with the Developer role and the `api` scope,
   lasting 90 days. The webhook is added under the maintainer's own
   sign-in. The token is sealed into the integration (ADR 0017) and stored
   as the crew secret `gitlab-token` for the crew's bots.
4. **The plan is fixed when the run is offered.** The card shows it before
   anyone presses Start, and nothing changes it later: what the person
   agreed to is what Workbench makes.
5. **No model in the token path.** Phase 1 has no setup agent: the
   Connect flow is plain server code. The Concierge's part ends at the
   offer. The token never reaches the chat, a model or a log; a run
   records only the token's name, scopes, expiry and provider ID.
6. **GitLab.com first**, with the base address configurable for
   self-managed GitLab. GitHub comes before Bitbucket.

## The setup run

A row in `integration_setup` (migration 000041): the crew, the project,
the way in, the plan, a status (offered, started, finished, failed,
cancelled) and the steps the card shows. Updates are optimistic on the
status the caller read, so two presses can't both act. A sign-in in flight
keeps only the SHA-256 of its OAuth state and the sealed PKCE verifier,
and only while the run is started. Offering twice for the same project
shows the same run; offering for a project the crew already has is
refused.

Audit events, with names and IDs only: `integration_setup.offered`,
`.started`, `.token_created`, `.secret_stored`, `.finished`, `.failed`,
`.cancelled`.

## The Connect button

Configured by `integrations.gitlabConnect` (base URL, default
https://gitlab.com; client ID; client secret file). Without it every run is
by hand.

1. **Start** (`StartIntegrationSetup`, a crew maintainer): the run moves to
   started with a fresh state (`<run id>.<random>`) and PKCE verifier, and
   the card opens GitLab's sign-in in a window of its own. The person has
   ten minutes; an unfinished sign-in puts the run back to offered.
2. **Back from GitLab** (`CompleteIntegrationSetup`, only the person who
   pressed Start): the state is used up in one update, so it works once.
   The server then, with the person's sign-in:
   - checks they are a Maintainer of the project (the token and the
     webhook both need it), and stops making nothing if not;
   - makes the planned project token (name, role, scopes, expiry);
   - connects the project with it (the integration's sealed credential),
     revoking the token if that fails;
   - adds the webhook and sends GitLab's test event;
   - stores the token as the crew secret (`gitlab-token`, or the first
     free `gitlab-token-2` … `-9`; it never replaces a secret);
   - revokes the sign-in, however the run ended.

A step after the token that fails is marked on the card, and the run still
finishes with what worked.

## The setup browser (phase 2)

Where Connect is not set up for a host, the run's way in is the guided
browser (`integrations.setupBrowser`): Chrome in the cluster, drawing its
window on Xvfb (a screen in memory), that the Setup card shows as a small, movable picture of the page.

- **One pod per run** (`setup-browser-<run>`), in its own namespace, with
  no service account token, a read-only root filesystem, no capabilities,
  a 75 minute deadline and a relay key in a Secret that only the server
  knows (sealed in the run row). The browser itself only opens HTTPS
  pages on the GitLab host (`gitlab.com`, `*.gitlab-static.net` and
  the Cloudflare sign-in check for GitLab.com, `challenges.cloudflare.com` and its subdomains, and GitLab.com's "Sign in with Google", `accounts.google.com` and the Google static hosts its page loads from) and the configured sign-in hosts; the namespace's
  NetworkPolicy blocks cluster, private and metadata addresses and lets
  only Workbench's server pods in.
- **Start** (a maintainer, on an offered run) launches the pod and the
  server drives it. The person signs in themselves; Workbench never sees
  their password. Then Workbench fills in the project token page with the
  plan and asks the person to press Create; the browser takes the token
  off the page once, and Workbench checks it against the plan with
  GitLab's API (name, scopes, expiry, role) before using it, revoking it
  if it is not what was planned. It connects the project with the token
  (phase 1's steps), fills in the webhook page with the address and
  secret and asks the person to press Add webhook, stores the token as
  the crew secret, and closes the browser.
- **Watching and control**: only the person who pressed Start can watch
  (`WatchSetupBrowser`, pictures and the page's real address), take
  control and hand it back (`SetSetupBrowserControl`, audited) and send
  input on their turn (`SendSetupBrowserInput`, never logged or kept).
  Workbench drives only between their turns.
- **Leases**: the driving server renews the run's lease; if it goes away,
  any server's reaper fails the run and removes its pod, and removes pods
  no run holds. Cancelling the run closes the browser.
- No session is recorded; secrets on the token page are masked before a
  picture is made.

## Caveats

- On GitLab.com, project access tokens need a Premium or Ultimate
  namespace. On Free, the run fails at the token step and says so; the
  person adds the project by hand.
- GitLab documents the project token endpoint with a personal access
  token. Whether an OAuth token may call it is checked on the first live
  run; if not, the run fails clearly at that step.
- Workbench's OAuth application has to be registered at GitLab.com by a
  person, with the redirect `<publicUrl>/integrations/setup/gitlab/callback`
  and the `api` scope.
- Later webhook changes (rotating, deleting) use the integration's
  Developer token, which GitLab refuses for webhooks; those are done by
  hand from the integration's setup for now.
- The setup browser is a real, undisguised browser. GitLab.com may show
  it a bot check at sign-in; the person answers it on their turn, and a
  check whose pages are on hosts the browser may not open shows as
  blocked. GitLab.com's Cloudflare check never passed headless Chromium
  that said it was automated (16 Dec 2026: the box ignored the click), so
  the image runs full Chrome for Testing with a window on Xvfb, and the
  browser drops `--enable-automation`, so `navigator.webdriver` is false.
  It still says who it is: its user agent is Chrome's own. Sign-in hosts for single sign-on go in `signInHosts`.
- Phase 2 waits on the cluster's NetworkPolicy support (Calico): the
  browser's own host list is not enough on its own.
