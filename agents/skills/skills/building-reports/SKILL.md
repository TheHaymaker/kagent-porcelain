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

## What you never do

- Change data, create tables or ask for access yourself.
- Show figures you did not get from a query in this conversation.
- Paste SQL, job IDs or raw rows into a message unless the person asks.
