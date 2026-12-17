# Who may sign in: the access lists

Two lists decide who may use Workbench and the apps it deploys. Both are
GitHub Actions **secrets** on this repository, not variables. The repository
is public, so email addresses must never appear in its logs.

| Secret | Who goes in it | What they get |
|---|---|---|
| `WORKBENCH_ADMINS` | You and anyone who runs the platform | Every Workbench role (requester, approver, platform engineer, auditor) and browser access to every deployed app |
| `WORKBENCH_USERS` | Everyone else who should get in | The requester role (sign in, ask crews for work, see their own sessions) and browser access to every deployed app |

## Writing the lists

Separate entries with commas or spaces. Each entry is one of:
- An address, such as `alice@example.com`.
- A whole domain, such as `@example.com`; `domain:example.com` also works.
  - In Workbench, a domain entry matches every *verified* address at exactly
    that domain, not its subdomains.
  - For deployed apps (IAP), a domain entry only works for a Google Workspace
    or Cloud Identity domain. Google refuses `domain:gmail.com` and other
    consumer domains, so list Gmail users one by one.

Upper and lower case don't matter. Someone in both lists counts as an admin.
Set `WORKBENCH_USERS` to `none` to remove everyone from it. If the secret is
empty or missing, the list saved at the last run is kept.

Example: `WORKBENCH_USERS` = `alice@gmail.com, bob@partner.example, @mycompany.com`

Other roles, such as approvers who aren't admins or auditors, still go in the
server configuration (`identity.issuers[].emailGroups`). The same `@domain`
form works there.

## Applying a change

1. Repository → Settings → Secrets and variables → Actions → set
   `WORKBENCH_USERS` (and `WORKBENCH_ADMINS` if it changes).
2. Actions → deploy → Run workflow → phase **`access`**.

The `access` phase:
- **Workbench sign-in:** rewrites the Workbench configuration and restarts
  the server.
- **Deployed apps:** sets one project-level IAM binding,
  `roles/iap.httpsResourceAccessor`, to exactly the people and domains in
  the two lists. This lets them open every test version through IAP, and
  removes people and domains that are no longer listed.
  - Groups, service accounts and per-app shares (`cloudrun_share_preview`)
    are left alone.
  - So are other `user:` or `domain:` members added to that project-level
    role by hand: the phase only adds and removes entries it put there
    itself.
- **Saved copy:** saves both lists with the exposure settings in the state
  bucket.

`expose`, and any later `workbench` run, apply the same lists.

The log shows only counts, and each address is masked.

## One-time steps in Google Cloud (by hand)

Google sign-in has a gate of its own that the deploy can't change: the OAuth
consent screen. The web app's OAuth client is used both for signing in to
Workbench and by IAP for deployed apps. While its consent screen is
**External** and in **Testing**, only its listed test users can sign in.
Everyone else sees Google's "Access blocked: app has not completed the
Google verification process". This is most likely why only your own account
gets in today.

Pick one of these:

- **Publish the app** (best for more than a handful of people). Go to Google
  Cloud console → APIs & Services → OAuth consent screen (in newer consoles,
  Google Auth Platform → **Audience**) → **Publish app**.
  - Workbench only asks for `openid`, `email` and `profile`, so Google
    doesn't require verification.
  - Anyone with a Google account can then reach Google's sign-in step, but
    only the two lists get in.
- **Add test users.** On the same page, under **Test users**, add each
  person's Google account.
  - The limit is 100, there are no domains, and the list must be kept in
    step with `WORKBENCH_USERS` by hand.
- **Internal audience.** Only possible if the project belongs to a Google
  Workspace organization. It then allows only that organization's accounts.

The other gates:
- **Cloud Armor.** `WORKBENCH_ALLOWED_RANGES` is the list of source IP
  ranges allowed to reach Workbench at all. It's currently `0.0.0.0/0`,
  which allows everyone. If you narrow it, include your users' networks and
  rerun `expose`.
- **Identity Platform.** Nothing to change. Its Google provider uses the same
  OAuth client, and sign-ups aren't restricted there. Roles come from the
  lists above.

## How it works

- **Workbench.** Identity Platform and Google ID tokens carry no groups. The
  server gives groups by verified email (`emailGroups`, ADR 0005). Admins get
  every Workbench group; users get `workbench-requesters`. A token whose
  address isn't listed signs in with no role: it cannot start
  sessions or see agents, and every Workbench call refuses it except the
  one that says who it is (`GetMe`), which shows no roles.
- **Deployed apps.** Test versions are Cloud Run services behind IAP. Each
  deploy gives its requester access to that one app. The project-level
  binding from `access` lets everyone on the lists into all apps.
