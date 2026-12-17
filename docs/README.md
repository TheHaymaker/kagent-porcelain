# Workbench documentation

Start here. Workbench is a stakeholder workspace built on
[kagent](https://github.com/kagent-dev/kagent): people sign in with their
company account, ask for an app in plain language, watch agents build it,
approve the steps that matter, and get a running app with a record of
everything that happened. It runs on Google Cloud (GKE, Cloud Build, Artifact
Registry, Vertex AI through a LiteLLM gateway) and is deployed by
[`deploy/gcp/up.sh`](../deploy/gcp/up.sh) through the
[`deploy` workflow](../.github/workflows/deploy.yaml).

The docs are in two sets. Developers start with
[developer/](#for-developers); the platform and infra team start with
[platform/](#for-the-platform-and-infra-team). Both sets were written from the
code on the `ccr-e02e5fe5-8sc5bp` branch, and where they mention something that
can only be confirmed in the live project, they say so.

## For developers

Suggested reading order for someone new to the repo:

| Doc | What it helps you do |
| --- | --- |
| [developer/local-development.md](developer/local-development.md) | Install the tools, build and test each part, run the web app in mock mode, reproduce each CI job locally |
| [developer/server.md](developer/server.md) | Find your way around the Go server: binaries, packages, configuration, listeners, workers, database and migrations, the approval flow, tests |
| [developer/api.md](developer/api.md) | Use or change the `workbench.v1` API: every service and RPC, who may call it, how clients connect, the buf workflow |
| [developer/web.md](developer/web.md) | Work on the React web app: routes, sign-in, gRPC-Web and A2A, A2UI rendering and the component catalogue, mock mode, tests, how it is served |
| [developer/agents-and-bots.md](developer/agents-and-bots.md) | Understand and change the platform agents, the crew bot pack, skills, the Library, lessons, models and budgets, routing rules |
| [developer/tools-and-integrations.md](developer/tools-and-integrations.md) | Work on the MCP tool servers, integrations and connectors, and the integration setup agent with its in-cluster setup browser |
| [developer/scaffolds.md](developer/scaffolds.md) | Understand the golden-path app templates the builder agents start from |
| [developer/contributing.md](developer/contributing.md) | Make a change: branches and lanes, pull requests, checks, migration numbering, decision records, conventions |

Also: [cli.md](cli.md) (the `wb` command line), [prd.md](prd.md) (the
product requirements) and the decision records in [adr/](adr).

## For the platform and infra team

| Doc | What it helps you do |
| --- | --- |
| [platform/gcp-setup-map.md](platform/gcp-setup-map.md) | See every Google Cloud resource, API, identity and role the system needs, what sets it, and a read-only command to check it; what is done by hand; the order for a new project |
| [platform/deploy-pipeline.md](platform/deploy-pipeline.md) | Deploy and roll back: the workflow and its inputs, every variable and secret it reads, each `up.sh` phase, images, deploy state |
| [platform/cluster.md](platform/cluster.md) | Know what runs in the cluster: namespaces, workloads, Helm releases, node pools and the waker, NetworkPolicy and Calico, the model gateway, the database |
| [platform/access-and-security.md](platform/access-and-security.md) | Control who can reach Workbench and what they can do; where every secret lives and how to rotate it; the audit chain; known gaps |
| [platform/operations.md](platform/operations.md) | Run it day to day: health checks, backups, key rotation, users, pins, failure playbooks, costs, and a first-week checklist |

Also: [setup-checklist.md](setup-checklist.md) (setup steps left on the
deployed Workbench), [access.md](access.md) (how people get in) and
[`deploy/gcp/README.md`](../deploy/gcp/README.md) (the phase-by-phase script
reference).

## Older documents

[architecture.md](architecture.md), [status.md](status.md) and some decision
records were written while the system was being built and are partly out of
date (for example, they describe a retired Claude Code builder pack, fewer
services, packages and images, and older model names). Where they disagree
with the docs above, the docs above match the code.
