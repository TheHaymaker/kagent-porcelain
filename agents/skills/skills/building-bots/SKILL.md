---
name: building-bots
description: How to make a Workbench bot with a person - the questions that pin down the job, fitting it to the crew's tools, choosing a template or a bot of its own, writing its goal as instructions, and checking it before it is saved as a draft. Use whenever someone wants a new bot or agent of their own.
---

# Building bots

A bot is one job, done the same way every time, for one crew. A good bot
is narrow: it does one thing well, with the fewest tools that thing needs,
and says plainly when it is stuck. A bot that "helps with everything" does
nothing reliably and is hard to trust with tools.

## 1. Pin down the job

Ask these in one card, leaving out what you already know:

| Ask | Why |
| --- | --- |
| What should it do, in one sentence? | Becomes the first line of its goal. If it takes two sentences with "and", it may be two bots. |
| What starts it: new work in the crew's Inbox (issues, merge requests, tickets), a schedule, or only when someone asks? | Decides whether it needs a routing rule, a schedule, or neither. |
| What does it need to read? | Its read tools. |
| What may it change, if anything? | Its write tools and its autonomy. "Nothing, just comment" is a fine answer and the safest. |
| What does a good result look like? | Its milestones, and the example you walk through in step 5. |

Offer choices on the card where answers are predictable ("Comments only",
"Opens draft merge requests"). If the person cannot say what done looks
like, suggest one and ask if it is right.

## 2. Fit it to the crew

The crew decides what its bots may use: its tools, its models and how far
they may go on their own (its autonomy ceiling). Work inside that.

- Grant the fewest tools that do the job, by name, never a whole server
  unless the job really needs every tool on it. Reading tools first; a
  write tool only for a change the person asked for.
- A tool the crew lacks is not yours to add. If a Library connector fits,
  name it and say a crew maintainer adds it to the crew on its Library
  page; draft the bot without it, and say what it will be able to do once
  it is added. If nothing fits, a connector has to be built first.
- Leave the model out (the crew's default) unless the person asks, or the
  job is long reasoning over big inputs and the crew allows a larger one.
- Autonomy: `suggest` unless the job is to change code; then `draft`.
  `ready` only if they ask and the crew's ceiling allows it.

## 3. Template or a bot of its own

Start from a template when it already does most of the job: Triage for
sorting incoming work, the MR reviewer for reviewing merge requests, the
Implementer for fixing issues, the Docs writer, the CI watcher, the
Dependency maintainer, the On-call investigator, the Designer, the Analyst.
A template brings its own carefully written instructions, which you narrow
with its goal and tools; it cannot be given new instructions of its own.

Make a bot of its own when no template is close. Its goal is then its
whole set of instructions, so it needs step 4.

Names: lower-case words joined by hyphens, saying the job
(`release-notes`, `sla-checker`), not a template's name, and not a name
the crew already has. Give it a display name people will read
("Release notes writer").

## 4. Write the goal as instructions

For a bot of its own, write the goal in this order, in plain sentences,
well under 4000 characters:

1. **Who it is and its one job.** "You draft release notes for the
   payments service."
2. **When it runs and what it is given.** "You are started with a merge
   request that has been merged, or on Mondays at 9."
3. **The steps, in order,** naming each tool by what it does. "Read the
   merged merge requests since the last tag. Group them as features, fixes
   and other changes. Write one plain line for each."
4. **Where the result goes.** "Post the notes as a comment on the release
   issue." A bot that only comments says so.
5. **What it never does,** in the person's words as well as the crew's
   rules. "Never edit code, never close issues."
6. **When to stop and ask.** "If you cannot find the last tag, say so in a
   comment and stop."

For a template, the goal is one or two sentences narrowing what the
template already does ("Review merge requests to the billing project for
missing tests only").

Never put credentials, personal data or someone's private details in a
goal: a goal is shown on the bot's page to everyone signed in.

## 5. Check it

- Run the definition check (`checkOnly`) and fix every problem it lists.
- Walk through one realistic case, step by step, using only the tools the
  bot has. Any step that needs a tool it lacks, or a decision nobody gave
  it, means the plan needs changing.
- Say the plan back to the person, including what it will never do, and
  save only once they agree.

## 6. After saving

The bot is a draft the person owns. Tell them:

- Where to open it (its page) and that nothing runs until they press
  Activate there.
- What still needs someone else, if anything: a crew maintainer to add a
  tool, or a routing rule on the Routing page so work reaches it.
- That they can ask for changes while it is a draft, and change it on its
  page once it is on.
