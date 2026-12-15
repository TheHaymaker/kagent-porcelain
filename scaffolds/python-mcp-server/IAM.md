# Access for a python-mcp-server connector

A connector sits between agents and one other system. Three questions decide
what it can do; each gets the least that works.

## 1. What the connector may reach

| Needs | How | Scope |
| --- | --- | --- |
| The other system's API | the hosts under `egress` in `connector.yaml` | those origins only; nothing else is reachable once deployed |
| The other system's credential | a crew secret, mounted as a file at `UPSTREAM_TOKEN_FILE` | that one secret, read-only |
| Write logs | none - stdout is collected | - |
| Google Cloud | nothing by default | - |

Ask the other system's owner for a credential that can only do what the tools
do. A read-only connector gets a read-only credential, for the narrowest set of
records that answers the request. Then the worst a bug or a misled agent can do
is read what the tools already return.

The credential goes in through Workbench's secure form, which stores it as a
crew secret. It is never pasted into chat, committed, baked into the image or
put in a plain environment variable. Changing it needs no rebuild: the server
reads the file on every call.

If a tool needs a Google API, give the connector's Kubernetes service account
Workload Identity to a dedicated Google service account with one role on the
narrowest resource (one dataset, one bucket, one secret). No project-level
`Editor`, `Owner` or `*Admin` role.

## 2. Who may call the connector

Agents call it; people never do, so there is no sign-in page.

- It runs in the crew's namespace. A NetworkPolicy should let only that
  crew's agents connect, but the connector doesn't rely on one: nothing
  guarantees it exists or that the cluster enforces it.
- Every call to `/mcp` must carry `Authorization: Bearer <token>`, where the
  token is the content of `CONNECTOR_CALLER_TOKEN_FILE`, a file mounted from
  a crew secret that the crew's `RemoteMCPServer` also sends as that header.
  Calls without it get 401. In a cluster with no token file set, every call
  gets 503, so a connector deployed without one serves nobody. `/healthz`
  needs no token.
- Which agents and bots may use which tools is a crew tool grant in Workbench.
  Each tool's `policyClass` in `connector.yaml` decides whether a call needs a
  person's approval first.
- `X-User-Id`, `X-Workbench-Crew` and `X-Workbench-Bot` say who asked. They are
  written to the log and prove nothing: do not decide access from them.
- Set `MCP_ALLOWED_HOSTS` to the service's own host name to refuse requests
  sent to any other `Host`.

## 3. Reading and writing

- Write tools are not served unless `CONNECTOR_ALLOW_WRITES=true`. Whoever
  approves the deploy sees `writes` and every tool's `readOnly` flag in
  `connector.yaml`.
- A tool that deletes or overwrites is declared with
  `@connector.write_tool(destructive=True)` and gets `policyClass:
  data_deletion`, so each call waits for a person.
- Turning writes on later is a new deploy with a new approval, and usually a
  new credential that is allowed to write.

## 4. Deployers

| Identity | Can | Roles |
| --- | --- | --- |
| GitLab CI via Workload Identity Federation (`up.sh connector-ci`) | start builds and read its images | a custom role on the build project with only `cloudbuild.builds.create` and `cloudbuild.builds.get`; on its own kind's build bucket, `roles/storage.admin`; act as its own kind's build service account only |
| `connector-builds@` (reviewed builds) | push images | `roles/artifactregistry.writer` on the `connectors` repository |
| `connector-mr-builds@` (merge-request builds) | push images | `roles/artifactregistry.writer` on the `connectors-mr` repository |
| Workbench | deploy a **test copy**, kept apart from the crew's real tools | write access to draft targets only |
| A reviewed merge request in the crew's GitOps project | deploy the **real** connector | applied by the cluster's GitOps sync; Workbench has no write access there |

The builder agent itself has no Google identity and no access to the cluster.

### Merge-request builds

A merge request's pipeline runs code nobody has reviewed yet, and it can
edit `.gitlab-ci.yml` itself. So what limits it is IAM, not the CI file:

- The pool's provider maps `attribute.reviewed` to `"true"` only when
  `assertion.ref_protected=="true"` and the pipeline is not a merge
  request's, and accepts only tokens for projects in the apps group.
- `principalSet://iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/attribute.reviewed/true`
  may act as `connector-builds@`, the only account that may write to
  `AR_REPOSITORY`.
- `attribute.reviewed/false` may act only as `connector-mr-builds@`, which
  may write only to `AR_MR_REPOSITORY`, a separate repository whose images
  are deleted after 7 days. The preview tool can deploy from it (its image
  prefix); production deploys only images from `AR_REPOSITORY`.
- Each kind has its own source and log bucket, so an unreviewed pipeline
  can't change a reviewed build's source while it waits to run.
- A build started with no service account runs as the project's default
  build account. `up.sh connector-ci` stops before granting anything if
  that default is the legacy Cloud Build account, if the legacy account
  holds project roles (starting a build as it needs no actAs), or if the
  pool holds any project role other than its own or any role on the
  default account. Otherwise starting a build as the default needs actAs
  on it, which no connector pipeline has.

Until `AR_MR_REPOSITORY` is set, merge-request builds still push to
`AR_REPOSITORY` and the pipeline prints a warning.

## Required APIs

`artifactregistry.googleapis.com`, `cloudbuild.googleapis.com` (CI),
`logging.googleapis.com`.
