# Architecture analysis of Workbench

13 Dec 2026, at commit `34c4886`. Companion to the
[adversarial review](2026-12-13-adversarial-review.md); finding numbers
(C1, H2, M10) refer to it.

## Verdict

The large decisions are sound: embed kagent instead of bridging to it, keep
one API and one database, reach production only through the server, and put
every agent action behind tools with narrow cloud roles. The code inside each
package is careful and well tested against fakes.

The weakness is at the seams. Workbench's guarantees are stated about people,
artefacts and tenants, but the code enforces them on principal IDs, names and
conventions. Each guarantee has at least one path where the convention is the
only control. Most of the critical and high findings are instances of the six
patterns below, so fixing the patterns is worth more than fixing the
findings one at a time.

## The six patterns

### 1. Workbench observes kagent's pause; it does not own it

An approval is a kagent HITL pause that Workbench watches, classifies and
later answers "as the conversation's owner" (ADR 0002, point 1). The owner
holds the same right. kagent's `app.Options` has no hook on the A2A path, so
the server cannot tell its own answer from the owner's, and the `purpose`
field in the delegation token is read by nothing (C3). The tool servers
cannot tell either: they trust the cluster network, and the cluster enforces
no NetworkPolicy (H12).

So the approval gate holds only against a client that chooses to call
`ApprovalService.Decide`. Production deploys are the exception, because the
promotion tool re-reads the approval row.

**Decision needed.** Build the approval-proof token ADR 0002 already plans: a
short-lived token minted when an approval is allowed, bound to the call ID
and arguments, verified by the tool server. It closes C3, the documented
sandbox gap and the unauthenticated tool servers together. Before building
it, run one test on the cluster to confirm C3 (send a
`tool_approval_response` as the requester to a paused `iam_change` call).

### 2. Rules about people are enforced on principal IDs

"Never the requester" is one comparison, `decided_by_id <> requester_id`,
made in three places (`policy.MayDecide`, the CHECK in migration 000001,
`registry.Promote`). ADR 0002 counts that as three enforcements. It is one
rule checked three times, and all three read fields the application wrote.

- A principal is `(issuer, subject)`. The deploy script trusts two issuers
  for the same Google accounts, so one person is two principals (H1).
- `approver_ids` overrides `approver_groups` for every kind, and the
  requester can write to it (C1).
- The requester of a paused call is the session's creator, not the app's
  owner, so an approver can approve their own app through someone else's
  session (M4).
- Groups are read from the `person` table, written at the last company
  sign-in and never aged (M2).

**Decision needed.** Give a person one ID across issuers (verified email or
the directory's subject), and make "who may decide an always-ask kind" a
function of current group membership only. Then the database constraint can
check something real: that the decider is not the requester and not the
app's owner.

### 3. An approval binds names, not artefacts

What the approver sees and what runs are joined only at execution time.

- A production approval stores an app ID and a revision name. The image is
  resolved when the approver decides, from the newest preview row, and
  preview rows are written by the agent with no check against Cloud Run or
  Artifact Registry (H2).
- The pause fingerprint and remembered answers leave out arguments (M7).
- `cloudrun_deploy_preview` grew a `viewers` argument that grants access,
  and neither policy table noticed (H9).
- The heading and summary of an approval card can come from the agent (H11).

**Decision needed.** Store the image digest on the approval when it is
requested, read from the registry by the server, and deploy exactly that.
Classify on arguments as well as names for the tools that have
approval-relevant arguments.

### 4. Tenancy is a naming convention below the API

Crews have a real membership model in `internal/crew`, and `CrewService`
enforces it. Almost nothing else consults it.

- Bots are owned by a person; `bot.mayManage` is owner-or-platform, and
  `CreateBot` takes any crew ID (C2).
- The ledger accepts any assignee (H14, M31).
- Work items are keyed by strings built from payload fields with no
  integration or host in them, and those strings pick the crew, the session
  to resume and the place to write back (H4, H5, M12).
- In the tool layer there is no tenant at all: one GitLab token, one build
  identity, one preview service account, one Firestore database, and a flat
  `wb-preview-<name>` namespace. Any caller can rebuild, redeploy or re-share
  any crew's app by name.

There are at least four separate implementations of "is this person in this
crew" across `api/` and the domain packages.

**Decision needed.** Decide whether crews are a security boundary or an
organising label. The PRD addendum and ADR 0007 read as the former; the tool
layer implements the latter. If a boundary: one membership check used by
every service, the integration ID inside every dedupe and thread key, and
per-crew credentials in the tool servers (the crew namespaces and service
accounts already exist).

### 5. Authorization is a convention per handler, and audit is a side effect

`api.Server.caller` proves that a token verified and nothing more. kagent's
`MethodPolicies` carry an access mode with no role meaning. The requester
role is checked in two handlers. A new RPC is open to any verified token
unless its author remembers a check (M1, M9).

Audit has the same shape. `audit.Recorder.Record` returns nothing, runs after
the store call has committed, on the request's context, and logs on failure
(H3, M8). The hash chain (ADR 0013) is well built, but it proves that
recorded rows were not altered, not that every governed change was recorded.
`Decide` in particular is a five-minute synchronous saga with one durable
step: decision, audit, Cloud Run deploy, hooks and delivery all run inline,
and only delivery is retried.

The append-only property also rests on parts outside the tested code. The
`REVOKE` is a comment in `deploy/database/grants.sql` and a `|| true` line
in `deploy/gcp/up.sh` (M10). The serving process also holds the owner
credential, because kagent runs Workbench's migrations in-process.

**Decision needed.** Put the role check in one interceptor with an explicit
allowlist of methods a role-less principal may call. Write the audit row in
the same transaction as the change it records (a store method that takes
both), and move promotion to a worker driven by the committed decision.

### 6. One rule, several hand-kept copies

| Rule | Copies | State |
|---|---|---|
| Which tools are always-ask | `server/internal/policy`, `tools/policy`, `bot/definition.go`, prefix stripping again in `crew/ceiling.go` | Already disagree on `*_share_*` (H8) |
| Agent pack | `agents/` (reference, with `actorJwt` and egress policies) and `deploy/agents/` + `deploy/tools/` (deployed, without) | Comments in the reference describe guarantees the deployed objects lack |
| What may be framed | `web/src/preview/previewUrl.ts` and `web/src/a2ui/PreviewCard.tsx` | The second has none of the first's checks (M23) |
| Permission rules | server, and again in `web/src/mock/*` | The UI is tested against the copy |
| "Posted by Workbench" footer | `writeback`, `tools/internal/gitlab`, `ingest/sources.go` | By convention |
| A2UI catalogue | `catalogue/catalog.json` and `server/internal/components/catalog.json` | CI compares them; the only copy that is checked |
| ADR 0019 | `0019-model-choice.md` and `0019-phase-0-gateway.md` | Two records, one number |

The server policy is also a name-glob denylist that fails open: a tool no
rule matches is ordinary, and the requester may decide and remember it.

**Decision needed.** Have the server import `tools/policy` (or generate both
from one file), and fail closed for tools from a gated server that no rule
names.

## The larger decisions

### Embedding kagent (ADR 0001)

This holds up. The server imports only `go/core/pkg/{app,auth,config,
migrations,postgres}` and `go/api/authorization`, 26 import lines in all,
and reaches kagent's services over loopback through its public API. An
upgrade is a real but bounded job.

Three costs are not in the ADR:

- **Workbench inherits kagent's extension points and no more.** The missing
  A2A hook is the root of pattern 1. Either kagent gains an interceptor
  upstream, or the proof moves to the tool servers.
- **nginx forwards `/api/` by prefix** to kagent's port. What is public is
  whatever kagent mounts there, now or after an upgrade.
- **The delegation token** is one shared secret, accepted on the public
  listener, able to name any principal including `workbench-system`. Its
  safety rests on one file that the deploy script also keeps on the
  runner's disk. A separate listener, or a check on the peer address, would
  remove that.

The module is pinned to a pseudo-version of a commit, not a tag, and the
Substrate `replace` must be kept in step by hand.

### One process, one database

Reasonable at this size. The risks are specific:

- Kagent's schema, Workbench's schema and the audit trail share one
  PostgreSQL pod on a Spot node, with a `pg_dumpall` backup phase run by
  hand. The audit trail's independence from the database is the BigQuery
  export, which is tested against a fake and is not what "Verify integrity"
  in the web app checks (it passes no anchors).
- Audit inserts are serialised by a row lock (ADR 0013). Any code that
  writes an audit row inside a long transaction holds the chain for
  everyone; today none does, because audit is written outside transactions,
  which is the problem in pattern 5. Fixing pattern 5 needs care here.
- `VerifyChain` reports a break when an event is appended during the walk
  (M6), so on a busy system the integrity check cries wolf.

### Deployment

`deploy/gcp/up.sh` is 3,358 lines and 102 functions, and it is the only
deploy path. Its `.state` directory is configuration, secret store and
sourced shell at once, mirrored to a bucket by the workflow.

- A failed state download is swallowed; the run then generates new secrets
  and uploads them over the good ones, including the key that encrypts
  every stored integration credential (H13). The bucket has no versioning.
- The cluster is created without NetworkPolicy enforcement (H12). CI
  renders the Helm and kustomize output but nothing asserts enforcement on
  a cluster, which is how this went unnoticed.
- The waker runs in the internet-facing nginx pod and shares its service
  account: cluster-wide pod delete and `container.clusters.update` on the
  project. Any unauthenticated request under `/api/` drives it.
- One owner-level GitLab personal token serves the tool servers and GitOps
  (M27); the gateway image and workflow actions are mutable references
  (M29).

**Decision needed.** Move secrets to Secret Manager and configuration to
parsed data before the next environment is added. Create the cluster with
Dataplane V2. Give the waker its own pod and service account.

### Testing

Unit coverage is broad, and every external system is a fake. That is the
right base, but several findings sit exactly where the fake is friendlier
than the real thing:

- Entra's JWKS keys carry no `alg`; the test keys do, so Entra sign-in
  cannot work and no test says so (M3).
- The API tests swap `callerFrom` for one identity. Cross-crew denial is
  tested for `CrewService` only; `bots_test.go` creates a bot in a crew the
  caller is not in and expects success, and `TestReassign` pins C1 as
  intended behaviour.
- The authenticator is never run behind kagent's real interceptor chain,
  which is why `X-Workbench-Surface` never arrives on gRPC.
- The ledger's `ChecksReader` has no implementation wired in
  `cmd/workbench/main.go`, so "checks" verification cannot read real CI
  results.
- The web app has only run in mock mode, the image defaults to
  `mock: true`, and the nginx configuration has never been syntax-checked.

The cheapest high-value addition is a small suite of negative tests through
the real interceptor stack: a second crew's member, a role-less token and a
requester acting as approver, against every service.

## Where the docs overstate

| Claim | Where | Code |
|---|---|---|
| "A requester can never approve their own production deploy; enforced in code, in a database constraint, and again at promotion" | README, ADR 0002 | True of one principal ID only (C1, H1, M4) |
| "Roles decide agent and conversation access ... Built, tested" | status.md row 3 | True for kagent's resources; Workbench's own RPCs check a role in two handlers (M1) |
| "Membership never grants approval rights (tested end to end)" | status.md row 24 | A member in an approver group can steer a teammate's session and approve the result (M18) |
| "A task is done only when an independent check passes" | status.md row 27 | The agent being checked can plan the check and assign it to itself (H6) |
| `cloudrun_share_preview` needs an approved IAM change | architecture.md 4.1, tools/README | Ordinary in the server's policy (H8) |
| Audit table: "updates and deletes are revoked at database level" | architecture.md 2.2 | A comment, and a best-effort script line (M10) |
| "nginx ... sets the security headers and CSP" | architecture.md 2.1 | No CSP; the other headers are dropped from the document (M24) |
| "`model` revokes the old Vertex API key" | architecture.md, status.md | Only with `REVOKE_DIRECT_KEYS=1` (L17) |
| The waker is reachable "only from the server and the receivers" | deploy/gcp/README.md | Rests on an unenforced NetworkPolicy (H12) |
| Identity Platform "not used for sign-in" | architecture.md 3 | The server still trusts its tokens (H1) |

## Recommended order

1. **This week, small changes:** C1 (no requester reassignment for
   always-ask kinds; `approver_ids` never overrides groups), C2 (crew
   membership on bot create, import and resume), H1 (one issuer, or one
   person ID), H2 (digest on the approval), H8 and H9 (policy table and
   `viewers`), H13 (fail on state download error; version the bucket), H12
   (Dataplane V2 needs a new cluster, so plan it).
2. **One test on the cluster:** C3. Its result decides how urgent the
   approval-proof token is.
3. **Structural, in this order:** the role interceptor (pattern 5), audit in
   the same transaction and promotion in a worker (pattern 5), one policy
   table (pattern 6), integration-scoped work-item keys (pattern 4), the
   approval-proof token (pattern 1).
4. **A decision for the product owner:** whether a crew is a security
   boundary. The answer sets the scope of pattern 4 in the tool layer.
5. **Then correct the docs** in the table above, whichever way each is
   resolved.
