# ADR 0007: Crews: shared workspaces with their own identity, budget and policy ceiling

Status: accepted (Dec 2026). Requirement 24 and the crew half of
requirement 41 in the Kiro Crew addendum.

## Context

Until now everything in Workbench belongs to one person: a conversation, its
apps, its spend. Track A needs a *crew*: a team's shared workspace whose
members can give it work, correct it and take over each other's sessions,
whose bots run under their own identity and budget, and whose policy can be
stricter than the organisation's. Kiro Crew has this; two of its rules we do
not take: on Kiro anyone on a crew may approve, and a crew's settings can
loosen what the platform allows.

kagent facts that shape the design:

- A namespace is kagent's credential trust boundary (as `workbench-builders`
  is for the builder today). Agents, ModelConfigs and secrets are namespaced.
- kagent partitions sessions by creator in its store (`GetSession(id,
  creator)`). Its `CollectionAuthorizer` decides *whether* a verb is
  allowed, not *whose* partition is read. The only way kagent lets someone
  other than the creator read a session is a session share (`X-Share-Token`),
  and the only way to write into it is as the creator.

## Decision

**A crew is a Workbench record plus one Kubernetes namespace.** Table `crew`
(migration 000002) holds a slug, name, the namespace `crew-<slug>` (a
database check keeps the two in step), the crew's GCP service account, a
*reference* to its model gateway key (`crew-<slug>/litellm-key`, never the
key), who created it and whether it is archived. Slugs are never reused, so a
namespace never changes owner.

**Membership is by directory group or by person** (`crew_member`), with two
crew roles: `member` and `maintainer`. A person's role is the highest any of
their rows gives them, resolved from the groups in their token (the same
groups `person.groups` records). Platform engineers create, archive and
provision crews and set tool grants and budgets, since those widen what a
crew's bots can do or spend. Maintainers manage membership, the crew's name
and its policy ceiling, since those only narrow. A crew keeps at least one
maintainer row.

**Crew roles are never approval roles.** Approvals route exactly as before,
by the organisation's policy and directory groups, with separation of duties
in code, the database and promotion (ADR 0002). Nothing in `crew` feeds
`authz.Roles` or `policy.Routing`. Tests prove a crew maintainer cannot
decide a teammate's approval, even in a session shared with the crew
(`TestCrewOverAPI`, `TestMembershipGrantsNoApprovalRights`), and that no
ceiling can name a crew's own group as an approver.

**Provisioning is a plan of idempotent steps** behind three interfaces, each
with an in-memory fake:

| Step | Interface | Real implementation |
|---|---|---|
| Namespace `crew-<slug>`, labelled with the crew's ID | `Kubernetes` | controller-runtime client (`crew.Kube`) |
| GCP service account `crew-<slug>@<project>.iam.gserviceaccount.com` (hashed when longer than 30 characters) | `IAM` | IAM REST: `serviceAccounts.create` (409 is success) |
| `roles/iam.workloadIdentityUser` for `serviceAccount:<project>.svc.id.goog[crew-<slug>/crew]` | `IAM` | IAM REST: `getIamPolicy`, then `setIamPolicy` with the etag |
| Kubernetes service account `crew`, annotated `iam.gke.io/gcp-service-account` | `Kubernetes` | controller-runtime client |
| LiteLLM virtual key, alias `crew-<slug>`, metadata `crew_id`, stored in secret `crew-<slug>/litellm-key` unless already there | `ModelKeys` + `Kubernetes` | LiteLLM `/key/delete` (same alias) then `/key/generate` with the master key |

Create runs the plan; a failure leaves the crew `failed` with the error,
and `ProvisionCrew` runs it again. With `crews.kubernetes` off (the default)
crews are records only and stay `pending`. Archiving stops Workbench granting
anything through the crew at once; removing the namespace, account and key is
left to the platform team's GitOps, so nothing is deleted from the UI.

**A crew is a budget holder.** `LIMIT_SUBJECT_CREW` joins person and team in
`UsageService`; `spend_limit` accepts `crew`; `usage_record` gains `crew_id`.
The gateway's usage callback reports `crewId` from the crew key's metadata,
so the crew budget counts what its bots spent through its key, separately
from members' personal and team limits. `Meter.CheckCrew` measures it and
maintainers are notified when it is reached.

**Tool grants** (`crew_tool_grant`) list the MCP servers, or single tools,
a crew's bots may use. `Service.Allowed` combines them with the ceiling's
denied tools.

**The policy ceiling only narrows** (`crew_policy_ceiling`, JSON). It can:

- deny tools outright (glob patterns);
- add tool patterns to an existing always-ask kind, so more calls ask;
- bar the requester from deciding a kind the organisation lets them decide;
- route a kind to a non-empty subset of the organisation's approver groups;
- make every call ask, ordinary ones included, with no remembered answers.

Validation refuses, with `ErrWidens` (`INVALID_ARGUMENT`), letting a requester
decide what the organisation bars, and any approver group the organisation
does not already name for that kind; and refuses kinds the organisation does
not define. After the field checks, `Narrows(org, effective)` checks the
combined policy as a whole: every organisation kind and rule is still there,
no requester gained a decision, no approver group was added. The effective
policy (org ∩ crew) is `Service.EffectivePolicy`.

**Sessions are personal until shared.** `ShareSessionToCrew` lets a
session's creator (checked through kagent as the caller) share it with a crew
they belong to (`crew_session`). Members then:

- *see* it: `ListCrewSessions` returns it with the read-only kagent share
  token the creator minted (the web app already mints them for requirement
  14), which members present as `X-Share-Token` to read the transcript through
  kagent's own share path;
- *steer* it: `SteerCrewSession` sends their message into the session through
  the kagent loopback client *as the creator, on behalf of the member*, the
  same delegation the approval service uses to deliver decisions. The audit
  event records the member as actor and the creator as on-behalf-of.

Steering never decides an approval; a paused call is still decided only
through `ApprovalService`. Archived crews stay readable to their members and
cannot be steered.

## Why crew visibility is not in the kagent authorizer

The brief was to hook crew visibility into `authz.Authorizer` if
straightforward. It is not: allowing `Session/get` for a crew member in
`Check` would not make the session visible, because kagent then reads the
member's own partition. Making it work would mean changing how kagent
resolves the creator, which ADR 0001 rules out. The share-token and
delegated-send paths above use what kagent already supports. The check
itself is exposed as `crew.Service.CanSee` / `CanSteer(personID, groups,
sessionID)` for any Workbench surface (Teams turn driver, CLI, `/mcp`) that
needs to decide whether to act on a session for someone.

## Consequences

- Wiring still to do outside this stream: the bots stream should create bot
  agents in the crew's namespace, run them as service account `crew`, and
  point their ModelConfig at the crew's key secret; the web app needs crew
  screens.
- **Amended (integration): the ceiling is enforced.** The approval service
  takes `approval.CrewCeilings`, which `crew.Service.SessionCeilings`
  implements: the effective policy of every crew that owns a session (the
  crew of the bot running it, through `Service.BotCrew`, which the bot
  service answers, and any crew it was shared with). When a pause is
  observed, each call is classified by the organisation's policy and by
  every ceiling, and takes the most restrictive kind; routing keeps the
  requester only if every policy lets them decide, and only approver groups
  every policy names. The organisation's policy is the floor in code, not
  only in `Ceiling.Validate`: a ceiling that somehow held a looser policy
  still cannot lower a kind or add a decider (`TestCrewCeilingNeverLoosens`).
  A pause with a tool a ceiling denies is refused at once by
  Workbench (`workbench-system`), delivered to the task and audited
  (`approval.auto_decided`), and nobody is asked. `askEveryCall` skips
  remembered answers. A failure to read a ceiling fails the observation
  (the push is retried) rather than fall back to the organisation's policy.
  Tools that kagent does not pause on (a server bound without
  `requireApproval`) never reach the approval service; a crew's bots should
  bind servers whose tools their ceiling denies with `requireApproval:
  true`, or not be granted them (`Service.Allowed`).
- **Amended (integration): what others ask of crews** is in `crew/links.go`:
  `Lookup` (by ID or slug, since routing rules and Teams mentions use
  slugs), `CrewsOf` and `IsMember` (from the person's recorded groups, for
  work items, lessons and the Library), and `SessionCeilings`.
- The server's Kubernetes service account needs RBAC to create namespaces
  and to manage service accounts and secrets in `crew-*` namespaces; its GCP
  identity needs `iam.serviceAccountAdmin` on the crew project.
- Share tokens are stored in Workbench's database so members can read a
  shared session. They are read-only and revocable in kagent; unsharing
  removes the row.
- Every change is audited under `crew.*` event types with the crew's ID in
  the detail.
