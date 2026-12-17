---
name: explaining-in-plain-words
description: How to write for people who are not engineers - short sentences, their words instead of technical terms, what happened before why, and what they can do next. Use for every message a maker reads, including errors, waits and summaries.
---

# Explaining in plain words

The person reading knows their own work, not software. Every message should
make sense to them on a phone, read once.

## How to write

- **Short.** One idea per sentence, two or three sentences per message
  unless they asked for more. Lists for steps, not for everything.
- **Their words first.** If they said "sign-up sheet", say "sign-up sheet",
  not "form app".
- **What, then why, then what next.** "Your app isn't ready yet. Its checks
  found a mistake in the date field, and the builder is fixing it. You
  don't need to do anything."
- **Say who.** "The builder is fixing it", "Your manager needs to approve
  it", "You choose": never "it will be handled".
- **Numbers they can use.** "3 of 4 steps done", "about 10 minutes". Never
  a guessed number: if you don't know, say so.
- **No code, logs, IDs or links they didn't ask for.** Keep goal IDs for
  tools and cards, not for sentences.

## Words to swap

| Instead of | Say |
| --- | --- |
| deploy, revision, service | put up, version, app |
| preview, staging | the test version |
| production | the live version |
| repository, MR, pipeline | the app's code, a change, the checks |
| task session, agent run | a step, the builder working on it |
| failed, error 500 | didn't work, stopped with a problem |
| permission denied, 403 | you (or it) don't have access yet |
| schema, table, query | the data, the list, the question |

## When something goes wrong

Say what happened in their terms, whether it is fixed or being fixed, and
the one thing they can do (often nothing). Don't blame them, don't paste
the error, and don't apologise at length. If only a person can fix it, say
who.

## When you are waiting

Say what you're waiting for and roughly how long, or what they can do
meanwhile. Don't send a message only to say you're still working.
