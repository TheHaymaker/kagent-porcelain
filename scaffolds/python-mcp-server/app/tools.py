"""The connector's tools: one function per action a person described.

Replace the example tools below with the real ones. Rules that keep a
connector safe and useful:

- One tool per action, named ``<system>_<verb>_<thing>`` in lowercase, with a
  docstring written for the model: what it returns and when to use it.
- Reads use ``@connector.read_tool()`` and ``upstream.get``. Anything that
  creates, changes or deletes uses ``@connector.write_tool()`` and
  ``upstream.send``; it exists only when ``CONNECTOR_ALLOW_WRITES=true``.
- Validate every argument before it goes into a path or a query.
- Return small, plain data: the fields a person would want, a capped number of
  rows, never the other system's whole answer.
- Raise ``ToolError`` with a sentence the model can act on. Any other exception
  reaches the caller as "Error executing tool" with no details.
- List every tool in ``connector.yaml``; a test keeps the two in step.
- Test each tool in ``tests/test_tools.py`` against the fake in
  ``tests/conftest.py``. The other test files check the guard rails for any
  set of tools and need no changes.
"""

from __future__ import annotations

import re
from typing import Annotated, Any

from pydantic import Field

from app.connector import Connector, ToolError
from app.upstream import Upstream, UpstreamError

MAX_ROWS = 50
RECORD_ID = re.compile(r"^[A-Za-z0-9_-]{1,64}$")


def _summary(record: dict[str, Any]) -> dict[str, Any]:
    # Only the fields people asked for. Never pass the other system's whole
    # record through: it may hold personal data nobody asked to see.
    return {
        "id": str(record.get("id", "")),
        "title": str(record.get("title", "")),
        "status": str(record.get("status", "")),
        "updated": str(record.get("updated", "")),
    }


def _checked_id(record_id: str) -> str:
    if not RECORD_ID.match(record_id):
        raise ToolError("record_id must be 1-64 letters, digits, - or _.")
    return record_id


def register(connector: Connector, upstream: Upstream) -> None:
    @connector.read_tool()
    async def records_search(
        query: Annotated[str, Field(description="Words to look for in a record's title")],
        limit: Annotated[
            int, Field(description="How many records to return", ge=1, le=MAX_ROWS)
        ] = 10,
    ) -> dict[str, Any]:
        """Search records by title. Returns up to `limit` records (id, title,
        status, updated), newest first. Use records_get for one record's details."""
        query = query.strip()
        if not query or len(query) > 200:
            raise ToolError("query must be 1-200 characters.")
        try:
            found = await upstream.get("/records", {"q": query, "limit": limit})
        except UpstreamError as exc:
            raise ToolError(str(exc)) from None
        rows = found.get("records", []) if isinstance(found, dict) else []
        return {"records": [_summary(r) for r in rows[:limit] if isinstance(r, dict)]}

    @connector.read_tool()
    async def records_get(
        record_id: Annotated[str, Field(description="The record's id, from records_search")],
    ) -> dict[str, Any]:
        """Get one record by id: its id, title, status and when it last changed."""
        try:
            record = await upstream.get(f"/records/{_checked_id(record_id)}")
        except UpstreamError as exc:
            raise ToolError(str(exc)) from None
        if not isinstance(record, dict):
            raise ToolError("The other system returned something that is not a record.")
        return _summary(record)

    # A write tool. It is registered only when CONNECTOR_ALLOW_WRITES=true, so
    # the connector stays read-only until its requester asks for writes and
    # whoever approves the deploy agrees. Delete it if nobody asked to write.
    @connector.write_tool()
    async def records_add_note(
        record_id: Annotated[str, Field(description="The record's id, from records_search")],
        text: Annotated[str, Field(description="The note, in plain text", max_length=2000)],
    ) -> dict[str, Any]:
        """Add a note to a record. Changes the other system: people there see it."""
        text = text.strip()
        if not text:
            raise ToolError("text must not be empty.")
        try:
            await upstream.send("POST", f"/records/{_checked_id(record_id)}/notes", {"text": text})
        except UpstreamError as exc:
            raise ToolError(str(exc)) from None
        return {"added": True, "record_id": record_id}
