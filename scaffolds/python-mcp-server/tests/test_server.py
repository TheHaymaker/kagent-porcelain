import json
import logging

import pytest
import yaml
from starlette.testclient import TestClient

from app.main import build_connector, create_app
from tests.conftest import upstream_for

MCP_HEADERS = {"Accept": "application/json, text/event-stream", "Content-Type": "application/json"}


def rpc(client, method: str, params: dict, **headers):
    body = {"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
    return client.post("/mcp", json=body, headers={**MCP_HEADERS, **headers})


@pytest.fixture
def client(fake):
    with TestClient(create_app(upstream_for(fake))) as client:
        yield client


def test_healthz_needs_nothing(client, fake):
    response = client.get("/healthz")
    assert response.status_code == 200 and response.json() == {"status": "ok"}
    assert response.headers["x-content-type-options"] == "nosniff"
    assert fake.requests == []


def test_a_tool_call_over_http(client):
    response = rpc(client, "tools/call", {"name": "records_get", "arguments": {"record_id": "r1"}})
    assert response.status_code == 200
    result = response.json()["result"]
    assert result["isError"] is False
    assert result["structuredContent"]["title"] == "Late delivery"


def test_tools_list_over_http_is_read_only(client):
    tools = rpc(client, "tools/list", {}).json()["result"]["tools"]
    assert {t["name"] for t in tools} == {"records_search", "records_get"}
    assert all(t["annotations"]["readOnlyHint"] for t in tools)


def test_only_mcp_and_healthz_are_served(client):
    assert client.get("/").status_code == 404
    assert client.get("/docs").status_code == 404


def test_the_caller_headers_reach_the_tool_log(client, caplog):
    with caplog.at_level(logging.INFO, logger="connector"):
        rpc(
            client,
            "tools/call",
            {"name": "records_search", "arguments": {"query": "late"}},
            **{
                "X-User-Id": "alice@example.com",
                "X-Workbench-Crew": "ops\r\nx",
                "X-Workbench-Bot": "b1",
            },
        )
    fields = next(r.fields for r in caplog.records if getattr(r, "fields", {}).get("tool"))
    assert (fields["requester"], fields["crew"], fields["bot"]) == (
        "alice@example.com",
        "opsx",
        "b1",
    )


def test_request_log_has_no_query_or_body(client, caplog):
    with caplog.at_level(logging.INFO):
        rpc(client, "tools/call", {"name": "records_search", "arguments": {"query": "invoice"}})
    lines = [r.getMessage() + json.dumps(getattr(r, "fields", {})) for r in caplog.records]
    assert any("POST /mcp 200" in line for line in lines)
    assert not any("invoice" in line.lower() for line in lines)


def test_allowed_hosts_are_enforced_when_set(monkeypatch, fake):
    monkeypatch.setenv("MCP_ALLOWED_HOSTS", "connector.crew-ops.svc.cluster.local:8080")
    with TestClient(create_app(upstream_for(fake))) as client:
        assert rpc(client, "tools/list", {}).status_code in (403, 421)
        ok = rpc(client, "tools/list", {}, Host="connector.crew-ops.svc.cluster.local:8080")
        assert ok.status_code == 200


# connector.yaml is what the Library and the approver read: it must list
# exactly the tools the server can serve.


def manifest() -> dict:
    with open("connector.yaml", encoding="utf-8") as f:
        return yaml.safe_load(f)


def test_connector_yaml_lists_exactly_the_tools(fake):
    everything = build_connector(upstream_for(fake, allow_writes=True), allow_writes=True)
    listed = {t["name"]: t for t in manifest()["tools"]}
    assert set(listed) == set(everything.registered)
    for name, read_only in everything.registered.items():
        assert listed[name]["readOnly"] is read_only, name
        assert listed[name]["description"].strip(), name
        assert listed[name]["policyClass"] in {
            "ordinary", "production_deploy", "iam_change", "data_deletion", "new_spend",
        }  # fmt: skip


def test_connector_yaml_egress_is_plain_https_origins():
    for need in manifest()["egress"]:
        origin = need["origin"]
        assert origin.startswith("https://") and origin.count("/") == 2, origin
