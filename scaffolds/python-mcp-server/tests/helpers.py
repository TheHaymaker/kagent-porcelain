"""Helpers every test file can use. Nothing here knows about particular tools."""

import anyio
from mcp.client import Client


def call(connector, tool: str, arguments: dict):
    """Calls one tool the way an agent would and returns the MCP result."""

    async def run():
        async with Client(connector.mcp) as client:
            return await client.call_tool(tool, arguments)

    return anyio.run(run)


def list_tools(connector):
    async def run():
        async with Client(connector.mcp) as client:
            return (await client.list_tools()).tools

    return anyio.run(run)


def text(result) -> str:
    return " ".join(c.text for c in result.content)
