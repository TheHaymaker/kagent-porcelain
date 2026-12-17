# Workbench design and UX audit

13 Dec 2026. Covers two things: Workbench itself (the web app people use), and
the apps its builder agents produce. It ends with what was fixed on this
branch and a roadmap for the rest.

> Written on branch `claude/lucid-johnson-tviwqv`, where the fixes it
> describes were made, and copied here on 15 Dec. On `ccr-e02e5fe5-8sc5bp`
> the starter app and agent prompt fixes arrive with PR #151 (lane U1), and
> the web app fixes are being brought over in lane U2, so until those merge
> the "after" pictures show that branch, not this one.

## Summary

- **Engineer screens hold up; maker screens leaked engineering detail.** Inbox,
  Bots, Crews and Usage are clear and consistent. The maker journey showed file
  paths, test commands, raw JSON and bot policy to someone who asked for an
  expense tracker.
- **A build that failed or was stopped showed nothing at all**, and "Try again"
  only dismissed the message. This was the most serious defect found. Fixed.
- **The apps the agents build started from an unstyled page**, and no prompt or
  skill said anything about layout, states, phone width or accessibility. The
  starter apps now share one stylesheet and the agents have a design skill and
  checks to match.
- **Accessibility was mostly sound.** An automated scan of 68 screens found two
  with failures; several more gaps (page titles, phone menu, focus) were found
  by hand. All fixed and now checked in CI.
- **There is no evidence yet from real users**, and no way to tell whether a
  prompt change makes builds better or worse. These are the two biggest gaps
  left, and neither can be closed by code review.

## How this was evaluated

| What | How |
| --- | --- |
| Workbench screens | The current build run in mock mode, driven by Playwright: maker and engineer modes; 1440, 820 and 390 px wide; 128 screenshots |
| Accessibility | axe-core (WCAG 2.0 A/AA and 2.2 AA) on 68 screens, plus keyboard checks by hand |
| Starter apps | Each of the three scaffolds run locally and shot at desktop and phone widths, with axe |
| Code | Read-through of `web/`, `agents/`, `deploy/agents/`, `scaffolds/`, `server/` and `docs/` |

Limits: mock mode has no real agent, so build quality was judged from the
prompts, skills, scaffolds and gates, not from watching real builds. Dark mode
is opt-in, so the automated run covered it on the conversation and home screens
only. Nothing here comes from watching a real person use the product.

## Findings: Workbench itself

Ranked by how much each one hurts the person using it.

### 1. A failed or stopped build showed nothing (fixed)

Turns that ended `failed` or `canceled` were never drawn: the progress simply
stopped. The stream-error banner's "Try again" dismissed the banner without
retrying. The first prompt lived in memory only, so a reload during the first
few seconds lost the request.

Now: a notice says what happened, that nothing was lost, and offers the same
request again. The stream retry really retries. The first prompt survives a
reload.

![Failed build, after](ux-audit/after-desktop-maker-failed-turn.png)

Where: `web/src/conversation/state.ts`, `useConversation.ts`,
`web/src/pages/conversation/ConversationPage.tsx`, `firstMessage.ts`.

### 2. Maker mode was not yet a maker's product (partly fixed)

| Seen on screen | Now |
| --- | --- |
| Side panel open by default, listing file paths and `pytest -q` | Closed by default in Maker mode and called **Steps** |
| Approval card led with "Create cloudsql instance" and a JSON block (`"tier": "db-g1-small"`) | Leads with what the step means and the estimated monthly cost; JSON sits under "Technical details" |
| Activity listed raw event types (`approval.decided`) | Hidden in Maker mode |
| Maker Settings was mostly bot autonomy and merge-request policy | Personal settings only |
| Board intro talked about sessions and the Verifier | Plain description |

Before and after, the approval step:

![Approval, before](ux-audit/before-desktop-maker-convo-3-approval.png)
![Approval, after](ux-audit/after-desktop-maker-convo-3-approval.png)

Still open: tool lines in the conversation ("Ran build start image", "Read
build get status ×5") are engineer wording shown to makers. They should
collapse to one plain progress line in Maker mode.

### 3. One thing had several names (fixed)

Made / Apps / My apps; "Activity" meant both the audit log and the conversation
side panel; session / conversation; Inbox / Work items. About 20 internal links
went through old-route redirects. Each thing now has one name, and links point
at current routes.

Still open: engineer pages keep "session" where it means the agent's run, and
the breadcrumb says "Home" where the nav says "New goal".

### 4. Search missed the person's own things (fixed)

Searching "invoice" returned nothing, although an app and a conversation with
that name existed. Search covered goals, bots and the Library only. It now
includes the person's conversations and what they made.

![Search, after](ux-audit/after-desktop-maker-search.png)

### 5. Accessibility gaps (fixed)

| Gap | How found |
| --- | --- |
| Usage chart: 14 prohibited ARIA attributes | axe |
| Settings: selected tile text failed contrast (3 nodes) | axe |
| Every page titled just "Workbench" | on screen |
| Phone menu did not close on Escape, did not hold focus | on screen |
| Focus stayed on the old link after moving page | code, then confirmed by test |
| Whole conversation timeline was a live region, so a screen reader would read every step | code |
| 14 px inputs, which make iOS zoom the page | code |
| Dark mode: white text on the light-red danger colour | code |
| Error toasts were announced politely, not as alerts | code |
| Nine native `window.confirm` prompts | code |

The other 66 scanned screens had no axe failures. All of the above are fixed,
and `eslint-plugin-jsx-a11y` now runs with lint.

### 6. Errors misled (partly fixed)

A feature that is switched off read "We couldn't reach Workbench. Check your
connection". Raw database constraint text could reach users. One crashing
component blanked the whole app.

Now: "This isn't turned on in this Workbench yet", internal wording is filtered
in the client, there is an error boundary around each page, and the server logs
unmapped errors instead of dropping them (`server/internal/api/api.go`).

Still open: the server has ten per-domain error mappers and `store.mapErr` can
still pass constraint text through. One mapper, with the detail logged and a
plain message returned, would close this at the source.

### 7. Nothing guarded the experience (fixed)

The repo's `web/scripts/screenshots.cjs` failed on the current build, the
committed screenshots showed an older nav, and CI had no browser test. There
are now 20 browser tests (`web/e2e/`), run in CI on desktop and phone sizes:
the maker journey to production approval, a failed build, a stopped build,
search, the phone menu, and an axe scan of every page in both modes.

## Findings: the apps the agents build

### 8. Starter apps looked unfinished (fixed)

Browser-default buttons, about ten lines of CSS, a header that collided at
390 px, loading and empty shown as the same state, raw API text ("title must
not be empty") shown to users, a contrast failure in each, and three scaffolds
that shared no look.

![Node starter on a phone, before](ux-audit/before-starter-node-phone.png)
![Node starter on a phone, after](ux-audit/after-starter-node-phone.png)

Now: one stylesheet, `scaffolds/_shared/workbench-app.css`, copied into the
FastAPI and Node scaffolds (CI checks the copies match) and a matching Streamlit
theme. Loading, empty and failed are separate states; validation messages are
plain sentences; a failed request says so and keeps what was typed. axe reports
no violations in light or dark, at either width.

### 9. No prompt or skill mentioned the screen (fixed)

Nothing told the builder how to lay out a page, what states a screen needs, or
that it must work on a phone. The Verifier was told to judge "not against your
own taste", which in practice meant not at all.

Now: a new skill, `agents/skills/skills/designing-app-screens`, and matching
changes to the planner (asks what device, what steps people take), builder,
reviewer (UI and accessibility items; blocking stays narrow) and verifier (a
usability pass after the functional walk).

### 10. Gates checked function only (partly fixed)

The Node scaffold had no linter and its Makefile claimed a type-check it did
not run. The Claude builder wrote no `PLAN.md`, so the Verifier had nothing to
check against. Only six of nine skills were loaded.

Now: ESLint in the Node scaffold, the claim corrected, `PLAN.md` written by
both builders, eight of the nine loaded (the ninth, `shaping-a-goal`, belongs
to the Concierge and tells its reader not to build).

Still open: the Verifier cannot see a phone-width layout or console errors,
because browser-mcp has no viewport or axe tool. The skills image must be
rebuilt for the new skill to take effect; the digest in
`agents/agenttemplates.yaml` is still a placeholder.

### 11. No way to tell if builds are getting better (open)

There is no set of standard requests run against the builder with scored
results. Every prompt change, including the ones on this branch, is a guess
until there is one.

### 12. Two builder stacks have drifted (open)

The Claude pack in `agents/` is not run anywhere; the Gemini stack in
`deploy/agents/` is what deploys. Fixes have to be made twice and were not
always. The Gemini builder also cannot add a library to a project.

## Findings: product and evidence

### 13. No user evidence (open)

The PRD has no success metrics. There has been no usability test. The product
has no way for a person to say "this wasn't what I asked for". `docs/status.md`
is out of date (it still counts six skills, as do ADR 0012 and ADR 0021).

## Journey scorecard

Scored on what the mock build shows today, after this branch. ADR 0021 says its
journeys are design only, so several cannot be scored yet.

| Journey | State | Notes |
| --- | --- | --- |
| M0 Say what you want, get a goal back | Good | Clear start; first prompt now survives reload |
| M1 Goal to a finished app | Good, with gaps | Failure and approval states now clear; tool lines still technical |
| M2 Goal to a report | Not evaluated | No mock path |
| M3 Goal to a connector | Not evaluated | No mock path |
| M4 Several deliverables | Not evaluated | Board exists; flow not built |
| M5 After launch | Fair | "Made" detail is clear; no feedback route |
| E1 Set up a factory | Good | Add-integration wizard is the strongest flow in the product |
| E2 Issue to merged change | Good | Inbox and routing decisions are clear |
| E3 Editor and CLI | Not evaluated | Outside the web app |
| E4 Keep the lights on | Fair | Usage and Schedules are clear; no health view |
| E5 Meet the maker | Not evaluated | Not built |

## Role-adaptive navigation: a proposal

Maker mode already hides engineer pages. The next step is to shape each mode
around its job instead of filtering one list:

- **Maker**: New goal, Made, Waiting on you (approvals and questions together).
  Board and Activity move inside each goal, where they have context.
- **Engineer**: Inbox, Board, Bots, Integrations as the working set; Crews,
  Library, Lessons, Schedules, Usage grouped under "Fleet".
- Same routes for both, so a link shared between a maker and an engineer opens
  the same thing.

This is a structural change and was left out of this pass on purpose.

## Roadmap

**Now (done on this branch)**: findings 1 to 10 as marked above.

**Next**

1. Golden-task evaluation for the builder: ten standard requests, scored on
   build pass, the Verifier's result, axe, and cost. Run on every prompt change.
2. Five usability sessions with people who are not engineers, on M0 to M1.
3. In-product feedback on a finished app ("Is this what you asked for?").
4. Viewport and axe tools in browser-mcp, so the Verifier can check a phone
   layout.
5. One server error mapper; request metrics and traces on the API.
6. Plain progress lines in Maker conversations.

**Later**

- The navigation restructure above.
- A shared query cache with polling that pauses when the tab is hidden.
- Split the largest pages (`BotDetailPage.tsx` is 880 lines).
- Retire one of the two builder stacks.
- Decide whether dark mode should follow the operating system. Design system
  v2.1 made it opt-in; most products follow the OS, and I'd recommend that.

**Proposed measures of success**

| Measure | Why |
| --- | --- |
| Time from request to first preview | The core promise |
| Share of builds that reach a working preview without help | Build quality |
| Time an approval waits | Where makers get stuck |
| Share of finished apps still used after 30 days | Usefulness, not output |
| Cost per finished app | Sustainability |

## What changed on this branch, and what did not

Changed: everything marked "fixed" above. Checks: web lint, typecheck, 393 unit
tests, build and 20 browser tests pass; all three scaffolds pass `make lint
test`; `go build ./...` and the API package tests pass. Database-backed server
tests were not run (no test database here), nor were Docker builds or a
kustomize render.

Deliberately not changed:

- Dark mode stays opt-in (a recorded design decision; see Later).
- Server error codes are unchanged; the clearer messages are produced in the
  client.
- The phone menu was hardened in place, not rebuilt on the shared dialog.

Evidence screenshots are in [`docs/ux-audit/`](ux-audit/).
