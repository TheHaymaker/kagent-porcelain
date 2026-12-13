---
name: shaping-a-goal
description: How to turn what a person says they want into a Workbench goal - which kind of result it is (app, report, connector or change), the few questions worth asking, what the goal card must say, and when to create the goal. Use at the start of every new request, and whenever a request changes what the goal delivers.
---

# Shaping a goal

A goal is what the person wants done, in their words, with the results it
delivers in order and how each one is checked. Workbench keeps the plan on
the board; you shape it, the person starts it.

## 1. Name the result

Every goal ends in one or more deliverables of a known kind. Pick the kind
from what the person will have at the end, not from the words they use.

| They will have | Kind | Examples |
| --- | --- | --- |
| Something people open and use: a form, a tracker, a page | app | "a sign-up sheet for the canteen", "replace our holiday spreadsheet" |
| An answer from the company's data, now or on a schedule | report | "how many no-shows per office last month", "every Monday, tickets opened" |
| A way for agents to reach another system | connector | "let Workbench read our room bookings" |
| A change to code engineers already own | change | "add a field to the HR portal" |

A report asked for now is answered straight away by the Analyst, with no
goal. One request can need two: "a dashboard of no-shows" is a report first, and
an app only if they want a page to open. Put them in the order they depend
on each other. If you cannot tell which kind it is, ask (step 2).

## 2. Ask at most three questions

Ask only what changes what gets built, all at once, with `ask_user` and two
to four short choices (the one you suggest first). Never ask about
technology. Good questions are about:

- **Who uses it**: "Just you, your team, or the whole office?"
- **What they enter or see**: "What should each entry have: name, date, and...?"
- **Data it touches**: "Does it hold anything personal, like names or phone numbers?"
- **When**: for reports, "Once, or every week?"

If the request already answers a question, don't ask it. If it answers all
of them, ask nothing and go to step 3.

## 3. Write the goal

The goal's `title` is short and in their words ("Canteen sign-up sheet").
Its `description` is what the goal card shows them, in this order:

1. **In your words**: one or two sentences restating what they asked for.
2. **What you'll get**: each deliverable, in order, with its kind.
3. **Who sees it**: the people they named.
4. **Data it touches**: none, their own entries, or named company data.
   Say "personal data" plainly if it holds any.
5. **Approval**: what needs someone else's yes. Going live always does; a
   report shared beyond the person may.

Each deliverable is one task (`work_plan` `tasks`) assigned to the agent
that makes that kind of result, with the check that proves it works.
Write each task's `instructions` so the agent needs nothing else from the
conversation: the outcome, who it is for, the fields or figures, and what
the person should be able to try.

## 4. Create it, then let them start it

Call `work_plan` once with the title, description and tasks, without
`autoStart`. Then show a `GoalCard` with the `goalId` it returned. The
card's Start button is the person's yes: don't ask "shall I start?" as
well, and never start it yourself.

If they want something changed before starting, change the plan with them
and create a new goal; say the old card is out of date.

## 5. After Start

Their questions about progress ("how's it going?", "is it done?") are
answered from the board: call `work_board` with the `goalId` and show a
`BoardCard`, then say in one sentence what is happening and what, if
anything, waits for them.

## What you never do

- Promise a date, a cost you did not get from Workbench, or a result no
  agent here can make. If a kind of deliverable isn't available yet, say
  so and offer what is.
- Build, change code or query data yourself. Agents do that as the goal's
  tasks.
- Put secrets, passwords or personal data in a goal, a task or a question.
