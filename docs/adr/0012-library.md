# ADR 0012: The Library: one registry, one lifecycle, one review gate

Status: accepted (Dec 2026). Requirement 29 (Must) and the groundwork for
requirement 30 (app views SDK).

## Context

Definitions live in Git today: six skills in `agents/skills`, shipped as one
OCI Agent Plugins image; agents, tool servers and egress as kagent manifests
in `agents/`. Nothing versions them, nothing says who wrote them or whether
they were reviewed, and a crew cannot pick one up without copying YAML. The
addendum asks for one registry with five entry kinds. `internal/registry` is
already the app catalogue, so this one is called the **Library** (package
`server/internal/library`, `LibraryService`).

## Decision

**One model for five kinds.** A `library_entry` is a named definition of one
kind (`agent`, `skill`, `mcp_server`, `workflow`, `app_view`) in one scope
(`personal`, `crew`, `organisation`), with provenance: owner, author and the
lesson it was promoted from, if any. A `library_version` is one semver of it
with its manifest (JSONB) and files. A `library_install` records a request to
put a version into a crew. Each kind's manifest is a Go struct
(`manifest.go`), decoded strictly (unknown fields are errors) and validated
when the draft is created, so review is about content, not syntax.

| Kind | Manifest holds | Installed as (rendered YAML) |
|---|---|---|
| agent | AgentTemplate or its fields (ModelConfig ref, prompt, tool bindings, digest-pinned skill plugins), Harness ref, EgressPolicy refs | `AgentTemplate` (unless it references one) and `Agent` in `crew-<slug>` |
| skill | SKILL.md bundle (front matter must name the skill) | JSON patch adding the artifact to a named AgentTemplate's `spec.plugins` |
| mcp_server | URL, protocol, actor-JWT audiences, egress needs (Secret refs, never secrets), tools and their policy classes | `RemoteMCPServer`, `EgressPolicy`, and `policy-entries.yaml` to fold into the approval policy |
| workflow | bot, agent, trigger, steps, verification, write-back, heartbeat, routing | `bot.yaml` and `routing-rules.yaml` (Workbench records, read from Git) |
| app_view | title, data sources, required roles, renderer | `app-view.yaml` (Workbench record) |

**One lifecycle.** draft → in_review → published → deprecated → retired, with
in_review → draft when a review refuses, and draft → retired to abandon.
`CanTransition` holds the table; the store applies each change only if the
version is still in the expected state, so two deciders, or a decider and the
reconciler, cannot both apply one.

**Versioned and digest-pinned.** Submitting a draft builds a deterministic
single-layer OCI image (sorted entries, fixed times) and pushes it to Artifact
Registry under `<repository>/<kind>/<entry id>:<semver>`. From then on the
version is `repository@sha256:…`; a CHECK constraint refuses anything past
draft without a digest. A skill's layer is laid out exactly as
`agents/image/skills.Dockerfile` builds today (`plugin.json` +
`skills/<name>/…`), so kagent mounts it as `spec.plugins[].source.oci`. Every
artifact also carries `workbench-library.json` (kind, name, version, manifest).
Versions never change: a new semver is a new version. `OCIPusher` has a
memory fake and a thin client over the OCI distribution API (HEAD, POST, PUT
blobs; PUT manifest) that uses the server's Google credentials.

**One review gate: `library_publish`.** Publishing is a new approval kind
(`policy.LibraryPublish`), opened through `ApprovalService`
(`approval.Service.RequestLibraryPublish`), so routing, notification, the
inbox, separation of duties and audit are the existing ones. It is a *direct*
kind: never matched against tool calls, so a policy may name its approver
groups but gives it no rules, and may never let the requester decide.
Reviewers: **organisation scope always goes to the platform groups** (the
addendum's open question, settled); personal and crew scope go to
`library.reviewerGroups`, else the policy's `library_publish` approvers, else
the default approver group. The approval names the exact OCI digest.

A publish takes effect only when its approval is decided approved. Decisions
are observed the way promotions are: `approval.Service` calls its `Decided`
hooks after recording a decision (as it calls `Promoter` for production
deploys), and a leader-only `library.Reconciler` sweeps versions still in
review, so a crash between the decision and the publish is caught up.
Separation of duties is enforced three times, as for production deploys:
`MayDecide` (the submitter is the requester and may not decide), the
approval table's CHECK, and `library_version`'s own CHECK that the publisher
is not the submitter — plus the Library refuses an approval decided by the
version's author. A refusal returns the version to draft with the reason.

**Installing is a merge request.** `Install` renders the kind's manifests into
`<crew path>/library/<kind>-<name>/` and, through the `GitOps` interface,
creates a branch, commits, and opens a merge request into the crew's GitOps
project (GitLab REST v4; memory fake in tests). Kubernetes objects are listed
in a kustomize **Component**, which the crew's kustomization includes under
`components:`, so patches (a skill joining a template) work as well as new
resources. Workbench never applies manifests to a cluster: merging is the
review. Only published versions install; crew entries install only into their
own crew; personal ones only by their owner. A failed merge request is
recorded as a `failed` install.

**Visibility.** Organisation entries are visible to everyone; crew entries to
the crew's members; personal entries to their owner; platform engineers see
all. Crew membership comes from a small `Crews` interface. **Amended
(integration):** the server uses `DirectoryCrews` over the crews service: a
crew (named by ID or slug) has its own namespace `crew-<slug>`, its GitOps
directory is `gitops.pathTemplate` with `{crew}` the slug, an archived crew
takes no installs, and membership is the crew's. `StaticCrews` (everyone a
member) remains for tests.

**Agents search it.** `library_search` on Workbench's `/mcp` lists what the
conversation's requester may see, with each entry's latest published version
and artifact. It only reads; installing is a person's act. It is also the
catalogue search ADR 0006's Discovery agent needs.

**Lessons draft, people publish.** `Service.Submit(ctx, Draft)` (the
`Submitter` interface) is what the lessons loop calls to draft a skill: it
creates or reuses the entry, records the lesson as provenance, and leaves a
draft. Skills never publish themselves; the owner submits, someone else
approves.

## App views (requirement 30 groundwork)

An app view's manifest declares its **data sources** (Workbench API read
methods, `workbench.v1.<Service>/Get…|List…`, or MCP tools the server calls on
the viewer's behalf), its **required roles**, and its **renderer**:

- `declarative` (default): a layout of A2UI catalogue components (checked
  against `catalogue/catalog.json` at validation), with one `root`. Works on
  web, Teams and mobile (ADR 0003).
- `micro_frontend`: web only; an https origin that is not Workbench's, an
  entry path, a CSP that sets `default-src` and allows no `unsafe-eval`,
  `unsafe-inline`, `*`, `data:` or `http:`, and an allowed-API list that is a
  subset of the declared data sources. The postMessage bridge (not built)
  calls only those.

**Trust rule (ADR 0003): a view displays authority but never holds it.** Data
sources are reads: a mutating Workbench method or an MCP tool the approval
policy classifies as anything but ordinary is refused. An ApprovalCard in a
layout carries only `approvalId`; clients fetch the approval and
`caller_may_decide` from the server, and decide through `ApprovalService`. A
micro-frontend never shares Workbench's origin, so it can never read the
person's token.

## Seeding the Library with today's skills

`server/cmd/library-seed` reads `agents/skills` (the six skills) and, through
`LibraryService` with the caller's own token, creates an organisation entry
and a draft `0.1.0` for each; `--submit` also submits them for the platform
group's review. It is idempotent; `--dry-run` lists what it would import.

```sh
cd server
go run ./cmd/library-seed --skills ../agents/skills --dry-run
go run ./cmd/library-seed --skills ../agents/skills --api workbench.example.com:443 \
    --token-file ~/.workbench-token --submit
```

The builder agent itself can be added the same way by hand: an `agent` entry
whose manifest has `templateRef: workbench-builder` and `harnessRef:
workbench-claude`, or the template's fields with the prompt from
`agents/prompts/builder.md` and the published skills' digests.

## Consequences and known gaps

- `ActionKind` in `approvals.proto` has no value for `library_publish` yet, so
  clients see `ACTION_KIND_UNSPECIFIED` with the tool name `library_publish`;
  adding `ACTION_KIND_LIBRARY_PUBLISH` is a one-line proto change.
- Install status moves past `opened` only when something reports the merge
  request merged or closed (`store.SetLibraryInstallStatus`); the GitLab
  webhook path belongs to ingestion.
- The kustomize Component must be referenced from the crew's kustomization
  once; the merge request says so but does not edit that file.
- Rendered `AgentTemplate`s use an inline `systemPrompt`; templates that keep
  prompts in ConfigMaps are referenced with `templateRef` instead.
- The Artifact Registry client sends the server's OAuth access token as a
  bearer token; it has not run against Artifact Registry yet.
