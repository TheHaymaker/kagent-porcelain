"""Offline tests for connector_ci.py against an in-memory GitLab.

    python3 -m unittest discover -s deploy/gitlab
"""

import argparse
import io
import re
import unittest
from contextlib import redirect_stdout

import connector_ci

ARGS = dict(group="top", gcp_project="p", gcp_project_number="123", region="us-central1",
            pool="gitlab-connectors", provider="gitlab", repository="connectors",
            mr_repository="connectors-mr", build_sa="b@p.iam.gserviceaccount.com",
            mr_build_sa="m@p.iam.gserviceaccount.com", build_bucket="p-connector-builds",
            mr_build_bucket="p-connector-mr-builds")


class FakeGitLab:
    def __init__(self):
        self.groups = {"top/apps": {"id": 2, "full_path": "top/apps"}}
        self.variables = {}
        self.integration = None
        self.calls = []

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
        return 404, {"message": f"unexpected {method} {path}"}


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
        self.assertEqual(len(gl.variables), 8)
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

    def test_missing_apps_group_stops(self):
        gl = FakeGitLab()
        gl.groups.clear()
        with self.assertRaises(SystemExit), redirect_stdout(io.StringIO()):
            connector_ci.run(gl, argparse.Namespace(**ARGS))
        self.assertIsNone(gl.integration)


if __name__ == "__main__":
    unittest.main()
