"""Offline tests for sample.py against an in-memory GitLab.

    python3 -m unittest discover -s deploy/gitlab
"""

import io
import re
import unittest
from contextlib import redirect_stdout

import sample


class FakeGitLab:
    """Just enough of the GitLab API for sample.run."""

    def __init__(self):
        self.groups = {"top/apps": {"id": 2, "full_path": "top/apps"},
                       "top/templates": {"id": 3, "full_path": "top/templates"}}
        self.projects = {}  # full path -> project
        self.branches = {}  # project id -> [branch]
        self.labels, self.milestones, self.issues = {}, {}, {}
        self.posts = []

    def get(self, path):
        return self.call("GET", path)

    def call(self, method, path, body=None, ok=(200, 201)):
        path, _, query = path.partition("?")
        q = dict(p.split("=", 1) for p in query.split("&") if p)
        if method == "POST":
            self.posts.append((path, body))
        if m := re.fullmatch(r"/groups/(.+)", path):
            g = self.groups.get(m[1].replace("%2F", "/"))
            return (200, g) if g else (404, {"message": "404 Group Not Found"})
        if m := re.fullmatch(r"/projects/([^/]+)", path):
            p = self.projects.get(m[1].replace("%2F", "/"))
            return (200, p) if p else (404, {"message": "404 Project Not Found"})
        if path == "/projects":
            ns = next(g for g in self.groups.values() if g["id"] == body["namespace_id"])
            pid = 100 + len(self.projects)
            p = {"id": pid, "path_with_namespace": f"{ns['full_path']}/{body['path']}"}
            self.projects[p["path_with_namespace"]] = p
            self.labels[pid], self.milestones[pid], self.issues[pid] = [], [], []
            return 201, p
        m = re.fullmatch(r"/projects/(\d+)/(.+)", path)
        pid, rest = int(m[1]), m[2]
        if rest == "repository/branches":
            return 200, self.branches.get(pid, [])
        if rest == "repository/commits":
            self.branches[pid] = [{"name": "main"}]
            return 201, {"short_id": "abc1234"}
        if rest == "repository/tree":
            return 200, []
        store = {"labels": self.labels, "milestones": self.milestones, "issues": self.issues}[rest]
        if method == "GET":
            per, page = int(q.get("per_page", 20)), int(q.get("page", 1))
            return 200, store[pid][(page - 1) * per:page * per]
        item = dict(body, id=len(store[pid]) + 1)
        store[pid].append(item)
        return 201, item


class SampleTest(unittest.TestCase):
    def run_sample(self, gl, **kw):
        with redirect_stdout(io.StringIO()):
            return sample.run(gl, "top", "workbench-sample", "python-fastapi-cloudrun", **kw)

    def test_creates_project_and_backlog_once(self):
        gl = FakeGitLab()
        proj = self.run_sample(gl)
        self.assertEqual(proj["path_with_namespace"], "top/apps/workbench-sample")
        pid = proj["id"]
        commits = [b for p, b in gl.posts if p.endswith("/repository/commits")]
        self.assertEqual(len(commits), 1)
        paths = {a["file_path"] for a in commits[0]["actions"]}
        self.assertTrue({"scaffold.yaml", "Dockerfile", "uv.lock", "app/main.py"} <= paths, paths)
        self.assertEqual(len(gl.issues[pid]), len(sample.ISSUES))
        self.assertGreaterEqual(len(sample.ISSUES), 18)
        self.assertEqual({lb["name"] for lb in gl.labels[pid]}, {"feature", "bug", "chore"})
        self.assertEqual(len(gl.milestones[pid]), 2)
        kinds = {lb for i in gl.issues[pid] for lb in i["labels"].split(",")}
        self.assertEqual(kinds, {"feature", "bug", "chore"})

        # A second run changes nothing.
        before = len(gl.posts)
        self.run_sample(gl)
        self.assertEqual(gl.posts[before:], [])

        # A deleted issue is recreated; the others are left alone.
        gl.issues[pid].pop(3)
        self.run_sample(gl)
        self.assertEqual(len(gl.issues[pid]), len(sample.ISSUES))
        self.assertEqual(len(gl.posts), before + 1)

    def test_titles_are_unique(self):
        titles = [t for t, *_ in sample.ISSUES]
        self.assertEqual(len(titles), len(set(titles)))
        for _, labels, milestone, _ in sample.ISSUES:
            self.assertTrue(set(labels) <= {n for n, *_ in sample.LABELS})
            self.assertIn(milestone, [None] + [t for t, _ in sample.MILESTONES])

    def test_template_flag_uses_template_group(self):
        proj = self.run_sample(FakeGitLab(), template=True)
        self.assertEqual(proj["path_with_namespace"], "top/templates/workbench-sample")

    def test_missing_group_stops(self):
        gl = FakeGitLab()
        del gl.groups["top/apps"]
        with redirect_stdout(io.StringIO()), self.assertRaises(SystemExit):
            sample.run(gl, "top", "workbench-sample", "python-fastapi-cloudrun")


if __name__ == "__main__":
    unittest.main()
