#!/usr/bin/env python3
"""Let connector projects' CI push their images, without keys.

    GITLAB_TOKEN=... python3 deploy/gitlab/connector_ci.py --group thehaymaker-workbench \\
        --gcp-project P --gcp-project-number N --region us-central1 \\
        --pool gitlab-connectors --provider gitlab \\
        --repository connectors --mr-repository connectors-mr \\
        --ci-file scaffolds/python-mcp-server/.gitlab-ci.yml

The Google Cloud side (pool, provider and the two repository grants) is made
by `up.sh connector-ci`, which runs this afterwards. Here, on
<group>/apps, where the builder creates connector projects:

- GitLab's Google Cloud IAM integration points at that pool and provider, so
  `identity: google_cloud` in a job gets short-lived Google credentials.
- Group CI/CD variables named CONNECTOR_*, which only the python-mcp-server
  scaffold's CI reads. The app scaffolds read GCP_PROJECT_ID, AR_REPOSITORY
  and the rest, with other values, so those names are left alone.
- In each connector project (one with a connector.yaml) whose .gitlab-ci.yml
  differs from --ci-file, a merge request on branch workbench/connector-ci
  that replaces it. Nothing is merged: the project's own review merges it,
  and the merge request's pipeline already builds with the new file.

The variables hold no secrets, so they are neither masked nor protected:
merge-request pipelines need them too, and Google Cloud IAM, not GitLab,
decides which repository each pipeline may push to. Idempotent. The token is
read from the environment and never printed.
"""

import argparse
import base64
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from setup import GitLab, die, enc  # noqa: E402

INTEGRATION = "google-cloud-platform-workload-identity-federation"
CI_BRANCH = "workbench/connector-ci"
CI_PATH = ".gitlab-ci.yml"


def connector_variables(args):
    """The group variables the connector scaffold's CI reads, in order."""
    return [
        ("CONNECTOR_GCP_PROJECT_ID", args.gcp_project, "Google Cloud project for connector image builds"),
        ("CONNECTOR_GCP_REGION", args.region, "Region of the connector image repositories and builds"),
        ("CONNECTOR_AR_REPOSITORY", args.repository, "Repository for reviewed default-branch connector builds"),
        ("CONNECTOR_AR_MR_REPOSITORY", args.mr_repository, "Repository for unreviewed merge-request connector builds"),
    ]


def set_integration(gl, group, args):
    body = {
        "workload_identity_federation_project_id": args.gcp_project,
        "workload_identity_federation_project_number": int(args.gcp_project_number),
        "workload_identity_pool_id": args.pool,
        "workload_identity_pool_provider_id": args.provider,
    }
    code, out = gl.call("PUT", f"/groups/{group['id']}/integrations/{INTEGRATION}", body)
    if code not in (200, 201):
        die(f"cannot set the Google Cloud IAM integration on {group['full_path']}: HTTP {code} {out}"
            " (it needs the Owner or Maintainer role on the group; it can also be set by hand under"
            " Settings > Integrations > Google Cloud IAM > Manual setup)")
    print(f"  Google Cloud IAM integration on {group['full_path']}: pool {args.pool}, provider {args.provider}")


def upsert_variable(gl, group, key, value, description):
    """Creates or updates one group variable. Returns created, updated or unchanged."""
    body = {"value": value, "protected": False, "masked": False, "raw": True,
            "variable_type": "env_var", "description": description}
    code, cur = gl.get(f"/groups/{group['id']}/variables/{enc(key)}")
    if code == 200:
        if (cur.get("value") == value and not cur.get("protected") and not cur.get("masked")
                and cur.get("raw", False) and cur.get("environment_scope", "*") == "*"):
            return "unchanged"
        code, out = gl.call("PUT", f"/groups/{group['id']}/variables/{enc(key)}", body)
        if code not in (200, 201):
            die(f"cannot update variable {key} on {group['full_path']}: HTTP {code} {out}")
        return "updated"
    code, out = gl.call("POST", f"/groups/{group['id']}/variables", dict(body, key=key))
    if code not in (200, 201):
        die(f"cannot create variable {key} on {group['full_path']}: HTTP {code} {out}")
    return "created"


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument("--group", required=True, help="top-level group path, e.g. thehaymaker-workbench")
    ap.add_argument("--base-url", default=os.environ.get("GITLAB_BASE_URL", "https://gitlab.com"))
    for flag in ("gcp-project", "gcp-project-number", "region", "pool", "provider", "repository",
                 "mr-repository", "ci-file"):
        ap.add_argument(f"--{flag}", required=True)
    args = ap.parse_args(argv)
    with open(args.ci_file, encoding="utf-8") as f:
        args.ci = f.read()
    if not args.gcp_project_number.isdigit():
        die("--gcp-project-number must be the project's number")
    if args.repository == args.mr_repository:
        die("--repository and --mr-repository must differ: unreviewed builds go only to the second")
    token = os.environ.get("GITLAB_TOKEN")
    if not token:
        die("GITLAB_TOKEN is not set")
    print(f"GitLab at {args.base_url}")
    run(GitLab(args.base_url, token), args)


def run(gl, args):
    path = f"{args.group}/apps"
    code, apps = gl.get(f"/groups/{enc(path)}")
    if code != 200:
        die(f"group {path} not found (HTTP {code}): run up.sh gitlab-setup first")
    print(f"  group {path}")
    set_integration(gl, apps, args)
    for key, value, description in connector_variables(args):
        print(f"  variable {key}={value}: {upsert_variable(gl, apps, key, value, description)}")
    for proj in group_projects(gl, apps):
        result = refresh_ci(gl, proj, args.ci)
        if result:
            print(f"  {proj['path_with_namespace']}: {result}")


def group_projects(gl, group):
    """The projects directly in the group, archived ones left out."""
    out, page = [], 1
    while True:
        code, batch = gl.get(f"/groups/{group['id']}/projects?per_page=100&page={page}&archived=false")
        if code != 200:
            die(f"cannot list projects in {group['full_path']}: HTTP {code} {batch}")
        out.extend(p for p in batch if p.get("namespace", {}).get("id", group["id"]) == group["id"])
        if len(batch) < 100:
            return out
        page += 1


def read_file(gl, proj, path, ref):
    code, f = gl.get(f"/projects/{proj['id']}/repository/files/{enc(path)}?ref={enc(ref)}")
    if code != 200:
        return None
    return base64.b64decode(f["content"]).decode("utf-8", errors="replace")


def refresh_ci(gl, proj, ci):
    """Opens or updates a merge request that gives a connector project the
    scaffold's CI file. Returns what happened, or None for a project that
    isn't a connector."""
    ref = proj.get("default_branch")
    if not ref or read_file(gl, proj, "connector.yaml", ref) is None:
        return None
    if read_file(gl, proj, CI_PATH, ref) == ci:
        return "CI file up to date"
    pid = proj["id"]
    code, mrs = gl.get(f"/projects/{pid}/merge_requests?state=opened&source_branch={enc(CI_BRANCH)}")
    open_mr = mrs[0] if code == 200 and mrs else None
    code, _ = gl.get(f"/projects/{pid}/repository/branches/{enc(CI_BRANCH)}")
    if code != 200:
        code, out = gl.call("POST", f"/projects/{pid}/repository/branches?branch={enc(CI_BRANCH)}&ref={enc(ref)}")
        if code not in (200, 201):
            die(f"cannot create branch {CI_BRANCH} in {proj['path_with_namespace']}: HTTP {code} {out}")
    current = read_file(gl, proj, CI_PATH, CI_BRANCH)
    changed = current != ci
    if changed:
        code, out = gl.call("POST", f"/projects/{pid}/repository/commits", {
            "branch": CI_BRANCH,
            "commit_message": "Build the image in GitLab and push it with Workload Identity\n\n"
                              "From the Workbench python-mcp-server scaffold (up.sh connector-ci).",
            "actions": [{"action": "update" if current is not None else "create",
                         "file_path": CI_PATH, "content": ci}],
        })
        if code not in (200, 201):
            die(f"cannot commit {CI_PATH} to {proj['path_with_namespace']}: HTTP {code} {out}")
    if open_mr:
        state = "updated" if changed else "already open"
        return f"CI file merge request {state}: {open_mr.get('web_url', '')}"
    code, mr = gl.call("POST", f"/projects/{pid}/merge_requests", {
        "source_branch": CI_BRANCH, "target_branch": ref,
        "title": "Update CI: build the image in GitLab",
        "description": "Replaces `.gitlab-ci.yml` with the Workbench connector scaffold's current one: "
                       "the image is built in this pipeline and pushed to Artifact Registry with "
                       "Workload Identity Federation, no keys. This merge request's own pipeline "
                       "already uses it, and pushes only to the merge-request repository.",
        "remove_source_branch": True,
    })
    if code not in (200, 201):
        die(f"cannot open a merge request in {proj['path_with_namespace']}: HTTP {code} {mr}")
    return f"CI file merge request opened: {mr.get('web_url', '')}"


if __name__ == "__main__":
    main()
