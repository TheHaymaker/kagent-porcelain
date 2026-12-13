import json
import logging

import pytest

from app.connector import Connector, ToolError
from tests.conftest import call


def test_a_tool_needs_a_docstring_and_a_plain_name():
    connector = Connector("t", "i")

    async def undocumented() -> str:
        return ""

    with pytest.raises(ValueError, match="docstring"):
        connector.read_tool()(undocumented)

    async def Bad() -> str:  # noqa: N802
        """Doc."""
        return ""

    with pytest.raises(ValueError, match="lowercase"):
        connector.read_tool()(Bad)

    def not_async() -> str:
        """Doc."""
        return ""

    with pytest.raises(TypeError, match="async"):
        connector.read_tool()(not_async)


def test_a_tool_cannot_be_defined_twice():
    connector = Connector("t", "i")

    async def things_list() -> str:
        """List things."""
        return ""

    connector.read_tool()(things_list)
    with pytest.raises(ValueError, match="twice"):
        connector.write_tool()(things_list)


def test_calls_are_logged_without_arguments_or_results(caplog):
    connector = Connector("t", "i")

    @connector.read_tool()
    async def things_find(secret_word: str) -> str:
        """Find things."""
        if secret_word == "refuse":  # noqa: S105
            raise ToolError("No.")
        if secret_word == "crash":  # noqa: S105
            raise RuntimeError("database password is hunter2")
        return "private result"

    with caplog.at_level(logging.INFO, logger="connector"):
        ok = call(connector, "things_find", {"secret_word": "swordfish"})
        refused = call(connector, "things_find", {"secret_word": "refuse"})
        crashed = call(connector, "things_find", {"secret_word": "crash"})

    assert not ok.is_error and refused.is_error and crashed.is_error
    # A crash tells the caller nothing about why.
    assert "hunter2" not in json.dumps([c.text for c in crashed.content])
    outcomes = [r.fields["outcome"] for r in caplog.records if hasattr(r, "fields")]
    assert outcomes == ["ok", "refused", "error"]
    logged = " ".join(r.getMessage() + json.dumps(getattr(r, "fields", {})) for r in caplog.records)
    assert "swordfish" not in logged and "private result" not in logged
