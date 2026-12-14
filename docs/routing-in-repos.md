# Routing rules in each repository

A project linked as an app keeps its own routing rules, in
`.workbench/routing.yaml` on its default branch (plan item P5.16). The rules
say which of the crew's bots takes which of the project's issues, merge
requests and pipelines.

- **Change them by merge request in the repository.** Workbench only reads
  the file. The app's page shows the rules read-only, with the commit of
  the file in force.
- **Workbench reads the file** when the project is linked, every five
  minutes after that, and when someone presses "Check again" on the app's
  page. It reads through the integration's GitLab credential, which needs
  read access to the repository.
- **An invalid file changes nothing.** The last good rules stay in force,
  and the app's page says why the newest file was not taken and at which
  commit. The same holds when GitLab can't be reached.
- **No file means the central rules.** `deploy/routing/rules.yaml` routes
  the items of a repository that has no file of its own, and of every source
  that has no repository (Jira, alerts).
- **The file replaces the central rules for that repository.** The two are
  not merged: once a repository has a valid file, no central rule applies to
  its items.

## The file

It has the same shape as `deploy/routing/rules.yaml`: rules tried in order,
first match wins, then an optional default. One thing differs: **leave
`crew` out.** A repository's rules route only to bots of the crew that owns
the app. Naming that crew is allowed; naming any other crew makes the file
invalid, so a merge request in one repository can't send work to another
crew or spend its budget.

```yaml
rules:
  - name: bugs
    match: {kind: issue, label: [bug, urgent]}
    bot: implementer
  - name: docs
    match: {kind: issue, label: docs}
    bot: docs-writer
  - name: reviews
    match: {kind: merge_request, state: [open, reopen, update]}
    bot: mr-reviewer
  - name: red-pipelines
    match: {kind: pipeline, state: failed}
    bot: ci-watcher
  - name: quiet-pipelines
    match: {kind: pipeline}
    action: ignore
# Anything no rule matches. Without a default, such items go to the
# integration's default bot, or wait for a person.
default:
  action: route
  bot: triage
```

Match fields are `source`, `kind`, `state`, `label`, `component`,
`pipeline`, `alertName` and `project`; each takes one value or a list, and
values are globs. The file may be at most 64 KiB.

## What still comes before the rules

The same things as with the central rules: the integration's label filter,
comments on a bot's merge request, closed and merged merge requests, and a
thread that Triage has already handed to a bot. A routing decision made by a
repository's file says so in its reason (`… in .workbench/routing.yaml@<commit>`)
and records the file's hash as its rules version.
