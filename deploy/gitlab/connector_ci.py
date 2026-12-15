#!/usr/bin/env python3
"""Let connector projects' CI push their images, without keys.

    GITLAB_TOKEN=... python3 deploy/gitlab/connector_ci.py --group thehaymaker-workbench \\
        --gcp-project P --gcp-project-number N --region us-central1 \\
        --pool gitlab-connectors --provider gitlab \\
        --repository connectors --mr-repository connectors-mr \\
        --build-sa connector-builds@P.iam.gserviceaccount.com \\
        --mr-build-sa connector-mr-builds@P.iam.gserviceaccount.com \\
        --build-bucket P-connector-builds --mr-build-bucket P-connector-mr-builds

The Google Cloud side (pool, provider, service accounts, buckets and grants)
is made by `up.sh connector-ci`, which runs this afterwards. Here, on
<group>/apps, where the builder creates connector projects:

- GitLab's Google Cloud IAM integration points at that pool and provider, so
  `identity: google_cloud` in a job gets short-lived Google credentials.
- Group CI/CD variables named CONNECTOR_*, which only the python-mcp-server
  scaffold's CI reads. The app scaffolds read GCP_PROJECT_ID, AR_REPOSITORY
  and the rest, with other values, so those names are left alone.

The variables hold no secrets, so they are neither masked nor protected:
merge-request pipelines need them too, and Google Cloud IAM, not GitLab,
decides which repository each pipeline may push to. Idempotent. The token is
read from the environment and never printed.
"""

import argparse
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from setup import GitLab, die, enc  # noqa: E402

INTEGRATION = "google-cloud-platform-workload-identity-federation"


def connector_variables(args):
    """The group variables the connector scaffold's CI reads, in order."""
    return [
        ("CONNECTOR_GCP_PROJECT_ID", args.gcp_project, "Google Cloud project for connector image builds"),
        ("CONNECTOR_GCP_REGION", args.region, "Region of the connector image repositories and builds"),
        ("CONNECTOR_AR_REPOSITORY", args.repository, "Repository for reviewed default-branch connector builds"),
        ("CONNECTOR_AR_MR_REPOSITORY", args.mr_repository, "Repository for unreviewed merge-request connector builds"),
        ("CONNECTOR_CLOUDBUILD_SERVICE_ACCOUNT", args.build_sa, "Service account reviewed connector builds run as"),
        ("CONNECTOR_CLOUDBUILD_MR_SERVICE_ACCOUNT", args.mr_build_sa, "Service account merge-request connector builds run as"),
        ("CONNECTOR_BUILD_BUCKET", args.build_bucket, "Source and log bucket for reviewed connector builds"),
        ("CONNECTOR_MR_BUILD_BUCKET", args.mr_build_bucket, "Source and log bucket for merge-request connector builds"),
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
                 "mr-repository", "build-sa", "mr-build-sa", "build-bucket", "mr-build-bucket"):
        ap.add_argument(f"--{flag}", required=True)
    args = ap.parse_args(argv)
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


if __name__ == "__main__":
    main()
