# ADR 0011: Lessons: a learning loop in Workbench's Postgres

Status: accepted (Dec 2026). Requirements 37 (the learning loop) and 34
(builder lessons that carry between apps), server side.

## Context

Agents repeat mistakes a person already corrected. We want a correction or
a failed task to become a short rule that applies next time, for the right
people, and a rule that keeps coming back to become a skill.

kagent has a memory store (its `memory` table, pgvector), but it is tied to
kagent's own ADK harness and cannot be replaced, and Track A runs builders
under the Claude Code harness too. Lessons must also be visible, editable
and audited, which kagent's memory is not.

## Decision

**Lessons live in Workbench's schema** (`000006_lessons.sql`): `lesson`,
`lesson_occurrence` (one row per session a lesson came up in) and
`lesson_conflict`. Agents reach them through two MCP tools on Workbench's
`/mcp`, which every harness binds:

| Tool | When | Does |
| --- | --- | --- |
| `memory_recall` | start of every task | Active lessons that apply, ranked by similarity to a one-sentence query. |
| `lesson_propose` | when corrected, or after a failed task | Records one rule; the same rule again in another session counts a recurrence. |

People use `LessonService` (List, Get, Propose, Update, Activate, Retire,
ExportLessonToCrew, ListPromotionCandidates). Domain rules are in
`server/internal/lesson`; SQL in `store/lessons.go`.

**Scopes.** A lesson applies to a person, an app, a repository, a crew or
the organisation. Recall gathers, for the caller: the organisation's, the
requester's own, the app's (only if they own it) and its repository's,
any repository named, and the crews named (only if they are a member).

| Scope | Starts as | Who may edit, activate, retire |
| --- | --- | --- |
| person | active | that person |
| app | active | the app's owner |
| repository | active | the person who corrected it, or owners of apps in it |
| crew | proposed | crew members (never an agent) |
| organisation | proposed | the platform team only |

The platform team may act on any lesson, except exporting someone's own.
Everyone may read organisation lessons; auditors read all.

**Personal lessons never flow into a crew implicitly.** Consolidation only
compares lessons within one (scope, scope id), and the only way a person,
app or repository lesson reaches a crew is `ExportLessonToCrew`, called by
the person who owns it, into a crew they belong to. It creates a crew copy
that the crew must activate; the original is untouched.

**Similarity.** An `Embedder` (the model gateway's OpenAI-compatible
`/embeddings`) embeds each lesson. Each row records its embedding model and
size, and recall compares only like with like, using pgvector's cosine
distance. Lessons without a matching embedding, or every lesson when no
embedder is configured, rank by PostgreSQL text search over the query's
words. The column has no fixed dimension, so there is no ANN index: recall
first narrows to the caller's few scopes, which is small. If that stops
being true, fix the model and add an HNSW index.

**pgvector's schema.** The migration runs with `search_path` set to
Workbench's schema only, and pgvector lives wherever it was installed
(kagent's default is `extensions`). The migration finds that schema, installs
the extension in `public` only if it is missing (under an advisory lock, for
concurrent test migrations), and names the type with its schema. Queries
look the schema up once and name the operator (`OPERATOR(schema.<=>)`).
Production installs the extension as an administrator
(`deploy/database/grants.sql`); CI uses `pgvector/pgvector:pg16`.

**Consolidation.** A leader-elected worker runs hourly (configurable):

1. embeds lessons that have no embedding from the current model;
2. within each scope, asks a cheap model (`Summarizer`, the gateway's
   `/chat/completions`) about pairs above a similarity threshold (word
   overlap where there are no embeddings), at most 50 per run. Duplicates
   are merged into the active, most recurrent, then oldest lesson, which
   takes the merged text and the other's sessions; the other is retired
   with `merged_into`. Conflicts are recorded for a person to settle and
   shown by recall, never resolved by the model;
3. drafts a SKILL.md for each active lesson that recurred in N sessions
   (default 3) and submits it through `LibrarySubmitter`, which the
   Library (ADR 0012) implements. **Drafts are never published directly**:
   the Library reviews them like any submission. The draft carries the
   lesson's scope, so a skill drafted from a personal lesson stays that
   person's until they share it.

**Audit.** Every change writes an audit event (`lesson.proposed`,
`recurred`, `updated` with before and after text, `activated`, `retired`,
`exported`, `merged`, `conflict_flagged`, `promotion_submitted`) with the
acting principal, the person it acted for, and the session.

## Consequences

- One store serves every harness, and the lessons screen shows exactly what
  agents recall.
- Without a gateway configured, everything works except merging and
  conflict detection; recall falls back to text search.
- Crew membership comes from the crews service (`crew.Service.CrewsOf`).
  **Amended (integration):** the Library submitter is
  `library.LessonSkills`: a drafted skill becomes a draft version, never a
  publish. A person's lesson becomes their personal draft, a crew's a crew
  draft owned by the lesson's author (who must be in the crew), an
  organisation lesson an organisation draft; app and repository lessons,
  which have no Library scope, become a personal draft of their author. A
  second lesson drafting the same skill name adds a pre-release
  (`0.1.0-<lesson>`), since versions never change. Without the Library,
  promotion candidates are listed but not submitted.
- Repository lessons are recalled by anyone whose agent names the
  repository. They should hold engineering rules, not personal data; the
  tool description says so.
- Lessons are text a person or agent wrote; agents are told never to put
  secrets or personal data in them, and every lesson is visible to the
  people it applies to, so a bad one is seen and retired.
- **Amended (deployment):** pgvector reaches kagent's bundled PostgreSQL as
  `workbench-postgres` (`deploy/database/Dockerfile`), built FROM the exact
  alpine image kagent installs with pgvector compiled in. Switching an
  existing database to the Debian-based `pgvector/pgvector` image failed on
  the test cluster: that image runs postgres as uid 999, not alpine's 70, so
  it could not read its TLS certificate, and glibc sorts text differently
  from musl, which would leave text indexes wrong. `up.sh db-rollback` puts
  the database back on kagent's own image.
