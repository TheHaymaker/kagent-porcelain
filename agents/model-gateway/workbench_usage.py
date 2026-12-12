"""Workbench usage reporter: a LiteLLM custom callback.

After every successful model call, LiteLLM hands this callback the call's
logging payload. The reporter turns it into Workbench's usage report and
posts it, in small batches, to Workbench's internal hooks listener
(``POST /hooks/usage``), signed the way ``server/internal/hooks`` checks it:

    X-Workbench-Signature: sha256=<hex HMAC-SHA256(secret, body)>

over the exact body bytes sent.

Attribution. The person, crew and bot come only from the virtual key: its
metadata (``person_id``, ``crew_id``, ``bot_id``, set when the key is minted)
or its alias (``crew:<id>``, ``bot:<id>``, ``person:<id>``). Workbench's own
keys (lessons, the platform agents) carry ``person_id: workbench-system``.
A key that names no one (the master key, a key minted by hand) is refused by
Workbench with HTTP 400; the warning names the key's alias. Request tags and
request metadata are chosen by the caller, so they may only add the
conversation (``session:<id>`` / ``workbench_session_id``) and the app
(``app:<id>`` / ``workbench_app_id``), which Workbench uses as hints; a caller
can never bill another person or crew.

Delivery. Posting happens on a background thread so model calls never wait
on Workbench. Network errors, 408, 429 and 5xx are retried with capped
exponential backoff and jitter; any other 4xx is a report Workbench will
never accept, so it is dropped with a warning. Each report carries LiteLLM's
call ID as ``requestId``, so a batch re-sent after a timeout is not counted
twice. Logs never contain the secret, the signature or the body.

Configuration (environment):
    WORKBENCH_USAGE_URL          default http://workbench-hooks.workbench.svc.cluster.local:8090/hooks/usage
    WORKBENCH_USAGE_SECRET_FILE  default /var/run/secrets/workbench/usage-secret
With no secret the reporter is disabled and says so once.

Load it from the LiteLLM config (this file sits beside config.yaml):
    litellm_settings:
      callbacks: workbench_usage.usage_reporter
"""

from __future__ import annotations

import atexit
import hashlib
import hmac
import json
import logging
import os
import queue
import random
import threading
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone
from typing import Any, Callable, Optional

try:  # LiteLLM is present in the gateway image; the unit tests run without it.
    from litellm.integrations.custom_logger import CustomLogger
except ImportError:  # pragma: no cover - exercised only outside the gateway
    CustomLogger = object  # type: ignore[misc,assignment]

log = logging.getLogger("workbench_usage")

DEFAULT_URL = "http://workbench-hooks.workbench.svc.cluster.local:8090/hooks/usage"
DEFAULT_SECRET_FILE = "/var/run/secrets/workbench/usage-secret"
SIGNATURE_HEADER = "X-Workbench-Signature"


def encode(reports: list[dict]) -> bytes:
    """The exact body bytes that are signed and sent: compact, sorted JSON."""
    return json.dumps(reports, separators=(",", ":"), sort_keys=True, ensure_ascii=False).encode("utf-8")


def sign(secret: bytes, body: bytes) -> str:
    """notify.Sign in the Go server: "sha256=" + hex HMAC-SHA256."""
    return "sha256=" + hmac.new(secret, body, hashlib.sha256).hexdigest()


def _get(obj: Any, key: str, default: Any = None) -> Any:
    if isinstance(obj, dict):
        return obj.get(key, default)
    return getattr(obj, key, default)


def _int(v: Any) -> int:
    try:
        return max(0, int(v or 0))
    except (TypeError, ValueError):
        return 0


def _rfc3339(ts: Any) -> str:
    if isinstance(ts, datetime):
        dt = ts if ts.tzinfo else ts.replace(tzinfo=timezone.utc)
    elif isinstance(ts, (int, float)) and ts > 0:
        dt = datetime.fromtimestamp(ts, timezone.utc)
    else:
        dt = datetime.now(timezone.utc)
    return dt.astimezone(timezone.utc).isoformat(timespec="microseconds").replace("+00:00", "Z")


def _prefixed(values: Any, prefix: str) -> str:
    """The first "<prefix>:<id>" among values, as <id>."""
    if isinstance(values, str):
        values = [values]
    for v in values or []:
        if isinstance(v, str) and v.startswith(prefix + ":") and len(v) > len(prefix) + 1:
            return v[len(prefix) + 1:]
    return ""


def build_report(kwargs: dict, response_obj: Any = None, end_time: Any = None) -> Optional[dict]:
    """Workbench's UsageReport for one call, or None if there is nothing to report."""
    slo = kwargs.get("standard_logging_object") or {}
    params_meta = (kwargs.get("litellm_params") or {}).get("metadata") or {}
    slo_meta = slo.get("metadata") or {}
    meta = {**params_meta, **{k: v for k, v in slo_meta.items() if v not in (None, "")}}

    key_meta = meta.get("user_api_key_metadata") or {}
    if not isinstance(key_meta, dict):
        key_meta = {}
    alias = meta.get("user_api_key_alias") or ""

    # Caller-supplied hints: request tags and the request body's metadata.
    tags = slo.get("request_tags") or meta.get("tags") or []
    asked = meta.get("requester_metadata") or {}
    if not isinstance(asked, dict):
        asked = {}

    usage = _get(response_obj, "usage") or {}
    model = slo.get("model_group") or meta.get("model_group") or slo.get("model") or kwargs.get("model") or ""
    request_id = slo.get("id") or kwargs.get("litellm_call_id") or _get(response_obj, "id") or ""
    if not model or not request_id:
        return None
    cost = slo.get("response_cost")
    if cost is None:
        cost = kwargs.get("response_cost") or 0.0
    return {
        "personId": str(key_meta.get("person_id") or _prefixed(alias, "person")),
        "crewId": str(key_meta.get("crew_id") or _prefixed(alias, "crew")),
        "botId": str(key_meta.get("bot_id") or _prefixed(alias, "bot")),
        "sessionId": str(key_meta.get("session_id") or _prefixed(tags, "session") or asked.get("workbench_session_id") or ""),
        "appId": str(key_meta.get("app_id") or _prefixed(tags, "app") or asked.get("workbench_app_id") or ""),
        "model": str(model),
        "inputTokens": _int(slo.get("prompt_tokens", _get(usage, "prompt_tokens"))),
        "outputTokens": _int(slo.get("completion_tokens", _get(usage, "completion_tokens"))),
        "costMicros": max(0, round(float(cost or 0.0) * 1_000_000)),
        "requestId": str(request_id),
        "time": _rfc3339(slo.get("endTime") or end_time),
        # Only to name the key in logs when a report cannot be attributed.
        "keyAlias": str(alias),
    }


class UsageReporter(CustomLogger):  # type: ignore[misc,valid-type]
    """Queues a report per successful call and posts batches in the background."""

    def __init__(
        self,
        url: str = DEFAULT_URL,
        secret: bytes = b"",
        *,
        opener: Callable[..., Any] = urllib.request.urlopen,
        sleep: Callable[[float], None] = time.sleep,
        max_attempts: int = 6,
        base_delay: float = 0.5,
        max_delay: float = 30.0,
        timeout: float = 10.0,
        batch_size: int = 50,
        flush_interval: float = 1.0,
        max_queue: int = 10_000,
    ) -> None:
        if CustomLogger is not object:
            super().__init__()
        self.url = url
        self._secret = secret
        self._opener = opener
        self._sleep = sleep
        self.max_attempts = max_attempts
        self.base_delay = base_delay
        self.max_delay = max_delay
        self.timeout = timeout
        self.batch_size = batch_size
        self.flush_interval = flush_interval
        self._queue: "queue.Queue[dict]" = queue.Queue(maxsize=max_queue)
        self._thread: Optional[threading.Thread] = None
        self._lock = threading.Lock()
        self._warned_disabled = False

    def __repr__(self) -> str:  # never show the secret
        return f"UsageReporter(url={self.url!r}, enabled={self.enabled})"

    @classmethod
    def from_env(cls) -> "UsageReporter":
        url = os.environ.get("WORKBENCH_USAGE_URL") or DEFAULT_URL
        path = os.environ.get("WORKBENCH_USAGE_SECRET_FILE") or DEFAULT_SECRET_FILE
        secret = b""
        try:
            with open(path, "rb") as f:
                secret = f.read().strip()
        except OSError:
            pass
        return cls(url, secret)

    @property
    def enabled(self) -> bool:
        return bool(self._secret and self.url)

    # LiteLLM hooks. Both paths only queue, so a call never waits on Workbench.
    def log_success_event(self, kwargs, response_obj, start_time, end_time):  # noqa: D102
        self.report(kwargs, response_obj, end_time)

    async def async_log_success_event(self, kwargs, response_obj, start_time, end_time):  # noqa: D102
        self.report(kwargs, response_obj, end_time)

    def report(self, kwargs: dict, response_obj: Any = None, end_time: Any = None) -> None:
        if not self.enabled:
            if not self._warned_disabled:
                self._warned_disabled = True
                log.warning("workbench usage reporting is off: no usage secret configured")
            return
        try:
            r = build_report(kwargs, response_obj, end_time)
        except Exception:  # a malformed payload must never break the model call
            log.exception("workbench usage: could not read the call's usage")
            return
        if r is None:
            return
        try:
            self._queue.put_nowait(r)
        except queue.Full:
            log.error("workbench usage: queue full, dropped the report for request %s", r["requestId"])
            return
        self._ensure_thread()

    def _ensure_thread(self) -> None:
        with self._lock:
            if self._thread is None or not self._thread.is_alive():
                self._thread = threading.Thread(target=self._run, name="workbench-usage", daemon=True)
                self._thread.start()

    def _run(self) -> None:
        while True:
            batch = [self._queue.get()]
            deadline = time.monotonic() + self.flush_interval
            while len(batch) < self.batch_size:
                left = deadline - time.monotonic()
                if left <= 0:
                    break
                try:
                    batch.append(self._queue.get(timeout=left))
                except queue.Empty:
                    break
            try:
                self.send(batch)
            finally:
                for _ in batch:
                    self._queue.task_done()

    def flush(self, timeout: float = 5.0) -> bool:
        """Wait up to timeout for queued reports to be sent or given up on.
        True when nothing is left."""
        deadline = time.monotonic() + timeout
        while self._queue.unfinished_tasks and time.monotonic() < deadline:
            time.sleep(0.01)
        return not self._queue.unfinished_tasks

    def send(self, batch: list[dict]) -> bool:
        """Post one batch with retries. True when Workbench accepted it."""
        body = encode(batch)
        headers = {"Content-Type": "application/json", SIGNATURE_HEADER: sign(self._secret, body)}
        for attempt in range(1, self.max_attempts + 1):
            status = 0
            try:
                req = urllib.request.Request(self.url, data=body, headers=headers, method="POST")
                with self._opener(req, timeout=self.timeout) as resp:
                    status = getattr(resp, "status", None) or resp.getcode()
            except urllib.error.HTTPError as e:
                status = e.code
            except (urllib.error.URLError, OSError) as e:
                log.warning("workbench usage: post failed (attempt %d/%d): %s", attempt, self.max_attempts,
                            type(e).__name__)
            if 200 <= status < 300:
                return True
            if status and status not in (408, 429) and status < 500:
                # 401 is a wrong secret, 400 a report Workbench refuses (its
                # key names no person or crew); both will fail again, so
                # retrying only delays the queue. Key aliases are not secret.
                aliases = sorted({str(r.get("keyAlias") or "(no alias)") for r in batch if isinstance(r, dict)})
                log.warning("workbench usage: Workbench refused %d reports with HTTP %d; dropped (keys: %s)",
                            len(batch), status, ", ".join(aliases)[:200])
                return False
            if status:
                log.warning("workbench usage: HTTP %d (attempt %d/%d)", status, attempt, self.max_attempts)
            if attempt < self.max_attempts:
                delay = min(self.max_delay, self.base_delay * 2 ** (attempt - 1))
                self._sleep(delay * random.uniform(0.5, 1.0))
        log.error("workbench usage: gave up on %d reports after %d attempts", len(batch), self.max_attempts)
        return False


# The instance LiteLLM loads (litellm_settings.callbacks).
usage_reporter = UsageReporter.from_env()
atexit.register(usage_reporter.flush)
