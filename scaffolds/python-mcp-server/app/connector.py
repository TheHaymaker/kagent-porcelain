"""Registers tools, read-only unless writes are switched on.

A connector's tools are plain functions registered with one of two decorators:

- ``@connector.read_tool()`` for a tool that only reads. Always registered, and
  marked ``readOnlyHint`` so clients know it changes nothing.
- ``@connector.write_tool()`` for a tool that creates, changes or deletes
  something. Registered only when ``CONNECTOR_ALLOW_WRITES=true``, so a
  connector is read-only until whoever deploys it decides otherwise.

Every call is logged as one line with the tool's name, the outcome, how long it
took and who called. Arguments and results are never logged: they can hold
personal data.
"""

from __future__ import annotations

import contextvars
import functools
import inspect
import logging
import os
import re
import time
from collections.abc import Callable
from dataclasses import dataclass
from typing import Any

from mcp.server.mcpserver import MCPServer
from mcp.server.mcpserver.exceptions import ToolError
from mcp.types import ToolAnnotations

log = logging.getLogger("connector")

WRITES_ENV = "CONNECTOR_ALLOW_WRITES"
TOOL_NAME = re.compile(r"^[a-z][a-z0-9_]{2,63}$")

__all__ = ["Caller", "Connector", "ToolError", "caller_context", "writes_allowed"]


@dataclass(frozen=True)
class Caller:
    """Who is calling, as Workbench's agents report it in request headers.

    Good for logs. Not proof of identity: any client that can reach the server
    can set these headers. Who may reach it is a network rule (IAM.md).
    """

    user: str = "unknown"
    crew: str = ""
    bot: str = ""


caller_context: contextvars.ContextVar[Caller] = contextvars.ContextVar("caller", default=Caller())  # noqa: B039


def writes_allowed() -> bool:
    return os.environ.get(WRITES_ENV, "").strip().lower() == "true"


class Connector:
    def __init__(self, name: str, instructions: str, *, allow_writes: bool = False) -> None:
        self.mcp = MCPServer(name, instructions=instructions)
        self.allow_writes = allow_writes
        # Tool name -> True when read-only. Only tools that are registered.
        self.registered: dict[str, bool] = {}
        # Write tools left out because writes are off.
        self.withheld: list[str] = []

    def read_tool(self, *, open_world: bool = True) -> Callable:
        """A tool that only reads. ``open_world``: it talks to another system."""
        return self._tool(read_only=True, destructive=False, open_world=open_world)

    def write_tool(self, *, destructive: bool = False, open_world: bool = True) -> Callable:
        """A tool that changes something. ``destructive``: it deletes or overwrites."""
        return self._tool(read_only=False, destructive=destructive, open_world=open_world)

    def _tool(self, *, read_only: bool, destructive: bool, open_world: bool) -> Callable:
        def decorate(fn: Callable) -> Callable:
            name = fn.__name__
            if not TOOL_NAME.match(name):
                raise ValueError(f"tool name {name!r}: use lowercase letters, digits and _")
            if name in self.registered or name in self.withheld:
                raise ValueError(f"tool {name!r} is defined twice")
            if not inspect.iscoroutinefunction(fn):
                raise TypeError(f"tool {name!r} must be an async function")
            if not (fn.__doc__ or "").strip():
                raise ValueError(f"tool {name!r} needs a docstring: it is what the model reads")
            if not read_only and not self.allow_writes:
                self.withheld.append(name)
                return fn
            annotations = ToolAnnotations(
                readOnlyHint=read_only,
                destructiveHint=destructive if not read_only else False,
                openWorldHint=open_world,
            )
            self.mcp.tool(annotations=annotations)(_logged(fn, read_only))
            self.registered[name] = read_only
            return fn

        return decorate


def _logged(fn: Callable, read_only: bool) -> Callable:
    @functools.wraps(fn)
    async def call(*args: Any, **kwargs: Any) -> Any:
        start = time.perf_counter()
        outcome = "ok"
        try:
            return await fn(*args, **kwargs)
        except ToolError:
            outcome = "refused"
            raise
        except Exception:
            # The caller sees only "Error executing tool <name>"; the MCP
            # library logs the stack trace.
            outcome = "error"
            raise
        finally:
            who = caller_context.get()
            log.info(
                f"tool {fn.__name__} {outcome}",
                extra={
                    "fields": {
                        "tool": fn.__name__,
                        "outcome": outcome,
                        "readOnly": read_only,
                        "latency": f"{time.perf_counter() - start:.6f}s",
                        "requester": who.user,
                        "crew": who.crew,
                        "bot": who.bot,
                    }
                },
            )

    return call
