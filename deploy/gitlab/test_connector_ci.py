"""Offline tests for connector_ci.py against an in-memory GitLab.

    python3 -m unittest discover -s deploy/gitlab
"""

import argparse
import base64
import io
import re
import unittest
from contextlib import redirect_stdout

import connector_ci

ARGS = dict(group="top", gcp_project="p", gcp_project_number="123", region="us-central1",
            pool="gitlab-connectors", provider="gitlab", repository="connectors",
            mr_repository="connectors-mr", ci="new ci\n")


class FakeGitLab:
    def __init__(self):
        self.groups = {"top/apps": {"id": 2, "full_path": "top/apps"}}
        self.variables = {}
        self.integration = None
        self.calls = []
        # project id -> {"path", "files": {branch: {path: text}}, "mrs": [...]}
        self.projects = {}
        self.commits = []

    def add_project(self, pid, path, files):
        self.projects[pid] = {"path": path, "files": {"main": dict(files)}, "mrs": []}

    def get(self, path):
        return self.call("GET", path)

    def call(self, method, path, body=None, ok=(200, 201)):
        self.calls.append((method, path))
        if m := re.fullmatch(r"/groups/([^/]+)", path):
            g = self.groups.get(m[1].replace("%2F", "/"))
            return (200, g) if g else (404, {"message": "404 Group Not Found"})
        if path == f"/groups/2/integrations/{connector_ci.INTEGRATION}" and method == "PUT":
            self.integration = body
            return 200, {"active": True}
        if path == "/groups/2/variables" and method == "POST":
            if body["key"] in self.variables:
                return 400, {"message": {"key": ["has already been taken"]}}
            self.variables[body["key"]] = dict(body, environment_scope="*")
            return 201, self.variables[body["key"]]
        if m := re.fullmatch(r"/groups/2/variables/([A-Z_]+)", path):
            if m[1] not in self.variables:
                return 404, {"message": "404 Variable Not Found"}
            if method == "PUT":
                self.variables[m[1]].update(body)
            return 200, self.variables[m[1]]
        if re.fullmatch(r"/groups/2/projects\?.*", path):
            return 200, [{"id": pid, "path_with_namespace": p["path"], "default_branch": "main",
                          "namespace": {"id": 2}} for pid, p in self.projects.items()]
        if m := re.fullmatch(r"/projects/(\d+)/(.*)", path):
            return self.project_call(self.projects[int(m[1])], method, m[2], body)
        return 404, {"message": f"unexpected {method} {path}"}

    def project_call(self, p, method, rest, body):
        from urllib.parse import unquote
        if m := re.fullmatch(r"repository/files/([^?]+)\?ref=(.+)", rest):
            branch = p["files"].get(unquote(m[2]))
            text = branch.get(unquote(m[1])) if branch is not None else None
            if text is None:
                return 404, {"message": "404 File Not Found"}
            return 200, {"content": base64.b64encode(text.encode()).decode()}
        if m := re.fullmatch(r"merge_requests\?state=opened&source_branch=(.+)", rest):
            return 200, [mr for mr in p["mrs"] if mr["source_branch"] == unquote(m[1])]
        if m := re.fullmatch(r"repository/branches/(.+)", rest):
            return (200, {}) if unquote(m[1]) in p["files"] else (404, {})
        if m := re.fullmatch(r"repository/branches\?branch=(.+)&ref=(.+)", rest):
            p["files"][unquote(m[1])] = dict(p["files"][unquote(m[2])])
            return 201, {}
        if rest == "repository/commits" and method == "POST":
            for a in body["actions"]:
                p["files"][body["branch"]][a["file_path"]] = a["content"]
            self.commits.append((p["path"], body["branch"]))
            return 201, {}
        if rest == "merge_requests" and method == "POST":
            mr = dict(body, web_url=f"https://gitlab.example/{p['path']}/-/merge_requests/1")
            p["mrs"].append(mr)
            return 201, mr
        return 404, {"message": f"unexpected {method} {rest}"}


def run(gl, **over):
    out = io.StringIO()
    with redirect_stdout(out):
        connector_ci.run(gl, argparse.Namespace(**dict(ARGS, **over)))
    return out.getvalue()


class ConnectorCITest(unittest.TestCase):
    def test_sets_integration_and_variables(self):
        gl = FakeGitLab()
        out = run(gl)
        self.assertEqual(gl.integration["workload_identity_pool_id"], "gitlab-connectors")
        self.assertEqual(gl.integration["workload_identity_federation_project_number"], 123)
        self.assertEqual(gl.variables["CONNECTOR_AR_REPOSITORY"]["value"], "connectors")
        self.assertEqual(gl.variables["CONNECTOR_AR_MR_REPOSITORY"]["value"], "connectors-mr")
        for v in gl.variables.values():
            self.assertTrue(v["key"].startswith("CONNECTOR_"))
            self.assertFalse(v["protected"])
            self.assertFalse(v["masked"])
        self.assertEqual(len(gl.variables), 4)
        self.assertIn("created", out)

    def test_rerun_changes_nothing_and_updates_a_changed_value(self):
        gl = FakeGitLab()
        run(gl)
        out = run(gl)
        self.assertNotIn("created", out)
        self.assertNotIn("updated", out)
        out = run(gl, mr_repository="other-mr")
        self.assertIn("CONNECTOR_AR_MR_REPOSITORY=other-mr: updated", out)
        self.assertEqual(gl.variables["CONNECTOR_AR_MR_REPOSITORY"]["value"], "other-mr")

    def test_opens_one_ci_merge_request_per_outdated_connector(self):
        gl = FakeGitLab()
        gl.add_project(10, "top/apps/census-lookup", {"connector.yaml": "x", ".gitlab-ci.yml": "old ci\n"})
        gl.add_project(11, "top/apps/fresh", {"connector.yaml": "x", ".gitlab-ci.yml": "new ci\n"})
        gl.add_project(12, "top/apps/some-app", {".gitlab-ci.yml": "app ci\n"})
        out = run(gl)
        self.assertIn("top/apps/census-lookup: CI file merge request opened", out)
        self.assertIn("top/apps/fresh: CI file up to date", out)
        self.assertNotIn("some-app", out)
        census = gl.projects[10]
        self.assertEqual(census["files"]["main"][".gitlab-ci.yml"], "old ci\n")  # nothing merged
        self.assertEqual(census["files"][connector_ci.CI_BRANCH][".gitlab-ci.yml"], "new ci\n")
        self.assertEqual(len(census["mrs"]), 1)
        self.assertEqual(gl.projects[12]["files"], {"main": {".gitlab-ci.yml": "app ci\n"}})
        # A rerun leaves the open merge request as it is.
        out = run(gl)
        self.assertIn("CI file merge request already open", out)
        self.assertEqual(len(census["mrs"]), 1)
        self.assertEqual(gl.commits, [("top/apps/census-lookup", connector_ci.CI_BRANCH)])

    def test_missing_apps_group_stops(self):
        gl = FakeGitLab()
        gl.groups.clear()
        with self.assertRaises(SystemExit), redirect_stdout(io.StringIO()):
            connector_ci.run(gl, argparse.Namespace(**ARGS))
        self.assertIsNone(gl.integration)


if __name__ == "__main__":
    unittest.main()
