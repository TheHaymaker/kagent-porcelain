"""The fake of the other system, and the connectors built on it.

This file and tests/test_tools.py are the two test files that change with the
tools. The other test files check the scaffold's guard rails and stay as
they are.
"""

import json

import httpx
import pytest

from app.main import build_connector
from app.upstream import Upstream

RECORDS = {
    "r1": {
        "id": "r1",
        "title": "Late delivery",
        "status": "open",
        "updated": "2026-01-05",
        "customer_email": "someone@example.com",
    },
    "r2": {"id": "r2", "title": "Late invoice", "status": "closed", "updated": "2026-01-02"},
}


class FakeRecords:
    """Stands in for the other system: answers like its HTTP API would."""

    def __init__(self) -> None:
        self.requests: list[httpx.Request] = []
        self.notes: list[tuple[str, str]] = []

    def __call__(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        path = request.url.path.removeprefix("/api")
        if request.method == "GET" and path == "/records":
            words = request.url.params.get("q", "").lower()
            rows = [r for r in RECORDS.values() if words in r["title"].lower()]
            return httpx.Response(200, json={"records": rows})
        if request.method == "GET" and path.startswith("/records/"):
            record = RECORDS.get(path.split("/")[2])
            return httpx.Response(200, json=record) if record else httpx.Response(404)
        if request.method == "POST" and path.endswith("/notes"):
            self.notes.append((path.split("/")[2], json.loads(request.content)["text"]))
            return httpx.Response(201, json={"ok": True})
        return httpx.Response(500)


@pytest.fixture(autouse=True)
def _clean_env(monkeypatch):
    for name in ("CONNECTOR_ALLOW_WRITES", "UPSTREAM_BASE_URL", "UPSTREAM_TOKEN_FILE"):
        monkeypatch.delenv(name, raising=False)
    monkeypatch.delenv("MCP_ALLOWED_HOSTS", raising=False)


@pytest.fixture
def fake():
    return FakeRecords()


def upstream_for(fake, **kwargs) -> Upstream:
    return Upstream(
        "https://records.example.com/api", transport=httpx.MockTransport(fake), **kwargs
    )


@pytest.fixture
def connector(fake):
    return build_connector(upstream_for(fake))


@pytest.fixture
def writing_connector(fake):
    return build_connector(upstream_for(fake, allow_writes=True), allow_writes=True)
