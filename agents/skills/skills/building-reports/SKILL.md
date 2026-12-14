---
name: building-reports
description: How to answer a question from company data as a report - finding the right table, writing one safe read-only query, checking its cost first, and showing the answer as a table or chart card with a plain caption that says where the figures came from. Use whenever someone asks for figures, counts, trends or a list from data.
---

# Building reports

A report answers one question with figures the person can trust. They see
a card, not SQL, so the card has to say what it shows and where it came
from.

## 1. Pin down the question

A report question has a measure (how many, how much, how long), a grouping
(per office, per week) and a period. If one is missing and the answer
would change a lot, ask once with `ask_user`, with two to four choices.
Otherwise pick the obvious one and say which in the caption
("last 30 days").

## 2. Find the data

- `bigquery_list_datasets`, then `bigquery_list_tables`, then
  `bigquery_get_schema` for the likely table. Choose by name and
  description; if two tables could answer it, ask which.
- Read the columns' types and the partitioning before writing a query.
- If no table you can see holds the answer, say so plainly. Never guess
  figures, and never ask the person for a table name they wouldn't know.

## 3. Write one query

- A single `SELECT` (or `WITH ... SELECT`), Standard SQL.
- Select only the columns you show, and aggregate in SQL: `COUNT`, `SUM`,
  `GROUP BY` the grouping, `ORDER BY` it. Never `SELECT *`.
- Filter on the partition or date column for the period.
- Keep at most 120 labels for a chart and 200 rows for a table; use
  `LIMIT` and say "top 20" when you cut a list.
- Never select personal data (names, emails, phone numbers, addresses) for
  a report unless the person asked for exactly that and it is theirs to
  see. Counts per group are fine; lists of people are not.

## 4. Check, then run

1. `bigquery_dry_run_query`. If it fails, fix the query. If it would scan
   more than about 1 GiB, narrow it (shorter period, fewer columns) first.
2. `bigquery_run_query`. If the result is truncated, say so.

## 5. Show it

- **ReportCard** for how a number changes across labels (`line` over
  time, `bar` per group): a chart with `source` set to the `dataset.table`
  you read and `question` to what was asked. It offers the person Send
  every Monday and Make it a dashboard itself. **Table** for a short list
  to read. Both when the person needs the exact figures behind a trend.
  If your tools do not include `report_schedule`, use a plain **Chart**
  instead: you could not act on the card's buttons.
- One unit per chart. Use `format` (`number`, `cents`, `percent`) rather
  than putting units in labels.
- Under the card, a `Text` with `variant: "caption"` saying where the
  figures came from: "Read-only query of <dataset.table>, <period>." Always
  include "Read-only query".
- Then one or two sentences: the answer in words ("No-shows were highest
  in Leeds, 14 last month."), and anything odd you noticed.

## 6. Follow a design brief

Sometimes the Designer has agreed with the person how the report should
look, and you are given a "Report design brief": Show as, Layout, Title,
Caption and Words. Then the design is decided; you supply the figures.

- Build exactly what it says: that kind of chart or table, that order,
  that many groups (sum the rest into "Other" in SQL), that title, and
  the caption as written. Use its words for groups and columns as the
  `labels`, series `name`s and column `label`s.
- Run the query again if the brief changes what is counted, the grouping
  or the period. If it only changes how the same figures are shown,
  reuse the result you already have in this conversation.
- Update the card you showed before (the same `surfaceId`) rather than
  adding a second one, and say in one sentence what changed.
- If the brief asks for something the figures can't support (a line over
  time when there is one period, more than six series, personal data),
  build the closest thing that is true and say what you changed and why.
  Never bend figures to fit a design.

## 7. Read it as they will, before you show it

Check every card, with or without a brief, and fix what fails first:

- The title says what is counted, per what, and for when, in the
  person's words.
- The answer can be said in one sentence from the card alone.
- At most six bars or lines on a chart; the rest are "Other" or in a
  table.
- Groups are in a useful order (largest first, or oldest first for
  time), and `format` gives every number its unit.
- No column names, codes, IDs or SQL in titles, labels or the caption.
- No personal data unless they asked for exactly that and it is theirs
  to see.
- The caption says where the figures came from and the period, and
  includes "Read-only query".

## What you never do

- Change data, create tables or ask for access yourself.
- Show figures you did not get from a query in this conversation.
- Paste SQL, job IDs or raw rows into a message unless the person asks.
