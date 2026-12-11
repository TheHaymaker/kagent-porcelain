# ADR 0008: The conductor and its work ledger

Status: accepted (Dec 2026). Requirements 27 and 33 of the Kiro Crew
addendum (server side).

## Context

ADR 0006 gave the builder three helpers as Shared subagents. That works, but
it has three limits the addendum calls out:

- **One level deep.** A Shared subagent cannot have subagents, so the
  builder cannot be started by a Concierge, and a crew's bots cannot split
  work further.
- **State in the chat.** The plan lives in the conversation and `PLAN.md`.
  A helper that forgets to transfer back keeps answering; a stuck
  conversation loses where the work was.
- **Self-assessed progress.** Nothing stops an agent saying "done, tests
  pass". Progress cards (`workbench_show`) were meant to show progress and
  are often rejected.

kagent creates a session when an A2A message names no context, and
deduplicates on the message ID. Workbench already calls kagent over
loopback A2A with delegation tokens, receives signed push notifications,
and records which person a session is for (`watched_session`).

## Decision

**The plan lives in tables.** `work_goal` holds what is wanted (title, app,
crew, requester, source work item). `work_task` holds each step: assignee
(an agent as `namespace/name`, or a bot), status, the assignee's structured
report, the verification kind and result, attempts, and the session of the
current attempt. `work_task_dependency` holds the order. Crews, bots and
work items are referred to by TEXT id, without foreign keys.

**Each task is its own session.** `ledger.Conductor` starts a task by
sending its opening message (goal, task, what it checks, how to report)
over A2A as the goal's requester, on behalf of whoever started it. The
message ID is `<task>-<attempt>`, so a retried start lands in the same
session. The session is recorded as watched, so approvals, usage and push
notifications work exactly as for a conversation. There is no nesting
limit: a task session can propose more tasks.

**Done means independently checked.** A task moves
`pending → ready → running → awaiting_verification → done`, with `failed`
and `cancelled` beside them. The assignee's report (`work_report`) moves it
only to *awaiting verification*. What finishes it is its verification kind:

| Kind | What finishes the task | Who records it |
| --- | --- | --- |
| `checks` | a passing `build_run_checks` run, by build ID | a tester task's session (confirmed against build-mcp when a `ChecksReader` is wired), or a platform engineer |
| `reviewer` | a reviewer's passing verdict | a reviewer task's session, or a platform engineer |
| `verifier` | the Verifier tried the running app and it worked | a Verifier task's session, or a platform engineer |
| `none` | the person the goal is for signs it off | that person (or a platform engineer) |

A *check task* (`verifies_task_id` set) is a task whose job is to check
another: its `verification_kind` names the check it performs, its verdict
is recorded on the task it checks, and it is complete once that verdict is
recorded. A check task becomes ready as soon as the task it checks has
reported; other dependencies need *done*. Several checks may run on one
task (tester, then reviewer, then Verifier); the task finishes when its own
kind of check passes and none failed. Any failed check fails the attempt.
A task can never be checked by its own session.

**Retries are bounded and automatic.** A failed attempt (failed check,
reported failure, a session that ended badly, a check that ended without a
verdict) goes back to pending if attempts remain (`work.maxAttempts`,
default 3), with the failure in the next attempt's message, and its check
tasks are reset to check the new attempt. A session that could not be
started is not retried automatically. A person may retry past the limit.
Cancelling a task cancels its session and, transitively, the tasks that
depended on it.

**Sessions report back two ways.** The hooks listener passes every verified
push notification to the conductor, which reads the A2A task back from
kagent (the body is only a hint). A leader-elected sweeper reads running
tasks every 30 seconds, for lost notifications. A completed session that
never called `work_report` still only reaches awaiting verification.

**Builder phases are a template (requirement 33).** `ledger.BuilderPlan`
expands a goal into a planner task (verification `none`: the requester
agrees the plan) and one phase: builder, tester (`checks`), reviewer
(`reviewer`) and Verifier (`verifier`), each its own session. The build
task's verification is the last configured check, so it is done when the
Verifier passes and after the tester and reviewer have. The planner adds
later phases with `work_plan`'s `phases`, each after the previous build.
Agents come from `work.phaseAgents`; a missing tester, reviewer or Verifier
leaves that check out.

**Surfaces.** `WorkService` serves goals, one board per goal, app or crew
(tasks in columns by status), the person-facing transitions, and a polling
`WatchBoard` stream. Agents use `work_plan`, `work_report` and
`work_board`. Every transition writes a `work.*` audit event with the
actor (person, `agent:<ns/name>`, `bot:<name>` or `system:workbench`) and
the requester it was for.

## Consequences

- The board replaces progress cards; the conversation no longer has to
  carry state, and a stuck task is retried or reassigned without losing the
  plan.
- More sessions and model calls per phase than ADR 0006's helpers; in
  exchange each check is independent and attributable.
- The ADR 0006 helpers stay as they are until the agents are re-deployed as
  standalone Agents for the template. Running both at once would check
  everything twice.
- **Amended (integration):** `bot.Service` is `ledger.Bots`. `Agent` takes
  the goal's crew: a crew's goal names the crew's bot by name (an active bot
  only), any goal may name a bot by ID, and a bot of another crew is
  refused. Without bots a bot task still waits in *ready*.
- **Amended (integration): crew membership is checked.** Creating a goal
  for a crew needs membership (or the platform role) and a live crew;
  members see the crew's goals (`GetGoal`, `ListGoals` with the crew), and
  its whole board, as auditors do. Membership is the crew's (person or
  directory group, from the caller's token); it grants no approval rights.
- `ChecksReader` (confirming a build ID with build-mcp) is an interface
  without a real client yet; until then the tester's reported result, from
  its own session and with a build ID, is used.
