"""The one door to the system this connector talks to.

Every tool goes through ``Upstream``, so the rules live in one place:

- one base URL (``UPSTREAM_BASE_URL``), https only, and no request leaves it:
  paths are relative and redirects are not followed;
- the credential is read from a mounted file (``UPSTREAM_TOKEN_FILE``), never
  from code, chat or a plain environment variable, and never logged;
- a timeout and a response size limit on every call;
- ``get`` for reads; ``send`` for writes, which refuses unless writes are on.

Errors raised to tools name the status and the path, never the credential or
the response body.
"""

from __future__ import annotations

import os
from pathlib import Path
from typing import Any
from urllib.parse import urlsplit

import httpx

DEFAULT_TIMEOUT_SECONDS = 10.0
DEFAULT_MAX_BYTES = 1024 * 1024
LOCAL_HOSTS = {"localhost", "127.0.0.1", "::1"}
WRITE_METHODS = {"POST", "PUT", "PATCH", "DELETE"}


class UpstreamError(Exception):
    """A failure talking to the other system, safe to show to the caller."""


class NotConnected(UpstreamError):
    def __init__(self) -> None:
        super().__init__("This connector is not connected yet: UPSTREAM_BASE_URL is not set.")


class Upstream:
    def __init__(
        self,
        base_url: str | None,
        *,
        token_file: str | None = None,
        auth_header: str = "Authorization",
        auth_prefix: str = "Bearer ",
        allow_writes: bool = False,
        timeout: float = DEFAULT_TIMEOUT_SECONDS,
        max_bytes: int = DEFAULT_MAX_BYTES,
        transport: httpx.AsyncBaseTransport | None = None,
    ) -> None:
        self.base_url = _checked_base_url(base_url) if base_url else None
        self.token_file = Path(token_file) if token_file else None
        self.auth_header = auth_header
        self.auth_prefix = auth_prefix
        self.allow_writes = allow_writes
        self.timeout = timeout
        self.max_bytes = max_bytes
        self._transport = transport

    @classmethod
    def from_env(cls, *, allow_writes: bool = False) -> Upstream:
        return cls(
            os.environ.get("UPSTREAM_BASE_URL") or None,
            token_file=os.environ.get("UPSTREAM_TOKEN_FILE") or None,
            auth_header=os.environ.get("UPSTREAM_AUTH_HEADER", "Authorization"),
            auth_prefix=os.environ.get("UPSTREAM_AUTH_PREFIX", "Bearer "),
            allow_writes=allow_writes,
        )

    async def get(self, path: str, params: dict[str, Any] | None = None) -> Any:
        """Read JSON from ``path`` (relative to the base URL)."""
        return await self._request("GET", path, params=params)

    async def send(self, method: str, path: str, body: dict[str, Any] | None = None) -> Any:
        """Write: POST, PUT, PATCH or DELETE. Refused unless writes are on."""
        method = method.upper()
        if method not in WRITE_METHODS:
            raise ValueError(f"send() is for writes, not {method}")
        if not self.allow_writes:
            raise UpstreamError("This connector is read-only.")
        return await self._request(method, path, body=body)

    async def _request(
        self,
        method: str,
        path: str,
        *,
        params: dict[str, Any] | None = None,
        body: dict[str, Any] | None = None,
    ) -> Any:
        if not self.base_url:
            raise NotConnected()
        url = self.base_url + _checked_path(path)
        try:
            async with httpx.AsyncClient(
                timeout=self.timeout, follow_redirects=False, transport=self._transport
            ) as client:
                async with client.stream(
                    method, url, params=params, json=body, headers=self._headers()
                ) as response:
                    raw = await self._read(response, path)
        except httpx.TimeoutException:
            raise UpstreamError(f"The other system did not answer in time ({path}).") from None
        except httpx.HTTPError:
            raise UpstreamError(f"The other system could not be reached ({path}).") from None
        if response.status_code == 404:
            raise UpstreamError(f"Not found ({path}).")
        if response.status_code in (401, 403):
            raise UpstreamError(
                f"The other system refused the connector's credential "
                f"(HTTP {response.status_code}, {path})."
            )
        if response.status_code >= 400 or 300 <= response.status_code < 400:
            raise UpstreamError(f"The other system answered HTTP {response.status_code} ({path}).")
        if not raw:
            return None
        try:
            return httpx.Response(200, content=raw).json()
        except ValueError:
            raise UpstreamError(f"The other system did not answer with JSON ({path}).") from None

    async def _read(self, response: httpx.Response, path: str) -> bytes:
        chunks: list[bytes] = []
        size = 0
        async for chunk in response.aiter_bytes():
            size += len(chunk)
            if size > self.max_bytes:
                raise UpstreamError(
                    f"The answer was larger than {self.max_bytes} bytes ({path}). "
                    "Ask for less: a smaller limit or a narrower search."
                )
            chunks.append(chunk)
        return b"".join(chunks)

    def _headers(self) -> dict[str, str]:
        headers = {"Accept": "application/json"}
        if self.token_file:
            try:
                # Read on every call, so a rotated secret is picked up.
                token = self.token_file.read_text(encoding="utf-8").strip()
            except OSError:
                raise UpstreamError("The connector's credential could not be read.") from None
            if not token:
                raise UpstreamError("The connector's credential is empty.")
            headers[self.auth_header] = f"{self.auth_prefix}{token}"
        return headers


def _checked_base_url(value: str) -> str:
    parts = urlsplit(value)
    if parts.username or parts.password or parts.query or parts.fragment:
        raise ValueError("UPSTREAM_BASE_URL must be a plain URL: no credentials, query or fragment")
    if not parts.hostname:
        raise ValueError("UPSTREAM_BASE_URL must be an absolute URL")
    if parts.scheme != "https" and not (parts.scheme == "http" and parts.hostname in LOCAL_HOSTS):
        raise ValueError("UPSTREAM_BASE_URL must be https (http only for localhost)")
    return value.rstrip("/")


def _checked_path(path: str) -> str:
    if not path.startswith("/") or path.startswith("//") or "\\" in path:
        raise ValueError(f"path {path!r} must start with one /")
    if any(part in ("..", ".") for part in path.split("?")[0].split("/")):
        raise ValueError(f"path {path!r} must not contain . or .. segments")
    if "?" in path or "#" in path:
        raise ValueError(f"path {path!r}: pass query values as params")
    return path
