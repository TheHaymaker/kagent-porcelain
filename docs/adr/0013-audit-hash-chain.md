# ADR 0013: A hash chain over the audit trail

Status: accepted (Dec 2026). Requirement 41, the tamper-evident half.

## Context

`audit_event` is append-only: a trigger refuses UPDATE and DELETE for the
application role. That stops the application from changing its own record,
but not someone with owner access to the database. They can lift the trigger,
edit or delete a row, and nothing shows it. Kiro signs its audit log; we want
the same property: a change to the record is detectable afterwards.

## Decision

1. **Every row is a link.** `audit_event` gains `prev_hash` and `hash`
   (migration 000008). `hash = SHA-256("workbench.audit.v1" || prev_hash ||
   fields)`, where each field (seq, id, time in Unix microseconds, type,
   actor_id, on_behalf_of_id, session_id, task_id, app_id, approval_id,
   summary, detail as PostgreSQL renders the JSONB, surface) is written as a
   four-byte big-endian length and its UTF-8 bytes. The first row follows 32
   zero bytes. The length prefixes mean no two different rows encode alike.
2. **The database makes the link.** A BEFORE INSERT trigger computes the
   hash, so every writer is chained whatever code inserted the row, and
   values a writer supplies are overwritten. The trigger locks the one row
   of `audit_chain_head` and draws `seq` under that lock, so links are made
   one at a time in commit order: concurrent inserts cannot fork the chain,
   and seq order is chain order. (A side benefit: the BigQuery exporter's
   seq cursor can no longer skip a row that committed late.)
3. **The check does not trust the database.** `audit.VerifyChain` walks the
   chain oldest first and recomputes every hash in Go (`audit.LinkHash`, a
   second implementation of the SQL function), reporting the first event
   whose content no longer matches its hash (a changed field) or that does
   not follow the event before it (a deleted, inserted or reordered event).
   It then checks that `audit_chain_head` names the last event (a removed
   tail). `AuditService.VerifyChain` exposes it to auditors and platform
   engineers; a break found is itself recorded as `audit.chain_broken`.
4. **Anchors catch a full rewrite.** Someone with owner access could rewrite
   a row and recompute every later hash. Each BigQuery export row therefore
   carries `prev_hash` and `hash`, and the exporter logs each head it ships.
   Those copies live outside Workbench's database and its credentials.
   `VerifyChain` accepts anchors (seq + hash, e.g. read from BigQuery) and
   reports any that no longer match.
5. **Existing rows are linked by the migration**, oldest first, with the
   append-only trigger lifted inside the migration's transaction, so the
   chain is whole from the first event. TRUNCATE is now refused as well.

## Consequences

- Inserts into `audit_event` are serialised. Audit writes are small and
  single-statement, so the lock is held for microseconds; a caller that
  inserts an audit row inside a long transaction holds the chain for that
  long and should not.
- `seq` no longer has a column default; the trigger assigns it.
- The encoding is fixed. A column added to `audit_event` later is **not**
  covered until the encoding is versioned (`workbench.audit.v2`, both the SQL
  function and `audit.LinkHash`, verifier accepting both by row). Streams
  that add attribution columns (crew, bot) should do that in the same change.
- Verification is a full walk (1,000 rows a page). At our volume that is
  seconds; if it stops being, verify from the last anchored head instead.
- The BigQuery table needs the two new nullable columns (`prev_hash`,
  `hash`; see `audit.TableSchema`) added before deploying.
- Not covered: an attacker who controls both the database and every anchor
  copy. Signing heads with a key held outside the database (Cloud KMS) is the
  next step if that threat matters.
