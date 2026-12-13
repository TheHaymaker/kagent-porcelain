"""The server and the read-only contract, whatever the tools are.

These tests use a small connector of their own, or read the real one's tool
list, so they do not change when app/tools.py does.
"""

import json
import logging

import pytest
import yaml
from starlette.testclient import TestClient

from app.connector import Connector
from app.main import build_connector, create_app
from app.upstream import Upstream
from tests.helpers import list_tools

MCP_HEADERS = {"Accept": "application/json, text/event-stream", "Content-Type": "application/json"}


def rpc(client, method: str, params: dict, **headers):
    body = {"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
    return client.post("/mcp", json=body, headers={**MCP_HEADERS, **headers})


def sample_connector() -> Connector:
    connector = Connector("sample", "A connector for tests.")

    @connector.read_tool()
    async def things_echo(word: str) -> dict[str, str]:
        """Say the word back."""
        return {"word": word}

    return connector


@pytest.fixture
def client():
    with TestClient(create_app(connector=sample_connector())) as client:
        yield client


def test_healthz_needs_nothing(client):
    response = client.get("/healthz")
    assert response.status_code == 200 and response.json() == {"status": "ok"}
    assert response.headers["x-content-type-options"] == "nosniff"


def test_a_tool_call_over_http(client):
    response = rpc(client, "tools/call", {"name": "things_echo", "arguments": {"word": "hi"}})
    assert response.status_code == 200
    result = response.json()["result"]
    assert result["isError"] is False
    assert result["structuredContent"] == {"word": "hi"}


def test_tools_list_over_http(client):
    tools = rpc(client, "tools/list", {}).json()["result"]["tools"]
    assert [t["name"] for t in tools] == ["things_echo"]
    assert tools[0]["annotations"]["readOnlyHint"] is True


def test_only_mcp_and_healthz_are_served(client):
    assert client.get("/").status_code == 404
    assert client.get("/docs").status_code == 404


def test_the_caller_headers_reach_the_tool_log(client, caplog):
    headers = {
        "X-User-Id": "alice@example.com",
        "X-Workbench-Crew": "ops\r\nx",
        "X-Workbench-Bot": "b1",
    }
    with caplog.at_level(logging.INFO, logger="connector"):
        rpc(client, "tools/call", {"name": "things_echo", "arguments": {"word": "hi"}}, **headers)
    fields = next(r.fields for r in caplog.records if getattr(r, "fields", {}).get("tool"))
    assert (fields["requester"], fields["crew"], fields["bot"]) == (
        "alice@example.com",
        "opsx",
        "b1",
    )


def test_logs_hold_no_arguments_or_results(client, caplog):
    with caplog.at_level(logging.INFO):
        rpc(client, "tools/call", {"name": "things_echo", "arguments": {"word": "swordfish"}})
    lines = [r.getMessage() + json.dumps(getattr(r, "fields", {})) for r in caplog.records]
    assert any("POST /mcp 200" in line for line in lines)
    assert not any("swordfish" in line for line in lines)


def test_allowed_hosts_are_enforced_when_set(monkeypatch):
    monkeypatch.setenv("MCP_ALLOWED_HOSTS", "connector.crew-ops.svc.cluster.local:8080")
    with TestClient(create_app(connector=sample_connector())) as client:
        assert rpc(client, "tools/list", {}).status_code in (403, 421)
        ok = rpc(client, "tools/list", {}, Host="connector.crew-ops.svc.cluster.local:8080")
        assert ok.status_code == 200


# Read-only by default: the real connector, as app/tools.py registers it.


def real_connector(*, allow_writes: bool | None = None) -> Connector:
    # No base URL: these tests list tools and never call the other system.
    return build_connector(
        Upstream(None, allow_writes=bool(allow_writes)), allow_writes=allow_writes
    )


def test_by_default_every_served_tool_only_reads():
    connector = real_connector()
    tools = list_tools(connector)
    assert tools, "a connector needs at least one read tool"
    for tool in tools:
        assert tool.annotations.read_only_hint is True, tool.name
        assert (tool.description or "").strip(), tool.name
    assert all(connector.registered.values())


def test_writes_are_served_only_when_the_switch_says_true(monkeypatch):
    writes = {
        n for n, read_only in real_connector(allow_writes=True).registered.items() if not read_only
    }
    for value in ("", "false", "yes", "1"):
        monkeypatch.setenv("CONNECTOR_ALLOW_WRITES", value)
        connector = real_connector()
        assert not writes & set(connector.registered), value
        assert set(connector.withheld) == writes
    monkeypatch.setenv("CONNECTOR_ALLOW_WRITES", "true")
    assert writes <= set(real_connector().registered)
    for tool in list_tools(real_connector()):
        assert tool.annotations.read_only_hint is (tool.name not in writes), tool.name


# connector.yaml is what the Library and the approver read: it must list
# exactly the tools the server can serve.


def manifest() -> dict:
    with open("connector.yaml", encoding="utf-8") as f:
        return yaml.safe_load(f)


def test_connector_yaml_lists_exactly_the_tools():
    everything = real_connector(allow_writes=True)
    listed = {t["name"]: t for t in manifest()["tools"]}
    assert set(listed) == set(everything.registered)
    for name, read_only in everything.registered.items():
        assert listed[name]["readOnly"] is read_only, name
        assert listed[name]["description"].strip(), name
        assert listed[name]["policyClass"] in {
            "ordinary", "production_deploy", "iam_change", "data_deletion", "new_spend",
        }  # fmt: skip


def test_connector_yaml_says_writes_only_if_there_is_a_write_tool():
    has_write_tool = not all(real_connector(allow_writes=True).registered.values())
    assert manifest()["writes"] in (False, has_write_tool)


def test_connector_yaml_egress_is_plain_https_origins():
    for need in manifest()["egress"]:
        origin = need["origin"]
        assert origin.startswith("https://") and origin.count("/") == 2, origin


def test_connector_yaml_holds_no_credential():
    credential = manifest()["credential"]
    assert set(credential) <= {"secret", "header", "prefix"}
