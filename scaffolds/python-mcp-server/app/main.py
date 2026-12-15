"""workbench-connector: an MCP server (connector) for Workbench agents.

Serves the tools in ``app/tools.py`` over MCP Streamable HTTP at ``/mcp`` and
liveness at ``/healthz``. Stateless: any replica can answer any request.
"""

from __future__ import annotations

import hmac
import logging
import os
import re
import time
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager

from mcp.server.transport_security import TransportSecuritySettings
from starlette.applications import Starlette
from starlette.requests import Request
from starlette.responses import JSONResponse, Response
from starlette.routing import Mount, Route
from starlette.types import ASGIApp, Message, Receive, Scope, Send

from app import tools
from app.connector import Caller, Connector, caller_context, writes_allowed
from app.logging_config import configure_logging, trace_context, trace_from_headers
from app.upstream import Upstream

APP_NAME = "workbench-connector"
INSTRUCTIONS = (
    "Tools for the records system. Search first, then get one record by id. "
    "Tools return a small summary, never the whole record."
)
# 1 MiB is far more than a tool call needs.
MAX_REQUEST_BYTES = 1024 * 1024

configure_logging()
log = logging.getLogger(APP_NAME)
# httpx logs every request URL at INFO, query included: what a person searched
# for does not belong in logs.
logging.getLogger("httpx").setLevel(logging.WARNING)

_UNSAFE = re.compile(r"[^A-Za-z0-9@._:/+-]")


def _header(request: Request, name: str, default: str = "") -> str:
    # Header values go into logs: keep them short and free of control characters.
    return _UNSAFE.sub("", request.headers.get(name, ""))[:128] or default


class RequestLog:
    """One structured log line per request, and the caller for tool logs."""

    def __init__(self, app: ASGIApp, project_id: str | None) -> None:
        self.app = app
        self.project_id = project_id

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] != "http":
            await self.app(scope, receive, send)
            return
        request = Request(scope)
        trace = trace_context.set(trace_from_headers(request.headers, self.project_id))
        caller = caller_context.set(
            Caller(
                user=_header(request, "x-user-id", "unknown"),
                crew=_header(request, "x-workbench-crew"),
                bot=_header(request, "x-workbench-bot"),
            )
        )
        status = 500
        start = time.perf_counter()

        async def send_with_status(message: Message) -> None:
            nonlocal status
            if message["type"] == "http.response.start":
                status = message["status"]
                message.setdefault("headers", []).append((b"x-content-type-options", b"nosniff"))
            await send(message)

        try:
            await self.app(scope, receive, send_with_status)
        finally:
            if request.url.path != "/healthz":
                log.info(
                    f"{request.method} {request.url.path} {status}",
                    extra={
                        "fields": {
                            "httpRequest": {
                                "requestMethod": request.method,
                                "requestUrl": request.url.path,
                                "status": status,
                                "latency": f"{time.perf_counter() - start:.6f}s",
                                "userAgent": request.headers.get("user-agent", ""),
                            }
                        }
                    },
                )
            caller_context.reset(caller)
            trace_context.reset(trace)


def _caller_token() -> str | None:
    # CONNECTOR_CALLER_TOKEN_FILE: a file holding the token Workbench's
    # agents send as "Authorization: Bearer <token>", mounted from the crew
    # secret. Read on every call, so a new token needs no restart.
    path = os.environ.get("CONNECTOR_CALLER_TOKEN_FILE")
    if not path:
        return None
    with open(path, encoding="utf-8") as f:
        return f.read().strip() or None


def _in_cluster() -> bool:
    return bool(os.environ.get("KUBERNETES_SERVICE_HOST"))


class CallerCheck:
    """Refuses /mcp requests that don't carry the caller token.

    A NetworkPolicy is meant to let only the crew's agents connect, but
    nothing guarantees one exists or is enforced. So in a cluster the
    connector also needs a token: without CONNECTOR_CALLER_TOKEN_FILE it
    refuses every call rather than serve whoever can reach it. Off a cluster
    (local runs and tests) an unset token means no check.
    """

    def __init__(self, app: ASGIApp) -> None:
        self.app = app

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] != "http" or scope["path"] == "/healthz":
            await self.app(scope, receive, send)
            return
        try:
            expected = _caller_token()
        except OSError:
            log.exception("caller token file unreadable: refusing the call")
            await Response("caller not verified", status_code=503)(scope, receive, send)
            return
        if expected is None:
            if _in_cluster():
                log.error("CONNECTOR_CALLER_TOKEN_FILE is not set: refusing the call")
                await Response("caller not verified", status_code=503)(scope, receive, send)
                return
            await self.app(scope, receive, send)
            return
        sent = Request(scope).headers.get("authorization", "")
        scheme, _, token = sent.partition(" ")
        if scheme.lower() != "bearer" or not hmac.compare_digest(
            token.strip().encode(), expected.encode()
        ):
            await Response(
                "caller not verified", status_code=401, headers={"WWW-Authenticate": "Bearer"}
            )(scope, receive, send)
            return
        await self.app(scope, receive, send)


def _transport_security() -> TransportSecuritySettings:
    # MCP_ALLOWED_HOSTS: comma-separated Host values the server answers to,
    # e.g. "my-connector.crew-ops.svc.cluster.local:8080". Unset, the Host
    # check is off: fine inside a cluster where a NetworkPolicy decides who can
    # connect, not for a server reachable from a browser.
    hosts = [h.strip() for h in os.environ.get("MCP_ALLOWED_HOSTS", "").split(",") if h.strip()]
    if not hosts:
        return TransportSecuritySettings(enable_dns_rebinding_protection=False)
    return TransportSecuritySettings(enable_dns_rebinding_protection=True, allowed_hosts=hosts)


def build_connector(
    upstream: Upstream | None = None, *, allow_writes: bool | None = None
) -> Connector:
    """The connector with its tools registered. Tests pass a fake upstream."""
    allow = writes_allowed() if allow_writes is None else allow_writes
    connector = Connector(APP_NAME, INSTRUCTIONS, allow_writes=allow)
    tools.register(connector, upstream or Upstream.from_env(allow_writes=allow))
    return connector


def create_app(
    upstream: Upstream | None = None,
    *,
    allow_writes: bool | None = None,
    connector: Connector | None = None,
) -> ASGIApp:
    """The ASGI app. Tests pass a fake upstream, or a whole connector."""
    connector = connector or build_connector(upstream, allow_writes=allow_writes)
    mcp_app = connector.mcp.streamable_http_app(
        stateless_http=True,
        json_response=True,
        max_request_body_size=MAX_REQUEST_BYTES,
        transport_security=_transport_security(),
    )

    @asynccontextmanager
    async def lifespan(_: Starlette) -> AsyncIterator[None]:
        async with connector.mcp.session_manager.run():
            log.info(
                "connector started",
                extra={
                    "fields": {
                        "tools": sorted(connector.registered),
                        "writes": connector.allow_writes,
                        "withheldWriteTools": sorted(connector.withheld),
                    }
                },
            )
            yield

    async def healthz(_: Request) -> JSONResponse:
        # Liveness only: no call to the other system, so its outage does not
        # make the platform restart a healthy server.
        return JSONResponse({"status": "ok"})

    app = Starlette(
        routes=[Route("/healthz", healthz, methods=["GET"]), Mount("/", app=mcp_app)],
        lifespan=lifespan,
    )
    return RequestLog(CallerCheck(app), os.environ.get("GOOGLE_CLOUD_PROJECT"))


app = create_app()
