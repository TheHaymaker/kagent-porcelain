from tests.conftest import call, list_tools


def text(result) -> str:
    return " ".join(c.text for c in result.content)


def test_search_returns_only_the_summary_fields(connector):
    result = call(connector, "records_search", {"query": "late"})
    assert not result.is_error
    rows = result.structured_content["records"]
    assert [r["id"] for r in rows] == ["r1", "r2"]
    assert set(rows[0]) == {"id", "title", "status", "updated"}
    assert "example.com" not in text(result)  # the other system's extra fields stay there


def test_search_caps_rows(connector):
    result = call(connector, "records_search", {"query": "late", "limit": 1})
    assert len(result.structured_content["records"]) == 1
    assert call(connector, "records_search", {"query": "late", "limit": 500}).is_error


def test_search_refuses_an_empty_query(connector, fake):
    result = call(connector, "records_search", {"query": "   "})
    assert result.is_error and "1-200 characters" in text(result)
    assert fake.requests == []


def test_get_one_record(connector):
    result = call(connector, "records_get", {"record_id": "r2"})
    assert result.structured_content == {
        "id": "r2",
        "title": "Late invoice",
        "status": "closed",
        "updated": "2026-01-02",
    }


def test_get_says_not_found(connector):
    result = call(connector, "records_get", {"record_id": "nope"})
    assert result.is_error and "Not found" in text(result)


def test_an_id_cannot_change_the_path(connector, fake):
    for bad in ("../admin", "r1/notes", "r1?x=1", ""):
        result = call(connector, "records_get", {"record_id": bad})
        assert result.is_error and "record_id must be" in text(result)
    assert fake.requests == []


def test_not_connected_is_said_plainly():
    from app.main import build_connector

    result = call(build_connector(), "records_search", {"query": "late"})
    assert result.is_error and "not connected yet" in text(result)


# Read-only by default.


def test_write_tools_are_absent_by_default(connector, fake):
    assert {t.name for t in list_tools(connector)} == {"records_search", "records_get"}
    assert connector.withheld == ["records_add_note"]
    result = call(connector, "records_add_note", {"record_id": "r1", "text": "hello"})
    assert result.is_error and fake.notes == []


def test_every_default_tool_is_marked_read_only(connector):
    for tool in list_tools(connector):
        assert tool.annotations.read_only_hint is True, tool.name
        assert tool.description, tool.name


def test_writes_must_be_switched_on(monkeypatch, fake):
    from app.main import build_connector
    from tests.conftest import upstream_for

    monkeypatch.setenv("CONNECTOR_ALLOW_WRITES", "yes")  # only "true" counts
    assert "records_add_note" not in build_connector(upstream_for(fake)).registered
    monkeypatch.setenv("CONNECTOR_ALLOW_WRITES", "true")
    assert build_connector(upstream_for(fake)).registered["records_add_note"] is False


def test_a_write_tool_writes_when_switched_on(writing_connector, fake):
    tools = {t.name: t for t in list_tools(writing_connector)}
    assert tools["records_add_note"].annotations.read_only_hint is False
    result = call(writing_connector, "records_add_note", {"record_id": "r1", "text": " hello "})
    assert not result.is_error
    assert fake.notes == [("r1", "hello")]
